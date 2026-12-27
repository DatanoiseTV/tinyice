#!/usr/bin/env bash
# Synthetic, silent HLS round trip. Run on a machine with the named device.
set -euo pipefail
worker="$(dirname "$0")/relay.sh"
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
if "$worker" software input.m3u8 "$work/rejected.m3u8"; then
    echo "Accepted a software encoder" >&2
    exit 1
fi

python3 -B - "$(dirname "$0")/profile.py" <<'PYTEST'
import runpy
import sys
check = runpy.run_path(sys.argv[1])['check_budget']
check(1.5, 0.5, 0.2)
for args in ((1.49, 0, 0), (2, 0.61, 0.10)):
    try:
        check(*args)
    except SystemExit as exc:
        assert exc.code
    else:
        raise AssertionError(f'Admitted unsafe profile {args}')
PYTEST

ffmpeg -v error -f lavfi -i testsrc2=s=1920x1080:r=25 -f lavfi -i anullsrc=r=48000:cl=stereo \
  -t 12 -c:v libx264 -preset ultrafast -g 50 -c:a aac -hls_time 2 -hls_list_size 0 "$work/input.m3u8"
/usr/bin/time -p "$worker" "${1:?pass videotoolbox, vaapi, nvenc or cpu}" "$work/input.m3u8" "$work/output.m3u8"
ffprobe -v error -select_streams v:0 -count_frames -show_entries stream=codec_name,width,height,nb_read_frames \
  -of csv=p=0 "$work/output.m3u8" | grep -Fx 'h264,1280,720,300'
for file in input output; do
    ffmpeg -v error -i "$work/$file.m3u8" -map 0:a:0 -c:a copy -f hash "$work/$file.hash"
done
cmp "$work/input.hash" "$work/output.hash"
