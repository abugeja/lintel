// Package sframe implements the parts of SFrame (RFC 9605) that Apple Home
// uses for end-to-end encrypted remote viewing: AES-CTR + HMAC-SHA512 suites,
// per-stream base keys derived from the SSRC, and the generic RTP
// packetisation with a one-byte start/end descriptor.
//
// Ported from camera.ui's HomeKit plugin (MIT), which matches what iOS 27
// sends and accepts; HAP-NodeJS #1132 documents the per-SSRC HKDF salt.
package sframe

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha512"
	"encoding/binary"
	"errors"
	"hash"
	"io"

	"golang.org/x/crypto/hkdf"
)

// Suite is an SFrame cipher suite.
type Suite uint16

// Suites used by Apple Home.
const (
	AES256CTRHMACSHA512_80 Suite = 0x0006 // video
	AES256CTRHMACSHA512_32 Suite = 0x0008 // audio
)

type params struct {
	nk, nka, nn, nt int
}

var suites = map[Suite]params{
	0x0006: {nk: 96, nka: 32, nn: 12, nt: 10},
	0x0007: {nk: 96, nka: 32, nn: 12, nt: 8},
	0x0008: {nk: 96, nka: 32, nn: 12, nt: 4},
}

// BaseKeyLength is the size of a sender or receiver base key.
const BaseKeyLength = 32

// NewSenderKey returns a random base key.
func NewSenderKey() []byte {
	k := make([]byte, BaseKeyLength)
	_, _ = rand.Read(k)
	return k
}

func hkdfBytes(h func() hash.Hash, secret, salt, info []byte, n int) []byte {
	out := make([]byte, n)
	if _, err := io.ReadFull(hkdf.New(h, secret, salt, info), out); err != nil {
		panic(err) // only fails if n is absurdly large
	}
	return out
}

// StreamBaseKey derives the per-RTP-stream base key: HKDF-SHA512 with the
// stream's SSRC (big endian) as salt.
func StreamBaseKey(key []byte, ssrc uint32) []byte {
	salt := binary.BigEndian.AppendUint32(nil, ssrc)
	return hkdfBytes(sha512.New, key, salt, []byte("SFrame 1.0 RTP Stream"), 64)
}

// Keys are the derived encryption material for one KID and suite.
type Keys struct {
	key, salt []byte
	p         params
	suite     Suite
	kid       uint64
}

// Derive derives keys from a base key (RFC 9605 4.4.2).
func Derive(base []byte, kid uint64, suite Suite) (*Keys, error) {
	p, ok := suites[suite]
	if !ok {
		return nil, errors.New("sframe: unsupported suite")
	}
	suffix := binary.BigEndian.AppendUint16(binary.BigEndian.AppendUint64(nil, kid), uint16(suite))
	key := hkdfBytes(sha512.New, base, nil, append([]byte("SFrame 1.0 Secret key "), suffix...), p.nk)
	salt := hkdfBytes(sha512.New, base, nil, append([]byte("SFrame 1.0 Secret salt "), suffix...), p.nn)
	return &Keys{key: key, salt: salt, p: p, suite: suite, kid: kid}, nil
}

func minBytes(v uint64) []byte {
	if v == 0 {
		return []byte{0}
	}
	var b []byte
	for v > 0 {
		b = append([]byte{byte(v)}, b...)
		v >>= 8
	}
	return b
}

// Header encodes the SFrame header for kid and ctr.
func Header(kid, ctr uint64) []byte {
	cfg := byte(0)
	var extra []byte
	if kid <= 7 {
		cfg |= byte(kid) << 4
	} else {
		kb := minBytes(kid)
		cfg |= 0x80 | byte(len(kb)-1)<<4
		extra = append(extra, kb...)
	}
	if ctr <= 7 {
		cfg |= byte(ctr)
	} else {
		cb := minBytes(ctr)
		cfg |= 0x08 | byte(len(cb)-1)
		extra = append(extra, cb...)
	}
	return append([]byte{cfg}, extra...)
}

// ParseHeader decodes an SFrame header and returns kid, ctr and its length.
func ParseHeader(b []byte) (kid, ctr uint64, n int, err error) {
	if len(b) < 1 {
		return 0, 0, 0, errors.New("sframe: empty")
	}
	cfg := b[0]
	n = 1
	read := func(l int) (uint64, error) {
		if n+l > len(b) {
			return 0, errors.New("sframe: truncated header")
		}
		var v uint64
		for _, c := range b[n : n+l] {
			v = v<<8 | uint64(c)
		}
		n += l
		return v, nil
	}
	if cfg&0x80 != 0 {
		if kid, err = read(int(cfg>>4&0x07) + 1); err != nil {
			return
		}
	} else {
		kid = uint64(cfg >> 4 & 0x07)
	}
	if cfg&0x08 != 0 {
		if ctr, err = read(int(cfg&0x07) + 1); err != nil {
			return
		}
	} else {
		ctr = uint64(cfg & 0x07)
	}
	return kid, ctr, n, nil
}

func (k *Keys) nonce(ctr uint64) []byte {
	out := make([]byte, len(k.salt))
	copy(out, k.salt)
	for i := 0; i < 8 && i < len(out); i++ {
		out[len(out)-1-i] ^= byte(ctr >> (8 * i))
	}
	return out
}

func (k *Keys) tag(aad, ct, iv []byte) []byte {
	lengths := make([]byte, 24)
	binary.BigEndian.PutUint64(lengths[0:], uint64(len(aad)))
	binary.BigEndian.PutUint64(lengths[8:], uint64(len(ct)))
	binary.BigEndian.PutUint64(lengths[16:], uint64(k.p.nt))
	m := hmac.New(sha512.New, k.key[k.p.nka:])
	m.Write(lengths)
	m.Write(iv)
	m.Write(aad)
	m.Write(ct)
	return m.Sum(nil)[:k.p.nt]
}

func (k *Keys) ctr(iv, dst, src []byte) {
	block, err := aes.NewCipher(k.key[:k.p.nka])
	if err != nil {
		panic(err)
	}
	counter := append(append([]byte(nil), iv...), 0, 0, 0, 0)
	cipher.NewCTR(block, counter).XORKeyStream(dst, src)
}

// Seal encrypts one frame with counter ctr: header || ciphertext || tag.
func (k *Keys) Seal(plaintext []byte, ctr uint64) []byte {
	h := Header(k.kid, ctr)
	iv := k.nonce(ctr)
	out := make([]byte, len(h)+len(plaintext), len(h)+len(plaintext)+k.p.nt)
	copy(out, h)
	k.ctr(iv, out[len(h):], plaintext)
	return append(out, k.tag(h, out[len(h):], iv)...)
}

// ErrAuth is returned when a frame fails authentication.
var ErrAuth = errors.New("sframe: authentication failed")

// Open decrypts a sealed frame.
func (k *Keys) Open(frame []byte) ([]byte, error) {
	kid, ctr, n, err := ParseHeader(frame)
	if err != nil {
		return nil, err
	}
	if kid != k.kid {
		return nil, errors.New("sframe: wrong key id")
	}
	if len(frame) < n+k.p.nt {
		return nil, errors.New("sframe: frame too short")
	}
	ct := frame[n : len(frame)-k.p.nt]
	iv := k.nonce(ctr)
	if !hmac.Equal(frame[len(frame)-k.p.nt:], k.tag(frame[:n], ct, iv)) {
		return nil, ErrAuth
	}
	out := make([]byte, len(ct))
	k.ctr(iv, out, ct)
	return out, nil
}

// Sender protects successive frames of one stream.
type Sender struct {
	keys    *Keys
	counter uint64
}

// NewSender derives a stream sender for ssrc from a base key.
func NewSender(base []byte, kid uint64, ssrc uint32, suite Suite) (*Sender, error) {
	k, err := Derive(StreamBaseKey(base, ssrc), kid, suite)
	if err != nil {
		return nil, err
	}
	return &Sender{keys: k}, nil
}

// Protect seals the next frame.
func (s *Sender) Protect(frame []byte) []byte {
	out := s.keys.Seal(frame, s.counter)
	s.counter++
	return out
}

// Descriptor bits of the generic SFrame RTP payload.
const (
	descStart = 0x80
	descEnd   = 0x40
)

// Packetize splits a protected frame into RTP payloads of at most maxPayload
// bytes, each prefixed with the start/end descriptor.
func Packetize(frame []byte, maxPayload int) [][]byte {
	chunk := max(1, maxPayload-1)
	var out [][]byte
	for off := 0; off < len(frame); off += chunk {
		end := min(off+chunk, len(frame))
		d := byte(0)
		if off == 0 {
			d |= descStart
		}
		if end == len(frame) {
			d |= descEnd
		}
		p := make([]byte, 0, 1+end-off)
		p = append(p, d)
		out = append(out, append(p, frame[off:end]...))
	}
	return out
}

// Depacketizer reassembles frames from generic SFrame RTP payloads.
type Depacketizer struct{ buf []byte }

// Push adds one payload and returns a complete frame when the end arrives.
func (d *Depacketizer) Push(payload []byte) []byte {
	if len(payload) == 0 {
		return nil
	}
	if payload[0]&descStart != 0 {
		d.buf = d.buf[:0]
	} else if len(d.buf) == 0 {
		return nil
	}
	d.buf = append(d.buf, payload[1:]...)
	if payload[0]&descEnd == 0 {
		return nil
	}
	out := append([]byte(nil), d.buf...)
	d.buf = d.buf[:0]
	return out
}
