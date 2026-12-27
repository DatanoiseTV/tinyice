package relay

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Share the original audio group. Only the video is scaled, and the original
// segment timestamps must survive each independent encoder invocation.
var (
	resolutionAttr = regexp.MustCompile(`RESOLUTION=([0-9]+)x([0-9]+)`)
	audioAttr      = regexp.MustCompile(`AUDIO="[^"]+"`)
	encodeSlots    = make(chan struct{}, 2)
)

func lowVariant(lines []string) (string, string) {
	best := 0
	var audio, source string
	for i, line := range lines {
		if !strings.HasPrefix(line, "#EXT-X-STREAM-INF:") || i+1 >= len(lines) || !strings.Contains(line, "avc1.") || !strings.Contains(line, "mp4a.40.2") {
			continue
		}
		size := resolutionAttr.FindStringSubmatch(line)
		group := audioAttr.FindString(line)
		if size == nil || group == "" {
			continue
		}
		w, _ := strconv.Atoi(size[1])
		h, _ := strconv.Atoi(size[2])
		if h <= 360 || h > 1080 || w > 1920 || w*9 != h*16 || best != 0 && h >= best {
			continue
		}
		source = strings.TrimSpace(lines[i+1])
		best = h
		audio = group
	}
	return source, audio
}

func encodeLow(ctx context.Context, data []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	select {
	case encodeSlots <- struct{}{}:
		defer func() { <-encodeSlots }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	cmd := exec.CommandContext(ctx, "ffmpeg", "-nostdin", "-loglevel", "error", "-copyts",
		"-threads", "1", "-protocol_whitelist", "pipe", "-f", "mpegts", "-c:v", "h264", "-i", "pipe:0",
		"-map", "0:v:0", "-vf", "scale=640:360:flags=fast_bilinear", "-c:v", "libx264",
		"-preset", "veryfast", "-threads", "2", "-profile:v", "main", "-level:v", "3.1",
		"-pix_fmt", "yuv420p", "-bf", "0", "-b:v", "290k", "-maxrate", "320k", "-bufsize", "320k",
		"-fps_mode", "passthrough", "-mpegts_copyts", "1", "-muxdelay", "0", "-fs", "4194304", "-f", "mpegts", "pipe:1")
	cmd.Stdin = bytes.NewReader(data)
	out, err := cmd.Output()
	if err != nil || len(out) == 0 || len(out) >= 4<<20 {
		return nil, fmt.Errorf("360p video encoding failed: %v", err)
	}
	return out, nil
}
