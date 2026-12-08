# Lintel

[![ci](https://github.com/abugeja/lintel/actions/workflows/ci.yml/badge.svg)](https://github.com/abugeja/lintel/actions/workflows/ci.yml)

**Lintel turns an Axis network camera into a native Apple Home camera with 4K HomeKit Secure Video, running on the camera itself.**

A lintel is the beam over a doorway. Lintel is a single Go binary that runs on the camera as an
[ACAP](https://developer.axis.com/acap/) app, or on a PC pointed at the camera.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/dark.png">
  <img src="docs/screenshots/overview.png" width="800" alt="Lintel's settings page: the camera is paired with Apple Home, and the last motion event was saved to iCloud as a 13 second clip">
</picture>

## Contents

- [What it does](#what-it-does)
- [Features](#features)
- [How it works](#how-it-works)
  - [HomeKit Secure Video in one picture](#homekit-secure-video-in-one-picture)
  - [Where Lintel sits on an Axis camera](#where-lintel-sits-on-an-axis-camera)
  - [Adding the camera to Home](#adding-the-camera-to-home)
  - [A motion event, from camera to iCloud](#a-motion-event-from-camera-to-icloud)
  - [Live view: local and remote](#live-view-local-and-remote)
  - [The accessory](#the-accessory)
- [Install](#install)
- [Configuration](#configuration)
- [Settings page](#settings-page)
- [Performance](#performance)
- [Repository layout](#repository-layout)
- [Building and testing](#building-and-testing)
- [Status and limitations](#status-and-limitations)
- [Licence and credits](#licence-and-credits)

Per-folder documentation:
[cmd/lintel](cmd/lintel/README.md) ·
[cmd/lintel-lab](cmd/lintel-lab/README.md) ·
[acap](acap/README.md) ·
[docs](docs/README.md) ·
[pkg/acap](pkg/acap/README.md) ·
[pkg/axis](pkg/axis/README.md) ·
[pkg/cmaf](pkg/cmaf/README.md) ·
[pkg/fmp4](pkg/fmp4/README.md) ·
[pkg/hapsrv](pkg/hapsrv/README.md) ·
[pkg/hds](pkg/hds/README.md) ·
[pkg/live](pkg/live/README.md) ·
[pkg/opack](pkg/opack/README.md) ·
[pkg/recorder](pkg/recorder/README.md) ·
[pkg/securevideo](pkg/securevideo/README.md) ·
[pkg/sframe](pkg/sframe/README.md) ·
[pkg/sysstat](pkg/sysstat/README.md) ·
[pkg/web](pkg/web/README.md) ·
[pkg/webrtc](pkg/webrtc/README.md)

## What it does

iOS/tvOS 27 added a new camera protocol to Apple Home, described in Apple's *HomeKit Secure Video
Open Source Compatibility Guide* (Developer Preview, June 2026). It allows 4K HEVC, several
stream tiers per camera, and remote viewing over WebRTC with end-to-end encryption (SFrame).

Bridges such as Home Assistant, Scrypted and Homebridge run on a separate machine, pull the
camera's video and often transcode it. An Axis camera can already encode every tier the guide asks
for in hardware. Lintel asks the camera's encoder for those tiers over RTSP and passes the HEVC
through unchanged:

- recordings are 3840x2160 HEVC clips cut from the camera's own stream;
- live view sends the tier the viewer asks for, repacketised but not re-encoded;
- motion comes from the camera's AXIS Object Analytics scenarios;
- no extra box sits between the camera and the Apple home hub.

## Features

- **HomeKit Secure Video in 4K.** Clips are HEVC fragmented MP4 (`hvc1`, a `prft` box before every
  `moof`), delivered over HomeKit Data Stream (HDS) from a GOP-aligned pre-buffer held in RAM.
- **Three tiers encoded by the camera.** 3840x2160 and 1920x1080 at `FPS` (the capture rate by
  default), and 640x360 at 15 fps, all H.265. Identical requests share one encode, so a 4K live
  view rides on the always-on 4K recording stream.
- **The encoder's 4K budget is shared.** On the P1468-LE (4K at 25 fps capture), Lintel's 4K at
  25 fps plus an NVR's 4K at 25 fps is more than the encoder delivers, and the camera drops about a
  third of the NVR's frames (measured 18 fps of 25). Lintel at `FPS=15` leaves the NVR a clean 25.
- **Local live view** over SRTP, on whichever tier the viewer selects.
- **Remote viewing** over WebRTC through Apple's relay: a 1080p layer and a 640x360 layer, each
  protected with SFrame (RFC 9605).
- **Motion from Object Analytics.** Pick which scenarios are reported to Apple Home on the settings page;
  the basic motion alarm is used when the camera has no scenarios.
- **Snapshots** over HDS (the iOS 27 path) and over HAP `/resource`.
- **Camera microphone** (optional): Opus encoded by the camera, forwarded to local and remote viewers.
- **Settings page** laid out like the camera's own web interface (same font, colours and controls): pairing QR and code, "Add to Apple Home" link,
  what happened to the last motion event (saved to iCloud, skipped, failed), recent events,
  preview, hub and stream status, motion trigger picker, CPU and memory, removing it from Home.
- **Pairing that recovers.** A pairing that iOS never uses is dropped after 3 minutes or replaced by
  the next attempt, so a failed add in the Home app needs no manual reset. The HAP port is kept
  across restarts so hubs reconnect to the address they already know.
- **No C SDK.** Credentials come over D-Bus and parameters through `param.cgi`, from pure Go.

## How it works

### HomeKit Secure Video in one picture

HomeKit Secure Video (HKSV) splits the work three ways. The **camera** keeps a few seconds of video
buffered and streams it out when something moves. The **home hub** (a HomePod or Apple TV) watches
that video on the local network and decides what is worth keeping: a person, an animal, a vehicle, a
package. **iCloud** stores the clips, end-to-end encrypted with keys that are created in your home
and never shared with Apple; the Home app on your devices fetches and decrypts them.

```mermaid
flowchart LR
    subgraph HOME["Your home network"]
        CAM["Camera<br/>4K buffer, motion sensor"]
        HUB["Home hub<br/>HomePod / Apple TV<br/>on-device analysis"]
        PHONE["iPhone, iPad, Mac<br/>Home app"]
    end
    ICLOUD[("iCloud<br/>encrypted clips")]
    RELAY["Apple relay"]
    AWAY["iPhone away"]

    CAM -->|"1 motion event (HAP)"| HUB
    HUB -->|"2 pull the video (HDS)"| CAM
    HUB -->|"3 verdict per fragment:<br/>record or not"| CAM
    CAM -->|"4 sealed clip,<br/>CMAF over HTTPS"| ICLOUD
    ICLOUD -->|"5 timeline"| PHONE
    ICLOUD --> AWAY
    CAM -->|"live view, SRTP"| PHONE
    CAM -->|"live view, WebRTC + SFrame"| RELAY --> AWAY
```

iOS 27 changed one part of this. Before, the camera handed the clip to the hub and the hub uploaded
it, capped at 1080p. Now the hub only judges the video and the camera uploads the clip to iCloud
itself, sealed with a Camera Key the hub gave it, which is what lets clips be 4K. Apple publishes
the new services in its *HKSV Open Source Compatibility Guide* (Developer Preview); Lintel implements
the accessory side of it.

### Where Lintel sits on an Axis camera

Lintel is an ACAP app: a Go binary in the camera's app sandbox. It never touches pixels. The
camera's hardware encoder produces every stream, its analytics produce every motion event, and
Lintel speaks HomeKit on the camera's behalf.

```mermaid
flowchart LR
    subgraph CAM["Axis camera (ARTPEC-8)"]
        ENC["Hardware encoder<br/>HEVC 4K, 1080p, 640x360<br/>Opus microphone"]
        AN["AXIS Object Analytics scenarios<br/>AXIS Video Motion Detection"]
        WEBSRV["Axis web server<br/>VAPIX, RTSP, events,<br/>reverse proxy"]
        subgraph LINTEL["Lintel (ACAP app)"]
            AXIS["pkg/axis<br/>RTSP, events, snapshots"]
            REC["pkg/recorder<br/>pre-buffer"]
            FMP4["pkg/fmp4<br/>hvc1 fragments"]
            HDS["pkg/hds<br/>HomeKit Data Stream"]
            CMAF["pkg/cmaf<br/>seal and upload clips"]
            LIVE["pkg/live<br/>SRTP"]
            RTC["pkg/webrtc + pkg/sframe"]
            SV["pkg/securevideo<br/>accessory, provisioning"]
            HAP["pkg/hapsrv<br/>HAP server, mDNS"]
            WEB["pkg/web<br/>settings page"]
        end
        ENC --> WEBSRV
        AN --> WEBSRV
        WEBSRV --> AXIS
        WEBSRV -->|"/local/lintel/ui"| WEB
    end

    HUB["Home hub"]
    LAN["Home app on the LAN"]
    RELAY["Apple relay"]
    ICLOUD[("iCloud")]

    AXIS -->|"4K access units"| REC
    REC --> FMP4
    FMP4 --> HDS
    FMP4 -.->|"same fragments"| CMAF
    AXIS -->|"motion events"| SV
    AXIS -->|"tier per viewer"| LIVE
    AXIS -->|"1080p + 640x360"| RTC
    SV --- HAP
    HAP <-->|"HAP: pairing, characteristics, events"| HUB
    HDS -->|"video for analysis, snapshots"| HUB
    CMAF -->|"HTTP/2, mutual TLS"| ICLOUD
    LIVE -->|"SRTP"| LAN
    RTC -->|"WebRTC, SFrame"| RELAY
```

`cmd/lintel` wires the packages together: it keeps the 4K tier streaming into the pre-buffer, maps
camera events to the HomeKit motion sensor, hands the hub's upload commands to the uploader and
serves the settings page. On the camera it reads its settings from the ACAP parameters; on a PC
from a JSON file.

### Adding the camera to Home

Pairing is classic HAP. What is new is the provisioning that follows: the hub gives the camera
everything it needs to upload to iCloud on its own.

```mermaid
sequenceDiagram
    autonumber
    participant P as iPhone (Home app)
    participant H as Home hub
    participant L as Lintel

    P->>L: pair-setup with the setup code
    Note over L: pairing stored as pending
    P->>L: pair-verify, GET /accessories, PUT characteristics
    Note over L: first successful write confirms the pairing.<br/>Unconfirmed pairings are dropped after 3 minutes.
    P->>L: add pairing for the home hub
    H->>L: pair-verify, subscribe to events
    L-)H: certificate status: Needs Update
    H->>L: nonce (8081)
    L-->>H: CSR for a P-256 key made on the camera, signed nonce
    H->>L: client certificate and CA (8082)
    H->>L: Camera Key and key number (8051)
    H->>L: publishing point: iCloud URL and CAs (8016)
    Note over L: credentials saved in the state directory
    H->>L: SetupDataStreamTransport
    L-->>H: HDS port and key salt
```

### A motion event, from camera to iCloud

```mermaid
sequenceDiagram
    autonumber
    participant C as Axis analytics
    participant L as Lintel
    participant H as Home hub
    participant I as iCloud

    C-)L: scenario or VMD profile active (VAPIX events)
    L-)H: Motion Detected = true
    H->>L: HDS dataSend/open ipcamera.recording
    L->>H: init segment (ftyp, moov, hvc1)
    loop pre-buffer first, then live, 4 s fragments
        L->>H: prft, moof, mdat
        H->>L: verdict for that fragment: record or not (8017)
    end
    C-)L: inactive
    L-)H: Motion Detected = false
    H->>L: upload command: clip ID, start and stop times (8013)
    Note over L: pick the fragments in that window,<br/>seal each with AES-256-GCM under a key<br/>derived from the Camera Key
    L->>I: PUT session_N/index.m3u8, high/high.init, high/segment_*.m4s
    L->>I: PUT closing playlist (#EXT-X-ENDLIST)
    Note over I: the clip appears in the Home timeline
```

Motion is also cleared after `motion_hold_seconds` (default 60) if the camera never reports the end.

### Live view: local and remote

```mermaid
flowchart LR
    subgraph CAM["Axis camera"]
        T1["4K tier"]
        T2["1080p tier"]
        T3["640x360 tier"]
        LIVE["pkg/live"]
        RTC["pkg/webrtc"]
    end

    T1 -->|"if selected"| LIVE
    T2 -->|"if selected"| LIVE
    T3 -->|"if selected"| LIVE
    LIVE -->|"SRTP, AES_CM_128_HMAC_SHA1_80"| LOCAL["Viewer on the home network"]

    T2 -->|"layer rid 2"| RTC
    T3 -->|"layer rid 3"| RTC
    HUB["Home hub"] -.->|"HAP: solicit offer, answer, SFrame keys"| RTC
    RTC -->|"WebRTC, both layers, SFrame per frame"| RELAY["Apple relay"]
    RELAY -->|"one layer per viewer"| REMOTE["Viewer away from home"]
```

- **Local:** the controller writes Setup Endpoints and then RTP Streaming Control with the tier it
  wants. Lintel opens that tier on the camera for the session and forwards the HEVC over SRTP.
  A 4K view uses the same camera stream as the pre-buffer, so it costs the encoder nothing. IPv4 only.
- **Remote:** the hub solicits an offer. Lintel answers with an SDP offer (one send-only m-line per
  layer, each with a single simulcast rid) and its SFrame key. After ICE and DTLS connect, every
  access unit is SFrame-encrypted and sent with the generic SFrame RTP packetisation, on one RTP
  clock across layers and with no header extensions. The relay forwards the 640x360 layer on slow
  links. HEVC only, UDP over IPv4.

### The accessory

One HAP accessory (category 17, camera) in the new form: no classic Camera RTP Stream Management
(`110`) and none of the classic recording-configuration characteristics. Mixing the two makes Home
show "No Response".

| Type | Service | Role in Lintel |
|---|---|---|
| `3E` | Accessory Information | name, model, serial, firmware |
| `A2` | Protocol Information | HAP version |
| `8010` | camera capabilities | sensor and supported tiers |
| `8032` | camera-wide switches | Camera Active, Streaming Enabled |
| `8031` | RTP stream management | local live view (Setup Endpoints, Streaming Control) |
| `8033` | WebRTC stream management | remote viewing |
| `8080` | client certificate management | CSR, certificate, certificate status |
| `8050` | Camera Key management | the key clips are sealed with |
| `8000` | buffer management | hub verdicts, upload commands, publishing point |
| `204` | Camera Recording Management | Active and Recording Audio Active, linked to `129` and `85` |
| `21A` | Camera Operating Mode | event and periodic snapshot switches |
| `129` | Data Stream Transport Management | HDS setup |
| `85` | Motion Sensor | driven by camera events |
| `112` | Microphone | mute and volume |

Switches, the hub's choices and the upload credentials are saved in the state directory. Details in
[pkg/securevideo](pkg/securevideo/README.md) and [pkg/cmaf](pkg/cmaf/README.md).

## Install

### On the camera (ACAP)

Tested on an AXIS P1468-LE (ARTPEC-8, aarch64) with AXIS OS 12.11. Other ARTPEC-8 and ARTPEC-9
cameras with HEVC should work but are untested.

1. Download `Lintel_<version>_aarch64_signed.eap` from the
   [latest release](https://github.com/abugeja/lintel/releases/latest). It is signed through
   Axis's ACAP signing service, so it installs without **Allow unsigned apps**. You can also build
   it yourself (needs Docker only): `sh acap/build.sh` writes an unsigned
   `build/Lintel_<version>_aarch64.eap`.
2. In the camera's web interface: **Apps**, **Add app**, upload the `.eap`, start it. For an
   unsigned build, turn on **Allow unsigned apps** first.
3. Set the app's parameters (below). With no **Pin**, Lintel generates a random setup code.
4. Open the app. The settings page shows the QR code and setup code; scan it in the Home app with
   **Add Accessory**. iOS warns that the accessory is uncertified; continue.

On the camera Lintel runs as the ACAP's dynamic (non-root) user, gets a VAPIX service account over
D-Bus, and keeps its HomeKit identity and pairings in `localdata`, which survives app upgrades.
More in [acap](acap/README.md).

### On a PC

Useful for development, or to try Lintel without installing anything on the camera. The PC must be
on the same network as the home hub and allow inbound TCP and mDNS (on Windows, allow `lintel.exe`
on private networks).

```sh
cp lintel.example.json lintel.json   # camera address, VAPIX account, setup code
./lintel -config lintel.json         # settings page on http://localhost:8090
```

Command-line flags: `-config <file>` (default `lintel.json`), `-acap` (on-camera mode),
`-debug` (log every HomeKit request), `-version`.

Stop a PC instance before pairing the camera instance of the same camera.

## Configuration

### ACAP parameters

Set in the app's settings in the Axis web interface (parameter group `root.Lintel`).

| Parameter | Default | Meaning |
|---|---|---|
| `Name` | `Front Camera` | Name shown in the Home app |
| `Pin` | empty | Setup code `123-45-678`. Empty: a random code is generated once and kept in `localdata/pin` |
| `MotionTopics` | empty | Comma-separated VAPIX event topics that drive motion. Empty: every Object Analytics scenario. Also written by the settings page's motion picker |
| `FPS` | `25` | Frame rate of the 4K and 1080p tiers, 10 to 30: the capture rate (`25` at 50 Hz, `30` at 60 Hz) or lower. Use `15` when an NVR also records 4K (see below) |
| `Audio` | `no` | `yes` forwards the camera microphone. Enable audio on the camera first |
| `Debug` | `no` | `yes` logs every HomeKit request |

Fixed on the camera: state in `localdata`, settings page on `127.0.0.1:8090` behind the reverse
proxy, VAPIX on `127.0.0.12` with Basic auth, media over RTSP over WebSocket, motion hold 60 s.

### JSON file (PC mode)

See [`lintel.example.json`](lintel.example.json).

| Field | Default | Meaning |
|---|---|---|
| `name` | `Lintel Camera` | Name shown in the Home app |
| `pin` | required | Setup code, 8 digits, e.g. `"314-15-926"` |
| `state_dir` | `state` | HomeKit identity, pairings, hub configuration |
| `hap_port` | `0` | HAP TCP port. `0` reuses the last port, or picks a free one |
| `web_addr` | empty | Settings page address, e.g. `"127.0.0.1:8090"`. Empty disables it. The page has no login of its own, so bind it to localhost or a trusted network |
| `web_hosts` | `[]` | Extra host names the page answers to (IP addresses, `localhost`, single-label and `.local` names always work; others are refused to stop DNS rebinding) |
| `camera.host` | required | Camera address |
| `camera.user`, `camera.password` | | VAPIX account |
| `camera.rtsp_hosts` | `[camera.host]` | Media hosts tried in order; `ws://host` tunnels RTSP over the camera's WebSocket endpoint |
| `camera.basic` | `false` | HTTP Basic instead of Digest |
| `camera.model` | `Axis camera` | Reported to HomeKit |
| `camera.serial` | `lintel` | Reported to HomeKit; also seeds the sensor UUID |
| `camera.firmware` | `1.0.0` | Reported to HomeKit |
| `motion_topics` | `[]` | VAPIX event topic filters. Empty: every Object Analytics scenario, or `tns1:VideoSource/MotionAlarm` when there are none |
| `motion_hold_seconds` | `60` | Clears motion if the camera never reports the end |
| `fps` | `25` | 10 to 30, as `FPS` above |
| `audio` | `false` | Forward the camera microphone |
| `debug` | `false` | Log every HomeKit request (same as `-debug`) |

An Object Analytics topic looks like
`tnsaxis:CameraApplicationPlatform/ObjectAnalytics/Device1Scenario3`. In PC mode a motion choice
made on the settings page is saved to `<state_dir>/motion_topics.json` and overrides the file.

### Stream tiers

| Tier | Camera request | Advertised to HomeKit |
|---|---|---|
| High | 3840x2160, capture fps, 2 s GOP, cap 5000 kbps | 30 fps, 4500 avg / 5000 peak kbps |
| Medium | 1920x1080, capture fps, 2 s GOP, cap 1800 kbps | 30 fps, 1700 / 1800 kbps |
| Low | 640x360, 15 fps, 2 s GOP, cap 190 kbps | 15 fps, 180 / 190 kbps |

Advertised rates follow Apple's guide; iOS reads the real rate from the stream. The camera uses
maximum-bitrate mode (`videobitratemode=mbr`) and a fixed GOP. Tiers are not configurable.

## Settings page

Served by Lintel on `web_addr`. On the camera, the app's **Open** button goes to
`/local/lintel/ui/` through the Axis reverse proxy, which requires a camera admin login; Lintel
itself listens only on `127.0.0.1`, where other apps installed on the camera could also reach it.
On a PC nothing authenticates the page: keep `web_addr` on localhost or a trusted network.

It looks like the camera's own web interface (AXIS OS): the same font (Segoe UI, or the system
font on a Mac), Axis's colours, a side menu with four pages, and Status-page style cards. On a
phone the menu becomes a row under the top bar.

- **Overview:** three cards and a preview refreshed every 10 seconds.
  - **Apple Home:** before pairing, three steps, the QR code, the setup code (with Copy) and, on
    Apple devices, an **Add to Apple Home** link (the `X-HM://` setup URI). Once paired, the code
    folds into **Show setup code**.
  - **Last motion** (once paired): what Apple Home did with the latest event: a clip saved to
    iCloud (with its length), skipped by the Home app's Recording Options, failed (with the
    reason), or not recorded because no home hub was connected.
  - **Right now:** home hub, camera stream, viewers at home and away, audio.
- **Motion:** a switch for each scenario reported to Apple Home ("All scenarios", or individual
  Object Analytics scenarios and Video Motion Detection profiles), and the last 10 motion events
  with their outcomes.
- **Video:** the stream tiers as the camera encodes them (read-only).
- **System:** **Remove from Apple Home**; camera and Lintel CPU and memory, uptime, version.

| Before pairing | Motion | On a phone |
|---|---|---|
| <img src="docs/screenshots/pairing.png" width="320" alt="Before pairing: three steps for the Home app, the QR code and the setup code with a Copy button"> | <img src="docs/screenshots/motion.png" width="320" alt="Motion page: switches for the scenarios reported to Apple Home, and recent motion events with what Apple Home did with each"> | <img src="docs/screenshots/mobile.png" width="150" alt="The Overview page on a phone"> |

| Video | System |
|---|---|
| <img src="docs/screenshots/video.png" width="400" alt="Video page: the stream tiers the camera encodes"> | <img src="docs/screenshots/system.png" width="400" alt="System page: remove from Apple Home, camera and Lintel CPU and memory"> |

Screenshots use a made-up setup code and a placeholder in place of the camera picture.

Pairing is guarded the HomeKit way: one pair-setup at a time, a growing delay after 10 wrong setup
codes, and none at all after 100 until Lintel restarts or pairing is reset.

Light and dark themes follow the system. The JSON API behind it is in [pkg/web](pkg/web/README.md).

## Performance

Measured on an AXIS P1468-LE (4 cores) with the camera's existing load running.

| | Camera CPU | Camera memory available | Lintel RSS |
|---|---|---|---|
| Without Lintel | 25.4 % | 510 MB | |
| Lintel idle (pre-buffer running) | 32.6 % | 483 MB | 38 MB |
| Recording 4K + 1080p live view | 35.5 % | 465 MB | 55 MB |

Lintel's own process stays under 1 % CPU. Most of the added cost is the camera encoding the
always-on 4K stream that feeds the pre-buffer. CPU is a share of all four cores. The settings page
shows the same figures, and Lintel logs raw `/proc` counters at start and stop
(`sysstat start:` / `sysstat stop:`) so the camera's load without Lintel can be measured.

## Repository layout

```
.
├── cmd/
│   ├── lintel/          the app: config, wiring, motion loop, settings page backend
│   └── lintel-lab/      bench tools against a real camera: capture, events, simulated hub
├── pkg/
│   ├── acap/            on-camera glue: D-Bus service account, param.cgi, device info
│   ├── axis/            VAPIX: RTSP tiers (also over WebSocket), snapshots, events, AOA scenarios, VMD profiles
│   ├── cmaf/            seal clips and upload them to iCloud (HLS over CMAF, HTTP/2, mutual TLS)
│   ├── fmp4/            HEVC fragmented MP4 writer (hvc1, prft)
│   ├── hapsrv/          HAP accessory server, pairing, mDNS
│   ├── hds/             HomeKit Data Stream: dataSend recordings and snapshots
│   ├── live/            multi-tier SRTP live view
│   ├── opack/           Apple's OPACK encoding (HDS messages)
│   ├── recorder/        GOP pre-buffer and clip streaming
│   ├── securevideo/     the iOS 27 camera services and recording management
│   ├── sframe/          SFrame (RFC 9605) as Apple Home uses it
│   ├── sysstat/         CPU and memory from /proc
│   ├── web/             settings page and its JSON API
│   └── webrtc/          remote viewing through Apple's relay
├── acap/                ACAP manifest, Dockerfile, build script
├── docs/                roadmap, testing guide, lab notes
├── lab/                 tier_probe.sh (concurrent tier test with ffmpeg)
├── .github/workflows/   CI, and releases on a version tag
└── lintel.example.json  PC-mode settings template
```

## Building and testing

No local Go install is needed; everything runs in `golang:1-bookworm`. From the repository root:

```sh
# tests (the race detector needs cgo, which the image has)
docker run --rm -v "$PWD":/src -w /src golang:1-bookworm go test -race ./...

# vet and staticcheck
docker run --rm -v "$PWD":/src -w /src golang:1-bookworm \
  sh -c 'go vet ./... && go run honnef.co/go/tools/cmd/staticcheck@latest ./...'

# binaries
docker run --rm -v "$PWD":/src -w /src -e CGO_ENABLED=0 -e GOOS=windows golang:1-bookworm \
  go build -o lintel.exe ./cmd/lintel
docker run --rm -v "$PWD":/src -w /src -e CGO_ENABLED=0 -e GOARCH=arm64 golang:1-bookworm \
  go build -o lintel-arm64 ./cmd/lintel

# ACAP package
sh acap/build.sh
```

CI ([`.github/workflows/ci.yml`](.github/workflows/ci.yml)) runs on every push and pull request:
`gofmt`, `go vet`, staticcheck, `go test -race`, cross-builds for linux/arm64, linux/amd64 and
windows/amd64, then builds the `.eap` and uploads it as an artifact.

Notable tests: `pkg/securevideo/e2e_test.go` pairs with the accessory and drives it like a home hub;
`pkg/opack` has a fuzz target. Against a real camera, `lintel-lab hub` does the same over the
network; see [cmd/lintel-lab](cmd/lintel-lab/README.md) and the [testing guide](docs/TESTING.md).

## Status and limitations

Version 1. On the reference camera (AXIS P1468-LE, AXIS OS 12) with iOS 27, the
Home app pairs it, shows live view at home and away through Apple's relay, and records motion
events as 4K clips uploaded to iCloud ([lab notes](docs/lab/2026-12-07-on-camera.md)).

- **Uncertified accessory.** iOS shows an uncertified-accessory warning when adding it. Lintel is
  not a certified "Works with Apple Home" product.
- **No talkback.** Lintel acknowledges the talkback keys but does not play viewer audio. It would
  need a camera with an audio output; the P1468-LE has none, and Axis cameras decode G.711/G.726,
  not Opus.
- **Clips are video only.** A recording audio configuration is advertised but clips carry no audio track.
- **IPv4 only** for live view and WebRTC.
- **Self-built packages are unsigned.** Only the release's `_signed.eap` is signed; AXIS OS 13 will
  only accept signed ACAPs.
- **Shared 4K encoder.** An NVR recording its own 4K stream competes with Lintel's; set `FPS` to 15
  (see [Configuration](#configuration)).
- **Developer Preview protocol.** The services follow Apple's Developer Preview guide and may change.

See the [roadmap](docs/ROADMAP.md).

## Licence and credits

MIT, see [LICENSE](LICENSE).

Lintel builds on other people's work:

- [go2rtc](https://github.com/AlexxIT/go2rtc) by AlexxIT: HAP pairing and session crypto, HDS frame
  encryption, mDNS, RTSP, SRTP and RTP helpers.
- [pion/webrtc](https://github.com/pion/webrtc) and the pion libraries: WebRTC, SDP, RTP, SRTP.
- [go2rtc #2343](https://github.com/AlexxIT/go2rtc/pull/2343) by rursache: the first Go
  implementation of the new Secure Video services.
- [HAP-NodeJS #1132](https://github.com/homebridge/HAP-NodeJS/pull/1132) by seydx: the first
  end-to-end verified implementation, and the field notes behind `hvc1`, `prft` and the per-SSRC
  SFrame salt.
- camera.ui's HomeKit plugin (MIT): SFrame and WebRTC behaviour.
- HAP-NodeJS and pyatv: the OPACK format. Supereg's
  [secure-video-specification](https://github.com/Supereg/secure-video-specification): the HDS message layer.
- [godbus/dbus](https://github.com/godbus/dbus), [gorilla/websocket](https://github.com/gorilla/websocket),
  [skip2/go-qrcode](https://github.com/skip2/go-qrcode).

Lintel is an independent project, not affiliated with, endorsed by, or certified by Apple Inc. or
Axis Communications AB. Apple, Apple Home and HomeKit are trademarks of Apple Inc. AXIS and ACAP
are trademarks of Axis Communications AB.
