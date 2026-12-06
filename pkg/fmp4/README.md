# pkg/fmp4

Writes HEVC fragmented MP4 the way an iOS/tvOS 27 home hub accepts it for Secure Video. Part of
[Lintel](../../README.md). Used by [pkg/recorder](../recorder/README.md).

| Entry point | Does |
|---|---|
| `Init(Track)` | `ftyp` + `moov` for one HEVC video track (90 kHz timescale) |
| `Fragment(seq, baseTime, wall, samples)` | `prft` + `moof` + `mdat`; returns `ErrNoKeyframe` unless the first sample is a keyframe |
| `CleanSample(avcc)` | strips VPS/SPS/PPS and access unit delimiters from a sample, reports whether it is a keyframe, and returns any parameter sets found |
| `HVCC(vps, sps, pps)` | builds the `hvcC` decoder configuration record |
| `SplitAVCC`, `NALType`, `IsKeyframeNAL` | HEVC NAL helpers (keyframe = IRAP: BLA, IDR or CRA) |

Gotchas, from HAP-NodeJS #1132 and camera.ui:

- **`hvc1`, not `hev1`.** With `hev1` the hub aborts after the third fragment. `hvc1` means
  parameter sets live only in `hvcC`, so `CleanSample` removes the in-band copies the camera sends
  before every IDR.
- **A `prft` box before every `moof`**, carrying the fragment's wall-clock start as an NTP
  timestamp. `homed` crashes reading the fragment date without it.
- **Each fragment starts on a keyframe.**

Video only: there is no audio track. Verified against real camera video with a full ffmpeg decode
([lab note](../../docs/lab/2026-12-06-fmp4-decode.md)).
