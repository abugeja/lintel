// Package live serves local live view: each controller session gets the HEVC
// tier it asks for, encoded by the camera and forwarded over SRTP unchanged.
package live

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/AlexxIT/go2rtc/pkg/h264"
	"github.com/AlexxIT/go2rtc/pkg/h265"
	"github.com/AlexxIT/go2rtc/pkg/srtp"
	"github.com/pion/rtp"

	"github.com/abugeja/lintel/pkg/axis"
	"github.com/abugeja/lintel/pkg/hapsrv"
	"github.com/abugeja/lintel/pkg/securevideo"
)

// MTU for RTP packets towards Apple devices.
const MTU = 1378

// Source opens a camera stream for a tier.
type Source interface {
	Stream(ctx context.Context, t axis.Tier, fn func(axis.AccessUnit)) error
	StreamAudio(ctx context.Context, fn func(axis.AudioPacket)) error
}

// AudioPayloadType is the RTP payload type of the Opus audio tier.
const AudioPayloadType = 110

// Server implements securevideo.LiveDelegate.
type Server struct {
	src Source
	// Audio forwards the camera's microphone when the hub asks for audio.
	Audio       bool
	tiers       map[uint32]axis.Tier
	payloadType uint8
	srtp        *srtp.Server
	port        int
	Logf        func(format string, args ...any)

	mu       sync.Mutex
	sessions map[securevideo.UUID]*session
}

type session struct {
	id         securevideo.UUID
	video      *srtp.Session
	audio      *srtp.Session
	cancel     context.CancelFunc
	unregister func() // drops the HAP session's OnClose for this session
	added      bool
	audioAdded bool
}

// New prepares a live server. tiers maps the advertised tier ids to the
// camera encodings that serve them.
func New(src Source, tiers map[uint32]axis.Tier, payloadType uint8) (*Server, error) {
	port, err := freeUDPPort()
	if err != nil {
		return nil, err
	}
	return &Server{
		src: src, tiers: tiers, payloadType: payloadType,
		srtp: srtp.NewServer(fmt.Sprintf(":%d", port)), port: port,
		sessions: map[securevideo.UUID]*session{},
	}, nil
}

func freeUDPPort() (int, error) {
	c, err := net.ListenPacket("udp", ":0")
	if err != nil {
		return 0, err
	}
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).Port, nil
}

func (s *Server) logf(format string, args ...any) {
	if s.Logf != nil {
		s.Logf(format, args...)
	}
}

func randBytes(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}

func randSSRC() uint32 { return binary.BigEndian.Uint32(randBytes(4)) | 1 }

// Prepare implements securevideo.LiveDelegate.
func (s *Server) Prepare(hs *hapsrv.Session, req securevideo.SetupEndpointsRequest) (securevideo.SetupEndpointsResponse, error) {
	return s.prepare(hs.LocalAddr(), hs.OnClose, req)
}

func (s *Server) prepare(localAddr net.Addr, onClose func(func()) func(), req securevideo.SetupEndpointsRequest) (securevideo.SetupEndpointsResponse, error) {
	if req.IPv6 {
		return securevideo.SetupEndpointsResponse{}, errors.New("live: IPv6 controllers are not supported yet")
	}
	local, _ := localAddr.(*net.TCPAddr)
	if local == nil || local.IP.To4() == nil {
		return securevideo.SetupEndpointsResponse{}, errors.New("live: no IPv4 address for this session")
	}
	ip := local.IP.To4().String()

	mk := func(port uint16, remote securevideo.SRTPParams) *srtp.Session {
		return &srtp.Session{
			Local: &srtp.Endpoint{
				Addr: ip, Port: uint16(s.port),
				MasterKey: randBytes(16), MasterSalt: randBytes(14), SSRC: randSSRC(),
			},
			Remote: &srtp.Endpoint{
				Addr: req.Address, Port: port,
				MasterKey: remote.MasterKey, MasterSalt: remote.MasterSalt,
			},
			RTCPInterval: 500 * time.Millisecond,
		}
	}
	sess := &session{
		id:    req.Session,
		video: mk(req.VideoPort, req.Video),
		audio: mk(req.AudioPort, req.Audio),
	}
	s.mu.Lock()
	if old := s.sessions[req.Session]; old != nil {
		s.stopLocked(old)
	}
	s.sessions[req.Session] = sess
	s.mu.Unlock()
	unregister := onClose(func() { _ = s.Stop(req.Session) })
	s.mu.Lock()
	if s.sessions[req.Session] == sess {
		sess.unregister = unregister
	} else {
		unregister()
	}
	s.mu.Unlock()

	return securevideo.SetupEndpointsResponse{
		Session: req.Session, Status: 0, Address: ip,
		VideoPort: uint16(s.port), AudioPort: uint16(s.port),
		Video:     securevideo.SRTPParams{Suite: securevideo.SRTPAES128SHA180, MasterKey: sess.video.Local.MasterKey, MasterSalt: sess.video.Local.MasterSalt},
		Audio:     securevideo.SRTPParams{Suite: securevideo.SRTPAES128SHA180, MasterKey: sess.audio.Local.MasterKey, MasterSalt: sess.audio.Local.MasterSalt},
		VideoSSRC: sess.video.Local.SSRC,
		AudioSSRC: sess.audio.Local.SSRC,
	}, nil
}

// Start implements securevideo.LiveDelegate.
func (s *Server) Start(c securevideo.StreamingControl) error {
	tier, ok := s.tiers[c.VideoTier]
	if !ok {
		return fmt.Errorf("live: unknown tier %d", c.VideoTier)
	}
	s.mu.Lock()
	sess := s.sessions[c.Session]
	if sess == nil {
		s.mu.Unlock()
		return fmt.Errorf("live: unknown session %s", c.Session)
	}
	if sess.cancel != nil {
		sess.cancel() // a restart with a different tier
	}
	sess.video.PayloadType = s.payloadType
	sess.video.Remote.SSRC = c.VideoSSRC
	sess.audio.Remote.SSRC = c.AudioSSRC
	sess.audio.PayloadType = AudioPayloadType
	wantAudio := s.Audio && c.HasAudio
	if !sess.added {
		s.srtp.AddSession(sess.video)
		if wantAudio {
			s.srtp.AddSession(sess.audio)
			sess.audioAdded = true
		}
		sess.added = true
	}
	ctx, cancel := context.WithCancel(context.Background())
	sess.cancel = cancel
	s.mu.Unlock()

	s.logf("live: session %s started on tier %d (%dx%d@%d)", c.Session, c.VideoTier, tier.Width, tier.Height, tier.FPS)
	go s.run(ctx, sess, tier)
	if wantAudio && sess.audioAdded {
		go s.runAudio(ctx, sess)
	}
	return nil
}

func (s *Server) run(ctx context.Context, sess *session, tier axis.Tier) {
	send := h265.RTPPay(MTU, func(p *rtp.Packet) { _, _ = sess.video.WriteRTP(p) })
	for ctx.Err() == nil {
		err := s.src.Stream(ctx, tier, func(au axis.AccessUnit) {
			send(&rtp.Packet{
				Header:  rtp.Header{Version: h264.RTPPacketVersionAVC, Timestamp: au.PTS},
				Payload: au.AVCC,
			})
		})
		if ctx.Err() != nil {
			return
		}
		s.logf("live: session %s stream: %v (retrying)", sess.id, err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

// Stop implements securevideo.LiveDelegate.
func (s *Server) Stop(id securevideo.UUID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess := s.sessions[id]
	if sess == nil {
		return nil
	}
	s.stopLocked(sess)
	s.logf("live: session %s stopped", id)
	return nil
}

func (s *Server) stopLocked(sess *session) {
	if sess.unregister != nil {
		sess.unregister()
		sess.unregister = nil
	}
	if sess.cancel != nil {
		sess.cancel()
	}
	if sess.added {
		s.srtp.DelSession(sess.video)
		if sess.audioAdded {
			s.srtp.DelSession(sess.audio)
		}
	}
	delete(s.sessions, sess.id)
}

// Active returns the number of running sessions.
func (s *Server) Active() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, sess := range s.sessions {
		if sess.cancel != nil {
			n++
		}
	}
	return n
}

// runAudio forwards the camera's Opus packets. Apple's guide: Opus is sent at
// the 48 kHz RTP clock whatever the capture rate.
func (s *Server) runAudio(ctx context.Context, sess *session) {
	sequencer := rtp.NewRandomSequencer()
	for ctx.Err() == nil {
		err := s.src.StreamAudio(ctx, func(p axis.AudioPacket) {
			_, _ = sess.audio.WriteRTP(&rtp.Packet{
				Header:  rtp.Header{Version: 2, SequenceNumber: sequencer.NextSequenceNumber(), Timestamp: p.PTS},
				Payload: p.Payload,
			})
		})
		if ctx.Err() != nil {
			return
		}
		s.logf("live: session %s audio: %v (retrying in 10 s)", sess.id, err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(10 * time.Second):
		}
	}
}
