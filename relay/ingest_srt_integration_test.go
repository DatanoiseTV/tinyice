package relay

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"testing"
	"time"

	srt "github.com/datarhei/gosrt"
)

// Exercise a real SRT socket, the ingest callbacks, the HLS segmenter and
// an independent decoder. Opt in because this requires FFmpeg with libx264.
func TestSRTToHLS(t *testing.T) {
	if os.Getenv("TINYICE_TEST_SRT") != "1" {
		t.Skip("set TINYICE_TEST_SRT=1 for FFmpeg integration")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	ts, err := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-f", "lavfi", "-i", "testsrc2=s=320x180:r=25", "-f", "lavfi", "-i", "anullsrc=r=48000:cl=stereo", "-t", "6", "-c:v", "libx264", "-preset", "veryfast", "-bf", "2", "-g", "12", "-c:a", "aac", "-f", "mpegts", "pipe:1").Output()
	if err != nil {
		t.Fatal(err)
	}
	cfg := srt.DefaultConfig()
	ln, err := srt.Listen("srt", "127.0.0.1:0", cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	r := NewRelay(false, nil)
	ss := NewSRTServer(r, nil)
	go func() {
		req, err := ln.Accept2()
		if err != nil {
			return
		}
		conn, err := req.Accept()
		if err != nil {
			return
		}
		ss.mountMap.Store(conn.SocketId(), &srtConnInfo{mount: "/stage"})
		ss.handlePublish(conn)
	}()
	cfg.StreamId = "stage"
	tx, err := srt.Dial("srt", ln.Addr().String(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Close()
	var h *HLSOutput
	for len(ts) > 0 {
		n := min(len(ts), 1316)
		if _, err := tx.Write(ts[:n]); err != nil {
			t.Fatal(err)
		}
		ts = ts[n:]
		time.Sleep(8 * time.Millisecond)
		if h == nil {
			v, ok := r.GetStream("/stage/video")
			if !ok {
				continue
			}
			a, _ := r.GetStream("/stage")
			hc := DefaultHLSConfig()
			hc.SegmentDuration = 150 * time.Millisecond
			h = NewHLSOutput("/stage", hc)
			defer h.Stop()
			if err := h.Start(ctx, []*Track{NewAudioTrack(a, "aac"), NewTrackFromStream(MediaVideo, "h264", v)}); err != nil {
				t.Fatal(err)
			}
		}
		if h.Ring().Sequence() < 2 {
			continue
		}
		v, _ := r.GetStream("/stage/video")
		isH264, headers := v.VideoInfo()
		sps, pps := ExtractSPSPPS(headers)
		pos := v.Buffer.LatestKeyframe()
		if !isH264 || len(sps) == 0 || len(pps) == 0 || pos < 0 {
			t.Fatal("missing H.264 thumbnail headers or keyframe")
		}
		buf := make([]byte, 128<<10)
		n, _, skipped := v.Buffer.ReadAt(pos, buf)
		if skipped || !ContainsKeyframe(buf[:n]) {
			t.Fatal("recorded keyframe does not contain an IDR")
		}
		for i := 0; i < 2; i++ {
			seg := h.Ring().Get(i)
			d := NewTSDemuxer()
			first := true
			d.OnVideo(func(_ []byte, _ int64, key bool) {
				if first && !key {
					t.Fatalf("segment %d starts mid-GOP", i)
				}
				first = false
			})
			d.OnAudio(func(data []byte, _ int64) {
				frames, tail := ParseADTSFrames(data)
				if len(frames) != 1 || len(tail) != 0 {
					t.Fatalf("got %d AAC frames per PES", len(frames))
				}
			})
			d.Feed(seg.Data)
			if first {
				t.Fatalf("segment %d has no video", i)
			}
			cmd := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-xerror", "-i", "pipe:0", "-map", "0:v:0", "-map", "0:a:0", "-f", "null", "-")
			cmd.Stdin = bytes.NewReader(seg.Data)
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, output)
			}
		}
		return
	}
	t.Fatalf("no decodable A/V segment, video appeared: %v", h != nil)
}
