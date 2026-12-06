package securevideo

import (
	"encoding/binary"
	"fmt"
)

// Classic recording management TLVs (HAP-NodeJS RecordingManagement.ts).
// On the secure video path the hub still selects one of these H.264
// configurations, but accepts the camera's own HEVC media in the clips.

// Event triggers (bit mask).
const (
	TriggerMotion   = 0x01
	TriggerDoorbell = 0x02
)

// Video profile and level ids of the recording configuration.
const (
	ProfileBaseline = 0
	ProfileMain     = 1
	ProfileHigh     = 2

	Level31 = 0
	Level32 = 1
	Level40 = 2
)

// Audio recording codecs and sample rates.
const (
	AudioAACLC  = 0
	AudioAACELD = 1

	Rate8k   = 0
	Rate16k  = 1
	Rate24k  = 2
	Rate32k  = 3
	Rate44k1 = 4
	Rate48k  = 5

	BitrateVariable = 0
	BitrateConstant = 1
)

// RecordingOptions describe what the accessory offers.
type RecordingOptions struct {
	PrebufferMs   uint32 // e.g. 8000
	FragmentMs    uint32 // e.g. 4000
	Triggers      uint64 // TriggerMotion | TriggerDoorbell
	Profiles      []uint8
	Levels        []uint8
	Resolutions   [][3]uint16 // width, height, fps
	AudioCodec    uint8
	AudioRates    []uint8
	AudioChannels uint8
}

func le32(v uint32) []byte { return binary.LittleEndian.AppendUint32(nil, v) }

// EncodeSupportedCameraRecording builds Supported Camera Recording Configuration.
func EncodeSupportedCameraRecording(o RecordingOptions) []byte {
	var params tlvWriter
	params.bytes(1, le32(o.FragmentMs))
	var container tlvWriter
	container.u8(1, 0) // fragmented MP4
	container.bytes(2, params)

	var w tlvWriter
	w.bytes(1, le32(o.PrebufferMs))
	w.u64(2, o.Triggers)
	w.list(3, [][]byte{container})
	return w
}

// EncodeSupportedVideoRecording builds Supported Video Recording Configuration.
func EncodeSupportedVideoRecording(o RecordingOptions) []byte {
	var codecParams tlvWriter
	codecParams.list(1, u8list(o.Profiles))
	codecParams.list(2, u8list(o.Levels))

	attrs := make([][]byte, 0, len(o.Resolutions))
	for _, r := range o.Resolutions {
		var a tlvWriter
		a.u16(1, r[0])
		a.u16(2, r[1])
		a.u8(3, uint8(r[2]))
		attrs = append(attrs, a)
	}

	var codec tlvWriter
	codec.u8(1, 0) // H.264
	codec.bytes(2, codecParams)
	codec.list(3, attrs)

	var w tlvWriter
	w.list(1, [][]byte{codec})
	return w
}

// EncodeSupportedAudioRecording builds Supported Audio Recording Configuration.
func EncodeSupportedAudioRecording(o RecordingOptions) []byte {
	var params tlvWriter
	params.u8(1, max(1, o.AudioChannels))
	params.u8(2, BitrateVariable)
	params.list(3, u8list(o.AudioRates))

	var codec tlvWriter
	codec.u8(1, o.AudioCodec)
	codec.bytes(2, params)

	var w tlvWriter
	w.list(1, [][]byte{codec})
	return w
}

func u8list(vs []uint8) [][]byte {
	out := make([][]byte, 0, len(vs))
	for _, v := range vs {
		out = append(out, []byte{v})
	}
	return out
}

// SelectedRecording is the configuration the home hub chose.
type SelectedRecording struct {
	PrebufferMs   uint32
	Triggers      uint64
	FragmentMs    uint32
	VideoCodec    uint8
	Profile       uint8
	Level         uint8
	VideoBitrate  uint32 // kbps
	IFrameMs      uint32
	Width         uint16
	Height        uint16
	FrameRate     uint8
	AudioCodec    uint8
	AudioChannels uint8
	AudioRate     uint8
	AudioBitrate  uint32 // kbps
}

func sub(r *tlvReader, typ byte, name string) (*tlvReader, error) {
	b, err := r.need(typ, name)
	if err != nil {
		return nil, err
	}
	return readTLV(b)
}

// DecodeSelectedRecording parses Selected Camera Recording Configuration.
func DecodeSelectedRecording(b []byte) (SelectedRecording, error) {
	var s SelectedRecording
	root, err := readTLV(b)
	if err != nil {
		return s, err
	}
	gen, err := sub(root, 1, "recording configuration")
	if err != nil {
		return s, err
	}
	vid, err := sub(root, 2, "video configuration")
	if err != nil {
		return s, err
	}
	aud, err := sub(root, 3, "audio configuration")
	if err != nil {
		return s, err
	}

	u := func(r *tlvReader, typ byte, name string) uint64 {
		if err != nil {
			return 0
		}
		var v uint64
		v, err = r.needUint(typ, name)
		return v
	}

	s.PrebufferMs = uint32(u(gen, 1, "prebuffer length"))
	s.Triggers = u(gen, 2, "event triggers")
	cont, e := sub(gen, 3, "media container")
	if e != nil {
		return s, e
	}
	cparams, e := sub(cont, 2, "media container parameters")
	if e != nil {
		return s, e
	}
	s.FragmentMs = uint32(u(cparams, 1, "fragment length"))

	s.VideoCodec = uint8(u(vid, 1, "video codec"))
	vp, e := sub(vid, 2, "video parameters")
	if e != nil {
		return s, e
	}
	va, e := sub(vid, 3, "video attributes")
	if e != nil {
		return s, e
	}
	s.Profile = uint8(u(vp, 1, "profile"))
	s.Level = uint8(u(vp, 2, "level"))
	s.VideoBitrate = uint32(u(vp, 3, "video bitrate"))
	s.IFrameMs = uint32(u(vp, 4, "iframe interval"))
	s.Width = uint16(u(va, 1, "width"))
	s.Height = uint16(u(va, 2, "height"))
	s.FrameRate = uint8(u(va, 3, "frame rate"))

	s.AudioCodec = uint8(u(aud, 1, "audio codec"))
	ap, e := sub(aud, 2, "audio parameters")
	if e != nil {
		return s, e
	}
	s.AudioChannels = uint8(u(ap, 1, "audio channels"))
	s.AudioRate = uint8(u(ap, 3, "audio sample rate"))
	if v, ok := ap.uint(4); ok {
		s.AudioBitrate = uint32(v)
	}
	if err != nil {
		return s, fmt.Errorf("selected recording configuration: %w", err)
	}
	return s, nil
}
