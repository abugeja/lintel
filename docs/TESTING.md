# Testing Lintel on a real home

Lintel has two ways to run. Test them in this order: the PC run proves the HomeKit side with
nothing installed on the camera. Unit tests, CI and the simulated hub are described in the
[root README](../README.md#building-and-testing) and [cmd/lintel-lab](../cmd/lintel-lab/README.md).

## 1. Run on a PC against the camera (no camera changes)

Requirements: the PC is on the same LAN as the home hub (HomePod or Apple TV on 27), and the
firewall allows Lintel (on Windows, accept the prompt for **private** networks; HomeKit needs mDNS
and inbound TCP).

```powershell
.\lintel.exe -config lintel.local.json -debug
```

`-debug` logs every HomeKit request by characteristic type; keep it on for the first pairing so any
rejection is visible.

`lintel.local.json` is git-ignored (`*.local.json`); start from
[`lintel.example.json`](../lintel.example.json) and set the camera, account, setup code and the
Object Analytics topic to use for motion. The settings page is at <http://localhost:8090>.

Then, in the Home app:

1. **Add Accessory**, scan the QR on the settings page (or type the setup code). iOS warns that it
   is uncertified; continue.
2. Open the camera. **Expected:** a snapshot tile, then local live view. Lintel's log shows
   `live: session ... started on tier N`.
3. Camera settings, **Recording Options**, **Stream & Allow Recording**. Lintel logs
   `hub selected recording ...`.
4. Walk into the watched area. **Expected:** `motion: true`, then `recording stream N opened`, and a
   clip in the Home app's timeline. Check whether the clip plays in 4K (zoom in on fine detail).

Report back with the log lines around anything that fails. Likely first-contact issues:

| Symptom | Likely cause |
|---|---|
| Accessory never appears for pairing | mDNS blocked (firewall) or wrong network profile |
| Pairing fails, then works on a retry | expected: an unfinished pairing is replaced by the next attempt, or dropped after 3 minutes |
| "No Response" after pairing | the hub rejects a service or characteristic; the log shows the last requests |
| Tile but no live view | Setup Endpoints / SRTP; note the tier the hub asked for |
| Live view works, no recording | selected recording config, HDS connection or the clip format |
| Recording opens then closes immediately | fragment format; note the close reason number |

### Remote viewing and audio

Remote viewing (WebRTC through Apple's relay) is implemented and loopback-tested but still being
validated against the relay.

- Away from home (turn Wi-Fi off), open the camera. Lintel logs `webrtc: ... streaming 2 layer(s)`;
  on a weak signal the relay should switch to the 640x360 layer. Send the `webrtc:` log lines.
- Audio is off by default: the P1468-LE has no built-in microphone. To try it, connect a
  microphone, enable audio on the camera (**System > Audio**), then set `"audio": true` (or the
  ACAP's **Audio** parameter to `yes`). Talkback is not supported (the camera has no audio output).

## 2. Install on the camera (ACAP)

```sh
sh acap/build.sh            # -> build/Lintel_<version>_aarch64.eap
```

On the camera (AXIS OS 12): **Apps**, **Allow unsigned apps** on (local builds are unsigned), **Add app**, upload the `.eap`,
start it. Set the app's parameters (Name, Pin, MotionTopics, FPS, Audio, Debug) and open the app.
Repeat the Home app steps above.

Stop the PC instance before pairing the camera instance: both use the same camera and name.

What the first on-camera run established (service account, Basic auth on `127.0.0.12`, RTSP over
WebSocket, parameter group, reverse-proxy prefix, mDNS coexistence) is in the
[on-camera lab note](lab/2026-12-07-on-camera.md). To measure the camera's load, compare the
settings page's System figures, or the `sysstat start:` / `sysstat stop:` log lines, with Lintel
running and stopped.
