package relay

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"
)

const HLSContentType = "application/vnd.apple.mpegurl"

// Only references discovered in upstream manifests can be requested.
// The cache shares concurrent downloads and bounds retained data per mount.
type HLSRelay struct {
	low             bool
	ctx             context.Context
	client          *http.Client
	root            *url.URL
	mount, password string
	mu              sync.Mutex
	refs            map[string]*hlsObject
	slots           chan struct{}
	done            chan struct{}
	cached          int
	queue           []*hlsObject
}

type hlsObject struct {
	low     bool
	url     *url.URL
	used    time.Time
	mu      sync.Mutex
	data    []byte
	expires time.Time
}

func (rm *RelayManager) HLS(mount string) *HLSRelay {
	if rm == nil {
		return nil
	}
	rm.mu.RLock()
	defer rm.mu.RUnlock()
	if inst := rm.instances[mount]; inst != nil {
		return inst.hls
	}
	return nil
}

func (h *HLSRelay) run(r *Relay, inst *RelayInstance, name string) {
	defer close(h.done)
	stream := r.GetOrCreateStream(h.mount)

	if name == "" {
		name = strings.TrimPrefix(h.mount, "/")
	}
	stream.mu.Lock()
	if stream.SourceIP != "" && stream.SourceIP != "relay-pull" {
		stream.mu.Unlock()
		inst.mu.Lock()
		inst.State = RelayFailed
		inst.LastError = "mount in use"
		inst.mu.Unlock()
		return
	}
	stream.hlsReserved = true
	stream.mu.Unlock()
	defer func() {
		stream.mu.Lock()
		stream.SourceIP = ""
		stream.hlsReserved = false
		stream.mu.Unlock()
	}()
	stream.UpdateMetadata(name, "HLS video relay", "", "", "", HLSContentType, false, inst.Visible)
	defer stream.SetVisible(false)
	bo := backoff{base: 2 * time.Second, max: time.Minute}
	for h.ctx.Err() == nil {
		_, err := h.load(h.refsRoot(), true)
		delay := 30 * time.Second
		inst.mu.Lock()
		if err != nil {
			inst.LastError = err.Error()
			inst.State = RelayReconnecting
			inst.ReconnectCount++
			delay = bo.next()
			stream.SetSourceIP("")
		} else {
			if inst.State != RelayConnected {
				inst.LastConnected = time.Now()
			}
			inst.State = RelayConnected
			inst.LastError = ""
			stream.SetSourceIP("relay-pull")
			bo.reset()
		}
		inst.mu.Unlock()
		select {
		case <-h.ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

func (h *HLSRelay) refsRoot() *hlsObject {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.refs[""]
}

var mediaURI = regexp.MustCompile(`URI="([^"]+)"`)

func (h *HLSRelay) rewritePlaylist(base *url.URL, data []byte, low bool) ([]byte, error) {
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if strings.TrimSpace(lines[0]) != "#EXTM3U" {
		return nil, fmt.Errorf("invalid HLS header")
	}
	var source, audio string
	if h.low && !low {
		source, audio = lowVariant(lines)
	}
	refs := make(map[string]*url.URL)
	for i, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		raw := line
		if strings.HasPrefix(line, "#") {
			if !strings.Contains(line, "URI=") {
				continue
			}
			match := mediaURI.FindStringSubmatch(line)
			if !strings.HasPrefix(line, "#EXT-X-MEDIA:") || match == nil || strings.Count(line, "URI=") != 1 {
				return nil, fmt.Errorf("unsupported HLS attribute")
			}
			raw = match[1]
		}
		u, err := base.Parse(raw)
		if err != nil || u.User != nil || u.Scheme != base.Scheme || u.Host != base.Host || len(raw) > 4096 {
			return nil, fmt.Errorf("invalid HLS reference")
		}
		ext := strings.ToLower(path.Ext(u.Path))
		if ext != ".ts" && ext != ".m3u8" {
			return nil, fmt.Errorf("unsupported HLS resource")
		}
		sum := sha256.Sum256([]byte(u.String()))
		id := fmt.Sprintf("%x%s", sum[:16], ext)
		if source != "" && raw == source && ext == ".m3u8" {
			refs["low-"+id] = u
			local := (&url.URL{Path: h.mount + "/relay-hls/low-" + id}).EscapedPath()
			lines = append(lines, `#EXT-X-STREAM-INF:RESOLUTION=640x360,CODECS="avc1.4d401f,mp4a.40.2",BANDWIDTH=600000,`+audio, local)
			source = ""
		}
		if low && ext == ".ts" {
			id = "low-" + id
		}
		refs[id] = u
		if len(refs) > 256 {
			return nil, fmt.Errorf("too many HLS references")
		}
		local := (&url.URL{Path: h.mount + "/relay-hls/" + id}).EscapedPath()
		if raw == line {
			lines[i] = local
		} else {
			lines[i] = strings.Replace(line, `URI="`+raw+`"`, `URI="`+local+`"`, 1)
		}
	}
	if len(refs) == 0 {
		return nil, fmt.Errorf("empty HLS playlist")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now()
	for id, u := range refs {
		if h.refs[id] == nil {
			h.refs[id] = &hlsObject{url: u, low: strings.HasPrefix(id, "low-")}
		}
		h.refs[id].used = now
	}
	for len(h.refs) > 513 {
		var oldest string
		for id, obj := range h.refs {
			if id != "" && (oldest == "" || obj.used.Before(h.refs[oldest].used)) {
				oldest = id
			}
		}
		delete(h.refs, oldest)
	}
	return []byte(strings.Join(lines, "\n") + "\n"), nil
}

func (h *HLSRelay) load(obj *hlsObject, playlist bool) ([]byte, error) {
	obj.mu.Lock()
	defer obj.mu.Unlock()
	h.mu.Lock()
	cached := obj.data
	h.mu.Unlock()
	if cached != nil && time.Now().Before(obj.expires) {
		return cached, nil
	}
	ctx, cancel := context.WithTimeout(h.ctx, 15*time.Second)
	defer cancel()
	select {
	case h.slots <- struct{}{}:
		defer func() { <-h.slots }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	req, err := http.NewRequestWithContext(ctx, "GET", obj.url.String(), nil)
	if err != nil {
		return nil, err
	}
	if h.password != "" && obj.url.Host == h.root.Host && obj.url.Scheme == h.root.Scheme {
		req.SetBasicAuth("source", h.password)
	}
	resp, err := h.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("HLS request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("HLS upstream HTTP %d", resp.StatusCode)
	}
	limit := 16 << 20
	if playlist {
		limit = 512 << 10
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, int64(limit+1)))
	if err != nil || len(data) == 0 || len(data) > limit {
		return nil, fmt.Errorf("invalid HLS resource size")
	}
	ttl := 30 * time.Second
	if playlist {
		data, err = h.rewritePlaylist(resp.Request.URL, data, obj.low)
		if err != nil {
			return nil, err
		}
		ttl = time.Second
	} else if data[0] != 0x47 {
		return nil, fmt.Errorf("invalid transport stream")
	} else if obj.low {
		data, err = encodeLow(ctx, data)
		if err != nil {
			return nil, err
		}
	}
	h.mu.Lock()
	if obj.data != nil {
		for i, o := range h.queue {
			if o == obj {
				h.queue = append(h.queue[:i], h.queue[i+1:]...)
				break
			}
		}
		h.cached -= len(obj.data)
	}
	h.queue = append(h.queue, obj)
	h.cached += len(data)
	for h.cached > 24<<20 || len(h.queue) > 512 {
		old := h.queue[0]
		h.queue[0] = nil
		h.queue = h.queue[1:]
		h.cached -= len(old.data)
		old.data = nil
	}
	obj.data = data
	h.mu.Unlock()
	obj.expires = time.Now().Add(ttl)
	return data, nil
}

func (h *HLSRelay) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	id := ""
	if r.URL.Path != h.mount+"/playlist.m3u8" {
		id = strings.TrimPrefix(r.URL.Path, h.mount+"/relay-hls/")
		if id == "" {
			http.NotFound(w, r)
			return
		}
	}
	h.mu.Lock()
	obj := h.refs[id]
	if obj != nil {
		obj.used = time.Now()
	}
	h.mu.Unlock()
	if obj == nil {
		http.NotFound(w, r)
		return
	}
	playlist := id == "" || strings.HasSuffix(id, ".m3u8")
	data, err := h.load(obj, playlist)
	if err != nil {
		http.Error(w, "HLS upstream unavailable", 502)
		return
	}
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if playlist {
		w.Header().Set("Content-Type", HLSContentType)
		w.Header().Set("Cache-Control", "no-store")
	} else {
		w.Header().Set("Content-Type", "video/mp2t")
		w.Header().Set("Cache-Control", "public, max-age=30")
	}
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
}

func newHLSRelay(ctx context.Context, client *http.Client, inst *RelayInstance) *HLSRelay {
	u, err := url.Parse(inst.URL)
	if err != nil || !strings.HasSuffix(strings.ToLower(u.Path), ".m3u8") {
		return nil
	}
	return &HLSRelay{
		ctx: ctx, client: client, root: u, mount: inst.Mount, password: inst.Password,
		refs:  map[string]*hlsObject{"": {url: u}},
		slots: make(chan struct{}, 4), done: make(chan struct{}),
	}
}
