package fmp4

import (
	"encoding/binary"
	"errors"
)

// HEVC NAL unit types used here.
const (
	NALVPS = 32
	NALSPS = 33
	NALPPS = 34
	NALAUD = 35
)

// NALType returns the type of an HEVC NAL unit.
func NALType(nal []byte) byte {
	if len(nal) == 0 {
		return 0xFF
	}
	return nal[0] >> 1 & 0x3F
}

// IsKeyframeNAL reports whether nal is an IRAP picture (BLA, IDR or CRA).
func IsKeyframeNAL(nal []byte) bool {
	t := NALType(nal)
	return t >= 16 && t <= 21
}

// unescape removes emulation-prevention bytes (00 00 03 -> 00 00).
func unescape(b []byte) []byte {
	out := make([]byte, 0, len(b))
	zeros := 0
	for _, c := range b {
		if zeros >= 2 && c == 3 {
			zeros = 0
			continue
		}
		out = append(out, c)
		if c == 0 {
			zeros++
		} else {
			zeros = 0
		}
	}
	return out
}

// HVCC builds an HEVCDecoderConfigurationRecord (ISO/IEC 14496-15 8.3.3)
// for an "hvc1" sample entry: one complete array each of VPS, SPS and PPS.
func HVCC(vps, sps, pps []byte) ([]byte, error) {
	if NALType(vps) != NALVPS || NALType(sps) != NALSPS || NALType(pps) != NALPPS {
		return nil, errors.New("fmp4: need VPS, SPS and PPS")
	}
	raw := unescape(sps)
	// 2-byte NAL header, then 4 bits vps id, 3 bits max_sub_layers_minus1,
	// 1 bit temporal_id_nesting, then the 12-byte general profile_tier_level.
	if len(raw) < 3+12 {
		return nil, errors.New("fmp4: SPS too short")
	}
	maxSubLayersMinus1 := raw[2] >> 1 & 0x07
	temporalNested := raw[2] & 0x01
	ptl := raw[3 : 3+12] // profile space/tier/idc, compat(4), constraints(6), level

	profileIDC := ptl[0] & 0x1F
	chroma, depth := byte(1), byte(0) // 4:2:0 8-bit for Main
	if profileIDC == 2 {              // Main 10
		depth = 2
	}

	out := make([]byte, 0, 23+3*5+len(vps)+len(sps)+len(pps))
	out = append(out, 1)       // configurationVersion
	out = append(out, ptl...)  // general profile/tier/level (12 bytes)
	out = append(out, 0xF0, 0) // reserved + min_spatial_segmentation_idc = 0
	out = append(out, 0xFC)    // reserved + parallelismType = 0
	out = append(out, 0xFC|chroma)
	out = append(out, 0xF8|depth) // bitDepthLumaMinus8
	out = append(out, 0xF8|depth) // bitDepthChromaMinus8
	out = append(out, 0, 0)       // avgFrameRate unknown
	// constantFrameRate=0, numTemporalLayers, temporalIdNested, lengthSizeMinusOne=3
	out = append(out, (maxSubLayersMinus1+1)<<3|temporalNested<<2|3)
	out = append(out, 3) // numOfArrays
	for _, nal := range [][]byte{vps, sps, pps} {
		out = append(out, 0x80|NALType(nal)) // array_completeness = 1
		out = binary.BigEndian.AppendUint16(out, 1)
		out = binary.BigEndian.AppendUint16(out, uint16(len(nal)))
		out = append(out, nal...)
	}
	return out, nil
}

// SplitAVCC splits 4-byte length-prefixed NAL units.
func SplitAVCC(b []byte) ([][]byte, error) {
	var out [][]byte
	for len(b) > 0 {
		if len(b) < 4 {
			return nil, errors.New("fmp4: truncated AVCC")
		}
		n := int(binary.BigEndian.Uint32(b))
		if n > len(b)-4 {
			return nil, errors.New("fmp4: truncated AVCC")
		}
		out = append(out, b[4:4+n])
		b = b[4+n:]
	}
	return out, nil
}

// CleanSample removes parameter sets and access unit delimiters from an
// access unit (they belong in hvcC for "hvc1") and reports whether it is a
// keyframe. It also returns any VPS/SPS/PPS it found.
func CleanSample(avcc []byte) (out []byte, key bool, vps, sps, pps []byte, err error) {
	nals, err := SplitAVCC(avcc)
	if err != nil {
		return nil, false, nil, nil, nil, err
	}
	out = make([]byte, 0, len(avcc))
	for _, n := range nals {
		switch NALType(n) {
		case NALVPS:
			vps = n
			continue
		case NALSPS:
			sps = n
			continue
		case NALPPS:
			pps = n
			continue
		case NALAUD:
			continue
		}
		if IsKeyframeNAL(n) {
			key = true
		}
		out = binary.BigEndian.AppendUint32(out, uint32(len(n)))
		out = append(out, n...)
	}
	return out, key, vps, sps, pps, nil
}
