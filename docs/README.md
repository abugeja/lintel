# docs

Project documents for [Lintel](../README.md).

| Document | Contents |
|---|---|
| [ROADMAP.md](ROADMAP.md) | phases, decisions and what is done |
| [TESTING.md](TESTING.md) | how to test with a real home hub, on a PC and on the camera, and what to report |

## Lab notes

Dated records of measurements against the reference camera (AXIS P1468-LE). They are kept as
written at the time; later code may have moved on.

| Date | Note | Summary |
|---|---|---|
| 2026-12-06 | [tier-probe](lab/2026-12-06-tier-probe.md) | the camera serves 4K, 1080p and 360p HEVC at once beside an existing NVR stream and analytics |
| 2026-12-06 | [fmp4-decode](lab/2026-12-06-fmp4-decode.md) | `pkg/fmp4` output from real 4K camera video decodes cleanly; in-band parameter sets and the go2rtc buffer reuse |
| 2026-12-07 | [on-camera](lab/2026-12-07-on-camera.md) | Lintel running as an ACAP: device facts (auth, RTSP over WebSocket, proxy prefix) and a simulated hub run |
