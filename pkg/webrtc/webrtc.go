// Package webrtc serves Apple Home remote viewing: WebRTC through Apple's
// relay, HEVC from the camera, end-to-end encrypted with SFrame.
//
// Flow (Apple's guide section 5; behaviour from camera.ui, MIT):
// the hub solicits an offer, the accessory answers with an SDP offer and its
// SFrame sender key, the hub provides an answer, ICE/DTLS connect, then each
// access unit is SFrame-protected and sent with the generic SFrame RTP
// packetisation.
//
// Each video layer is its own send-only m-line with a single simulcast rid,
// so the relay can forward the small layer on slow links (mobile data) and
// the large one elsewhere. The camera encodes every layer itself.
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

// Source provides camera media.
type Source interface {
	Stream(ctx context.Context, t axis.Tier, fn func(axis.AccessUnit)) error
	StreamAudio(ctx context.Context, fn func(axis.AudioPacket)) error
}

// Layer is one video layer offered for remote viewing.
type Layer struct {
	RID     string
	Tier    axis.Tier
	MaxKbps int
}

// Options configure remote viewing.
type Options struct {
	// Layers, largest first. Apple's relay picks one per viewer.
	Layers []Layer
	// Audio sends the camera's microphone (it must be enabled on the camera).
	Audio bool
}

// Server implements securevideo.WebRTCDelegate.
type Server struct {
	src  Source
	opts Options
	Logf func(format string, args ...any)

	mu       sync.Mutex
	sessions map[securevideo.UUID]*session
	report   func(int)
	api      *pion.API
}

type layer struct {
	Layer
	track  *pion.TrackLocalStaticRTP
	sender *pion.RTPSender
	mid    string
	ssrc   uint32
}

type session struct {
	id      securevideo.UUID
	pc      *pion.PeerConnection
	layers  []*layer
	audio   *pion.TrackLocalStaticRTP
	audioS  uint32
	key     []byte
	cancel  context.CancelFunc
	timer   *time.Timer
	started bool
	epoch   time.Time // the session's media clock starts here
}

// clockNow is the session's shared media clock at rate Hz.
func (ss *session) clockNow(rate float64) uint32 {
	return uint32(time.Since(ss.epoch).Seconds() * rate)
}

// New returns a remote viewing server.
func New(src Source, opts Options) (*Server, error) {
	if len(opts.Layers) == 0 {
		return nil, errors.New("webrtc: no layers")
	}
	m := &pion.MediaEngine{}
	fb := []pion.RTCPFeedback{{Type: "nack"}, {Type: "nack", Parameter: "pli"}, {Type: "ccm", Parameter: "fir"}}
	if err := m.RegisterCodec(pion.RTPCodecParameters{
		RTPCodecCapability: pion.RTPCodecCapability{
			MimeType: pion.MimeTypeH265, ClockRate: 90000, RTCPFeedback: fb,
		},
		PayloadType: videoPT,
	}, pion.RTPCodecTypeVideo); err != nil {
		return nil, err
	}
	if err := m.RegisterCodec(pion.RTPCodecParameters{
		RTPCodecCapability: pion.RTPCodecCapability{
			MimeType: pion.MimeTypeOpus, ClockRate: 48000, Channels: 2,
			SDPFmtpLine: "minptime=20;useinbandfec=0",
		},
		PayloadType: audioPT,
	}, pion.RTPCodecTypeAudio); err != nil {
		return nil, err
	}
	// Every section lists MID and RID, but no packet may carry them: with a
	// stream ID on its packets, Apple's viewer refuses every video packet
	// (HKSV3 protocol guide, "Sending The Picture").
	for _, kind := range []pion.RTPCodecType{pion.RTPCodecTypeVideo, pion.RTPCodecTypeAudio} {
		for _, uri := range []string{sdp.SDESMidURI, sdp.SDESRTPStreamIDURI} {
			if err := m.RegisterHeaderExtension(pion.RTPHeaderExtensionCapability{URI: uri}, kind); err != nil {
				return nil, err
			}
		}
	}
	reg := &interceptor.Registry{}
	if err := pion.RegisterDefaultInterceptors(m, reg); err != nil {
		return nil, err
	}
	se := pion.SettingEngine{}
	se.SetNetworkTypes([]pion.NetworkType{pion.NetworkTypeUDP4})
	return &Server{
		src: src, opts: opts,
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

func ssrcOf(snd *pion.RTPSender) uint32 {
	if enc := snd.GetParameters().Encodings; len(enc) > 0 {
		return uint32(enc[0].SSRC)
	}
	return 0
}

// SolicitOffer implements securevideo.WebRTCDelegate.
func (s *Server) SolicitOffer(id securevideo.UUID, useSFrame bool) (securevideo.Offer, error) {
	s.mu.Lock()
	full := len(s.sessions) >= maxSessions
	s.mu.Unlock()
	if full {
		return securevideo.Offer{}, errors.New("webrtc: session limit")
	}

	pc, err := s.api.NewPeerConnection(pion.Configuration{})
	if err != nil {
		return securevideo.Offer{}, err
	}
	fail := func(err error) (securevideo.Offer, error) {
		_ = pc.Close()
		return securevideo.Offer{}, err
	}

	ss := &session{id: id, pc: pc, epoch: time.Now()}
	for _, l := range s.opts.Layers {
		track, err := pion.NewTrackLocalStaticRTP(pion.RTPCodecCapability{MimeType: pion.MimeTypeH265, ClockRate: 90000},
			"video"+l.RID, "lintel", pion.WithRTPStreamID(l.RID))
		if err != nil {
			return fail(err)
		}
		tr, err := pc.AddTransceiverFromTrack(track, pion.RTPTransceiverInit{Direction: pion.RTPTransceiverDirectionSendonly})
		if err != nil {
			return fail(err)
		}
		go drainRTCP(tr.Sender())
		ss.layers = append(ss.layers, &layer{Layer: l, track: track, sender: tr.Sender(), ssrc: ssrcOf(tr.Sender())})
	}
	audio, err := pion.NewTrackLocalStaticRTP(pion.RTPCodecCapability{MimeType: pion.MimeTypeOpus, ClockRate: 48000, Channels: 2}, "audio", "lintel")
	if err != nil {
		return fail(err)
	}
	at, err := pc.AddTransceiverFromTrack(audio, pion.RTPTransceiverInit{Direction: pion.RTPTransceiverDirectionSendonly})
	if err != nil {
		return fail(err)
	}
	go drainRTCP(at.Sender())
	ss.audio, ss.audioS = audio, ssrcOf(at.Sender())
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
		return fail(err)
	}
	gathered := pion.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(offer); err != nil {
		return fail(err)
	}
	select {
	case <-gathered:
	case <-time.After(3 * time.Second):
	}
	// mids are assigned by SetLocalDescription.
	for _, tr := range pc.GetTransceivers() {
		for _, l := range ss.layers {
			if tr.Sender() == l.sender {
				l.mid = tr.Mid()
			}
		}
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

	out := securevideo.Offer{SDP: appleSDP(addLayers(pc.LocalDescription().SDP, ss.layers))}
	if ss.key != nil {
		out.SFrame = &securevideo.SFrameKey{Key: ss.key, KID: senderKID}
	}
	var desc []string
	for _, l := range ss.layers {
		desc = append(desc, fmt.Sprintf("rid %s %dx%d ssrc %d", l.RID, l.Tier.Width, l.Tier.Height, l.ssrc))
	}
	s.logf("webrtc: %s offer ready (%s; sframe %v)", short(id), strings.Join(desc, ", "), ss.key != nil)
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
func (s *Server) ProvideAnswer(id securevideo.UUID, sdpText string, candidates []securevideo.Candidate) error {
	ss := s.get(id)
	if ss == nil {
		return errors.New("webrtc: unknown session")
	}
	if err := ss.pc.SetRemoteDescription(pion.SessionDescription{Type: pion.SDPTypeAnswer, SDP: sdpText}); err != nil {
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
func (s *Server) Reoffer(id securevideo.UUID, sdpText string, _ bool) (string, *securevideo.SFrameKey, error) {
	ss := s.get(id)
	if ss == nil {
		return "", nil, errors.New("webrtc: unknown session")
	}
	if err := ss.pc.SetRemoteDescription(pion.SessionDescription{Type: pion.SDPTypeOffer, SDP: sdpText}); err != nil {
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

// UpdateSession implements securevideo.WebRTCDelegate. The keys protect
// talkback audio from the viewer; Lintel does not play talkback, so they are
// acknowledged and ignored.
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

	for _, l := range ss.layers {
		protect, err := s.protector(ss, l.ssrc, sframe.AES256CTRHMACSHA512_80)
		if err != nil {
			s.logf("webrtc: %s sframe: %v", short(ss.id), err)
			_ = s.End(ss.id)
			return
		}
		go s.runVideo(ctx, ss, l, protect)
	}
	if s.opts.Audio {
		protect, err := s.protector(ss, ss.audioS, sframe.AES256CTRHMACSHA512_32)
		if err == nil {
			go s.runAudio(ctx, ss, protect)
		}
	}
	s.logf("webrtc: %s streaming %d layer(s), audio %v", short(ss.id), len(ss.layers), s.opts.Audio)
}

func (s *Server) protector(ss *session, ssrc uint32, suite sframe.Suite) (func([]byte) []byte, error) {
	if ss.key == nil {
		return func(b []byte) []byte { return b }, nil
	}
	snd, err := sframe.NewSender(ss.key, senderKID, ssrc, suite)
	if err != nil {
		return nil, err
	}
	return snd.Protect, nil
}

// clock keeps RTP timestamps increasing across camera reconnects.
type clock struct {
	offset, last uint32
	have         bool
	step         uint32
}

// anchor maps pts to the timestamp want (keeping timestamps rising).
func (c *clock) anchor(pts, want uint32) {
	c.offset = want - pts
	if c.have && int32(want-c.last) <= 0 {
		c.offset += c.last - want + c.step
	}
}

func (c *clock) next(pts uint32) uint32 {
	ts := pts + c.offset
	if c.have && int32(ts-c.last) <= 0 {
		c.offset += c.last - ts + c.step
		ts = pts + c.offset
	}
	c.last, c.have = ts, true
	return ts
}

func (s *Server) runVideo(ctx context.Context, ss *session, l *layer, protect func([]byte) []byte) {
	var seq uint16
	clk := clock{step: 3600}
	for ctx.Err() == nil {
		gotKey := false
		anchored := false
		err := s.src.Stream(ctx, l.Tier, func(au axis.AccessUnit) {
			if !gotKey {
				if !isKeyframe(au.AVCC) {
					return
				}
				gotKey = true
			}
			// Every tier shares one RTP clock: each source's timestamps are
			// anchored to the session's wall clock, so one moment carries one
			// timestamp on every tier.
			if !anchored {
				clk.anchor(au.PTS, ss.clockNow(90000))
				anchored = true
			}
			ts := clk.next(au.PTS)
			payloads := sframe.Packetize(protect(au.AVCC), maxPayload)
			for i, p := range payloads {
				pkt := &rtp.Packet{Header: rtp.Header{
					Version: 2, PayloadType: videoPT, SequenceNumber: seq,
					Timestamp: ts, Marker: i == len(payloads)-1,
				}, Payload: p}
				seq++
				if err := l.track.WriteRTP(pkt); err != nil {
					return
				}
			}
		})
		if ctx.Err() != nil {
			return
		}
		s.logf("webrtc: %s layer %s: %v (retrying)", short(ss.id), l.RID, err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

func (s *Server) runAudio(ctx context.Context, ss *session, protect func([]byte) []byte) {
	var seq uint16
	clk := clock{step: 960}
	for ctx.Err() == nil {
		err := s.src.StreamAudio(ctx, func(p axis.AudioPacket) {
			for _, payload := range sframe.Packetize(protect(p.Payload), maxPayload) {
				pkt := &rtp.Packet{Header: rtp.Header{
					Version: 2, PayloadType: audioPT, SequenceNumber: seq, Timestamp: clk.next(p.PTS),
				}, Payload: payload}
				seq++
				if err := ss.audio.WriteRTP(pkt); err != nil {
					return
				}
			}
		})
		if ctx.Err() != nil {
			return
		}
		s.logf("webrtc: %s audio: %v (retrying in 10 s)", short(ss.id), err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(10 * time.Second):
		}
	}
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

// addLayers adds, per video m-section, the bandwidth lines and the
// rid/simulcast description of its layer (as camera.ui sends them).
func addLayers(sdpText string, layers []*layer) string {
	byMid := map[string]*layer{}
	for _, l := range layers {
		byMid[l.mid] = l
	}
	lines := strings.Split(strings.TrimRight(sdpText, "\r\n"), "\r\n")
	var out []string
	var cur *layer
	hasRID := false
	closeSection := func() {
		if cur != nil && !hasRID {
			out = append(out, ridLine(cur), "a=simulcast:send "+cur.RID)
		}
	}
	for i, l := range lines {
		if strings.HasPrefix(l, "m=") {
			closeSection()
			cur, hasRID = nil, false
			if strings.HasPrefix(l, "m=video") {
				for j := i + 1; j < len(lines) && !strings.HasPrefix(lines[j], "m="); j++ {
					if mid, ok := strings.CutPrefix(lines[j], "a=mid:"); ok {
						cur = byMid[mid]
					}
				}
			}
		}
		if cur != nil && strings.HasPrefix(l, "a=rid:"+cur.RID+" send") {
			l, hasRID = ridLine(cur), true
		}
		out = append(out, l)
		if cur != nil && strings.HasPrefix(l, "c=") {
			out = append(out, fmt.Sprintf("b=AS:%d", cur.MaxKbps), fmt.Sprintf("b=TIAS:%d", cur.MaxKbps*1000))
		}
	}
	closeSection()
	return strings.Join(out, "\r\n") + "\r\n"
}

func ridLine(l *layer) string {
	return fmt.Sprintf("a=rid:%s send max-width=%d;max-height=%d;max-fps=%d;max-br=%d",
		l.RID, l.Tier.Width, l.Tier.Height, l.Tier.FPS, l.MaxKbps*1000)
}

// appleSDP adjusts pion's offer to the form Apple's relay accepts (HKSV3
// protocol guide, "The Offer"): Opus written opus/48000 with
// minptime=20;useinbandfec=0, and exactly one a=ssrc line per section.
func appleSDP(sdpText string) string {
	lines := strings.Split(strings.TrimRight(sdpText, "\r\n"), "\r\n")
	out := lines[:0]
	for _, l := range lines {
		if strings.HasPrefix(l, "a=rtpmap:") && strings.HasSuffix(l, " opus/48000/2") {
			l = strings.TrimSuffix(l, "/2")
		}
		if strings.HasPrefix(l, "a=ssrc:") && !strings.Contains(l, " cname:") {
			continue
		}
		if strings.HasPrefix(l, "a=ssrc-group:") {
			continue
		}
		out = append(out, l)
	}
	return strings.Join(out, "\r\n") + "\r\n"
}
