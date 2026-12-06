# pkg/webrtc

Apple Home remote viewing: WebRTC through Apple's relay, HEVC from the camera, end-to-end encrypted
with [SFrame](../sframe/README.md). Built on pion/webrtc. Part of [Lintel](../../README.md).

`Server` implements `securevideo.WebRTCDelegate`:

| Method | Does |
|---|---|
| `New(src, Options)` | `Options.Layers` (largest first) and `Options.Audio` |
| `SolicitOffer(id, useSFrame)` | creates the peer connection, one send-only video m-line per layer plus audio, and returns the SDP offer and SFrame sender key |
| `ProvideAnswer(id, sdp, candidates)` | applies the hub's answer and ICE candidates |
| `Reoffer(id, sdp, ...)` | renegotiation |
| `UpdateSession(id, keys, ...)` | talkback keys; acknowledged and ignored, as Lintel does not play talkback |
| `End(id)` | closes a session |
| `Active()`, `OnSessions(fn)` | connected session count (settings page and Active Sessions characteristic) |

Flow (Apple's guide, section 5): the hub solicits an offer, Lintel answers with an SDP offer and its
SFrame key, the hub provides an answer, ICE and DTLS connect, then each access unit is SFrame-protected
and sent with the generic SFrame RTP packetisation (payloads up to 1200 bytes).

Lintel offers two layers, both encoded by the camera: rid `1` = 1920x1080 (1800 kbps) and rid `2` =
640x360 at 15 fps (190 kbps). Each layer is its own m-line with a single simulcast rid, so the relay
can forward the small layer on slow links.

Details:

- H.265 only (payload type 99, `level-id=153`), Opus audio on payload type 110. HAP-NodeJS #1132
  found Apple's H.264 receive path fails on this route.
- Video uses suite `AES256CTRHMACSHA512_80`, audio `AES256CTRHMACSHA512_32`; each stream's key is
  derived from its SSRC.
- **pion does not stamp the MID and RID header extensions for single-rid senders**, which the relay
  needs to map SSRCs to layers, so Lintel writes them itself.
- RTP timestamps keep increasing across camera reconnects.
- At most 6 sessions (the guide's minimum). An offer that never connects is closed after 60 s.
- UDP over IPv4 only. ICE gathering waits at most 3 s.
