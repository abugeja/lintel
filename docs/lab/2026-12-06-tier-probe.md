# Lab: can the camera serve all three HKSV tiers at once?

**Date:** 2026-12-06, about 21:30 local (night, static scene)
**Camera:** AXIS P1468-LE, AXIS OS 12.11.77, ARTPEC-8
**Background load during the test:** Milestone XProtect recording the 4K H.264 main
stream, AXIS Object Analytics (3 scenarios) and VMD 4 running, Home Assistant pulling a
1080p H.264 profile.
**Script:** [`lab/tier_probe.sh`](../../lab/tier_probe.sh), run in `linuxserver/ffmpeg`, 30 s,
all three streams opened concurrently over RTSP/TCP.

| Tier | Request | Got | Frames / 30 s | Max keyframe gap | Avg bitrate |
|---|---|---|---|---|---|
| High | 3840x2160, HEVC, cap 5000 kbps | HEVC Main 3840x2160 @ 25 | 752 (25.1 fps) | 2.40 s | 1896 kbps |
| Medium | 1920x1080, HEVC, cap 1800 kbps | HEVC Main 1920x1080 @ 25 | 751 (25.0 fps) | 2.40 s | 515 kbps |
| Low | 640x360 @ 15, HEVC, cap 400 kbps | HEVC Main 640x360 @ 15 | 452 (15.1 fps) | 2.00 s | 107 kbps |

## Findings

- **The encoder keeps up.** All three tiers ran at full frame rate alongside the existing
  4K H.264 NVR stream and analytics. The spec's "three concurrent encodings per sensor"
  minimum is met by the camera itself, with no help from Lintel.
- **Keyframes:** `videokeyframeinterval=60` at 25 fps gives 2.4 s GOPs, comfortably
  inside the 4 s Apple asks for.
- **Bitrates:** night-time figures are far below the spec targets (4500 / 1700 / 180 kbps).
  Re-test in daylight with motion to check the caps hold (`videobitratemode=mbr`).
- **Frame rate (open question):** the sensor runs at 25 fps (50 Hz capture mode). The spec
  lists 4K at "24 or 30" and 1080p at 30. Plan: advertise 25 in the tier TLVs first. If the
  hub rejects it, fall back to `fps=24` from the camera, or switch the capture mode to 60 Hz.
- **Codec tag:** RTSP gives no sample-entry tag. Lintel writes the fMP4 itself and must use
  `hvc1`, not `hev1` (see HAP-NodeJS #1132).
