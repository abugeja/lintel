# Testing Lintel on a real home

Lintel has two ways to run. Test them in this order: the PC run proves the
HomeKit side with nothing installed on the camera.

## 1. Run on a PC against the camera (no camera changes)

Requirements: the PC is on the same LAN as the home hub (HomePod/Apple TV on 27),
and Windows allows `lintel.exe` through the firewall (accept the prompt for
**private** networks; HomeKit needs mDNS and inbound TCP).

```powershell
cd C:\Users\andre\Projects\lintel
.\lintel.exe -config lintel.local.json -debug
```

`-debug` logs every HomeKit request by characteristic type; keep it on for
the first pairing so any rejection is visible.

`lintel.local.json` (git-ignored) points at the P1468-LE and uses Front Yard
(Object Analytics scenario 3) for motion. The settings page is at
<http://localhost:8090>.

Then, in the Home app:

1. **Add Accessory**, scan the QR on the settings page (or type `314-15-926`).
   iOS will warn that it is uncertified; continue.
2. Open the camera. **Expected:** a snapshot tile, then local live view.
   Lintel's log shows `live: session ... started on tier N`.
3. Camera settings → **Recording Options → Stream & Allow Recording**.
   Lintel logs `hub selected recording ...`.
4. Walk into the front yard. **Expected:** `motion: true`, then
   `recording stream N opened (motion)`, and a clip in the Home app's timeline.
   Check whether the clip plays in 4K (pinch to zoom on the number plate test).

Report back with the log lines around anything that fails. The most likely
first-contact issues and what they mean:

| Symptom | Likely cause |
|---|---|
| Accessory never appears for pairing | mDNS blocked (firewall) or wrong network profile |
| "No Response" after pairing | the hub rejects a service/characteristic; the log shows the last requests |
| Tile but no live view | Setup Endpoints / SRTP; note the tier the hub asked for |
| Live view works, no recording | selected recording config, HDS connection or the clip format |
| Recording opens then closes immediately | fragment format; note the close reason number |

Remote viewing (WebRTC through Apple's relay) is implemented and loopback-tested
but untested against the relay: try it on mobile data and send the `webrtc:` log lines.

### Remote viewing and audio

- Away from home (turn Wi-Fi off), open the camera. Lintel logs
  `webrtc: ... streaming 2 layer(s)`; on a weak signal the relay should fall back
  to the 640x360 layer.
- Audio is off by default: the P1468-LE has no built-in microphone. To try it,
  connect a microphone, enable audio on the camera (**System > Audio**), then set
  `"audio": true` (or the ACAP's **Audio** parameter to `yes`). Talkback is not
  supported on this camera (it has no audio output).

## 2. Install on the camera (ACAP)

```sh
sh acap/build.sh            # -> build/Lintel_0_2_0_aarch64.eap
```

On the camera (AXIS OS 12): **Apps → Allow unsigned apps** on, **Add app**,
upload the `.eap`, start it. Then set the app's parameters (Name, Pin, Audio,
MotionTopics, FPS) and open the app.

Things only a device can confirm (please report what you see):

- the app starts as its dynamic user and gets VAPIX credentials over D-Bus
  (`lintel: config:` errors in the app log mean it did not);
- the parameter group name (`root.lintel` or `root.Lintel`);
- the reverse-proxy URL of the settings page (the app's **Open** button
  redirects to `ui/`);
- mDNS coexisting with the camera's own Bonjour responder;
- CPU and memory with three tiers plus Milestone running.

Stop the PC instance before pairing the camera instance: both use the same
camera and name.
