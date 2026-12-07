# pkg/web

Lintel's settings page and the JSON API behind it. Part of [Lintel](../../README.md).

The page (`static/`, embedded with `go:embed`) shows pairing state, QR code, setup code and an
"Add to Apple Home" link, a preview, stream and viewer status, the motion trigger picker, CPU and
memory, and a pairing reset. It polls `api/status` and refreshes the preview every 10 seconds.

| Entry point | Does |
|---|---|
| `Serve(ctx, addr, backend)` | listens on `addr` until `ctx` ends |
| `Handler(backend)` | the HTTP handler, for tests or embedding |
| `Backend` | implemented by `cmd/lintel`: `Status()`, `ResetPairing()`, `Snapshot()`, `SetMotionTopics(topics)` |
| `Status`, `Scenario`, `Tier`, `Event` | the JSON shape of `api/status`; `Event` is a motion event with the hub's verdict (`record`/`skip`) and the clip upload (`uploading`/`uploaded`/`failed`) |

## Routes

| Route | Does |
|---|---|
| `GET /` | the page and its assets |
| `GET api/status` | `Status` as JSON |
| `GET qr.png` | pairing QR code (512 px) for the `X-HM://` setup URI |
| `GET snapshot.jpg` | 640x360 preview from the camera |
| `POST api/reset-pairing` | removes every pairing; needs header `X-Lintel: 1` |
| `POST api/motion-topics` | body `{"topics": [...]}`; empty list means every Object Analytics scenario; needs `X-Lintel: 1` |

Gotchas:

- **The Axis reverse proxy keeps its prefix.** The camera forwards `/local/lintel/ui/...` with the
  prefix intact, so the handler strips `/local/lintel/ui`. All URLs in the page are relative, so the
  same page works on `http://localhost:8090/` and behind the proxy.
- The `X-Lintel` header requirement blocks cross-site form posts: another origin cannot set it.
- Every response carries `X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer` and a
  `Content-Security-Policy` limited to `'self'` (images also allow `data:`).
- There is no authentication of its own. On the camera the proxy allows admin users only; in PC mode
  bind `web_addr` to an address you trust.
