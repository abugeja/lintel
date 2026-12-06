# Roadmap

Each phase ends with something you can see working in the Home app.

## Phase 0: groundwork (now)

- [x] Read Apple's *HKSV Open Source Compatibility Guide* (Developer Preview 1.0, 2026-06-03).
- [x] Survey prior art: go2rtc #2343 (Go, untested on a real hub) and HAP-NodeJS #1132
      (TypeScript, verified end to end).
- [ ] Confirm the reference camera can encode 4K + 1080p + 360p HEVC at the same time,
      next to an existing 4K H.264 NVR stream, with Object Analytics running.

## Phase 1: prove it on a Pi

Goal: the Axis camera appears in Apple Home as a 4K HEVC Secure Video camera, served
from a test box rather than the camera.

- [ ] Fork go2rtc and rebase #2343 onto current master.
- [ ] Feed the three tiers straight from the camera (`videocodec=h265&resolution=…`),
      with no ffmpeg in the path.
- [ ] Record over HDS bulk send, not CMAF direct upload. Apple currently answers
      CMAF uploads with 404, and HAP-NodeJS #1132 shows recording still goes over HDS.
- [ ] Apply the #1132 field notes:
  - fMP4 sample entry `hvc1`, not `hev1` (the hub aborts after the third fragment);
  - a `prft` box before every `moof` (homed crashes without it);
  - never mix classic `CameraRTPStreamManagement` with the new services on one
    accessory (Home shows "No Response");
  - HEVC only on the WebRTC path (Apple's H.264 receive path fails).
- [ ] Local live view over multi-tier RTP.
- [ ] Recording: a motion event produces a 4K clip in the Home app.

## Phase 2: remote viewing

- [ ] WebRTC through Apple's relay.
- [ ] SFrame end-to-end encryption (RFC 9605, per-SSRC HKDF salt per #1132).
- [ ] Two-way audio (Opus, 16 or 24 kHz capture).

## Phase 3: onto the camera

- [ ] Cross-compile a static `linux/arm64` binary.
- [ ] Package a native ACAP (`.eap`) with the ACAP Native SDK: non-root dynamic user,
      loopback RTSP through a dedicated VAPIX service account.
- [ ] mDNS: coexist with the camera's own Bonjour responder.
- [ ] Motion source: VAPIX event stream with a selectable Object Analytics scenario.
- [ ] Keep the pre-record buffer in RAM (about 3 MB for 4 s of 4K at 5 Mbps).
- [ ] Budget: under 60 MB RSS and under 10 % CPU while idle-armed.

## Phase 4: polish and release

- [ ] Settings page in the Axis web UI: pairing QR and code, tier status, viewers,
      motion source picker, resource meters, reset pairing. Light and dark themes.
- [ ] Signed release build. AXIS OS 13 will only accept signed ACAPs.
- [ ] Docs: install, pair, troubleshoot. A short demo video.
- [ ] Upstream fixes to go2rtc where they belong.
