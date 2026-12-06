# pkg/securevideo

The camera services from Apple's *HomeKit Secure Video Open Source Compatibility Guide* (Developer
Preview, June 2026), the "secure video" path of iOS/tvOS 27, together with the classic recording
management that still carries recordings over HDS. This package builds the accessory database.
Part of [Lintel](../../README.md).

Wire layouts follow the guide and HAP-NodeJS #1132; behaviour follows camera.ui's HomeKit plugin.

| Entry point | Does |
|---|---|
| `New(Config)` | builds the accessory; needs `HDS`, `Live` and `Recorder`; `WebRTC` and `Audio` optional |
| `(*Controller).Accessory()` | the `hapsrv.Accessory` to serve |
| `(*Controller).SetMotion(active)` | updates Motion Detected and Contributing Sensors (ignored while motion is disabled) |
| `LiveDelegate`, `RecordingDelegate`, `WebRTCDelegate` | implemented by `pkg/live`, `pkg/recorder`, `pkg/webrtc` |
| `VideoTier`, `AudioTier`, `Sensor`, `RecordingOptions` | what the accessory advertises |
| `Encode*` / `Decode*` | TLV8 codecs for tiers, capabilities, zones, Setup Endpoints, Streaming Control, recording configuration |
| `NameUUID(name)` | stable UUID from a name, as HAP-NodeJS's `uuid.generate` |

## Services

| Type | Service | Notes |
|---|---|---|
| `3E` | Accessory Information | |
| `A2` | Protocol Information | version `1.1.0`, published because HAP-NodeJS does |
| `8010` | camera capabilities | version `17.99`, sensor and tiers (`8011`) |
| `8032` | camera-wide switches | Camera Active (`21B`), Streaming Enabled (`8041`) |
| `8021` | motion zones | Active (`B0`), Camera Zones (`8022`), stored as written |
| `8031` | RTP stream management | tiers (`8043`), audio tiers (`8044`), Setup Endpoints (`118`), Streaming Control (`8045`); linked to `8033` and `129` |
| `8033` | WebRTC stream management | Solicit Offer (`8053`), Provide Answer (`8054`), Reoffer (`8058`), Update Session (`805C`), Streaming Control (`8056`), Active Sessions (`8057`); linked to `8031` and `129` |
| `204` | Camera Recording Management | Active (`B0`), Selected (`209`), Supported (`205`-`207`), Recording Audio Active (`226`); linked to `85` |
| `21A` | Camera Operating Mode | event and periodic snapshots, Camera Active |
| `129` | Data Stream Transport Management | from `pkg/hds` |
| `85` | Motion Sensor | Motion Detected, Contributing Sensors (`8086`), Motion Enabled (`8087`) |
| `112` | Microphone | present when `Config.Audio` is set (Lintel always sets it) |

## Gotchas

- **Never mix** the classic `CameraRTPStreamManagement` service with these services on one
  accessory; Home shows "No Response".
- **Recording configuration stays classic.** `204` advertises H.264 Main at levels 3.1/3.2/4.0 and
  720p/1080p; the hub selects one of those but accepts the camera's 4K HEVC in the clips.
- **TLV8 here is little-endian**, values over 255 bytes are split into fragments of the same type,
  and list entries are separated by an empty type-0 item (`00 00`).
- Recording opens are rejected with "not allowed" when Camera Active or Recording Active is off,
  "busy" while another recording runs, and "invalid configuration" before the hub has selected one.
  A recording that never finishes is closed after 15 s with "unexpected failure".
- HDS snapshot opens (`ipcamera.snapshot`) call `Config.Snapshot`.
- Switches, the selected configuration and zones are saved as JSON at `StatePath`
  (`securevideo.json`) and restored at start.
- Without a `WebRTCDelegate`, WebRTC writes return an error status.

`e2e_test.go` drives the accessory through `pkg/hapsrv` like a home hub: it checks the service
links and that every readable characteristic has a value, selects a recording configuration, sets
up HDS, checks a recording is refused until enabled and then receives one (init segment and fragments), pulls a snapshot over HDS, and watches motion
arrive as an event.
