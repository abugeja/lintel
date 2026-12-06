# pkg/live

Local live view: each controller session gets the HEVC tier it asks for, encoded by the camera and
forwarded over SRTP without re-encoding. Part of [Lintel](../../README.md).

`Server` implements `securevideo.LiveDelegate`:

| Method | Does |
|---|---|
| `New(src, tiers, payloadType)` | `tiers` maps the tier ids advertised to HomeKit to camera `axis.Tier`s |
| `Prepare(sess, req)` | answers Setup Endpoints: local IPv4 address of the HAP session, one UDP port, fresh SRTP keys and SSRCs |
| `Start(control)` | starts (or restarts on a new tier) streaming the requested tier to the session |
| `Stop(id)` | ends a session; also called when the HAP session closes |
| `Active()` | number of running sessions (settings page) |

Details:

- Each session opens its own RTSP stream of the chosen tier on the camera, packetised with go2rtc's
  H.265 RTP payloader at MTU 1378.
- SRTP suite AES_CM_128_HMAC_SHA1_80, RTCP every 500 ms. Video and audio share one UDP port.
- With `Audio` set and audio requested, the camera's Opus is sent with payload type 110 on the
  48 kHz RTP clock, as Apple's guide requires whatever the capture rate.
- IPv4 only; an IPv6 request is refused.
- A dropped camera stream is retried every second while the session lasts.
