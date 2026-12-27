package relay

import (
	"bytes"
	"context"
	"image/jpeg"
	"os/exec"
	"path"
	"strings"
	"sync"
	"time"
)

// A preview lives only as long as its source. Its lock is independent of
// the broadcaster, so slow decodes cannot interrupt audio or video.
type previewCache struct {
	mu             sync.Mutex
	jpeg           []byte
	retry, expires time.Time
}

var previewWorkers = make(chan struct{}, 2)

// Preview samples the newest complete transport segment or an Annex B
// keyframe. The decoder only receives bytes through stdin, never a URL.
func (s *Stream) Preview(ctx context.Context, h *HLSRelay) []byte {
	c := &s.preview
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Now().Before(c.retry) {
		if time.Now().Before(c.expires) {
			return c.jpeg
		}
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	select {
	case previewWorkers <- struct{}{}:
		defer func() { <-previewWorkers }()
	case <-ctx.Done():
		return nil
	}
	c.retry = time.Now().Add(5 * time.Second)
	var data []byte
	format := "h264"
	if h != nil {
		format = "mpegts"
		data = h.previewSegment()
	} else if ok, headers := s.VideoInfo(); ok {
		offset := s.Buffer.LatestKeyframe()
		if offset >= 0 {
			size := min(s.Buffer.HeadOffset()-offset, 2<<20)
			if size > 0 {
				buf := make([]byte, size)
				n, _, skipped := s.Buffer.ReadAt(offset, buf)
				if !skipped {
					data = append(headers, buf[:n]...)
				}
			}
		}
	}
	if len(data) > 0 {
		cmd := exec.CommandContext(ctx, "ffmpeg", "-nostdin", "-loglevel", "error", "-protocol_whitelist", "pipe", "-threads", "1", "-f", format, "-i", "pipe:0", "-map", "0:v:0", "-frames:v", "1", "-vf", "scale=480:270:force_original_aspect_ratio=decrease,pad=480:270:(ow-iw)/2:(oh-ih)/2", "-threads", "1", "-c:v", "mjpeg", "-q:v", "5", "-f", "image2pipe", "pipe:1")
		cmd.Stdin = bytes.NewReader(data)
		if out, err := cmd.Output(); err == nil {
			if _, err := jpeg.DecodeConfig(bytes.NewReader(out)); err == nil {
				c.jpeg = out
				c.retry = time.Now().Add(25 * time.Second)
				c.expires = time.Now().Add(2 * time.Minute)
			}
		}
	}
	if time.Now().After(c.expires) {
		return nil
	}
	return c.jpeg
}

// Follow only local IDs registered by rewritePlaylist. Prefer the smaller
// original variant so thumbnail requests never start a 360p encoder.
func (h *HLSRelay) previewSegment() []byte {
	obj := h.refsRoot()
	for depth := 0; depth < 2; depth++ {
		if obj == nil {
			return nil
		}
		body, err := h.load(obj, true)
		if err != nil {
			return nil
		}
		var segment, variant string
		lines := strings.Split(string(body), "\n")
		for i, line := range lines {
			if line == "" || line[0] == '#' {
				continue
			}
			id := path.Base(line)
			if strings.HasPrefix(id, "low-") {
				continue
			}
			if strings.HasSuffix(id, ".ts") {
				segment = id
			}
			if i > 0 && strings.HasPrefix(lines[i-1], "#EXT-X-STREAM-INF:") {
				variant = id
			}
		}
		if segment != "" {
			variant = segment
		}
		if variant == "" {
			return nil
		}
		h.mu.Lock()
		obj = h.refs[variant]
		h.mu.Unlock()
		if segment != "" && obj != nil {
			data, err := h.load(obj, false)
			if err != nil {
				return nil
			}
			return data
		}
	}
	return nil
}
