package securevideo

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/abugeja/lintel/pkg/hapsrv"
	"github.com/abugeja/lintel/pkg/hds"
)

// LiveDelegate serves local live view over multi-tier SRTP.
type LiveDelegate interface {
	// Prepare allocates ports and keys for a session. sess is the HAP session
	// (its LocalAddr is the address the controller reached us on).
	Prepare(sess *hapsrv.Session, req SetupEndpointsRequest) (SetupEndpointsResponse, error)
	// Start begins sending the requested tier to the prepared session.
	Start(c StreamingControl) error
	// Stop ends a session. Unknown sessions are not an error.
	Stop(session UUID) error
}

// RecordingDelegate produces Secure Video clips.
type RecordingDelegate interface {
	// Record writes one clip (init segment, then fragments, the last one
	// flagged) into st, starting cfg.PrebufferMs before now. It must return
	// once the clip is finished or st.Done() is closed.
	Record(st *hds.SendStream, cfg SelectedRecording)
}

// Config describes the camera accessory.
type Config struct {
	Name, Manufacturer, Model, Serial, Firmware string

	Sensor           Sensor
	VideoCodec       uint8 // CodecH265 for the secure video path
	VideoPayloadType uint8 // e.g. 99
	Tiers            []VideoTier
	AudioPayloadType uint8      // e.g. 110
	Audio            *AudioTier // nil: no microphone

	Recording RecordingOptions

	HDS      *hds.Server
	Live     LiveDelegate
	Recorder RecordingDelegate
	WebRTC   WebRTCDelegate // nil: remote viewing answers with an error
	Snapshot func() ([]byte, error)

	// StatePath keeps what the home hub configured (selected recording
	// configuration, switches, zones) across restarts.
	StatePath string
	Logf      func(format string, args ...any)
}

// state is persisted as JSON.
type state struct {
	SelectedRecording []byte `json:"selected_recording,omitempty"`
	RecordingActive   uint64 `json:"recording_active"`
	RecordingAudio    uint64 `json:"recording_audio"`
	CameraActive      uint64 `json:"camera_active"`
	StreamingEnabled  bool   `json:"streaming_enabled"`
	RTPEnabled        bool   `json:"rtp_enabled"`
	WebRTCEnabled     bool   `json:"webrtc_enabled"`
	MotionEnabled     bool   `json:"motion_enabled"`
	EventSnapshots    uint64 `json:"event_snapshots"`
	PeriodicSnapshots uint64 `json:"periodic_snapshots"`
	ZonesActive       uint64 `json:"zones_active"`
	Zones             []byte `json:"zones,omitempty"`
}

func defaultState() state {
	return state{
		CameraActive: 1, StreamingEnabled: true, RTPEnabled: true, WebRTCEnabled: true,
		MotionEnabled: true, EventSnapshots: 1, PeriodicSnapshots: 1,
	}
}

// Controller owns the camera's HAP services and their behaviour.
type Controller struct {
	cfg Config
	acc *hapsrv.Accessory

	motion       *hapsrv.Characteristic
	contributing *hapsrv.Characteristic
	statusActive *hapsrv.Characteristic

	mu        sync.Mutex
	st        state
	selected  *SelectedRecording
	recording *hds.SendStream
}

// New builds the accessory.
func New(cfg Config) (*Controller, error) {
	if cfg.HDS == nil || cfg.Live == nil || cfg.Recorder == nil {
		return nil, errors.New("securevideo: HDS, Live and Recorder are required")
	}
	c := &Controller{cfg: cfg, st: defaultState()}
	if err := c.load(); err != nil {
		return nil, err
	}
	if len(c.st.SelectedRecording) > 0 {
		if sel, err := DecodeSelectedRecording(c.st.SelectedRecording); err == nil {
			c.selected = &sel
		}
	}
	c.build()
	cfg.HDS.OnOpen = c.onOpen
	return c, nil
}

// Accessory returns the HAP accessory to serve.
func (c *Controller) Accessory() *hapsrv.Accessory { return c.acc }

func (c *Controller) logf(format string, args ...any) {
	if c.cfg.Logf != nil {
		c.cfg.Logf(format, args...)
	}
}

// ------------------------------------------------------------ persistence

func (c *Controller) load() error {
	if c.cfg.StatePath == "" {
		return nil
	}
	b, err := os.ReadFile(c.cfg.StatePath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(b, &c.st)
}

// saveLocked persists state; c.mu must be held.
func (c *Controller) saveLocked() {
	if c.cfg.StatePath == "" {
		return
	}
	b, err := json.MarshalIndent(c.st, "", "  ")
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(c.cfg.StatePath), 0o700)
	tmp := c.cfg.StatePath + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err == nil {
		_ = os.Rename(tmp, c.cfg.StatePath)
	}
}

// ------------------------------------------------------------ char helpers

var (
	pr   = []string{hapsrv.PermRead}
	prev = []string{hapsrv.PermRead, hapsrv.PermEvents}
	rw   = []string{hapsrv.PermRead, hapsrv.PermWrite}
	rwev = []string{hapsrv.PermRead, hapsrv.PermWrite, hapsrv.PermEvents}
	rwtw = []string{hapsrv.PermRead, hapsrv.PermWrite, hapsrv.PermEvents, hapsrv.PermTimedWrite}
	rwwr = []string{hapsrv.PermRead, hapsrv.PermWrite, hapsrv.PermWriteResponse}
)

func ch(typ, format string, perms []string, v any) *hapsrv.Characteristic {
	return &hapsrv.Characteristic{Type: typ, Format: format, Perms: perms, Value: v}
}

func u8ch(typ string, perms []string, v uint64) *hapsrv.Characteristic {
	c := ch(typ, hapsrv.FormatUint8, perms, v)
	c.MinValue, c.MaxValue, c.ValidValues = 0, 1, []int{0, 1}
	return c
}

// bindU8 makes a persisted 0/1 switch.
func (c *Controller) bindU8(typ string, perms []string, field *uint64) *hapsrv.Characteristic {
	x := u8ch(typ, perms, *field)
	x.OnRead = func(*hapsrv.Session) (any, error) {
		c.mu.Lock()
		defer c.mu.Unlock()
		return *field, nil
	}
	x.OnWrite = func(s *hapsrv.Session, v any, _ bool) (any, error) {
		n := v.(uint64)
		if n > 1 {
			return nil, hapsrv.StatusError(hapsrv.StatusInvalidValue)
		}
		c.mu.Lock()
		*field = n
		c.saveLocked()
		c.mu.Unlock()
		x.Set(n, s)
		c.afterSwitch()
		return nil, nil
	}
	return x
}

// bindBool makes a persisted boolean switch.
func (c *Controller) bindBool(typ string, perms []string, field *bool) *hapsrv.Characteristic {
	x := ch(typ, hapsrv.FormatBool, perms, *field)
	x.OnRead = func(*hapsrv.Session) (any, error) {
		c.mu.Lock()
		defer c.mu.Unlock()
		return *field, nil
	}
	x.OnWrite = func(s *hapsrv.Session, v any, _ bool) (any, error) {
		c.mu.Lock()
		*field = v.(bool)
		c.saveLocked()
		c.mu.Unlock()
		x.Set(v, s)
		c.afterSwitch()
		return nil, nil
	}
	return x
}

func (c *Controller) afterSwitch() {
	c.statusActive.Set(c.streamingAllowed(), nil)
	c.mu.Lock()
	active := c.st.RecordingActive == 1 && c.st.CameraActive == 1
	rec := c.recording
	c.mu.Unlock()
	if !active && rec != nil {
		rec.Close(hds.ReasonNotAllowed)
	}
}

func (c *Controller) streamingAllowed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.st.CameraActive == 1 && c.st.StreamingEnabled && c.st.RTPEnabled
}

// ------------------------------------------------------------ services

func (c *Controller) build() {
	cfg := c.cfg
	sensorUUID := cfg.Sensor.UUID[:]
	videoTiers := EncodeVideoTiers(cfg.VideoCodec, cfg.VideoPayloadType, cfg.Tiers)
	var audioTiers []byte
	if cfg.Audio != nil {
		audioTiers = EncodeAudioTiers(cfg.AudioPayloadType, *cfg.Audio)
	} else {
		audioTiers = []byte{}
	}

	info := &hapsrv.Service{Type: "3E", Chars: []*hapsrv.Characteristic{
		ch("14", hapsrv.FormatBool, []string{hapsrv.PermWrite}, nil),
		ch("20", hapsrv.FormatString, pr, cfg.Manufacturer),
		ch("21", hapsrv.FormatString, pr, cfg.Model),
		ch("23", hapsrv.FormatString, pr, cfg.Name),
		ch("30", hapsrv.FormatString, pr, cfg.Serial),
		ch("52", hapsrv.FormatString, pr, cfg.Firmware),
	}}

	// HAP-NodeJS always publishes Protocol Information; match the verified setup.
	protocol := &hapsrv.Service{Type: "A2", Chars: []*hapsrv.Characteristic{
		ch("37", hapsrv.FormatString, pr, "1.1.0"),
	}}

	capabilities := &hapsrv.Service{Type: "8010", Chars: []*hapsrv.Characteristic{
		ch("37", hapsrv.FormatString, pr, CapabilitiesVersion),
		ch("8011", hapsrv.FormatTLV8, pr, EncodeCapabilities(cfg.Sensor, cfg.Tiers)),
	}}

	global := &hapsrv.Service{Type: "8032", Chars: []*hapsrv.Characteristic{
		c.bindU8("21B", rwev, &c.st.CameraActive),
		c.bindBool("8041", rwtw, &c.st.StreamingEnabled),
		u8chPerm("21D", rwtw, 1),
		u8ch("21C", prev, 1),
	}}

	zones := ch("8022", hapsrv.FormatTLV8, rw, nil)
	zones.OnRead = func(*hapsrv.Session) (any, error) {
		c.mu.Lock()
		defer c.mu.Unlock()
		return nonNil(c.st.Zones), nil
	}
	zones.OnWrite = func(_ *hapsrv.Session, v any, _ bool) (any, error) {
		b := v.([]byte)
		if len(b) > 0 {
			if _, err := DecodeZones(b); err != nil {
				return nil, hapsrv.StatusError(hapsrv.StatusInvalidValue)
			}
		}
		c.mu.Lock()
		c.st.Zones = b
		c.saveLocked()
		c.mu.Unlock()
		return nil, nil
	}
	motionZones := &hapsrv.Service{Type: "8021", Chars: []*hapsrv.Characteristic{
		ch("37", hapsrv.FormatString, pr, CapabilitiesVersion),
		c.bindU8("B0", rwev, &c.st.ZonesActive),
		zones,
	}}

	c.statusActive = ch("75", hapsrv.FormatBool, prev, c.streamingAllowedUnlocked())
	setup := ch("118", hapsrv.FormatTLV8, rw, nil)
	setup.OnWrite = c.handleSetupEndpoints
	setup.OnRead = func(s *hapsrv.Session) (any, error) {
		if v, ok := s.Take("setup-endpoints"); ok {
			return v, nil
		}
		return []byte{}, nil
	}
	control := ch("8045", hapsrv.FormatTLV8, rwwr, nil)
	control.OnWrite = c.handleStreamingControl
	control.OnRead = func(*hapsrv.Session) (any, error) { return []byte{}, nil }

	rtp := &hapsrv.Service{Type: "8031", Chars: []*hapsrv.Characteristic{
		c.bindBool("8041", rwtw, &c.st.RTPEnabled),
		c.statusActive,
		ch("8043", hapsrv.FormatTLV8, prev, videoTiers),
		ch("8044", hapsrv.FormatTLV8, prev, audioTiers),
		ch("116", hapsrv.FormatTLV8, pr, SupportedRTPConfiguration),
		setup,
		control,
		ch("805B", hapsrv.FormatData, pr, sensorUUID),
	}}

	activeSessions := ch("8057", hapsrv.FormatUint8, prev, uint64(0))
	if cfg.WebRTC != nil {
		cfg.WebRTC.OnSessions(func(n int) { activeSessions.Set(uint64(n), nil) })
	}
	webrtcChars := append([]*hapsrv.Characteristic{
		ch("805B", hapsrv.FormatData, pr, sensorUUID),
		c.bindBool("8041", rwtw, &c.st.WebRTCEnabled),
		activeSessions,
	}, c.webrtcChars()...)
	webrtcChars = append(webrtcChars,
		ch("8059", hapsrv.FormatTLV8, prev, videoTiers),
		ch("805A", hapsrv.FormatTLV8, prev, audioTiers),
	)
	webrtc := &hapsrv.Service{Type: "8033", Chars: webrtcChars}

	selected := ch("209", hapsrv.FormatTLV8, rwev, nil)
	selected.OnRead = func(*hapsrv.Session) (any, error) {
		c.mu.Lock()
		defer c.mu.Unlock()
		return nonNil(c.st.SelectedRecording), nil
	}
	selected.OnWrite = func(_ *hapsrv.Session, v any, _ bool) (any, error) {
		b := v.([]byte)
		sel, err := DecodeSelectedRecording(b)
		if err != nil {
			c.logf("securevideo: bad selected recording configuration: %v", err)
			return nil, hapsrv.StatusError(hapsrv.StatusInvalidValue)
		}
		c.mu.Lock()
		c.st.SelectedRecording = b
		c.selected = &sel
		c.saveLocked()
		c.mu.Unlock()
		c.logf("securevideo: hub selected recording %dx%d@%d, prebuffer %dms, fragments %dms",
			sel.Width, sel.Height, sel.FrameRate, sel.PrebufferMs, sel.FragmentMs)
		return nil, nil
	}

	c.motion = ch("22", hapsrv.FormatBool, prev, false)
	c.contributing = ch("8086", hapsrv.FormatTLV8, prev, EncodeContributingSensors())
	motionSensor := &hapsrv.Service{Type: "85", Chars: []*hapsrv.Characteristic{
		c.motion,
		ch("75", hapsrv.FormatBool, prev, true),
		c.bindBool("8087", rwtw, &c.st.MotionEnabled),
		c.contributing,
		ch("23", hapsrv.FormatString, pr, cfg.Name+" Motion"),
	}}

	recording := &hapsrv.Service{Type: "204", Chars: []*hapsrv.Characteristic{
		c.bindU8("B0", rwev, &c.st.RecordingActive),
		selected,
		ch("205", hapsrv.FormatTLV8, prev, EncodeSupportedCameraRecording(cfg.Recording)),
		ch("206", hapsrv.FormatTLV8, prev, EncodeSupportedVideoRecording(cfg.Recording)),
		ch("207", hapsrv.FormatTLV8, prev, EncodeSupportedAudioRecording(cfg.Recording)),
		c.bindU8("226", rwtw, &c.st.RecordingAudio),
	}}

	operating := &hapsrv.Service{Type: "21A", Chars: []*hapsrv.Characteristic{
		c.bindU8("223", rwev, &c.st.EventSnapshots),
		c.bindU8("21B", rwev, &c.st.CameraActive),
		c.bindU8("225", rwev, &c.st.PeriodicSnapshots),
	}}

	data := cfg.HDS.Service()
	// Recording links its data stream (how the hub finds where to open HDS
	// for recordings and, on iOS 27, for snapshots) and its motion sensor.
	recording.Linked = []*hapsrv.Service{data, motionSensor}
	rtp.Linked = []*hapsrv.Service{webrtc, data}
	webrtc.Linked = []*hapsrv.Service{rtp, data}

	services := []*hapsrv.Service{info, protocol, capabilities, global, motionZones, rtp, webrtc, recording, operating, data, motionSensor}
	if cfg.Audio != nil {
		mic := &hapsrv.Service{Type: "112", Chars: []*hapsrv.Characteristic{
			ch("11A", hapsrv.FormatBool, rwev, false),
			volume(),
		}}
		services = append(services, mic)
	}
	c.acc = &hapsrv.Accessory{AID: 1, Services: services}
}

func u8chPerm(typ string, perms []string, v uint64) *hapsrv.Characteristic {
	return u8ch(typ, perms, v)
}

func volume() *hapsrv.Characteristic {
	v := ch("119", hapsrv.FormatUint8, rwev, uint64(100))
	v.MinValue, v.MaxValue, v.MinStep = 0, 100, 1
	return v
}

func (c *Controller) streamingAllowedUnlocked() bool {
	return c.st.CameraActive == 1 && c.st.StreamingEnabled && c.st.RTPEnabled
}

// webrtcUnavailable answers WebRTC writes with an error status until remote
// viewing is implemented. statusType is the TLV type of the response's status
// field (4 for Solicit Offer, 3 for Reoffer, 2 otherwise).
func (c *Controller) webrtcUnavailable(typ string, statusType byte) *hapsrv.Characteristic {
	x := ch(typ, hapsrv.FormatTLV8, rwwr, nil)
	x.OnRead = func(*hapsrv.Session) (any, error) { return []byte{}, nil }
	x.OnWrite = func(_ *hapsrv.Session, v any, _ bool) (any, error) {
		var w tlvWriter
		if typ == "8053" {
			w.u8(statusType, 2) // Solicit Offer status: Error
		} else {
			if r, err := readTLV(v.([]byte)); err == nil {
				if id, ok := r.get(1); ok {
					w.bytes(1, id)
				}
			}
			w.u8(statusType, 3) // WebRTC Streaming Status = Error
		}
		return []byte(w), nil
	}
	return x
}

// ------------------------------------------------------------ live view

func (c *Controller) handleSetupEndpoints(s *hapsrv.Session, v any, _ bool) (any, error) {
	req, err := DecodeSetupEndpoints(v.([]byte))
	if err != nil {
		return nil, hapsrv.StatusError(hapsrv.StatusInvalidValue)
	}
	resp, err := c.cfg.Live.Prepare(s, req)
	if err != nil {
		c.logf("securevideo: prepare stream: %v", err)
		resp = SetupEndpointsResponse{Session: req.Session, Status: 2}
	}
	resp.Session = req.Session
	s.Put("setup-endpoints", EncodeSetupEndpointsResponse(resp))
	return nil, nil
}

func (c *Controller) handleStreamingControl(_ *hapsrv.Session, v any, _ bool) (any, error) {
	ctl, err := DecodeStreamingControl(v.([]byte))
	if err != nil {
		return EncodeSessionStatus(nil, StreamError), nil
	}
	switch ctl.Command {
	case CommandStart:
		if !c.streamingAllowed() {
			return EncodeSessionStatus(&ctl.Session, StreamError), nil
		}
		if err := c.cfg.Live.Start(ctl); err != nil {
			c.logf("securevideo: start stream: %v", err)
			return EncodeSessionStatus(&ctl.Session, StreamError), nil
		}
	case CommandEnd:
		if err := c.cfg.Live.Stop(ctl.Session); err != nil {
			return EncodeSessionStatus(&ctl.Session, StreamNoSuchStream), nil
		}
	default:
		return EncodeSessionStatus(&ctl.Session, StreamError), nil
	}
	return EncodeSessionStatus(&ctl.Session, StreamSuccess), nil
}

// ------------------------------------------------------------ motion

// SetMotion reports the camera's motion state to HomeKit. While recording is
// enabled, the home hub reacts by opening a recording stream.
func (c *Controller) SetMotion(active bool) {
	c.mu.Lock()
	enabled := c.st.MotionEnabled
	c.mu.Unlock()
	if active && !enabled {
		return
	}
	if cur, _ := c.motion.Get().(bool); cur == active {
		return
	}
	if active {
		c.contributing.Set(EncodeContributingSensors(c.cfg.Sensor.UUID), nil)
	} else {
		c.contributing.Set(EncodeContributingSensors(), nil)
	}
	c.motion.Set(active, nil)
}

// ------------------------------------------------------------ HDS streams

func (c *Controller) onOpen(req *hds.OpenRequest) {
	c.mu.Lock()
	cameraOn := c.st.CameraActive == 1
	recOn := c.st.RecordingActive == 1
	sel := c.selected
	busy := c.recording != nil
	c.mu.Unlock()

	if req.Type == hds.TypeSnapshot {
		if !cameraOn || c.cfg.Snapshot == nil {
			req.Reject(hds.ReasonNotAllowed)
			return
		}
		st, err := req.Accept()
		if err != nil {
			return
		}
		go func() {
			jpeg, err := c.cfg.Snapshot()
			if err == nil {
				err = st.WriteImage(jpeg)
			}
			if err != nil {
				c.logf("securevideo: hds snapshot: %v", err)
				st.Close(hds.ReasonUnexpectedFailure)
			}
		}()
		return
	}

	switch {
	case !recOn || !cameraOn:
		req.Reject(hds.ReasonNotAllowed)
	case busy:
		req.Reject(hds.ReasonBusy)
	case sel == nil:
		req.Reject(hds.ReasonInvalidConfiguration)
	default:
		st, err := req.Accept()
		if err != nil {
			return
		}
		c.mu.Lock()
		c.recording = st
		c.mu.Unlock()
		c.logf("securevideo: recording stream %d opened (%s)", st.ID(), req.Reason)
		go func() {
			c.cfg.Recorder.Record(st, *sel)
			select {
			case <-st.Done():
			case <-time.After(15 * time.Second):
				// The recorder gave up without finishing the clip.
				st.Close(hds.ReasonUnexpectedFailure)
			}
			c.mu.Lock()
			if c.recording == st {
				c.recording = nil
			}
			c.mu.Unlock()
			c.logf("securevideo: recording stream %d finished (reason %d)", st.ID(), st.Reason())
		}()
	}
}
