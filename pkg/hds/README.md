# pkg/hds

The accessory side of HomeKit Data Stream (HDS): the Data Stream Transport Management service
(`129`), the TCP listener, the `control/hello` handshake, and the `dataSend` protocol that carries
Secure Video recordings and iOS 27 snapshots. Part of [Lintel](../../README.md).

Frame encryption comes from go2rtc's `pkg/hap/hds`. Messages are [OPACK](../opack/README.md); the
message layer follows HAP-NodeJS and Supereg's secure-video-specification.

| Entry point | Does |
|---|---|
| `Server` | `Service()` builds the HAP service, `Listen(ctx)` serves on a free TCP port, `OnOpen` receives open requests |
| `OpenRequest` | a controller's `dataSend/open`: `Type` (`ipcamera.recording` or `ipcamera.snapshot`), `Reason`; answer with `Accept()` or `Reject(reason)` promptly |
| `SendStream` | `WriteInit`, `WriteFragment(b, last)`, `WriteImage(jpeg)`, `Close(reason)`, `Done()`, `Reason()` |
| `Conn` | one HDS connection: `Owner()` (the HAP session that set it up), `SendEvent`, `SendResponse` |
| `Reason*` | `dataSend` close reasons (normal, not allowed, busy, ..., invalid configuration) |

Flow: the controller writes SetupDataStreamTransport; the server derives keys from the HAP session's
shared secret and the controller's salt, and answers with its port and salt. The controller
connects; its first frame must be `control/hello`. Recordings then arrive as `dataSend/open`, and
the accessory sends the init segment and fragments as `dataSend/data` events.

Details:

- An incoming connection is matched to its HAP session by trial-decrypting the first frame with each
  prepared key, as HAP-NodeJS does.
- Data is sent in chunks of at most 256 KiB (`ChunkSize`).
- A stream whose controller never acknowledges the end is freed after 12 s.
- go2rtc pads the 8-byte HAP nonce to 12 bytes.
