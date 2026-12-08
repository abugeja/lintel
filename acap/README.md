# acap

Packaging for running Lintel on an Axis camera as a native ACAP app. Part of [Lintel](../README.md).

| File | Purpose |
|---|---|
| `app/manifest.json` | ACAP manifest (schema 1.8.0): app name `lintel`, version, `-acap` run option, parameters, reverse proxy, D-Bus permission |
| `app/html/index.html` | the app's settings link; redirects to `ui/` |
| `app/Makefile` | satisfies `acap-build`; the binary is prebuilt, so there is nothing to compile |
| `Dockerfile` | builds a static `linux/arm64` Go binary in `golang:1-bookworm`, then packages it with `axisecp/acap-native-sdk:12.9.0-aarch64-ubuntu24.04` |
| `build.sh` | reads the version from the manifest, runs the Docker build, copies the result to `build/` |

```sh
sh acap/build.sh     # -> build/Lintel_<version>_aarch64.eap
```

Bump `version` in `app/manifest.json` for a release; the build passes it to `main.version`.

## Manifest

- **Parameters:** `Name`, `Pin`, `MotionTopics`, `FPS`, `Audio`, `Debug` (all strings). Their
  meaning is in the [root README](../README.md#acap-parameters).
- **Reverse proxy:** `apiPath` `ui` to `http://localhost:8090`, admin access. The camera serves it
  at `/local/lintel/ui/` and forwards the full path, prefix included; `pkg/web` strips it.
- **D-Bus:** `com.axis.HTTPConf1.VAPIXServiceAccounts1.GetCredentials`, for the VAPIX service account.
- **Run mode:** `respawnOnFailure`.

## On-device facts

Confirmed on a P1468-LE with AXIS OS 12.11.77 ([lab notes](../docs/lab/2026-12-07-on-camera.md)):

- the service account works only through the camera's web server on `127.0.0.12`, with HTTP Basic
  (Digest gets an HTML 401 page);
- RTSP to `127.0.0.1` rejects the service account, so media goes over
  `ws://127.0.0.12/rtsp-over-websocket`;
- the parameter group is `root.Lintel`;
- `localdata` survives upgrades, so the HomeKit identity and pairings are kept;
- Lintel's mDNS responder coexists with the camera's own.

A local build is unsigned: AXIS OS 12 needs **Allow unsigned apps**, and AXIS OS 13 will only
accept signed ACAPs. Releases are signed through Axis's
[ACAP signing service](https://www.axis.com/support/acap-signing), which needs `vendor` to be the
signing account's email; build for it with `ACAP_VENDOR=<email> sh acap/build.sh`, upload the
`.eap`, and attach the signed file to the release as `Lintel_<version>_aarch64_signed.eap`.
