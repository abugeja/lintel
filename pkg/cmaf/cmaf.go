// Package cmaf uploads HomeKit Secure Video clips the iOS 27 way: the camera
// sends each clip to the iCloud publishing point a home hub provisioned, as
// encrypted HLS over CMAF (playlists, a sealed init segment, sealed media
// segments), over HTTP/2 with mutual TLS.
//
// The hub pulls the recording over HDS to analyse it and answers with
// upload commands naming fragments by their prft time; the Uploader taps
// the same fragments and uploads the run the hub asks for.
//
// The format follows HAP-NodeJS 2.4's HKSV3 protocol guide (guides/
// HKSV3Protocol.md, sections 7 and 8 and appendix A), observed on real hubs.
package cmaf

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/abugeja/lintel/pkg/fmp4"
)

// Credentials is what a hub provisioned.
type Credentials struct {
	Certificate   []byte // DER, issued by the hub
	CA            []byte // DER, the certificate's issuer (optional)
	PrivateKeyPEM string // the key the camera made for its certificate request
	PublishingURL string // ends in "/"
	PublishingCAs [][]byte
	CameraKey     []byte // 32 bytes
	KeyNumber     uint64
}

// Config configures an Uploader.
type Config struct {
	// Credentials returns the current provisioning; an error declines uploads.
	Credentials func() (Credentials, error)
	// NextSession returns the next session folder number. It must keep
	// rising for the life of the camera, through re-provisioning.
	NextSession func() (uint64, error)

	UserAgent  string // "HKSV/3.0 <software> (<vendor>; <model>; <firmware>)"
	Track      string // video track name by tier quality: "high"
	Width      int
	Height     int
	PeakKbps   int
	AvgKbps    int
	SensorUUID string // optional, names the sensor in the clip

	Logf func(format string, args ...any)
	// OnResult, if set, hears when a clip starts uploading and how it ended.
	OnResult func(Result)

	// Client overrides the HTTP client (tests). Nil: HTTP/2 with mTLS.
	Client func(Credentials) (*http.Client, error)
}

// Result reports a clip's progress. Start is when the clip's first fragment
// began (or the time the hub asked for, if it was declined).
type Result struct {
	Session  uint64 // folder number; 0 when the upload was declined
	Start    time.Time
	Done     bool          // false: uploading has begun
	Segments int           // when Done
	Duration time.Duration // when Done
	Err      error         // when Done: why it failed or was declined
}

func (u *Uploader) result(r Result) {
	if u.cfg.OnResult != nil {
		u.cfg.OnResult(r)
	}
}

// Uploader turns pulled recordings into uploaded clips.
type Uploader struct {
	cfg Config

	mu    sync.Mutex
	recs  map[int64]*recording
	clips map[uint64]*clip // by the hub's session id
}

// New returns an Uploader.
func New(cfg Config) *Uploader {
	if cfg.Track == "" {
		cfg.Track = "high"
	}
	return &Uploader{cfg: cfg, recs: map[int64]*recording{}, clips: map[uint64]*clip{}}
}

func (u *Uploader) logf(format string, args ...any) {
	if u.cfg.Logf != nil {
		u.cfg.Logf(format, args...)
	}
}

type fragment struct {
	ntp     uint64
	dur     time.Duration
	data    []byte // nil once let go
	pending int    // clips that queued it and haven't sent it yet
}

func (f *fragment) start() time.Time { return fmp4.NTPToTime(f.ntp) }
func (f *fragment) end() time.Time   { return f.start().Add(f.dur) }

type recording struct {
	id    int64
	init  []byte
	frags []*fragment
	ended time.Time // zero while the hub is still pulling
	clips []*clip
}

// keepWithoutClip is how much video a recording keeps before any clip
// claims it: the hub's Start names the fragment before the one it judged.
const keepWithoutClip = 20 * time.Second

// Tap returns the function to set as the HDS stream's Tap for recording id.
func (u *Uploader) Tap(id int64) func(init bool, b []byte) {
	u.mu.Lock()
	u.recs[id] = &recording{id: id}
	u.gcLocked()
	u.mu.Unlock()
	return func(init bool, b []byte) {
		b = bytes.Clone(b)
		u.mu.Lock()
		defer u.mu.Unlock()
		rec := u.recs[id]
		if rec == nil {
			return
		}
		if init {
			rec.init = b
			return
		}
		info, err := fmp4.Inspect(b, fmp4.Timescale)
		if err != nil {
			u.logf("cmaf: recording %d: %v", id, err)
			return
		}
		f := &fragment{ntp: info.NTP, dur: info.Duration, data: b}
		rec.frags = append(rec.frags, f)
		for _, c := range rec.clips {
			c.offer(f)
		}
		rec.trim(time.Now().Add(-keepWithoutClip))
	}
}

// StreamDone marks recording id as no longer pulled by the hub.
func (u *Uploader) StreamDone(id int64) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if rec := u.recs[id]; rec != nil {
		rec.ended = time.Now()
		// A hub always writes Stop after its close; if it doesn't, finish
		// the clip ourselves so the folder is closed.
		for _, c := range rec.clips {
			c := c
			time.AfterFunc(30*time.Second, func() { c.stop(0, "the hub sent no Stop") })
		}
	}
}

// trim lets go of fragments that ended before t and that no clip is still
// waiting to send.
func (r *recording) trim(t time.Time) {
	for _, f := range r.frags {
		if f.pending == 0 && f.end().Before(t) {
			f.data = nil
		}
	}
}

func (u *Uploader) gcLocked() {
	for id, r := range u.recs {
		if !r.ended.IsZero() && time.Since(r.ended) > 2*time.Minute {
			delete(u.recs, id)
		}
	}
	for id, c := range u.clips {
		if c.isDone() {
			delete(u.clips, id)
		}
	}
}

// Start handles a hub's Buffer Upload Command Start: upload the run of the
// recording that begins at the fragment starting at ntp.
func (u *Uploader) Start(session, ntp uint64) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if c := u.clips[session]; c != nil {
		return // repeated command
	}
	at := fmp4.NTPToTime(ntp)
	rec, first := u.findLocked(at)
	if rec == nil {
		u.logf("cmaf: hub asked to upload from %s, but no recording holds that time", at.Format("15:04:05.000"))
		u.result(Result{Start: at, Done: true, Err: errors.New("no recording holds that time")})
		return
	}
	creds, err := u.cfg.Credentials()
	if err != nil {
		u.logf("cmaf: declining upload: %v", err)
		u.result(Result{Start: at, Done: true, Err: err})
		return
	}
	n, err := u.cfg.NextSession()
	if err != nil {
		u.logf("cmaf: declining upload: %v", err)
		u.result(Result{Start: at, Done: true, Err: err})
		return
	}
	c, err := u.newClip(creds, n, rec)
	if err != nil {
		u.logf("cmaf: session_%d: %v", n, err)
		u.result(Result{Session: n, Start: at, Done: true, Err: err})
		return
	}
	u.clips[session] = c
	rec.clips = append(rec.clips, c)
	u.logf("cmaf: hub session %d -> session_%d, from %s", session, n, rec.frags[first].start().Format("15:04:05.000"))
	c.from = rec.frags[first].start()
	u.result(Result{Session: n, Start: c.from})
	for _, f := range rec.frags[first:] {
		c.offer(f)
	}
}

// Stop handles Buffer Upload Command Stop: the clip ends at ntp.
func (u *Uploader) Stop(session, ntp uint64) {
	u.mu.Lock()
	c := u.clips[session]
	u.mu.Unlock()
	if c == nil {
		return
	}
	c.stop(ntp, "")
}

// findLocked returns the recording and index of the fragment holding t.
func (u *Uploader) findLocked(t time.Time) (*recording, int) {
	const slack = 250 * time.Millisecond
	var best *recording
	idx := -1
	for _, r := range u.recs {
		for i, f := range r.frags {
			if f.data == nil {
				continue
			}
			if !t.Before(f.start().Add(-slack)) && t.Before(f.end().Add(-slack)) {
				if best == nil || r.id > best.id {
					best, idx = r, i
				}
			}
		}
	}
	return best, idx
}

// ------------------------------------------------------------------ clip

type clip struct {
	u       *Uploader
	n       uint64
	base    string // publishing point + "session_<n>/"
	creds   Credentials
	key     []byte // content key
	kid     string
	client  *http.Client
	rec     *recording
	codec   string
	jobs    chan job
	started bool

	mu       sync.Mutex
	queued   map[*fragment]bool
	segments []time.Duration
	stopAt   time.Time // zero until Stop
	closed   bool
	done     chan struct{}
	from     time.Time // first fragment's start, for Result
}

type job struct {
	frag  *fragment
	close bool
}

func (u *Uploader) newClip(creds Credentials, n uint64, rec *recording) (*clip, error) {
	if len(rec.init) == 0 {
		return nil, errors.New("recording has no init segment")
	}
	if len(creds.CameraKey) != 32 {
		return nil, errors.New("no camera key")
	}
	codec, err := fmp4.CodecString(rec.init)
	if err != nil {
		return nil, err
	}
	key, err := ContentKey(creds.CameraKey)
	if err != nil {
		return nil, err
	}
	mk := u.cfg.Client
	if mk == nil {
		mk = HTTPClient
	}
	client, err := mk(creds)
	if err != nil {
		return nil, err
	}
	c := &clip{
		u: u, n: n, creds: creds, key: key, kid: KeyID(creds.KeyNumber),
		base: creds.PublishingURL + fmt.Sprintf("session_%d/", n), client: client,
		rec: rec, codec: codec, jobs: make(chan job, 1024),
		queued: map[*fragment]bool{}, done: make(chan struct{}),
	}
	go c.run()
	return c, nil
}

// offer queues f if it belongs to the clip. Called with the Uploader's lock.
func (c *clip) offer(f *fragment) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.queued[f] || f.data == nil {
		return
	}
	if !c.stopAt.IsZero() && !f.start().Before(c.stopAt.Add(-250*time.Millisecond)) {
		return
	}
	c.queued[f] = true
	f.pending++
	c.jobs <- job{frag: f}
}

func (c *clip) stop(ntp uint64, why string) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	if ntp != 0 {
		c.stopAt = fmp4.NTPToTime(ntp)
	} else {
		c.stopAt = time.Now()
	}
	c.closed = true
	c.mu.Unlock()
	if why != "" {
		c.u.logf("cmaf: session_%d: closing (%s)", c.n, why)
	}
	c.jobs <- job{close: true}
}

func (c *clip) isDone() bool {
	select {
	case <-c.done:
		return true
	default:
		return false
	}
}

func (c *clip) run() {
	defer close(c.done)
	var first time.Time
	var failed error
	finish := func(err error) {
		c.u.result(Result{Session: c.n, Start: c.from, Done: true, Segments: len(c.segments), Duration: sum(c.segments), Err: err})
	}
	for j := range c.jobs {
		if failed != nil {
			if j.close {
				finish(failed)
				return
			}
			c.u.mu.Lock()
			j.frag.pending--
			c.u.mu.Unlock()
			continue
		}
		if j.close {
			if !c.started {
				c.u.logf("cmaf: session_%d: nothing to upload", c.n)
				finish(errors.New("nothing to upload"))
				return
			}
			if err := c.put(c.u.cfg.Track+"/index.m3u8", mimePlaylist, c.mediaPlaylist(true), 0); err != nil {
				c.u.logf("cmaf: session_%d: closing playlist: %v", c.n, err)
				finish(err)
				return
			}
			c.u.logf("cmaf: session_%d uploaded: %d segments, %s", c.n, len(c.segments), sum(c.segments).Round(100*time.Millisecond))
			finish(nil)
			return
		}
		f := j.frag
		c.mu.Lock()
		stopAt := c.stopAt
		c.mu.Unlock()
		c.u.mu.Lock()
		data := f.data
		f.pending--
		c.u.mu.Unlock()
		if data == nil || !stopAt.IsZero() && !f.start().Before(stopAt.Add(-250*time.Millisecond)) {
			continue
		}
		if !c.started {
			first = f.start()
			if err := c.open(first); err != nil {
				c.u.logf("cmaf: session_%d: %v", c.n, err)
				failed = err
				continue
			}
			c.started = true
		}
		seq := 1001 + len(c.segments)
		sealed, err := Seal(c.key, data)
		if err == nil {
			err = c.put(fmt.Sprintf("%s/segment_%d.m4s", c.u.cfg.Track, seq), mimeSegment, sealed, f.dur)
		}
		if err != nil {
			c.u.logf("cmaf: session_%d: segment %d: %v", c.n, seq, err)
			failed = err
			continue
		}
		c.segments = append(c.segments, f.dur)
	}
}

// open sends the multivariant playlist, the opening media playlist and the
// sealed init segment.
func (c *clip) open(start time.Time) error {
	mv, err := c.multivariant(start)
	if err != nil {
		return err
	}
	if err := c.put("index.m3u8", mimePlaylist, mv, 0); err != nil {
		return fmt.Errorf("multivariant playlist: %w", err)
	}
	if err := c.put(c.u.cfg.Track+"/index.m3u8", mimePlaylist, c.mediaPlaylist(false), 0); err != nil {
		return fmt.Errorf("media playlist: %w", err)
	}
	init, err := Seal(c.key, c.rec.init)
	if err != nil {
		return err
	}
	if err := c.put(fmt.Sprintf("%s/%s.init", c.u.cfg.Track, c.u.cfg.Track), mimeInit, init, 0); err != nil {
		return fmt.Errorf("init segment: %w", err)
	}
	return nil
}

const (
	mimePlaylist = "application/vnd.apple.mpegurl"
	mimeInit     = "video/mp4"
	mimeSegment  = "video/iso.segment"
)

// TargetDuration is stated the same in every playlist of a clip.
const TargetDuration = 15

func (c *clip) multivariant(start time.Time) ([]byte, error) {
	stamp, err := SealTimestamp(c.key, c.kid, start)
	if err != nil {
		return nil, err
	}
	cfg := c.u.cfg
	var b strings.Builder
	b.WriteString("#EXTM3U\n#EXT-X-VERSION:11\n#EXT-X-INDEPENDENT-SEGMENTS\n")
	if cfg.SensorUUID != "" {
		fmt.Fprintf(&b, "#EXT-X-SESSION-DATA:DATA-ID=\"com.apple.homekit.sensor-id\",VALUE=\"%s\"\n", cfg.SensorUUID)
	}
	fmt.Fprintf(&b, "#EXT-X-SESSION-KEY:METHOD=AES-256-GCM,URI=\"hksv3:%s.key\"\n", c.kid)
	fmt.Fprintf(&b, "#EXT-X-SESSION-DATA:DATA-ID=\"com.apple.encrypted-datetime.timestamp\",VALUE=\"%s\"\n\n", stamp)
	fmt.Fprintf(&b, "#EXT-X-STREAM-INF:BANDWIDTH=%d,AVERAGE-BANDWIDTH=%d,RESOLUTION=%dx%d,CODECS=\"%s\"\n%s/index.m3u8\n",
		cfg.PeakKbps*1000, cfg.AvgKbps*1000, cfg.Width, cfg.Height, c.codec, cfg.Track)
	return []byte(b.String()), nil
}

func (c *clip) mediaPlaylist(closing bool) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "#EXTM3U\n#EXT-X-VERSION:11\n#EXT-X-TARGETDURATION:%d\n#EXT-X-MEDIA-SEQUENCE:1001\n#EXT-X-PLAYLIST-TYPE:EVENT\n#EXT-X-INDEPENDENT-SEGMENTS\n", TargetDuration)
	// The key line before the map: the init segment is sealed too.
	fmt.Fprintf(&b, "#EXT-X-KEY:METHOD=AES-256-GCM,URI=\"hksv3:%s.key\"\n", c.kid)
	fmt.Fprintf(&b, "#EXT-X-MAP:URI=\"%s.init\"\n", c.u.cfg.Track)
	if closing {
		for i, d := range c.segments {
			fmt.Fprintf(&b, "#EXTINF:%.6f,\nsegment_%d.m4s\n", d.Seconds(), 1001+i)
		}
		b.WriteString("#EXT-X-ENDLIST\n")
	}
	return []byte(b.String())
}

// put sends one object, again after a 503 or a dropped connection (twice).
func (c *clip) put(path, ctype string, body []byte, dur time.Duration) error {
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Second)
		}
		var req *http.Request
		req, err = http.NewRequest(http.MethodPut, c.base+path, bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", ctype)
		req.Header.Set("User-Agent", c.u.cfg.UserAgent)
		if dur > 0 {
			req.Header.Set("x-extinf-duration", fmt.Sprintf("%.6f", dur.Seconds()))
		}
		var res *http.Response
		res, err = c.client.Do(req)
		if err != nil {
			continue
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
		_ = res.Body.Close()
		switch {
		case res.StatusCode == 201 || res.StatusCode == 208 || res.StatusCode == 200:
			return nil
		case res.StatusCode == 503:
			err = fmt.Errorf("%s: %s", path, res.Status)
			continue
		default:
			return fmt.Errorf("%s: %s", path, res.Status)
		}
	}
	return err
}

func sum(ds []time.Duration) time.Duration {
	var t time.Duration
	for _, d := range ds {
		t += d
	}
	return t
}

// ------------------------------------------------------------- crypto

// ContentKey derives a clip's content key from the Camera Key.
func ContentKey(cameraKey []byte) ([]byte, error) {
	return hkdf.Key(sha256.New, cameraKey, nil, "HomeKit 1.0 CMAF Content", 32)
}

// KeyID is the key identifier playlists name: the key number shifted left
// 16 bits with 0x4000 set, in lowercase hexadecimal.
func KeyID(keyNumber uint64) string {
	return fmt.Sprintf("%x", keyNumber<<16|0x4000)
}

func gcm(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithNonceSize(block, 16)
}

// Seal returns IV (16 bytes) || AES-256-GCM ciphertext || tag, with no
// additional data: a sealed segment.
func Seal(key, plaintext []byte) ([]byte, error) {
	g, err := gcm(key)
	if err != nil {
		return nil, err
	}
	iv := make([]byte, 16)
	if _, err := rand.Read(iv); err != nil {
		return nil, err
	}
	return g.Seal(iv, iv, plaintext, nil), nil
}

// Open reverses Seal (tests and tools).
func Open(key, sealed []byte) ([]byte, error) {
	g, err := gcm(key)
	if err != nil {
		return nil, err
	}
	if len(sealed) < 32 {
		return nil, errors.New("cmaf: sealed object too short")
	}
	return g.Open(nil, sealed[:16], sealed[16:], nil)
}

// SealTimestamp seals a clip's start for the multivariant playlist's
// com.apple.encrypted-datetime.timestamp line.
func SealTimestamp(key []byte, kid string, start time.Time) (string, error) {
	g, err := gcm(key)
	if err != nil {
		return "", err
	}
	iv := make([]byte, 16)
	if _, err := rand.Read(iv); err != nil {
		return "", err
	}
	plain := start.UTC().Round(time.Millisecond).Format("2006-01-02T15:04:05.000Z")
	out := g.Seal(nil, iv, []byte(plain), nil)
	ct, tag := out[:len(out)-16], out[len(out)-16:]
	// Field order matters to the reader; marshal a struct, not a map.
	v := struct {
		Method     string `json:"method"`
		IV         string `json:"iv"`
		Ciphertext string `json:"ciphertext"`
		Tag        string `json:"tag"`
		KID        string `json:"kid"`
	}{"AES-256-GCM", base64.StdEncoding.EncodeToString(iv), base64.StdEncoding.EncodeToString(ct),
		base64.StdEncoding.EncodeToString(tag), kid}
	js, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(js), nil
}

// ------------------------------------------------------------- transport

// HTTPClient is an HTTP/2 client authenticating with the provisioned
// certificate. The service is verified against the system roots plus the
// server authorities the hub handed over.
func HTTPClient(cr Credentials) (*http.Client, error) {
	block, _ := pem.Decode([]byte(cr.PrivateKeyPEM))
	if block == nil {
		return nil, errors.New("cmaf: no private key")
	}
	key, err := x509.ParseECPrivateKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	chain := [][]byte{cr.Certificate}
	if len(cr.CA) > 0 {
		chain = append(chain, cr.CA)
	}
	roots, err := x509.SystemCertPool()
	if err != nil || roots == nil {
		roots = x509.NewCertPool()
	}
	for _, der := range cr.PublishingCAs {
		if crt, err := x509.ParseCertificate(der); err == nil {
			roots.AddCert(crt)
		}
	}
	tr := &http.Transport{
		TLSClientConfig: &tls.Config{
			Certificates: []tls.Certificate{{Certificate: chain, PrivateKey: key}},
			RootCAs:      roots,
			MinVersion:   tls.VersionTLS12,
		},
		ForceAttemptHTTP2:   true,
		TLSHandshakeTimeout: 15 * time.Second,
		IdleConnTimeout:     60 * time.Second,
	}
	return &http.Client{Transport: tr, Timeout: 60 * time.Second}, nil
}
