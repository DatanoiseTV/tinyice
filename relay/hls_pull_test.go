package relay

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestHLSRelayMount(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=200000\nHD.m3u8\n")
	}))
	defer srv.Close()
	rm := NewRelayManager(NewRelay(false, nil))
	rm.client = srv.Client()
	rm.StartRelay(srv.URL+"/live.m3u8", "/room", "", 0, true)
	defer rm.StopAll()
	for i := 0; i < 100; i++ {
		if s, ok := rm.relay.GetStream("/room"); ok && s.Snapshot().ContentType == "application/vnd.apple.mpegurl" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("HLS playlist was not exposed as a video relay")
}

func TestHLSRelayResources(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/master.m3u8":
			http.Redirect(w, r, "/feeds/main.m3u8", 302)
		case "/feeds/main.m3u8":
			fmt.Fprint(w, "#EXTM3U\n#EXT-X-MEDIA:TYPE=AUDIO,URI=\"audio.m3u8\"\n#EXT-X-STREAM-INF:BANDWIDTH=200000\nHD.m3u8\n")
		case "/feeds/HD.m3u8", "/feeds/audio.m3u8":
			fmt.Fprint(w, "#EXTM3U\n#EXTINF:3,\npart.ts?token=test\n")
		case "/feeds/part.ts":
			calls.Add(1)
			if r.URL.Query().Get("token") != "test" {
				t.Error("missing query")
			}
			w.Write([]byte{0x47, 1, 2, 3})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	h := newHLSRelay(t.Context(), srv.Client(), &RelayInstance{URL: srv.URL + "/master.m3u8", Mount: "/room"})
	get := func(p string, status int) string {
		w := httptest.NewRecorder()
		req := httptest.NewRequest("GET", p, nil)
		if status == 206 {
			req.Header.Set("Range", "bytes=1-2")
		}
		h.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("%s: %d %s", p, w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	master := get("/room/playlist.m3u8", 200)
	urls := regexp.MustCompile(`/room/relay-hls/[a-f0-9]+\.m3u8`).FindAllString(master, -1)
	if len(urls) != 2 {
		t.Fatal(master)
	}
	for _, u := range urls {
		pl := get(u, 200)
		seg := strings.TrimSpace(strings.Split(pl, "\n")[2])
		if strings.Contains(seg, "token") || get(seg, 206) != "\x01\x02" {
			t.Fatal(pl)
		}
	}
	if calls.Load() != 1 {
		t.Fatal("segment cache miss")
	}
	get("/room/relay-hls/unknown.ts", 404)
	for _, ref := range []string{"https://example.org/a.ts", "file:///tmp/x.ts", "#EXT-X-KEY:METHOD=AES-128,URI=\"key.ts\"", "map.mp4"} {
		if _, err := h.rewritePlaylist(h.root, []byte("#EXTM3U\n"+ref+"\nok.ts"), false); err == nil {
			t.Errorf("accepted %s", ref)
		}
	}
}

func TestHLSRelaySurvivesIdleHealthChecks(t *testing.T) {
	r := NewRelay(false, nil)
	s := r.GetOrCreateStream("/room")
	s.hlsReserved = true
	s.Started = time.Now().Add(-time.Hour)
	hm := NewHealthMonitor(r).WithAutoRemove(time.Minute)
	for _, source := range []string{"relay-pull", ""} {
		s.SetSourceIP(source)
		hm.check()
		if _, ok := r.GetStream("/room"); !ok {
			t.Fatal("configured HLS mount removed by audio inactivity check")
		}
		if (s.Snapshot().Health > 0) != (source != "") {
			t.Fatal("HLS health must follow upstream playlist availability")
		}
	}
}

func TestHLSAdaptiveVariant(t *testing.T) {
	h := newHLSRelay(t.Context(), http.DefaultClient, &RelayInstance{URL: "https://example.org/master.m3u8", Mount: "/live"})
	data := []byte("#EXTM3U\n#EXT-X-STREAM-INF:RESOLUTION=1920x1080,CODECS=\"avc1.640828,mp4a.40.2\",BANDWIDTH=3300000,AUDIO=\"main\"\nHD.m3u8\n#EXT-X-STREAM-INF:RESOLUTION=1024x576,CODECS=\"avc1.64081f,mp4a.40.2\",BANDWIDTH=1100000,AUDIO=\"main\"\nSD.m3u8\n")
	h.low = true
	out, err := h.rewritePlaylist(h.root, data, false)
	if err != nil || !strings.Contains(string(out), "RESOLUTION=640x360") || strings.Count(string(out), "AUDIO=\"main\"") != 3 {
		t.Fatalf("%s %v", out, err)
	}
	for id, obj := range h.refs {
		if strings.HasPrefix(id, "low-") && obj.url.Path == "/SD.m3u8" {
			return
		}
	}
	t.Fatal("no rendition derived from SD")
}
