# Lintel

**4K Secure Video for Apple Home, running on the camera itself.**

A lintel is the beam over a doorway: small, structural, there before anyone moves in.
Lintel is an [ACAP](https://developer.axis.com/acap/) application for Axis network cameras.
It turns the camera into a native Apple Home camera with 4K HEVC streaming and
Secure Video recording, with no hub, NVR, bridge or Raspberry Pi in the video path.

> **Status: pre-alpha.** Everything below is implemented and unit-tested, and
> verified against a real Axis camera, but has not been paired with a real
> home hub yet. Remote viewing is loopback-tested only. See the
> [roadmap](docs/ROADMAP.md) and [testing guide](docs/TESTING.md).

---

## Why

iOS 27 / tvOS 27 added a new camera protocol to Apple Home (Apple's *HomeKit Secure Video
Open Source Compatibility Guide*, Developer Preview, June 2026). It brings 4K HEVC,
multi-tier streams, and WebRTC remote viewing with end-to-end encryption.

Existing bridges (Home Assistant, Scrypted, Homebridge) run on a separate box and have to
pull, and often transcode, the camera's video. An Axis camera already encodes every tier
the spec asks for in hardware. Lintel runs where the video is made:

```
            ┌──────────────── Axis camera (ARTPEC-8) ────────────────┐
            │                                                        │
            │  hardware encoder ──► 4K / 1080p / 360p  HEVC tiers    │
            │          │                                             │
            │          ▼                                             │
            │  ┌──────────── Lintel (ACAP) ───────────┐              │
            │  │  HAP accessory · mDNS                │              │
 Apple      │  │  multi-tier RTP   (local live view)  │ ◄── AOA /    │
 Home  ◄────┼──┤  WebRTC + SFrame  (remote live view) │     motion   │
 hub        │  │  fMP4 over HDS    (Secure Video rec) │     events   │
            │  │  pre-record ring buffer (in RAM)     │              │
            │  └──────────────────────────────────────┘              │
            └────────────────────────────────────────────────────────┘
```

No transcoding, no extra hardware, and motion comes straight from the camera's own
analytics, so recordings start on what AXIS Object Analytics actually sees.

## How it's built

- **Runtime:** a single static Go binary, based on [go2rtc](https://github.com/AlexxIT/go2rtc)'s
  HomeKit stack, packaged as a native (non-root) ACAP for AXIS OS 12.
- **Video:** pulls the camera's own HEVC tiers over loopback RTSP. Nothing is re-encoded.
- **Events:** subscribes to the camera's event stream (VAPIX) and maps a chosen
  Object Analytics scenario to the HomeKit motion sensor.
- **UI:** a settings page inside the Axis web interface: pairing QR, stream tiers,
  motion source, live status.

## Run it

On any machine on the same network as the camera and home hub:

```sh
go build -o lintel ./cmd/lintel
cp lintel.example.json lintel.json   # set camera address, account, setup code
./lintel -config lintel.json         # settings page on :8090
```

On the camera as an ACAP app:

```sh
sh acap/build.sh                     # -> build/Lintel_<version>_aarch64.eap
```

## Layout

| Package | What it does |
|---|---|
| `pkg/hapsrv` | HAP accessory server: write-response, timed writes, events, pairing |
| `pkg/hds` | HomeKit Data Stream: recordings and iOS 27 snapshots |
| `pkg/opack` | Apple's OPACK encoding used by HDS |
| `pkg/securevideo` | the iOS 27 camera services and recording management |
| `pkg/fmp4` | HEVC fragmented MP4 the home hub accepts (`hvc1`, `prft`) |
| `pkg/recorder` | GOP-aligned pre-buffer and clip streaming |
| `pkg/live` | multi-tier SRTP live view |
| `pkg/axis` | VAPIX: RTSP tiers, snapshots, events, Object Analytics |
| `pkg/acap` | on-camera glue: D-Bus service account, app parameters |
| `pkg/web` | the settings page |
| `cmd/lintel` | the app |
| `cmd/lintel-lab` | bench tools against a real camera |

## Target hardware

| | |
|---|---|
| Reference camera | AXIS P1468-LE (ARTPEC-8, aarch64, 1 GB RAM) |
| Firmware | AXIS OS 12 (LTS track) |
| Apple home hub | HomePod / Apple TV on 27.x |

Other ARTPEC-8 / ARTPEC-9 cameras with HEVC should work but are untested.

## Credits

Lintel stands on a lot of other people's work:

- [go2rtc](https://github.com/AlexxIT/go2rtc) by AlexxIT: HAP, RTSP and media plumbing.
- [go2rtc #2343](https://github.com/AlexxIT/go2rtc/pull/2343) by rursache: first Go
  implementation of the new Secure Video services.
- [HAP-NodeJS #1132](https://github.com/homebridge/HAP-NodeJS/pull/1132) by seydx: the first
  end-to-end-verified implementation, and the field notes that make this one possible.

## Disclaimer

Lintel is an independent project. It is not affiliated with, endorsed by, or certified by
Apple Inc. or Axis Communications AB. Apple, Apple Home and HomeKit are trademarks of
Apple Inc. AXIS and ACAP are trademarks of Axis Communications AB. Lintel is not a
certified "Works with Apple Home" accessory.
