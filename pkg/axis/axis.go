// Package axis talks to an Axis camera over VAPIX: RTSP media tiers encoded
// by the camera, JPEG snapshots and the event stream.
package axis

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/AlexxIT/go2rtc/pkg/core"
	"github.com/AlexxIT/go2rtc/pkg/h265"
	"github.com/AlexxIT/go2rtc/pkg/rtsp"
	"github.com/icholy/digest"
	"github.com/pion/rtp"
)

// Debug, when set, receives diagnostic messages.
var Debug func(format string, args ...any)

// Camera is one Axis device.
type Camera struct {
	Host     string // "192.168.1.151", or 127.0.0.12 (VAPIX) when running on the camera
	User     string
	Password string
	// RTSPHosts are tried in order for media when set; the first that works
	// sticks. An entry "ws://host" tunnels RTSP over the camera's
	// /rtsp-over-websocket endpoint, which goes through the web server (on
	// the camera itself that is the only place the VAPIX service account is
	// valid); a plain host uses RTSP over TCP.
	RTSPHosts []string
	// Basic uses HTTP Basic instead of Digest auth (the on-camera service
	// account on 127.0.0.12 expects Basic).
	Basic bool

	mu       sync.Mutex
	rtspHost string
}

func (c *Camera) mediaHosts() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.rtspHost != "" {
		return []string{c.rtspHost}
	}
	if len(c.RTSPHosts) > 0 {
		return c.RTSPHosts
	}
	return []string{c.Host}
}

// Tier asks the camera for one HEVC encoding.
type Tier struct {
	Width, Height int
	FPS           int
	MaxKbps       int // MBR cap
	GOP           int // frames between keyframes
}

// URL returns the RTSP URL for a tier. The camera encodes each request
// separately in hardware, so tiers cost the Pi or the ACAP nothing.
func (c *Camera) URL(t Tier) string { return c.urlFor(c.mediaHosts()[0], t) }

func (c *Camera) urlFor(host string, t Tier) string {
	q := url.Values{}
	q.Set("videocodec", "h265")
	q.Set("resolution", fmt.Sprintf("%dx%d", t.Width, t.Height))
	q.Set("fps", fmt.Sprint(t.FPS))
	q.Set("videokeyframeinterval", fmt.Sprint(t.GOP))
	q.Set("videozgopmode", "fixed")
	q.Set("videomaxbitrate", fmt.Sprint(t.MaxKbps))
	q.Set("videobitratemode", "mbr")
	q.Set("audio", "0")
	u := url.URL{
		Scheme:   "rtsp",
		User:     url.UserPassword(c.User, c.Password),
		Host:     host,
		Path:     "/axis-media/media.amp",
		RawQuery: q.Encode(),
	}
	return u.String()
}

// AccessUnit is one HEVC picture from the camera.
type AccessUnit struct {
	AVCC     []byte // 4-byte length-prefixed NAL units
	PTS      uint32 // 90 kHz RTP timestamp
	Received time.Time
	// VPS, SPS and PPS from the SDP (sprop-*), for cameras that do not
	// repeat them in-band. In-band copies, when present, take precedence.
	VPS, SPS, PPS []byte
}

// Stream plays a tier until ctx ends or the connection fails, calling fn for
// every access unit. It returns the error that ended the stream.
func (c *Camera) Stream(ctx context.Context, t Tier, fn func(AccessUnit)) error {
	client, err := c.dial(func(host string) string { return c.urlFor(host, t) })
	if err != nil {
		return err
	}
	defer client.Close()

	var media *core.Media
	var codec *core.Codec
	for _, m := range client.Medias {
		if m.Kind != core.KindVideo {
			continue
		}
		for _, cd := range m.Codecs {
			if cd.Name == core.CodecH265 {
				media, codec = m, cd
			}
		}
	}
	if codec == nil {
		return errors.New("axis: camera offered no H.265 video")
	}
	track, err := client.GetTrack(media, codec)
	if err != nil {
		return fmt.Errorf("axis: setup: %w", err)
	}
	vps, sps, pps := h265.GetParameterSet(codec.FmtpLine)
	if Debug != nil {
		Debug("axis: sdp fmtp %q (vps %d, sps %d, pps %d bytes)", codec.FmtpLine, len(vps), len(sps), len(pps))
	}
	sender := core.NewSender(media, codec)
	sender.Handler = h265.RTPDepay(codec, func(p *rtp.Packet) {
		// go2rtc's depayloader reuses its buffer for the next frame: copy.
		au := append([]byte(nil), p.Payload...)
		fn(AccessUnit{AVCC: au, PTS: p.Timestamp, Received: time.Now(), VPS: vps, SPS: sps, PPS: pps})
	})
	sender.WithParent(track)
	sender.Start()
	defer sender.Close()

	if err := client.Play(); err != nil {
		return fmt.Errorf("axis: play: %w", err)
	}
	done := make(chan error, 1)
	go func() { done <- client.Start() }()
	select {
	case <-ctx.Done():
		_ = client.Stop()
		<-done
		return ctx.Err()
	case err := <-done:
		if err == nil {
			err = io.EOF
		}
		return err
	}
}

// Snapshot fetches a JPEG at the given resolution (0 for the default).
func (c *Camera) Snapshot(ctx context.Context, width, height int) ([]byte, error) {
	q := url.Values{}
	if width > 0 && height > 0 {
		q.Set("resolution", fmt.Sprintf("%dx%d", width, height))
	}
	q.Set("compression", "30")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		fmt.Sprintf("http://%s/axis-cgi/jpg/image.cgi?%s", c.Host, q.Encode()), nil)
	if err != nil {
		return nil, err
	}
	res, err := c.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("axis: snapshot: %s", res.Status)
	}
	return io.ReadAll(io.LimitReader(res.Body, 8<<20))
}

func (c *Camera) client() *http.Client {
	if c.Basic {
		return &http.Client{Timeout: 15 * time.Second, Transport: basicTransport{c.User, c.Password}}
	}
	return &http.Client{
		Timeout:   15 * time.Second,
		Transport: &digest.Transport{Username: c.User, Password: c.Password},
	}
}

type basicTransport struct{ user, pass string }

func (b basicTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.SetBasicAuth(b.user, b.pass)
	return (&http.Transport{Proxy: nil}).RoundTrip(r)
}

// AudioPacket is one Opus packet from the camera's microphone.
type AudioPacket struct {
	Payload []byte // one Opus packet (20 ms)
	PTS     uint32 // 48 kHz RTP timestamp
}

// AudioURL is the RTSP URL for the camera's microphone as Opus, which the
// camera encodes itself (AXIS OS lists "opus" under Properties.Audio.Format).
func (c *Camera) AudioURL(host string) string {
	q := url.Values{}
	q.Set("video", "0")
	q.Set("audio", "1")
	q.Set("audiocodec", "opus")
	q.Set("audiosamplerate", "16000")
	q.Set("audiobitrate", "24000")
	u := url.URL{Scheme: "rtsp", User: url.UserPassword(c.User, c.Password), Host: host,
		Path: "/axis-media/media.amp", RawQuery: q.Encode()}
	return u.String()
}

// StreamAudio plays the camera's microphone until ctx ends or the stream
// fails. Audio must be enabled on the camera (System > Audio).
func (c *Camera) StreamAudio(ctx context.Context, fn func(AudioPacket)) error {
	client, err := c.dial(c.AudioURL)
	if err != nil {
		return err
	}
	defer client.Close()

	var media *core.Media
	var codec *core.Codec
	for _, m := range client.Medias {
		for _, cd := range m.Codecs {
			if m.Kind == core.KindAudio && cd.Name == core.CodecOpus {
				media, codec = m, cd
			}
		}
	}
	if codec == nil {
		return errors.New("axis: camera offered no Opus audio (is audio enabled?)")
	}
	track, err := client.GetTrack(media, codec)
	if err != nil {
		return fmt.Errorf("axis: audio setup: %w", err)
	}
	sender := core.NewSender(media, codec)
	sender.Handler = func(p *rtp.Packet) {
		fn(AudioPacket{Payload: append([]byte(nil), p.Payload...), PTS: p.Timestamp})
	}
	sender.WithParent(track)
	sender.Start()
	defer sender.Close()

	if err := client.Play(); err != nil {
		return fmt.Errorf("axis: audio play: %w", err)
	}
	done := make(chan error, 1)
	go func() { done <- client.Start() }()
	select {
	case <-ctx.Done():
		_ = client.Stop()
		<-done
		return ctx.Err()
	case err := <-done:
		if err == nil {
			err = io.EOF
		}
		return err
	}
}

// dial connects and describes a media URL on the first host that works.
func (c *Camera) dial(urlFor func(host string) string) (*rtsp.Conn, error) {
	var errs []error
	for _, entry := range c.mediaHosts() {
		host, ws := strings.CutPrefix(entry, "ws://")
		cl := rtsp.NewClient(urlFor(host))
		cl.Timeout = 10 * time.Second
		if ws {
			cl.Transport = (&url.URL{Scheme: "ws", User: url.UserPassword(c.User, c.Password),
				Host: host, Path: "/rtsp-over-websocket"}).String()
		} else {
			cl.Transport = "tcp"
		}
		if err := cl.Dial(); err != nil {
			errs = append(errs, fmt.Errorf("%s: dial: %w", entry, err))
			continue
		}
		if err := cl.Describe(); err != nil {
			_ = cl.Close()
			errs = append(errs, fmt.Errorf("%s: describe: %w", entry, err))
			continue
		}
		c.mu.Lock()
		c.rtspHost = entry
		c.mu.Unlock()
		return cl, nil
	}
	return nil, fmt.Errorf("axis: %w", errors.Join(errs...))
}
