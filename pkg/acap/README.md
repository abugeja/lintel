# pkg/acap

On-camera glue for running as an ACAP app, in pure Go (no ACAP C SDK). Part of [Lintel](../../README.md).

| Entry point | Does |
|---|---|
| `Credentials(ctx, user)` | asks `com.axis.HTTPConf1` on the system D-Bus (`VAPIXServiceAccounts1.GetCredentials`) for a VAPIX service account |
| `Params(ctx, app, user, pass)` | reads `root.<app>.*` through `param.cgi`, keys without the prefix |
| `SetParam(ctx, app, user, pass, name, value)` | updates one parameter through `param.cgi` |
| `Info(ctx, user, pass)` | model, serial and firmware from `basicdeviceinfo.cgi` (`DeviceInfo`) |
| `VAPIXHost` | `127.0.0.12`, the only host the service account is valid on |

Used by `acapConfig` in [cmd/lintel](../../cmd/lintel/README.md).

Gotchas, from Axis' ACAP 12 documentation and the device:

- service-account credentials have admin access, are valid only on `127.0.0.12`, do not survive a
  reboot and must never be written to disk; Lintel fetches them at every start;
- requests to `127.0.0.12` use HTTP Basic (Digest gets an HTML 401 page);
- the parameter group follows the app name; on the P1468-LE it is `root.Lintel`.
