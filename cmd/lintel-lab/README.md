# cmd/lintel-lab

Bench tools that exercise Lintel's packages against a real camera or a running Lintel. Part of
[Lintel](../../README.md). Results from these tools are in [docs/lab](../../docs/lab/).

```sh
lintel-lab capture -host <camera> -user <u> -pass <p> [-ws] [-w 3840 -h 2160 -fps 25] [-t 10s] -out clip.mp4
lintel-lab events  -host <camera> [-t 20s]
lintel-lab hub     [-addr host:port -id <device id>] [-pin 314-15-926] [-t 12] [-out hubclip.mp4]
```

`capture` and `events` also read `CAM_USER` and `CAM_PASS` from the environment (`events` only
from there).

| Command | Does |
|---|---|
| `capture` | Streams one HEVC tier for a while and writes it with `pkg/fmp4` as a recording would be written, so ffprobe/ffmpeg can check it decodes. `-ws` tunnels RTSP over the camera's WebSocket endpoint. Logs the NAL types of the first access units. |
| `events` | Lists the Object Analytics scenarios and their topics, then prints matching events (plus `tns1:VideoSource/MotionAlarm`). |
| `hub` | Plays a home hub against a running Lintel (`hub.go`). |

## `hub`

Finds an unpaired HomeKit camera over mDNS (or uses `-addr` and `-id`), then:

1. pair-setup and pair-verify (go2rtc's HAP client);
2. reads `/accessories` and saves it to `accessories.json`;
3. writes a Selected Recording Configuration (1080p30 H.264 Main, 4 s fragments) and Recording Active;
4. sets up HDS, fetches a snapshot (`hubsnapshot.jpg`) and a recording of `-t` seconds (`-out`);
5. sets up live view on tier 2 (1080p) and counts the decrypted SRTP packets for 5 s;
6. removes its pairing, leaving the accessory unpaired for the Home app.

Each step logs `PASS` or `FAIL`. It does not cover Apple's own controllers or the remote relay.
