# pkg/sysstat

Reads CPU and memory counters from Linux `/proc`, for the settings page and for measuring Lintel's
cost on the camera. Part of [Lintel](../../README.md).

| Entry point | Does |
|---|---|
| `Read()` | one `Sample`: cores, total and busy jiffies, this process's CPU jiffies and RSS, memory total and available, 1-minute load. Fails where `/proc` is missing (Windows, macOS) |
| `RateBetween(a, b)` | CPU use between two samples as `Rate{System, Process}`, a percentage of the whole camera (all cores together = 100) |

Busy time is total minus idle and iowait. Process CPU is `utime + stime` from `/proc/self/stat`,
parsed after the closing parenthesis because the command name may contain spaces.

`cmd/lintel` samples every 5 s and logs the raw counters at start and stop, so the camera's load
with Lintel stopped can be worked out from two log lines.
