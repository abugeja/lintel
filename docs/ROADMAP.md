# Roadmap

Each phase ends with something you can see working in the Home app.

## Phase 0: groundwork

- [x] Read Apple's *HKSV Open Source Compatibility Guide* (Developer Preview 1.0, 2026-06-03).
- [x] Survey prior art: go2rtc #2343 (Go, untested on a real hub) and HAP-NodeJS #1132
      (TypeScript, verified end to end).
- [x] Confirm the reference camera can encode 4K + 1080p + 360p HEVC at the same time,
      next to an existing 4K H.264 NVR stream, with Object Analytics running
      ([lab notes](lab/2026-12-06-tier-probe.md)).

## Phase 1: prove it on a Pi

Goal: the Axis camera appears in Apple Home as a 4K HEVC Secure Video camera, served
from a test box rather than the camera.

**Decision (2026-12-06):** go2rtc #2343 is not a sound base for the new path. It mixes
classic and new camera services on one accessory (Home shows "No Response"), records
through CMAF upload (Apple answers 404) and writes one fragment per frame. Lintel
implements the new services itself, modelled on the verified HAP-NodeJS #1132, and
uses go2rtc only for pairing crypto, session encryption, HDS frame encryption, mDNS,
RTSP and MP4 helpers.

Building blocks:

- [x] `pkg/opack`: OPACK encoder/decoder (HDS message format), fuzzed.
- [x] `pkg/hapsrv`: HAP accessory server with write-response, timed writes,
      events and pairing management, tested against go2rtc's HAP client.
- [x] `pkg/hds`: HomeKit Data Stream server and the `dataSend` recording protocol,
      tested against a simulated home hub.
- [x] `pkg/securevideo`: the new services and TLV types from Apple's guide, plus
      recording management (selected configuration, active, audio).
- [x] `pkg/fmp4`: HEVC fragmented MP4 writer (`hvc1`, `prft` before each `moof`).
- [x] `pkg/live` (planned as `pkg/rtp`): multi-tier SRTP sender for local live view.
- [x] `pkg/webrtc` + `pkg/sframe`: WebRTC + SFrame remote view (loopback-tested; not yet through Apple's relay).
- [x] `pkg/axis`: VAPIX source (RTSP tiers, event stream, snapshots).
- [x] `cmd/lintel`: wire it together and run it on a test box.

Earlier exploration, kept for reference:

- [x] Fork go2rtc and rebase #2343 onto current master
      ([abugeja/go2rtc@lintel/hksv](https://github.com/abugeja/go2rtc/tree/lintel/hksv)).
- [x] Feed the three tiers straight from the camera (`videocodec=h265&resolution=…`),
      with no ffmpeg in the path.
- [x] Record over HDS bulk send, not CMAF direct upload. Apple currently answers
      CMAF uploads with 404, and HAP-NodeJS #1132 shows recording still goes over HDS.
- [x] Apply the #1132 field notes:
  - fMP4 sample entry `hvc1`, not `hev1` (the hub aborts after the third fragment);
  - a `prft` box before every `moof` (homed crashes without it);
  - never mix classic `CameraRTPStreamManagement` with the new services on one
    accessory (Home shows "No Response");
  - HEVC only on the WebRTC path (Apple's H.264 receive path fails).
- [x] Local live view over multi-tier RTP.
- [x] Recording: a motion event produces a 4K clip, sealed and uploaded to iCloud over
      CMAF (verified 2026-12-07 on the P1468-LE).

## Phase 2: remote viewing

- [x] WebRTC through Apple's relay: live view away from home (verified 2026-12-07).
- [x] SFrame end-to-end encryption (RFC 9605, per-SSRC HKDF salt per #1132).
- [x] Low-bandwidth layer: a 640x360 HEVC simulcast layer the relay can use on mobile
      data, encoded by the camera (verified on the P1468-LE: ~130 kbps).
- [x] Camera microphone to viewers: Opus encoded by the camera, forwarded to local
      (SRTP) and remote (SFrame) viewers when `audio` is on.
- [ ] Talkback (viewer to camera speaker): needs a camera with an audio output and an
      Opus decoder (Axis decodes only G.711/G.726). The P1468-LE has no output
      (`DuplexMode=get`), so this waits for a camera that can use it.

## Phase 3: onto the camera

- [x] Running on the P1468-LE: pairing, recording, HDS snapshot and live view pass a
      simulated hub on the device ([lab notes](lab/2026-12-07-on-camera.md)).
- [x] Cross-compile a static `linux/arm64` binary.
- [x] Package a native ACAP (`.eap`) with the ACAP Native SDK: non-root dynamic user,
      VAPIX service account over D-Bus, RTSP over the camera's WebSocket endpoint (plain
      loopback RTSP rejects the service account).
- [x] mDNS: coexist with the camera's own Bonjour responder.
- [x] Motion source: VAPIX event stream with selectable Object Analytics scenarios.
- [x] Keep the pre-record buffer in RAM (12 s of the 4K tier).
- [x] Budget: under 60 MB RSS and under 10 % CPU while idle-armed. Measured: 38 MB RSS idle, 55 MB recording; Lintel under 1 % CPU.

## Phase 4: polish and release

- [x] Settings page in the Axis web UI: pairing QR and code, tier status, viewers,
      motion source picker, resource meters, reset pairing. Light and dark themes.
- [x] Signed release build (1.0.0, 2026-12-08): signed through Axis's ACAP signing service; the camera reports it as Signed.
- [x] Docs: install, configure, pair, troubleshoot (README, per-package READMEs, testing guide).
- [x] Version 1.0 (2026-12-08): pairing, live view at home and away, and 4K clips to iCloud
      running unattended on the reference camera; fixed a data stream connection leak first.
- [ ] A short demo video.
- [ ] Upstream fixes to go2rtc where they belong.
