# pkg/hapsrv

A HomeKit Accessory Protocol (HAP) accessory server for one accessory. Part of [Lintel](../../README.md).

Pair-setup, pair-verify, session encryption and the mDNS responder come from go2rtc's `pkg/hap` and
`pkg/mdns`. This package adds what the Secure Video services need and go2rtc's built-in handler
lacks: write-response (HTTP 207), timed writes (`/prepare`), per-connection event subscriptions,
and characteristic callbacks that see the calling session (HDS derives its keys from the session's
shared secret).

| Entry point | Does |
|---|---|
| `New(Config)`, `(*Server).Serve(ctx)` | prepare and run the server: TCP listener, mDNS, sessions |
| `Accessory`, `Service`, `Characteristic` | the accessory model; `OnRead` / `OnWrite` callbacks, `Set` notifies subscribers |
| `Session` | one encrypted controller connection: `SharedKey`, `LocalAddr`, `Put`/`Take`, `OnClose` |
| `StatusError` | return from a callback to send a HAP status code |
| `SetupURI`, `Paired`, `PairingPending`, `Sessions`, `ResetPairing`, `Port` | state for the settings page |

`Config.Snapshot` serves `/resource` image requests. `Config.Debug` logs each request named by
characteristic type, e.g. `8053 write r=true -> 207`.

## Pairing

- A pairing made by pair-setup is stored as **pending**. It is confirmed by the controller's first
  successful PUT or POST (a characteristic write or a pairings call); reading `/accessories` does
  not count.
- If iOS walks away (for example it refuses the accessory after pairing), the next pair-setup
  replaces the pending pairing, and it is dropped after `PendingTimeout` (default 3 minutes)
  anyway. Pending pairings left from before a restart get the same timer. Once a pairing is
  confirmed, further pair-setup attempts are refused.
- Add, remove and list pairings are supported. Removing a controller closes its sessions.

## State and discovery

- `State` (device id, ed25519 key, setup id, config number, pairings, port) is written atomically to
  `StatePath`. Losing it un-pairs the accessory.
- **Stable port.** With `Port` 0 the last port is reused, because hubs reconnect to the address they
  know before mDNS tells them a new one. If it is taken, a free port is picked.
- The config number `c#` is bumped when the accessory database's hash changes.
- **mDNS:** go2rtc's responder reads its entries without locking, so a TXT change starts a new
  responder. go2rtc also binds a socket per interface on `<ip>:5353` and never reads it; Lintel
  answers unicast queries there too, which otherwise pile up unanswered in the socket buffers.
- **Readable characteristics always have a value** in `/accessories`. iOS 27 reports "Accessory out
  of compliance" otherwise. Control points report an empty value, since their reads can have side
  effects.
