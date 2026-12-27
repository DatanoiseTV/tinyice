# HLS video relay

An enabled relay whose HTTP(S) URL path ends in `.m3u8` publishes a video
mount using the existing relay fields. The public player and stream listings
report video and HLS availability. GET on the bare mount redirects to its playlist.

GET or HEAD on `/{mount}/playlist.m3u8` returns the upstream HLS master or
media playlist with local references. Clients follow those references at
`/{mount}/relay-hls/{id}.m3u8` and `/{mount}/relay-hls/{id}.ts`.
IDs are opaque, mount scoped and temporary. Segments support byte ranges.
Missing references return 404, disabled mounts 403, failed upstream reads 502.
Only same-origin clear MPEG-TS HLS playlists and segments are supported.

Setting `hls_360p` on a relay adds an on-demand 640×360 H.264 rendition
to compatible master playlists. It shares the upstream audio group and uses
the same local resource routes. The lowest eligible 16:9 AVC rendition above
360p supplies video. FFmpeg with libx264 is required on the TinyIce host.
