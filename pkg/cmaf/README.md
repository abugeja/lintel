# pkg/cmaf

Uploads HomeKit Secure Video clips to iCloud the iOS 27 way: the camera itself sends each clip to
the publishing point a home hub provisioned, as encrypted HLS over CMAF, over HTTP/2 with mutual
TLS. Part of [Lintel](../../README.md). Fed by [pkg/hds](../hds/README.md); credentials come from
[pkg/securevideo](../securevideo/README.md).

The format follows HAP-NodeJS 2.4's HKSV3 protocol guide, checked against real hubs.

| Entry point | Does |
|---|---|
| `New(Config)` | an `Uploader`; `Config` supplies the credentials, the next session number and the User-Agent |
| `(*Uploader).Tap(id)` | a hook for `hds.SendStream.Tap`: keeps a copy of every fragment sent to the hub |
| `(*Uploader).StreamDone(id)` | the hub closed that recording stream |
| `(*Uploader).Start` / `Stop` | the hub's upload command (8013): start and stop times as NTP, matched to fragments by their `prft` |
| `ContentKey(cameraKey)` | HKDF-SHA256 of the Camera Key, info `HomeKit 1.0 CMAF Content` |
| `KeyID(n)` | the key id named in playlists, `hksv3:<kid>.key` |
| `Seal` / `Open` | IV (16 bytes), AES-256-GCM ciphertext, tag |
| `SealTimestamp` | the sealed `com.apple.encrypted-datetime.timestamp` playlist tag |
| `HTTPClient(Credentials)` | mutual TLS with the camera's certificate; trusts system roots plus the hub's CAs |

A clip is a folder `session_N/` (N never resets) holding `index.m3u8`, `high/index.m3u8`,
`high/high.init` and `high/segment_1001.m4s` onwards. Segments go up as the hub's verdicts arrive; a
closing media playlist with `#EXT-X-ENDLIST` finishes the clip. Fragments not claimed by an upload
are dropped after 20 seconds.

`cmaf_test.go` runs a full clip against an HTTP/2 TLS server and decrypts what it receives.
