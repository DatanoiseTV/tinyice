#!/usr/bin/env bash
# Keep decoded frames on the video device through scaling and H.264 encode.
set -euo pipefail

die() { echo "$*" >&2; exit 2; }
[[ $# == 3 ]] || die "Usage: $0 videotoolbox|vaapi|nvenc|cpu input.m3u8 output.m3u8|rtmp://host/mount"
backend=$1 input=$2 output=$3
height=${HEIGHT:-720}
rate=${KBPS:-1800}
[[ $height =~ ^[1-9][0-9]*$ && $rate =~ ^[1-9][0-9]*$ ]] || die "HEIGHT and KBPS must be positive integers"
(( height % 2 == 0 )) || die "HEIGHT must be even"
case $backend in
    videotoolbox)
        decode=(-hwaccel videotoolbox -hwaccel_output_format videotoolbox_vld)
        encode=(-vf "scale_vt=w=-2:h=$height" -c:v h264_videotoolbox -allow_sw 0 -realtime 1)
        ;;
    vaapi)
        decode=(-hwaccel vaapi -hwaccel_device "${VAAPI_DEVICE:-/dev/dri/renderD128}" -hwaccel_output_format vaapi)
        encode=(-vf "scale_vaapi=w=-2:h=$height:format=nv12" -c:v h264_vaapi)
        ;;
    nvenc)
        decode=(-hwaccel cuda -hwaccel_output_format cuda)
        encode=(-vf "scale_cuda=w=-2:h=$height:format=nv12" -c:v h264_nvenc -preset p4 -tune ll)
        ;;
    cpu)
        decode=(-threads 2)
        encode=(-vf "scale=w=-2:h=$height:flags=fast_bilinear" -c:v libx264 -preset ultrafast -tune zerolatency -threads 3)
        ;;
    *) die "Expected videotoolbox, vaapi, nvenc or cpu" ;;
esac
case $output in
    rtmp://*|rtmps://*)
        [[ -s ${KEY_FILE:-} && -r $KEY_FILE ]] || die "Set KEY_FILE to a readable RTMP stream key file"
        mux=(-f flv -flvflags no_duration_filesize -rtmp_playpath "$(<"$KEY_FILE")")
        ;;
    /*.m3u8|./*.m3u8)
        mux=(-f hls -hls_time 2 -hls_list_size 8 -hls_start_number_source epoch
             -hls_flags delete_segments+temp_file+independent_segments)
        ;;
    *) die "Use an RTMP mount URL or a local HLS path starting with / or ./" ;;
esac
video=("${encode[@]}" -b:v "${rate}k" -fps_mode passthrough -bf 0 -force_key_frames 'expr:gte(t,n_forced*2)')
if [[ $backend == cpu ]]; then
    python3 "$(dirname "$0")/profile.py" "$input" "${video[@]}"
fi
exec ffmpeg -nostdin -hide_banner -loglevel warning -xerror \
    "${decode[@]}" -readrate 1 -i "$input" -map 0:v:0 -map '0:a:0?' \
    "${video[@]}" -c:a copy "${mux[@]}" "$output"
