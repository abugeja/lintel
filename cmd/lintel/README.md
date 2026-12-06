# cmd/lintel

The Lintel application. Part of [Lintel](../../README.md).

```sh
lintel -config lintel.json      # PC mode, settings from a JSON file
lintel -acap                    # on the camera, settings from the ACAP parameters
lintel -debug                   # log every HomeKit request
lintel -version
```

## Files

- `main.go`: builds the pieces and runs them until SIGINT/SIGTERM.
- `config.go`: `Config` (the JSON file), `acapConfig` (on-camera settings), defaults and validation.

## What `run` starts

| Goroutine | Does |
|---|---|
| `hds` | HomeKit Data Stream listener (`pkg/hds`) |
| `hap` | HAP server and mDNS (`pkg/hapsrv`) |
| `prebuffer` | streams the 4K tier into `pkg/recorder`, reconnecting with backoff from 1 s up to 30 s |
| `motion` | lists Object Analytics scenarios, subscribes to the chosen event topics, drives the motion sensor |
| `sysstat` | samples `/proc` every 5 s for the settings page; logs raw counters at start and stop |
| `web` | settings page (`pkg/web`), when `web_addr` is set |

The `app` type implements `web.Backend` (`Status`, `ResetPairing`, `Snapshot`, `SetMotionTopics`).

## Fixed choices in `run`

- Camera tiers: 3840x2160 and 1920x1080 at `fps` with a 2 s GOP (caps 5000 and 1800 kbps),
  640x360 at 15 fps (cap 190 kbps). HomeKit is told 30/30/15 fps, as Apple's guide lists.
- Recorder keeps 12 s of the 4K tier; the accessory advertises an 8 s pre-buffer and 4 s fragments.
- Remote viewing layers: rid `1` = 1080p tier, rid `2` = 640x360 tier.
- Video payload type 99, audio 110 (Opus, 16 kHz, 24 kbps, mono, 20 ms).
- Snapshots: 1920x1080 for HDS, 640x360 for the settings page preview.

## Motion

Topics come from `motion_topics` / the `MotionTopics` parameter. Empty means every Object Analytics
scenario; with no scenarios, `tns1:VideoSource/MotionAlarm`. Motion is on while any watched topic
is active, and is cleared after `motion_hold_seconds` if the camera never sends the end. A choice
made on the settings page cancels the subscription and starts a new one; on the camera it is
written back to the `MotionTopics` parameter, on a PC to `<state_dir>/motion_topics.json`.

## On the camera (`-acap`)

`acapConfig` gets a VAPIX service account over D-Bus, reads `root.lintel` or `root.Lintel`
(the group follows the app name; both spellings are tried), and reads model, serial and firmware
from `basicdeviceinfo.cgi`. It then sets: VAPIX host `127.0.0.12` with Basic auth, media hosts
`ws://127.0.0.12`, `127.0.0.12`, `127.0.0.1` in that order, state in `localdata`, settings page on
`127.0.0.1:8090`. An empty `Pin` gets a random code, stored in `localdata/pin`; trivial codes such
as `12345678` are never generated.

The version is set at build time with `-ldflags "-X main.version=..."` (see `acap/Dockerfile`).
