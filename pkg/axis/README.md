# pkg/axis

Talks to an Axis camera over VAPIX: HEVC tiers over RTSP, JPEG snapshots, the microphone, the event
stream and AXIS Object Analytics scenarios. Part of [Lintel](../../README.md).

| Entry point | Does |
|---|---|
| `Camera` | one device: `Host`, `User`, `Password`, optional `RTSPHosts`, `Basic` |
| `Tier` | one HEVC encoding request: size, fps, max bitrate, GOP |
| `(*Camera).Stream(ctx, tier, fn)` | plays a tier and calls `fn` with each `AccessUnit` (AVCC, 90 kHz PTS, receive time, SDP parameter sets) |
| `(*Camera).StreamAudio(ctx, fn)` | plays the microphone as Opus (16 kHz, 24 kbps, encoded by the camera) |
| `(*Camera).Snapshot(ctx, w, h)` | JPEG from `/axis-cgi/jpg/image.cgi` |
| `(*Camera).Events(ctx, topics, fn)` | subscribes over `ws://<host>/vapix/ws-data-stream?sources=events`; reconnects until `ctx` ends |
| `(*Camera).Scenarios(ctx)` | lists AOA scenarios from `/local/objectanalytics/control.cgi`; `Scenario.Topic()` gives the event topic |

Each tier is an `/axis-media/media.amp` request with `videocodec=h265`, `resolution`, `fps`,
`videokeyframeinterval`, `videozgopmode=fixed`, `videomaxbitrate`, `videobitratemode=mbr` and
`audio=0`. The camera encodes every request separately in hardware.

Gotchas:

- **RTSP over WebSocket.** An `RTSPHosts` entry `ws://host` tunnels RTSP through the camera's
  `/rtsp-over-websocket` endpoint. On the camera this is the only media path that accepts the
  service account. Hosts are tried in order and the first that works is kept.
- **Basic auth on `127.0.0.12`.** Set `Basic` for the on-camera service account; otherwise Digest is used.
- **go2rtc's H.265 depayloader reuses its frame buffer**, so `Stream` copies every access unit.
  Without the copy, frames held in the pre-buffer are overwritten.
- If the WebSocket upgrade is refused with Digest auth, `Events` retries with a token from `wssession.cgi`.
- `Event.Known` is false when a notification carried no recognisable active/inactive state.
- `Debug` (package variable) receives diagnostic messages such as the SDP fmtp line.
