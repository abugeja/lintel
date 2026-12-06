// Package securevideo implements the camera services of Apple's "HomeKit Secure
// Video Open Source Compatibility Guide" (Developer Preview, June 2026), the
// "secure video" path of iOS/tvOS 27, together with the classic recording
// management that still carries the recordings over HDS.
//
// Wire layouts follow the guide and the end-to-end verified HAP-NodeJS #1132
// (Apache-2.0); behavioural details come from camera.ui's HomeKit plugin (MIT).
package securevideo

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
)

// UUID is a 16-byte UUID in network byte order.
type UUID [16]byte

func (u UUID) String() string {
	h := hex.EncodeToString(u[:])
	return fmt.Sprintf("%s-%s-%s-%s-%s", h[0:8], h[8:12], h[12:16], h[16:20], h[20:32])
}

// NameUUID derives a stable UUID from a name (SHA-1 based, like HAP-NodeJS's
// uuid.generate), so identifiers survive restarts without being stored.
func NameUUID(name string) UUID {
	sum := sha1.Sum([]byte(name))
	var u UUID
	copy(u[:], sum[:16])
	u[6] = u[6]&0x0f | 0x50 // version 5
	u[8] = u[8]&0x3f | 0x80 // RFC 4122 variant
	return u
}

// Capability version strings from the Developer Preview.
const CapabilitiesVersion = "17.99"

// Video codecs in the stream tier characteristics.
const (
	CodecH264 = 1
	CodecH265 = 2
)

// Audio codec in the stream tier characteristics.
const CodecOpus = 3

// Video quality of a tier.
const (
	QualityHighest = 1 // 4K on a camera that also offers 2K as High
	QualityHigh    = 2
	QualityMedium  = 3
	QualityLow     = 4
)

// Audio sample rates and bit depths.
const (
	SampleRate16k = 1
	SampleRate24k = 2
	SampleRate32k = 3
	SampleRate48k = 4
	BitDepth16    = 2
)

// Sensor type and intent.
const (
	SensorPrimary = 1
	IntentMain    = 1
)

// VideoTier is one entry of Supported Video Stream Tiers.
type VideoTier struct {
	ID          uint32
	Quality     uint8
	Width       uint16
	Height      uint16
	FrameRate   uint8
	AvgBitrate  uint32 // kbps
	PeakBitrate uint32 // kbps (capabilities only)
}

// AudioTier is the single entry of Supported Audio Stream Tiers.
type AudioTier struct {
	ID         uint32
	Bitrate    uint32 // bits per second
	SampleRate uint8
	BitDepth   uint8
	PacketTime uint8 // ms, must be 20
	Channels   uint8 // must be 1
}

// EncodeVideoTiers builds Supported Video Stream Tiers (also used for WebRTC).
func EncodeVideoTiers(codec, payloadType uint8, tiers []VideoTier) []byte {
	var w tlvWriter
	w.u8(1, codec)
	w.u8(2, payloadType)
	entries := make([][]byte, 0, len(tiers))
	for _, t := range tiers {
		var e tlvWriter
		e.u32(1, t.ID)
		e.u8(2, t.Quality)
		e.u32(3, t.AvgBitrate)
		e.u16(4, t.Width)
		e.u16(5, t.Height)
		e.u8(6, t.FrameRate)
		entries = append(entries, e)
	}
	w.list(3, entries)
	return w
}

// EncodeAudioTiers builds Supported Audio Stream Tiers (Opus, exactly one tier).
func EncodeAudioTiers(payloadType uint8, t AudioTier) []byte {
	var e tlvWriter
	e.u32(1, t.ID)
	e.u32(2, t.Bitrate)
	e.u8(3, t.SampleRate)
	e.u8(4, t.BitDepth)
	e.u8(5, t.PacketTime)
	e.u8(6, t.Channels)
	var w tlvWriter
	w.u8(1, CodecOpus)
	w.u8(2, payloadType)
	w.list(3, [][]byte{e})
	return w
}

// Sensor describes the camera's image sensor for Camera Capabilities.
type Sensor struct {
	UUID          UUID
	Width, Height uint16
	Type, Intent  uint8
}

// EncodeCapabilities builds the Camera Capabilities characteristic value.
func EncodeCapabilities(s Sensor, tiers []VideoTier) []byte {
	var dims tlvWriter
	dims.u16(1, s.Width)
	dims.u16(2, s.Height)

	streams := make([][]byte, 0, len(tiers))
	for _, t := range tiers {
		id := NameUUID(fmt.Sprintf("%s:tier:%d", s.UUID, t.ID))
		var e tlvWriter
		e.bytes(1, id[:])
		e.u8(2, t.Quality)
		e.u16(3, t.Width)
		e.u16(4, t.Height)
		e.u8(5, t.FrameRate)
		e.u32(6, t.AvgBitrate)
		e.u32(7, t.PeakBitrate)
		streams = append(streams, e)
	}

	var sensor tlvWriter
	sensor.bytes(1, dims)
	sensor.bytes(2, s.UUID[:])
	sensor.u8(3, s.Type)
	sensor.u8(4, s.Intent)
	sensor.list(5, streams)

	var sensors tlvWriter
	sensors.list(1, [][]byte{sensor})

	var w tlvWriter
	w.u8(1, 1) // capabilities data version
	w.bytes(2, sensors)
	return w
}

// EncodeContributingSensors lists the sensors behind the current motion state.
func EncodeContributingSensors(ids ...UUID) []byte {
	if len(ids) == 0 {
		return []byte{1, 0} // an empty list entry, as HAP-NodeJS publishes it
	}
	entries := make([][]byte, 0, len(ids))
	for _, id := range ids {
		var e tlvWriter
		e.bytes(1, id[:])
		entries = append(entries, e)
	}
	var w tlvWriter
	w.list(1, entries)
	if w == nil {
		return []byte{}
	}
	return w
}

// ------------------------------------------------------------- motion zones

// Zone application methods.
const (
	ZoneNormal   = 1
	ZoneInverted = 2
)

// Point is a vertex in sensor pixel coordinates (origin top left).
type Point struct{ X, Y uint16 }

// Polygon is one region of interest.
type Polygon struct {
	ID       UUID
	Vertices []Point
}

// Zone is a set of polygons and how to apply them.
type Zone struct {
	Method   uint8
	Polygons []Polygon
}

// Zones is the Camera Zones value (data version 2).
type Zones struct {
	Version uint8
	Zones   []Zone
}

// EncodeZones serialises Camera Zones.
func EncodeZones(z Zones) []byte {
	zones := make([][]byte, 0, len(z.Zones))
	for _, zone := range z.Zones {
		polys := make([][]byte, 0, len(zone.Polygons))
		for _, p := range zone.Polygons {
			verts := make([]byte, 0, 4*len(p.Vertices))
			for _, v := range p.Vertices {
				verts = append(verts, byte(v.X), byte(v.X>>8), byte(v.Y), byte(v.Y>>8))
			}
			var e tlvWriter
			e.bytes(1, p.ID[:])
			e.bytes(3, verts)
			polys = append(polys, e)
		}
		var e tlvWriter
		e.u8(1, zone.Method)
		e.list(3, polys)
		zones = append(zones, e)
	}
	var w tlvWriter
	w.u8(1, z.Version)
	w.list(2, zones)
	return w
}

// DecodeZones parses Camera Zones.
func DecodeZones(b []byte) (Zones, error) {
	r, err := readTLV(b)
	if err != nil {
		return Zones{}, err
	}
	ver, err := r.needUint(1, "zone data version")
	if err != nil {
		return Zones{}, err
	}
	out := Zones{Version: uint8(ver)}
	for _, zb := range r.all(2) {
		zr, err := readTLV(zb)
		if err != nil {
			return Zones{}, err
		}
		zone := Zone{Method: ZoneNormal}
		if m, ok := zr.uint(1); ok {
			zone.Method = uint8(m)
		}
		for _, pb := range zr.all(3) {
			pr, err := readTLV(pb)
			if err != nil {
				return Zones{}, err
			}
			var p Polygon
			p.ID, _ = pr.uuid(1)
			vb, _ := pr.get(3)
			for i := 0; i+4 <= len(vb); i += 4 {
				p.Vertices = append(p.Vertices, Point{
					X: uint16(vb[i]) | uint16(vb[i+1])<<8,
					Y: uint16(vb[i+2]) | uint16(vb[i+3])<<8,
				})
			}
			zone.Polygons = append(zone.Polygons, p)
		}
		out.Zones = append(out.Zones, zone)
	}
	return out, nil
}

// --------------------------------------------------------------- live RTP

// SRTP crypto suite AES_CM_128_HMAC_SHA1_80.
const SRTPAES128SHA180 = 0

// SupportedRTPConfiguration: SRTP_CRYPTO_SUITE = AES_CM_128_HMAC_SHA1_80.
var SupportedRTPConfiguration = []byte{0x02, 0x01, 0x00}

// SRTPParams are one direction's SRTP keys.
type SRTPParams struct {
	Suite      uint8
	MasterKey  []byte // 16 bytes
	MasterSalt []byte // 14 bytes
}

// SetupEndpointsRequest is the controller's Setup Endpoints write.
type SetupEndpointsRequest struct {
	Session   UUID
	IPv6      bool
	Address   string
	VideoPort uint16
	AudioPort uint16
	Video     SRTPParams
	Audio     SRTPParams
}

// SetupEndpointsResponse is served on the next Setup Endpoints read.
type SetupEndpointsResponse struct {
	Session   UUID
	Status    uint8 // 0 success, 1 busy, 2 error
	IPv6      bool
	Address   string
	VideoPort uint16
	AudioPort uint16
	Video     SRTPParams
	Audio     SRTPParams
	VideoSSRC uint32
	AudioSSRC uint32
}

func decodeSRTP(b []byte) (SRTPParams, error) {
	r, err := readTLV(b)
	if err != nil {
		return SRTPParams{}, err
	}
	var p SRTPParams
	if v, ok := r.uint(1); ok {
		p.Suite = uint8(v)
	}
	p.MasterKey, _ = r.get(2)
	p.MasterSalt, _ = r.get(3)
	return p, nil
}

func encodeSRTP(p SRTPParams) []byte {
	var w tlvWriter
	w.u8(1, p.Suite)
	w.bytes(2, nonNil(p.MasterKey))
	w.bytes(3, nonNil(p.MasterSalt))
	return w
}

func nonNil(b []byte) []byte {
	if b == nil {
		return []byte{}
	}
	return b
}

// DecodeSetupEndpoints parses a Setup Endpoints write.
func DecodeSetupEndpoints(b []byte) (SetupEndpointsRequest, error) {
	var req SetupEndpointsRequest
	r, err := readTLV(b)
	if err != nil {
		return req, err
	}
	var ok bool
	if req.Session, ok = r.uuid(1); !ok {
		return req, fmt.Errorf("securevideo: setup endpoints without session id")
	}
	ab, err := r.need(3, "controller address")
	if err != nil {
		return req, err
	}
	ar, err := readTLV(ab)
	if err != nil {
		return req, err
	}
	if v, _ := ar.uint(1); v == 1 {
		req.IPv6 = true
	}
	addr, err := ar.need(2, "address")
	if err != nil {
		return req, err
	}
	req.Address = string(addr)
	vp, err := ar.needUint(3, "video port")
	if err != nil {
		return req, err
	}
	ap, err := ar.needUint(4, "audio port")
	if err != nil {
		return req, err
	}
	req.VideoPort, req.AudioPort = uint16(vp), uint16(ap)
	vb, err := r.need(4, "video srtp")
	if err != nil {
		return req, err
	}
	if req.Video, err = decodeSRTP(vb); err != nil {
		return req, err
	}
	ab2, err := r.need(5, "audio srtp")
	if err != nil {
		return req, err
	}
	req.Audio, err = decodeSRTP(ab2)
	return req, err
}

// EncodeSetupEndpointsResponse serialises the accessory's endpoint answer.
func EncodeSetupEndpointsResponse(resp SetupEndpointsResponse) []byte {
	var addr tlvWriter
	if resp.IPv6 {
		addr.u8(1, 1)
	} else {
		addr.u8(1, 0)
	}
	addr.str(2, resp.Address)
	addr.u16(3, resp.VideoPort)
	addr.u16(4, resp.AudioPort)

	var w tlvWriter
	w.bytes(1, resp.Session[:])
	w.u8(2, resp.Status)
	w.bytes(3, addr)
	w.bytes(4, encodeSRTP(resp.Video))
	w.bytes(5, encodeSRTP(resp.Audio))
	w.u32(6, resp.VideoSSRC)
	w.u32(7, resp.AudioSSRC)
	return w
}

// RTP streaming commands and statuses.
const (
	CommandEnd   = 1
	CommandStart = 2

	StreamSuccess        = 0
	StreamUnknownSession = 1
	StreamNoSuchStream   = 2
	StreamBusy           = 3
	StreamError          = 4
)

// StreamingControl is an RTP Streaming Control write.
type StreamingControl struct {
	Session   UUID
	Command   uint8
	VideoTier uint32
	VideoSSRC uint32
	AudioTier uint32
	AudioSSRC uint32
	HasAudio  bool
}

// DecodeStreamingControl parses an RTP Streaming Control write.
func DecodeStreamingControl(b []byte) (StreamingControl, error) {
	var c StreamingControl
	r, err := readTLV(b)
	if err != nil {
		return c, err
	}
	var ok bool
	if c.Session, ok = r.uuid(1); !ok {
		return c, fmt.Errorf("securevideo: streaming control without session id")
	}
	cmd, err := r.needUint(2, "command")
	if err != nil {
		return c, err
	}
	c.Command = uint8(cmd)
	if v, ok := r.uint(3); ok {
		c.VideoTier = uint32(v)
	}
	if v, ok := r.uint(4); ok {
		c.VideoSSRC = uint32(v)
	}
	if v, ok := r.uint(5); ok {
		c.AudioTier, c.HasAudio = uint32(v), true
	}
	if v, ok := r.uint(6); ok {
		c.AudioSSRC = uint32(v)
	}
	return c, nil
}

// EncodeSessionStatus answers RTP Streaming Control (and WebRTC Streaming Control).
func EncodeSessionStatus(session *UUID, status uint8) []byte {
	var w tlvWriter
	if session != nil {
		w.bytes(1, session[:])
	}
	w.u8(2, status)
	return w
}
