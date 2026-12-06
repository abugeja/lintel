// Package webrtc serves Apple Home remote viewing: WebRTC through Apple's
// relay, HEVC from the camera, end-to-end encrypted with SFrame.
//
// Flow (Apple's guide section 5; behaviour from camera.ui, MIT):
// the hub solicits an offer, the accessory answers with an SDP offer and its
// SFrame sender key, the hub provides an answer, ICE/DTLS connect, then each
// access unit is SFrame-protected and sent with the generic SFrame RTP
// packetisation on an H.265 m-line.
package webrtc

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtp"
	"github.com/pion/sdp/v3"
	pion "github.com/pion/webrtc/v4"

	"github.com/abugeja/lintel/pkg/axis"
	"github.com/abugeja/lintel/pkg/securevideo"
	"github.com/abugeja/lintel/pkg/sframe"
)

const (
	videoPT                = 99
	audioPT                = 110
	maxPayload             = 1200
	unansweredAfter        = 60 * time.Second
	senderKID       uint64 = 0x100
	maxSessions            = 6 // the guide's minimum
)

// Source opens a camera stream for a tier.
type Source interface {
	Stream(ctx context.Context, t axis.Tier, fn func(axis.AccessUnit)) error
}

// Server implements securevideo.WebRTCDelegate.
type Server struct {
	src     Source
	tier    axis.Tier
	maxKbps int
	Logf    func(format string, args ...any)

	mu       sync.Mutex
	sessions map[securevideo.UUID]*session
	report   func(int)
	api      *pion.API
}

type session struct {
	id      securevideo.UUID
	pc      *pion.PeerConnection
	video   *pion.TrackLocalStaticRTP
	audio   *pion.TrackLocalStaticRTP
	ssrc    uint32
	key     []byte
	cancel  context.CancelFunc
	timer   *time.Timer
	started bool
	sender  *pion.RTPSender
	mid     string
}

// simulcastIDs returns the negotiated MID and RID header extension ids (0 if
// the remote did not accept them).
func (ss *session) simulcastIDs() (midID, ridID uint8) {
	for _, e := range ss.sender.GetParameters().HeaderExtensions {
		switch e.URI {
		case sdp.SDESMidURI:
			midID = uint8(e.ID)
		case sdp.SDESRTPStreamIDURI:
			ridID = uint8(e.ID)
		}
	}
	return
}

// New returns a server streaming tier (the 1080p tier; remote links are slow).
func New(src Source, tier axis.Tier, maxKbps int) (*Server, error) {
	m := &pion.MediaEngine{}
	fb := []pion.RTCPFeedback{{Type: "nack"}, {Type: "nack", Parameter: "pli"}, {Type: "ccm", Parameter: "fir"}}
	if err := m.RegisterCodec(pion.RTPCodecParameters{
		RTPCodecCapability: pion.RTPCodecCapability{
			MimeType: pion.MimeTypeH265, ClockRate: 90000,
			SDPFmtpLine: "profile-id=1;tier-flag=0;level-id=153;tx-mode=SRST", RTCPFeedback: fb,
		},
		PayloadType: videoPT,
	}, pion.RTPCodecTypeVideo); err != nil {
		return nil, err
	}
	if err := m.RegisterCodec(pion.RTPCodecParameters{
		RTPCodecCapability: pion.RTPCodecCapability{
			MimeType: pion.MimeTypeOpus, ClockRate: 48000, Channels: 2,
			SDPFmtpLine: "minptime=20;useinbandfec=1;stereo=0;sprop-stereo=0",
		},
		PayloadType: audioPT,
	}, pion.RTPCodecTypeAudio); err != nil {
		return nil, err
	}
	// Simulcast with a single rid, as Apple's relay expects: pion then signals
	// a=rid/a=simulcast itself and stamps every packet with MID and RID.
	for _, uri := range []string{sdp.SDESMidURI, sdp.SDESRTPStreamIDURI} {
		if err := m.RegisterHeaderExtension(pion.RTPHeaderExtensionCapability{URI: uri}, pion.RTPCodecTypeVideo); err != nil {
			return nil, err
		}
	}
	reg := &interceptor.Registry{}
	if err := pion.RegisterDefaultInterceptors(m, reg); err != nil {
		return nil, err
	}
	se := pion.SettingEngine{}
	se.SetNetworkTypes([]pion.NetworkType{pion.NetworkTypeUDP4})
	return &Server{
		src: src, tier: tier, maxKbps: maxKbps,
		sessions: map[securevideo.UUID]*session{},
		api:      pion.NewAPI(pion.WithMediaEngine(m), pion.WithInterceptorRegistry(reg), pion.WithSettingEngine(se)),
	}, nil
}

func (s *Server) logf(format string, args ...any) {
	if s.Logf != nil {
		s.Logf(format, args...)
	}
}

// OnSessions implements securevideo.WebRTCDelegate.
func (s *Server) OnSessions(report func(int)) {
	s.mu.Lock()
	s.report = report
	s.mu.Unlock()
}

func (s *Server) reportLocked() {
	if s.report != nil {
		n := 0
		for _, ss := range s.sessions {
			if ss.started {
				n++
			}
		}
		go s.report(n)
	}
}

// SolicitOffer implements securevideo.WebRTCDelegate.
func (s *Server) SolicitOffer(id securevideo.UUID, useSFrame bool) (securevideo.Offer, error) {
	s.mu.Lock()
	if len(s.sessions) >= maxSessions {
		s.mu.Unlock()
		return securevideo.Offer{}, errors.New("webrtc: session limit")
	}
	s.mu.Unlock()

	pc, err := s.api.NewPeerConnection(pion.Configuration{})
	if err != nil {
		return securevideo.Offer{}, err
	}
	video, err := pion.NewTrackLocalStaticRTP(pion.RTPCodecCapability{MimeType: pion.MimeTypeH265, ClockRate: 90000}, "video", "lintel",
		pion.WithRTPStreamID("1"))
	if err != nil {
		_ = pc.Close()
		return securevideo.Offer{}, err
	}
	audio, err := pion.NewTrackLocalStaticRTP(pion.RTPCodecCapability{MimeType: pion.MimeTypeOpus, ClockRate: 48000, Channels: 2}, "audio", "lintel")
	if err != nil {
		_ = pc.Close()
		return securevideo.Offer{}, err
	}
	vt, err := pc.AddTransceiverFromTrack(video, pion.RTPTransceiverInit{Direction: pion.RTPTransceiverDirectionSendonly})
	if err != nil {
		_ = pc.Close()
		return securevideo.Offer{}, err
	}
	if _, err := pc.AddTransceiverFromTrack(audio, pion.RTPTransceiverInit{Direction: pion.RTPTransceiverDirectionSendonly}); err != nil {
		_ = pc.Close()
		return securevideo.Offer{}, err
	}
	go drainRTCP(vt.Sender())

	ss := &session{id: id, pc: pc, video: video, audio: audio, sender: vt.Sender()}
	if enc := vt.Sender().GetParameters().Encodings; len(enc) > 0 {
		ss.ssrc = uint32(enc[0].SSRC)
	}
	if useSFrame {
		ss.key = sframe.NewSenderKey()
	}

	pc.OnConnectionStateChange(func(st pion.PeerConnectionState) {
		s.logf("webrtc: %s %s", short(id), st)
		switch st {
		case pion.PeerConnectionStateConnected:
			s.start(ss)
		case pion.PeerConnectionStateFailed, pion.PeerConnectionStateClosed, pion.PeerConnectionStateDisconnected:
			_ = s.End(id)
		}
	})

	offer, err := pc.CreateOffer(nil)
	if err != nil {
		_ = pc.Close()
		return securevideo.Offer{}, err
	}
	gathered := pion.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(offer); err != nil {
		_ = pc.Close()
		return securevideo.Offer{}, err
	}
	select {
	case <-gathered:
	case <-time.After(3 * time.Second):
	}

	s.mu.Lock()
	s.sessions[id] = ss
	ss.timer = time.AfterFunc(unansweredAfter, func() {
		s.mu.Lock()
		started := ss.started
		s.mu.Unlock()
		if !started {
			s.logf("webrtc: %s never connected, closing", short(id))
			_ = s.End(id)
		}
	})
	s.mu.Unlock()

	out := securevideo.Offer{SDP: addVideoLayer(pc.LocalDescription().SDP, vt.Mid(), s.tier, s.maxKbps)}
	if ss.key != nil {
		out.SFrame = &securevideo.SFrameKey{Key: ss.key, KID: senderKID}
	}
	s.logf("webrtc: %s offer ready (ssrc %d, sframe %v)", short(id), ss.ssrc, ss.key != nil)
	return out, nil
}

func drainRTCP(sender *pion.RTPSender) {
	buf := make([]byte, 1500)
	for {
		if _, _, err := sender.Read(buf); err != nil {
			return
		}
	}
}

// ProvideAnswer implements securevideo.WebRTCDelegate.
func (s *Server) ProvideAnswer(id securevideo.UUID, sdp string, candidates []securevideo.Candidate) error {
	ss := s.get(id)
	if ss == nil {
		return errors.New("webrtc: unknown session")
	}
	if err := ss.pc.SetRemoteDescription(pion.SessionDescription{Type: pion.SDPTypeAnswer, SDP: sdp}); err != nil {
		return err
	}
	for _, c := range candidates {
		init := pion.ICECandidateInit{Candidate: c.Candidate}
		if c.SDPMid != "" {
			init.SDPMid = &c.SDPMid
		}
		init.SDPMLineIndex = c.MLineIndex
		if err := ss.pc.AddICECandidate(init); err != nil {
			s.logf("webrtc: %s candidate: %v", short(id), err)
		}
	}
	return nil
}

// Reoffer implements securevideo.WebRTCDelegate.
func (s *Server) Reoffer(id securevideo.UUID, sdp string, _ bool) (string, *securevideo.SFrameKey, error) {
	ss := s.get(id)
	if ss == nil {
		return "", nil, errors.New("webrtc: unknown session")
	}
	if err := ss.pc.SetRemoteDescription(pion.SessionDescription{Type: pion.SDPTypeOffer, SDP: sdp}); err != nil {
		return "", nil, err
	}
	ans, err := ss.pc.CreateAnswer(nil)
	if err != nil {
		return "", nil, err
	}
	gathered := pion.GatheringCompletePromise(ss.pc)
	if err := ss.pc.SetLocalDescription(ans); err != nil {
		return "", nil, err
	}
	select {
	case <-gathered:
	case <-time.After(3 * time.Second):
	}
	var key *securevideo.SFrameKey
	if ss.key != nil {
		key = &securevideo.SFrameKey{Key: ss.key, KID: senderKID}
	}
	return ss.pc.LocalDescription().SDP, key, nil
}

// UpdateSession implements securevideo.WebRTCDelegate. The keys are for
// talkback audio, which Lintel does not play (the camera has no speaker).
func (s *Server) UpdateSession(id securevideo.UUID, _ []securevideo.SFrameKey, _ []uint64) error {
	if s.get(id) == nil {
		return errors.New("webrtc: unknown session")
	}
	return nil
}

// End implements securevideo.WebRTCDelegate.
func (s *Server) End(id securevideo.UUID) error {
	s.mu.Lock()
	ss := s.sessions[id]
	delete(s.sessions, id)
	s.reportLocked()
	s.mu.Unlock()
	if ss == nil {
		return nil
	}
	if ss.timer != nil {
		ss.timer.Stop()
	}
	if ss.cancel != nil {
		ss.cancel()
	}
	go func() { _ = ss.pc.Close() }()
	s.logf("webrtc: %s ended", short(id))
	return nil
}

// Active returns the number of connected sessions.
func (s *Server) Active() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, ss := range s.sessions {
		if ss.started {
			n++
		}
	}
	return n
}

func (s *Server) get(id securevideo.UUID) *session {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessions[id]
}

// start begins sending once ICE and DTLS are up.
func (s *Server) start(ss *session) {
	s.mu.Lock()
	if ss.started || s.sessions[ss.id] != ss {
		s.mu.Unlock()
		return
	}
	ss.started = true
	ctx, cancel := context.WithCancel(context.Background())
	ss.cancel = cancel
	s.reportLocked()
	s.mu.Unlock()

	var protect func([]byte) []byte
	if ss.key != nil {
		snd, err := sframe.NewSender(ss.key, senderKID, ss.ssrc, sframe.AES256CTRHMACSHA512_80)
		if err != nil {
			s.logf("webrtc: %s sframe: %v", short(ss.id), err)
			_ = s.End(ss.id)
			return
		}
		protect = snd.Protect
	} else {
		protect = func(b []byte) []byte { return b }
	}

	midID, ridID := ss.simulcastIDs()
	mid := ""
	for _, tr := range ss.pc.GetTransceivers() {
		if tr.Sender() == ss.sender {
			mid = tr.Mid()
		}
	}
	go func() {
		var seq uint16
		var offset uint32
		var have bool
		var last uint32
		gotKey := false
		for ctx.Err() == nil {
			err := s.src.Stream(ctx, s.tier, func(au axis.AccessUnit) {
				if !gotKey {
					if !isKeyframe(au.AVCC) {
						return
					}
					gotKey = true
				}
				ts := au.PTS + offset
				if have && int32(ts-last) <= 0 { // camera restart: keep time moving forward
					offset += last - ts + 3600
					ts = au.PTS + offset
				}
				last, have = ts, true
				payloads := sframe.Packetize(protect(au.AVCC), maxPayload)
				for i, p := range payloads {
					pkt := &rtp.Packet{Header: rtp.Header{
						Version: 2, PayloadType: videoPT, SequenceNumber: seq,
						Timestamp: ts, Marker: i == len(payloads)-1,
					}, Payload: p}
					// The offer signals simulcast rid 1: tag packets so the
					// receiver can map the SSRC to the layer.
					if midID != 0 && mid != "" {
						_ = pkt.Header.SetExtension(midID, []byte(mid))
					}
					if ridID != 0 {
						_ = pkt.Header.SetExtension(ridID, []byte("1"))
					}
					seq++
					if err := ss.video.WriteRTP(pkt); err != nil {
						return
					}
				}
			})
			if ctx.Err() != nil {
				return
			}
			s.logf("webrtc: %s camera stream: %v (retrying)", short(ss.id), err)
			gotKey = false
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
		}
	}()
	s.logf("webrtc: %s streaming %dx%d", short(ss.id), s.tier.Width, s.tier.Height)
}

func isKeyframe(avcc []byte) bool {
	for i := 0; i+5 <= len(avcc); {
		n := int(avcc[i])<<24 | int(avcc[i+1])<<16 | int(avcc[i+2])<<8 | int(avcc[i+3])
		t := avcc[i+4] >> 1 & 0x3F
		if t >= 16 && t <= 23 {
			return true
		}
		i += 4 + n
	}
	return false
}

func short(id securevideo.UUID) string { return id.String()[:8] }

// addVideoLayer adds the bandwidth lines and the rid restrictions (size,
// frame rate, bitrate) that camera.ui sends on the video m-section.
func addVideoLayer(sdpText, mid string, t axis.Tier, maxKbps int) string {
	lines := strings.Split(strings.TrimRight(sdpText, "\r\n"), "\r\n")
	var out []string
	inVideo, hasRID := false, false
	closeVideo := func() {
		// pion signals a single rid only through the header extensions, so
		// add the rid and simulcast lines the extensions belong to.
		if inVideo && !hasRID {
			out = append(out,
				fmt.Sprintf("a=rid:1 send max-width=%d;max-height=%d;max-fps=%d;max-br=%d", t.Width, t.Height, t.FPS, maxKbps*1000),
				"a=simulcast:send 1")
		}
	}
	for i, l := range lines {
		if strings.HasPrefix(l, "m=") {
			closeVideo()
			hasRID = false
			inVideo = false
			for j := i + 1; j < len(lines) && !strings.HasPrefix(lines[j], "m="); j++ {
				if lines[j] == "a=mid:"+mid && strings.HasPrefix(l, "m=video") {
					inVideo = true
				}
			}
		}
		if inVideo && strings.HasPrefix(l, "a=rid:1 send") {
			l = fmt.Sprintf("a=rid:1 send max-width=%d;max-height=%d;max-fps=%d;max-br=%d", t.Width, t.Height, t.FPS, maxKbps*1000)
			hasRID = true
		}
		out = append(out, l)
		if inVideo && strings.HasPrefix(l, "c=") {
			out = append(out, fmt.Sprintf("b=AS:%d", maxKbps), fmt.Sprintf("b=TIAS:%d", maxKbps*1000))
		}
	}
	closeVideo()
	return strings.Join(out, "\r\n") + "\r\n"
}
