# Optional H.264 relay worker

Use this worker when a relay needs a different resolution or bitrate. Run
one process per output on a machine with FFmpeg, Bash and an accessible
video engine. The server can stay on a different host. For unchanged
quality, use TinyIce's HLS relay directly and skip the encoder.

```sh
# Publish to the /stage-720 mount through an SSH tunnel to TinyIce RTMP.
KEY_FILE=/run/secrets/stage-720 HEIGHT=720 KBPS=1800 \
  ./relay.sh vaapi https://radio.example.org/stage/playlist.m3u8 rtmp://127.0.0.1:1935/stage-720

# Write a local live HLS window to a dedicated, existing directory.
./relay.sh videotoolbox https://radio.example.org/stage/playlist.m3u8 /srv/hls/stage/index.m3u8
```

Use a trusted HLS source with H.264 video and optional AAC audio. FFmpeg
reads the first video and first audio stream, copies audio unchanged and
targets 720 lines at 1800 kbit/s by default. Keep the output mount separate
from the input. For RTMP, enable ingest and put the destination mount's
source password alone in a private file. FFmpeg receives it as a playpath
argument, visible to process inspectors. Use an isolated worker and a
trusted private connection or tunnel. Plain RTMP sends credentials in clear.
Use a supervisor with a restart delay for unattended live operation.

| Backend | Requirements |
| --- | --- |
| `videotoolbox` | macOS, FFmpeg with scale_vt and h264_videotoolbox |
| `vaapi` | Linux, scale_vaapi and h264_vaapi, access to `VAAPI_DEVICE` (default /dev/dri/renderD128) |
| `nvenc` | NVIDIA driver, CUDA decode, scale_cuda and h264_nvenc |
| `cpu` | Linux or macOS with Python 3 and libx264 |

Hardware modes keep video frames on the device and fail on unavailable
encoders. Software encoding requires explicitly selecting `cpu`. At startup
it buffers eight seconds of video and measures unpaced decode, scaling and
encode with the requested settings. It requires at least 1.5 times real
time and 30% projected host CPU idle after adding this worker. This is a
startup estimate. Start workers one at a time and monitor changing workloads.

Run `./test.sh videotoolbox` or substitute the target backend. The test
needs Python 3, FFmpeg with libx264, ffprobe and /usr/bin/time. It generates
12 seconds of synthetic 1080p25 with silence, checks 300 decoded 720p frames
and compares compressed audio hashes. CPU test timings include preflight.
