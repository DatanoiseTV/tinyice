package relay

import (
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/DatanoiseTV/tinyice/config"
	"github.com/DatanoiseTV/tinyice/logger"
	srt "github.com/datarhei/gosrt"
)

// SRTServer accepts SRT connections and feeds audio and video into TinyIce streams.
// It uses the pure-Go gosrt library (no CGO required).
type SRTServer struct {
	relay    *Relay
	config   *config.Config
	server   *srt.Server
	mountMap sync.Map // socket ID -> srtConnInfo
	mu       sync.Mutex
	running  bool
}

// srtConnInfo holds connection metadata established during HandleConnect.
type srtConnInfo struct {
	mount string
}

// NewSRTServer creates a new SRT ingest server.
func NewSRTServer(r *Relay, cfg *config.Config) *SRTServer {
	return &SRTServer{
		relay:  r,
		config: cfg,
	}
}

// Start begins listening for SRT connections on the configured port.
func (ss *SRTServer) Start() error {
	port := ss.config.Ingest.SRTPort
	if port == "" {
		port = "9000"
	}

	addr := fmt.Sprintf(":%s", port)

	ss.server = &srt.Server{
		Addr: addr,
		HandleConnect: func(req srt.ConnRequest) srt.ConnType {
			streamID := req.StreamId()
			mount, password, mode := parseSRTStreamID(streamID)
			if mount == "" {
				logger.L.Warnw("SRT: Rejected connection with empty mount",
					"remote", req.RemoteAddr(),
				)
				req.Reject(srt.REJ_PEER)
				return srt.REJECT
			}

			// Only accept publish connections
			if mode != "" && mode != "publish" {
				logger.L.Warnw("SRT: Rejected non-publish connection",
					"remote", req.RemoteAddr(),
					"mode", mode,
				)
				req.Reject(srt.REJX_BAD_MODE)
				return srt.REJECT
			}

			// Check if mount is disabled
			if ss.config.DisabledMounts[mount] {
				logger.L.Warnw("SRT: Mount is disabled",
					"mount", mount,
					"remote", req.RemoteAddr(),
				)
				req.Reject(srt.REJX_FORBIDDEN)
				return srt.REJECT
			}

			// Validate source password
			requiredPass, found := getSourcePassword(ss.config, mount)
			if !found {
				requiredPass = ss.config.DefaultSourcePassword
			}
			if requiredPass != "" && !config.CheckPasswordHash(password, requiredPass) {
				logger.L.Warnw("SRT: Auth failed",
					"mount", mount,
					"remote", req.RemoteAddr(),
				)
				req.Reject(srt.REJX_UNAUTHORIZED)
				return srt.REJECT
			}

			// Store mount info for HandlePublish lookup by socket ID
			ss.mountMap.Store(req.SocketId(), &srtConnInfo{
				mount: mount,
			})

			logger.L.Infow("SRT: Accepting publish connection",
				"mount", mount,
				"remote", req.RemoteAddr(),
			)
			return srt.PUBLISH
		},
		HandlePublish: func(conn srt.Conn) {
			ss.handlePublish(conn)
		},
	}

	logger.L.Infof("SRT server listening on %s", addr)

	ss.mu.Lock()
	ss.running = true
	ss.mu.Unlock()

	go func() {
		if err := ss.server.ListenAndServe(); err != nil {
			if err != srt.ErrServerClosed {
				logger.L.Errorf("SRT server error: %v", err)
			}
			ss.mu.Lock()
			ss.running = false
			ss.mu.Unlock()
		}
	}()

	return nil
}

// Stop shuts down the SRT server. The underlying gosrt.Server.Shutdown()
// closes the listener and terminates Serve, so goroutines waiting on
// accept exit cleanly — the previous implementation only flipped the
// running flag and left the listener up.
func (ss *SRTServer) Stop() {
	ss.mu.Lock()
	server := ss.server
	ss.running = false
	ss.mu.Unlock()
	if server != nil {
		server.Shutdown()
	}
}

// IsRunning returns whether the SRT server is currently running.
func (ss *SRTServer) IsRunning() bool {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	return ss.running
}

// handlePublish processes an SRT publish connection, demuxing MPEG-TS and
// publishing timestamped audio and video to the stream and HLS frame hubs.
func (ss *SRTServer) handlePublish(conn srt.Conn) {
	defer conn.Close()
	defer recoverIngest("srt", conn.RemoteAddr())

	remoteAddr := conn.RemoteAddr()
	started := time.Now()

	// Look up mount info stored during HandleConnect
	v, ok := ss.mountMap.LoadAndDelete(conn.SocketId())
	if !ok {
		logger.L.Warnw("SRT: No mount found for connection", "remote", remoteAddr)
		return
	}
	info := v.(*srtConnInfo)
	mount := info.mount

	stream := ss.relay.GetOrCreateStream(mount)
	if !stream.TryClaimSource(remoteAddr.String()) {
		logger.L.Warnw("SRT: Mount in use", "mount", mount)
		return
	}
	stream.SetSourceCloser(func() { conn.Close() })
	name, visible := strings.TrimPrefix(mount, "/"), false
	if ss.config != nil {
		ss.config.LockMaps()
		visible = ss.config.VisibleMounts[mount]
		if settings := ss.config.AdvancedMounts[mount]; settings != nil && settings.NameOverride != "" {
			name = settings.NameOverride
		}
		ss.config.UnlockMaps()
	}
	stream.mu.Lock()
	stream.Name, stream.Visible = name, visible
	stream.ContentType = "audio/mpeg" // default for MPEG-TS with MP3
	stream.mu.Unlock()

	// Mirror the RTMP ingest: spin up a dedicated /video sub-mount with
	// an 8 MB buffer so demuxed H.264 bytes have somewhere to go. The
	// sub-mount is created lazily on first video packet so audio-only
	// SRT sources don't pollute the stream list.
	videoMount := mount + "/video"
	var videoStream *Stream

	logger.L.Infow("SRT: Publishing started",
		"mount", mount,
		"remote", remoteAddr,
	)

	demuxer := NewTSDemuxer()
	// The PMT precedes both kinds of payload. Set the codec before creating
	// the video mount, even if video arrives before the first audio frame.
	var audioType byte
	setAudioType := func() {
		if demuxer.audioType == audioType {
			return
		}
		audioType = demuxer.audioType
		stream.mu.Lock()
		if audioType == audioStreamTypeAAC {
			stream.ContentType = "audio/aac"
		} else {
			stream.ContentType = "audio/mpeg"
		}
		stream.mu.Unlock()
	}
	var adts srtADTS
	demuxer.OnAudio(func(data []byte, pts int64) {
		setAudioType()
		stream.Broadcast(data, ss.relay)
		if audioType != audioStreamTypeAAC {
			stream.Frames.Publish(Frame{Kind: FrameAudio, PTS: pts, DTS: pts, Data: data})
			return
		}
		adts.push(data, pts, stream.Frames.Publish)
	})
	var headers []byte
	demuxer.onVideoFrame = func(f Frame) {
		if videoStream == nil {
			setAudioType()
			vs := ss.relay.GetOrCreateStreamSized(videoMount, 8*1024*1024)
			if !vs.TryClaimSource(remoteAddr.String()) {
				conn.Close()
				return
			}
			videoStream = vs
			videoStream.mu.Lock()
			videoStream.ContentType = "video/h264"
			videoStream.mu.Unlock()
		}
		var width, height int
		if f.Keyframe {
			sps, pps := ExtractSPSPPS(f.Data)
			if len(sps) > 0 && len(pps) > 0 {
				width, height, _ = ParseSPSResolution(sps)
				headers = append([]byte{0, 0, 0, 1}, sps...)
				headers = append(headers, 0, 0, 0, 1)
				headers = append(headers, pps...)
				videoStream.StoreVideoHeaders(headers)
			} else if len(headers) > 0 && len(sps) == 0 && len(pps) == 0 {
				f.Data = append(append([]byte(nil), headers...), f.Data...)
			}
			videoStream.Buffer.RecordKeyframe(videoStream.Buffer.HeadOffset())
		}
		videoStream.RecordVideoSample(width, height, len(f.Data), f.Keyframe, time.Now())
		videoStream.Broadcast(f.Data, ss.relay)
		videoStream.Frames.Publish(f)
	}

	// Per-read deadline. A wedged peer can keep the SRT connection
	// technically "alive" while delivering zero bytes — protocol-level
	// keepalives don't help if the publisher is silent at the data
	// layer. Without this, conn.Read parks forever, listeners get a
	// stale stream while the source still counts as connected, and on
	// the next reconnect we leak the prior handler goroutine.
	const srtIdleTimeout = 60 * time.Second

	buf := make([]byte, 4096)
	for {
		_ = conn.SetReadDeadline(time.Now().Add(srtIdleTimeout))
		n, err := conn.Read(buf)
		if err != nil {
			if err != io.EOF {
				logger.L.Warnw("SRT: Read error",
					"mount", mount,
					"remote", remoteAddr,
					"error", err,
				)
			}
			break
		}
		if n > 0 {
			demuxer.Feed(buf[:n])
		}
	}

	logger.L.Infow("SRT: Source disconnected",
		"mount", mount,
		"remote", remoteAddr,
		"duration", time.Since(started),
	)
	// Only tear down the streams that this handler actually owns, matching
	// the RTMP path — prevents a delayed OnClose from killing a successor
	// publisher's mount.
	if st, ok := ss.relay.GetStream(mount); ok && st == stream {
		ss.relay.RemoveStream(mount)
	}
	if videoStream != nil {
		if st, ok := ss.relay.GetStream(videoMount); ok && st == videoStream {
			ss.relay.RemoveStream(videoMount)
		}
	}
}

// A PES may hold multiple ADTS frames or end partway through one.
// Its PTS applies to the first frame that starts in this PES.
type srtADTS struct {
	tail    []byte
	tailPTS int64
}

func (a *srtADTS) push(data []byte, pts int64, publish func(Frame)) {
	partial := len(a.tail) > 0
	if partial {
		data = append(a.tail, data...)
	}
	frames, tail := ParseADTSFrames(data)
	a.tail = nil
	// Derive timestamps from total samples to avoid cumulative rounding.
	var samples int64
	next := pts
	for i, frame := range frames {
		rate := int64(AACSampleRate(frame.SampleRateIdx))
		if rate == 0 {
			return
		}
		t := next
		if partial && i == 0 {
			t = a.tailPTS
		} else {
			samples += 1024 * int64(1+(frame.Data[6]&3))
			next = pts + samples*90000/rate
		}
		publish(Frame{Kind: FrameAudio, PTS: t, DTS: t, Data: frame.Data})
	}
	// ADTS uses a 13-bit frame length. Discard invalid sync and lengths.
	if len(tail) > 0 && len(tail) < 8192 && tail[0] == 0xff {
		a.tail = tail
		if !partial || len(frames) > 0 {
			a.tailPTS = next
		}
	}
}

// parseSRTStreamID extracts mount, password, and mode from an SRT stream ID.
// Supported formats:
//   - "#!::r=mountname,m=publish" (SRT access control)
//   - "#!::r=mountname,m=publish,key=password"
//   - "/mountname" or "/mountname?key=password" (simple path)
//   - "mountname" (bare name)
func parseSRTStreamID(streamID string) (mount, password, mode string) {
	streamID = strings.TrimSpace(streamID)

	// SRT access control format: #!::key=value,key=value
	if strings.HasPrefix(streamID, "#!::") {
		params := strings.TrimPrefix(streamID, "#!::")
		for _, part := range strings.Split(params, ",") {
			kv := strings.SplitN(part, "=", 2)
			if len(kv) != 2 {
				continue
			}
			switch kv[0] {
			case "r":
				mount = kv[1]
			case "m":
				mode = kv[1]
			case "key":
				password = kv[1]
			}
		}
		if mount != "" && !strings.HasPrefix(mount, "/") {
			mount = "/" + mount
		}
		return mount, password, mode
	}

	// Simple path format
	mount = streamID
	if !strings.HasPrefix(mount, "/") {
		mount = "/" + mount
	}

	// Extract query parameters
	if idx := strings.Index(mount, "?"); idx >= 0 {
		query := mount[idx+1:]
		mount = mount[:idx]
		for _, param := range strings.Split(query, "&") {
			kv := strings.SplitN(param, "=", 2)
			if len(kv) == 2 && kv[0] == "key" {
				password = kv[1]
			}
		}
	}

	return mount, password, "publish"
}
