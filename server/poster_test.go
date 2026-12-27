package server

import (
	"bytes"
	"image/jpeg"
	"net/http/httptest"
	"os/exec"
	"testing"
)

func TestLiveVideoPoster(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("requires ffmpeg")
	}
	data, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=640x360", "-frames:v", "1", "-c:v", "libx264", "-f", "h264", "pipe:1").Output()
	if err != nil {
		t.Fatal(err)
	}
	s, r, cancel := newHLSTestServer(t)
	defer cancel()
	r.GetOrCreateStream("/hall")
	v := r.GetOrCreateStream("/hall/video")
	v.ContentType = "video/h264"
	v.Buffer.RecordKeyframe(0)
	v.Broadcast(data, r)
	get := func(code int) []byte {
		w := httptest.NewRecorder()
		s.handlePoster(w, httptest.NewRequest("GET", "/hall/poster.jpg", nil))
		if w.Code != code {
			t.Fatalf("expected %d, got %d", code, w.Code)
		}
		return w.Body.Bytes()
	}
	frame := get(200)
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(frame))
	if err != nil || cfg.Width != 480 || cfg.Height != 270 {
		t.Fatalf("invalid poster %v %v", cfg, err)
	}
	v.Buffer.ResetKeyframes()
	if !bytes.Equal(frame, get(200)) {
		t.Fatal("preview not cached")
	}
	s.Config.DisabledMounts = map[string]bool{"/hall": true}
	get(403)
}
