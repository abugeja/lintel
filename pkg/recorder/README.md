# pkg/recorder

Keeps a rolling pre-buffer of the camera's 4K HEVC stream and turns it into Secure Video clips.
Part of [Lintel](../../README.md).

| Entry point | Does |
|---|---|
| `New(keep, width, height)` | a recorder holding `keep` of history (Lintel uses 12 s of 3840x2160) |
| `(*Recorder).Push(au)` | feeds one access unit from the camera stream goroutine |
| `(*Recorder).Record(st, cfg)` | implements `securevideo.RecordingDelegate`: writes one clip into an HDS stream |
| `Sink` | what a clip is written to; `*hds.SendStream` implements it |
| `ErrNoStream` | no keyframe with parameter sets seen yet |

How a clip is built:

1. Samples are cleaned with `fmp4.CleanSample` on the way in and grouped into GOPs (a keyframe and
   the frames after it). GOPs older than `keep` are trimmed.
2. `Record` writes the init segment, then every complete GOP from the last one that starts at or
   before `now - PrebufferMs` (the hub's selected pre-buffer).
3. It then subscribes to new GOPs as they complete and writes each as one fragment
   (`prft` + `moof` + `mdat`), with decode times continuous from zero, until the hub closes the stream.

A recording that cannot keep up drops a GOP rather than stalling the camera stream. Clips are
video only.
