#!/bin/sh
# Pull the three Apple HKSV tiers from an Axis camera at once and report what arrives.
# Usage (in a container with ffmpeg/ffprobe): CAM=host CAM_USER=.. CAM_PASS=.. DUR=30 sh tier_probe.sh
set -eu
DUR=${DUR:-30}
base="rtsp://${CAM_USER}:${CAM_PASS}@${CAM}/axis-media/media.amp?videocodec=h265&videozgopmode=fixed&audio=0"
HIGH="$base&resolution=3840x2160&fps=30&videokeyframeinterval=60&videomaxbitrate=5000&videobitratemode=mbr"
MED="$base&resolution=1920x1080&fps=30&videokeyframeinterval=60&videomaxbitrate=1800&videobitratemode=mbr"
LOW="$base&resolution=640x360&fps=15&videokeyframeinterval=30&videomaxbitrate=400&videobitratemode=mbr"
mkdir -p /out
for t in HIGH MED LOW; do
  eval url=\$$t
  ffprobe -v error -rtsp_transport tcp -select_streams v:0 -show_entries stream=codec_name,codec_tag_string,profile,width,height,r_frame_rate -of compact=p=0:nk=0 "$url" > /out/$t.probe 2>&1 || true
done
for t in HIGH MED LOW; do
  eval url=\$$t
  ffmpeg -hide_banner -nostats -loglevel error -rtsp_transport tcp -t "$DUR" -i "$url" -map 0:v -c copy -f matroska -y /out/$t.mkv > /out/$t.err 2>&1 &
done
wait
for t in HIGH MED LOW; do
  echo "== $t: $(cat /out/$t.probe | tr '\n' ' ')"
  ffprobe -v error -select_streams v:0 -count_packets -show_entries stream=nb_read_packets -of csv=p=0 /out/$t.mkv | sed "s/^/   frames in ${DUR}s: /"
  ffprobe -v error -select_streams v:0 -skip_frame nokey -show_entries frame=pts_time -of csv=p=0 /out/$t.mkv | awk 'NR>1{d=$1-p; if(d>m)m=d} {p=$1} END{printf "   keyframes: %d, max keyframe gap: %.2fs\n", NR, m}'
  sz=$(stat -c %s /out/$t.mkv); echo "   avg bitrate: $((sz*8/DUR/1000)) kbps"
  [ -s /out/$t.err ] && sed 's/^/   err: /' /out/$t.err | head -3 || true
done
