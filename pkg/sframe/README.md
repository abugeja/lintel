# pkg/sframe

The parts of SFrame (RFC 9605) that Apple Home uses for end-to-end encrypted remote viewing. Part of
[Lintel](../../README.md). Used by [pkg/webrtc](../webrtc/README.md).

Ported from camera.ui's HomeKit plugin, which matches what iOS 27 sends and accepts; HAP-NodeJS
#1132 documents the per-SSRC salt.

| Entry point | Does |
|---|---|
| `Suite` | `AES256CTRHMACSHA512_80` (video), `AES256CTRHMACSHA512_32` (audio); `0x0007` (tag 8) is also known |
| `NewSenderKey()` | random 32-byte base key |
| `StreamBaseKey(key, ssrc)` | per-RTP-stream base key: HKDF-SHA512 with the SSRC (big-endian) as salt |
| `Derive(base, kid, suite)` | key and salt per RFC 9605 section 4.4.2 (`Keys`) |
| `(*Keys).Seal` / `Open` | header, AES-CTR ciphertext, truncated HMAC-SHA512 tag |
| `NewSender(base, kid, ssrc, suite)`, `(*Sender).Protect` | protects successive frames of one stream with an increasing counter |
| `Header`, `ParseHeader` | SFrame header encoding for KID and counter |
| `Packetize`, `Depacketizer` | generic SFrame RTP packetisation: a one-byte start/end descriptor per payload |

Each RTP stream (each simulcast layer and the audio) gets its own derived key because the SSRC is
the HKDF salt. Lintel sends with KID `0x100`.
