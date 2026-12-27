package server

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/DatanoiseTV/tinyice/config"
	"github.com/DatanoiseTV/tinyice/logger"
	"github.com/DatanoiseTV/tinyice/relay"
)

func (s *Server) handleRoot(w http.ResponseWriter, r *http.Request) {
	logger.L.Debugw("Root handler request", "method", r.Method, "path", r.URL.Path)
	if r.Method == "PUT" || r.Method == "SOURCE" {
		s.handleSource(w, r)
		return
	}
	if strings.HasSuffix(r.URL.Path, ".m3u8") || strings.HasSuffix(r.URL.Path, ".m3u") {
		s.handlePlaylist(w, r)
		return
	}
	if strings.HasSuffix(r.URL.Path, ".pls") {
		s.handlePLS(w, r)
		return
	}
	// Known app paths — serve the appropriate page, not a stream listener
	path := r.URL.Path
	if strings.HasPrefix(path, "/admin") {
		// All /admin/* paths serve the admin SPA shell
		s.handleAdmin(w, r)
		return
	}

	// Only treat as stream listener if it's not a known app route
	appPrefixes := []string{"/login", "/logout", "/setup", "/auth/", "/api/", "/explore", "/developers", "/assets/", "/events", "/player", "/embed/", "/webrtc", "/kiosk"}
	isAppRoute := path == "/" || path == "/favicon.ico"
	for _, prefix := range appPrefixes {
		if strings.HasPrefix(path, prefix) || path == prefix {
			isAppRoute = true
			break
		}
	}

	if r.Method == "GET" && !isAppRoute {
		s.handleListener(w, r)
		return
	}
	s.handleStatus(w, r)
}

func (s *Server) handlePLS(w http.ResponseWriter, r *http.Request) {
	mount := strings.TrimSuffix(r.URL.Path, ".pls")
	st, ok := s.Relay.GetStream(mount)
	if !ok {
		http.NotFound(w, r)
		return
	}

	baseURL := s.Config.BaseURL
	if baseURL == "" {
		proto := "http://"
		if s.Config.UseHTTPS || r.Header.Get("X-Forwarded-Proto") == "https" {
			proto = "https://"
		}
		baseURL = proto + r.Host
	}
	baseURL = strings.TrimSuffix(baseURL, "/")

	w.Header().Set("Content-Type", "audio/x-scpls")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s.pls\"", st.Name))
	fmt.Fprintf(w, "[playlist]\nNumberOfEntries=1\nFile1=%s%s\nTitle1=%s\nLength1=-1\nVersion=2\n", baseURL, mount, st.Name)
}

func (s *Server) handlePlaylist(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	ext := ".m3u8"
	if strings.HasSuffix(path, ".m3u") {
		ext = ".m3u"
	}
	mount := strings.TrimSuffix(path, ext)

	st, ok := s.Relay.GetStream(mount)
	if !ok {
		http.NotFound(w, r)
		return
	}

	baseURL := s.Config.BaseURL
	if baseURL == "" {
		proto := "http://"
		if s.Config.UseHTTPS || r.Header.Get("X-Forwarded-Proto") == "https" {
			proto = "https://"
		}
		baseURL = proto + r.Host
	}
	baseURL = strings.TrimSuffix(baseURL, "/")

	w.Header().Set("Content-Type", "audio/x-mpegurl")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s%s\"", st.Name, ext))
	fmt.Fprintf(w, "#EXTM3U\n#EXTINF:-1,%s\n%s%s\n", st.Name, baseURL, mount)
}

// sourceHasFramedBody reports whether the request carries a body that
// net/http can frame and decode on its own. Classic Icecast source
// clients send neither Content-Length nor Transfer-Encoding (ContentLength
// == 0, empty TransferEncoding); anything else — a length, or chunked,
// which is what a reverse proxy produces — can and must be read via
// r.Body so the framing is stripped.
func sourceHasFramedBody(r *http.Request) bool {
	if len(r.TransferEncoding) > 0 {
		return true
	}
	return r.ContentLength != 0
}

func (s *Server) handleSource(w http.ResponseWriter, r *http.Request) {
	clientIP := s.clientIP(r)
	if s.isBanned(clientIP) {
		logger.L.Warnw("Banned IP source connection", "ip", clientIP)
		return
	}
	mount := r.URL.Path
	requiredPass, found := s.getSourcePassword(mount)
	if !found {
		requiredPass = s.Config.DefaultSourcePassword
	}

	if s.Config.DisabledMounts[mount] {
		logger.L.Warnw("Disabled mount connection", "mount", mount)
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}

	// Same lockout the login form and the WebRTC source endpoint apply.
	// This path had none, so the source password — which grants the
	// ability to broadcast on the station — could be brute-forced at
	// line rate with no consequence.
	if err := s.checkAuthLimit(clientIP); err != nil {
		w.Header().Set("WWW-Authenticate", `Basic realm="Icecast"`)
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	_, p, ok := r.BasicAuth()
	if !ok || !config.CheckPasswordHash(p, requiredPass) {
		u, _, _ := r.BasicAuth()
		if u == "" {
			u = "unknown"
		}
		s.recordAuthFailure(clientIP)
		s.logAuthFailed(u, clientIP, "source password mismatch")
		w.Header().Set("WWW-Authenticate", `Basic realm="Icecast"`)
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	s.recordAuthSuccess(clientIP)

	s.logAuth().Infow("Source auth successful", "mount", mount, "ip", clientIP)

	if s.Relay.History != nil {
		s.Relay.History.RecordUA(r.Header.Get("User-Agent"), "source")
	}

	// Single-source enforcement. Without this, robodj-class clients
	// that retry on connect (we've observed 3 SOURCE attempts within
	// 25 ms after a restart) all get accepted concurrently. Two write
	// loops then interleave bytes into the same ring buffer and every
	// downstream MP3 / Ogg decoder errors out on missing frame
	// headers. Claim BEFORE the hijack so we can return a clean 403
	// for the loser; release in defer so the next reconnect (after
	// the current source drops) succeeds.
	stream := s.Relay.GetOrCreateStream(mount)
	if !stream.TryClaimSource(clientIP) {
		existing := stream.GetSourceIP()
		logger.L.Warnw("Source rejected: mount already has an active source",
			"mount", mount, "new_ip", clientIP, "existing_ip", existing)
		http.Error(w, "Mount already has an active source", http.StatusForbidden)
		return
	}
	defer stream.ReleaseSource()

	// Per-read deadline on the source. Without it, a source that
	// silently drops (network blip, encoder crash without FIN)
	// holds the handler goroutine in Read forever; the stream
	// stays mounted, transcoders keep their input subscription, and
	// the next reconnect from the same encoder leaves zombies. The
	// deadline is refreshed after every successful read so a
	// continuously-streaming source is never penalised — only
	// genuinely silent connections die.
	const sourceReadTimeout = 60 * time.Second

	// How the body is read depends on how the client framed it.
	//
	// A classic Icecast source (BUTT, darkice, ices) sends SOURCE/PUT with
	// neither Content-Length nor Transfer-Encoding and then streams audio
	// forever. That is not valid HTTP/1.1 framing, so net/http hands us an
	// empty r.Body — hence the hijack, which reads the raw socket.
	//
	// But when the client is framing correctly (chunked, or a length),
	// hijacking is wrong: the raw socket then still carries the chunk
	// headers, and they get broadcast to listeners as if they were audio
	// (we measured "d08\r\n" landing in the middle of an MP3 stream).
	// That is exactly what a reverse proxy in front of us produces, since
	// it re-frames the request before forwarding. In that case let
	// net/http do the de-chunking and read r.Body.
	var src io.Reader
	var setReadDeadline func(time.Time) error

	// Let an admin kick (or a mount being disabled) terminate this
	// connection: without it the encoder keeps streaming and recreates
	// the mount on its next write.
	var closeOnce sync.Once
	if sourceHasFramedBody(r) {
		// NOTE: deliberately no Flush here. Flushing the response
		// before the request body has been read blocks in net/http
		// until the client goes away (measured: ~7 s, i.e. the client's
		// whole lifetime), which starved the ingest completely. The
		// header goes out with the first write / on return; a client
		// that framed its body is already streaming and is not waiting
		// on our 200.
		w.Header().Set("Server", "Icecast 2.4.4")
		w.WriteHeader(http.StatusOK)
		rc := http.NewResponseController(w)
		src = r.Body
		setReadDeadline = rc.SetReadDeadline
		defer r.Body.Close()
		stream.SetSourceCloser(func() { closeOnce.Do(func() { _ = r.Body.Close() }) })
	} else {
		hj, ok := w.(http.Hijacker)
		if !ok {
			http.Error(w, "Hijacking unsupported", http.StatusInternalServerError)
			return
		}
		conn, bufrw, err := hj.Hijack()
		if err != nil {
			logger.L.Errorf("Hijack failed: %v", err)
			return
		}
		defer conn.Close()
		bufrw.WriteString("HTTP/1.0 200 OK\r\nServer: Icecast 2.4.4\r\nConnection: Keep-Alive\r\n\r\n")
		bufrw.Flush()
		src = bufrw
		setReadDeadline = conn.SetReadDeadline
		stream.SetSourceCloser(func() { closeOnce.Do(func() { _ = conn.Close() }) })
	}
	defer stream.SetSourceCloser(nil)

	logger.L.Infow("Source connected", "mount", mount, "ip", clientIP, "ua", r.Header.Get("User-Agent"))
	s.dispatchWebhook("source_connect", map[string]interface{}{
		"mount": mount,
		"ip":    clientIP,
		"ua":    r.Header.Get("User-Agent"),
		"name":  r.Header.Get("Ice-Name"),
	})

	s.updateSourceMetadata(stream, mount, r)
	logger.L.Infow("Source bitrate headers", "mount", mount,
		"ice_bitrate", r.Header.Get("Ice-Bitrate"),
		"ice_audio_info", r.Header.Get("Ice-Audio-Info"),
		"content_type", r.Header.Get("Content-Type"))

	// Late-joining listeners on Ogg-based mounts (Vorbis / Opus / FLAC-in-Ogg)
	// need the BOS + comment/setup pages prepended so they can initialise the
	// codec. Capture those pages while forwarding the byte stream.
	captureHeaders := isOggContentType(r.Header.Get("Content-Type")) || stream.IsOgg()
	var headerBuf []byte
	captureStartOffset := stream.Buffer.HeadOffset()

	// Vorbis/Opus sources put TITLE/ARTIST in the Ogg comment header, not
	// in an ICY metadata request; feed history from there.
	var sniffer *relay.OggCommentSniffer
	if captureHeaders {
		sniffer = relay.NewOggCommentSniffer(func(song string) { stream.SetCurrentSong(song, s.Relay) })
	}

	buf := make([]byte, 8192)
	var totalIn atomic.Int64
	ingestStart := time.Now()
	bitrateMeasured := false

	// Zero-data watchdog. A source that authenticates and then delivers
	// nothing is nearly always an HTTP reverse proxy in front of us: the
	// classic Icecast source protocol sends neither Content-Length nor
	// Transfer-Encoding, so the proxy sees a bodiless request, forwards
	// no body, and the audio never leaves the proxy. Waiting for the
	// read deadline to surface that takes a minute, by which time most
	// encoders have already reconnected — so say it while the operator
	// is still looking.
	watchdogDone := make(chan struct{})
	defer close(watchdogDone)
	go func() {
		select {
		case <-watchdogDone:
			return
		case <-time.After(10 * time.Second):
		}
		if totalIn.Load() > 0 {
			return
		}
		logger.L.Warnw("Source connected but has sent no audio after 10s",
			"mount", mount,
			"ip", clientIP,
			"ua", r.Header.Get("User-Agent"),
			"framed_body", sourceHasFramedBody(r),
			"hint", "if this encoder reaches TinyIce through an HTTP reverse proxy (Caddy/nginx), the proxy drops the body of a classic Icecast SOURCE request — point the encoder straight at TinyIce (it can terminate TLS itself) or proxy the port at TCP/stream level instead of HTTP",
		)
	}()

	// Report a ResponseWriter that can't carry a read deadline once,
	// rather than silently running the ingest with no idle timeout: a
	// wrapper that doesn't implement Unwrap makes every call here fail
	// with ErrNotSupported and there is no other symptom until a
	// half-open source parks the goroutine forever.
	deadlineWarned := false
	for {
		if setReadDeadline != nil {
			if err := setReadDeadline(time.Now().Add(sourceReadTimeout)); err != nil && !deadlineWarned {
				deadlineWarned = true
				logger.L.Warnw("Source: read deadline unsupported on this connection; a silent source will not time out",
					"mount", mount, "error", err)
			}
		}
		n, err := src.Read(buf)
		if n > 0 {
			totalIn.Add(int64(n))
			// Sources that declare no bitrate (Traktor over Ogg Vorbis) would
			// show 0k; after a few seconds, publish the measured rate instead.
			if elapsed := time.Since(ingestStart); !bitrateMeasured && elapsed >= 10*time.Second {
				bitrateMeasured = true
				kbps := int(float64(totalIn.Load()) * 8 / 1000 / elapsed.Seconds())
				if stream.SetBitrateIfUnknown(kbps) {
					logger.L.Infow("Source declared no bitrate; using measured rate", "mount", mount, "kbps", kbps)
				}
			}
			stream.Broadcast(buf[:n], s.Relay)
			if sniffer != nil {
				sniffer.Feed(buf[:n])
			}
			if captureHeaders {
				headerBuf = append(headerBuf, buf[:n]...)
				endPos, needMore, abort := relay.FindOggHeaderEnd(headerBuf)
				if abort {
					captureHeaders = false
					headerBuf = nil
				} else if !needMore {
					headers := make([]byte, endPos)
					copy(headers, headerBuf[:endPos])
					stream.StoreOggHead(headers, captureStartOffset+int64(endPos))
					logger.L.Infow("Source: Captured Ogg headers",
						"mount", mount,
						"bytes", len(headers),
						"offset", captureStartOffset+int64(endPos),
					)
					captureHeaders = false
					headerBuf = nil
				}
			}
		}
		if err != nil {
			break
		}
	}
	// A source that connected, authenticated and then delivered nothing
	// is almost always an HTTP reverse proxy in front of us: the classic
	// Icecast source protocol has no Content-Length and no chunked
	// encoding, so the proxy sees a request with no body, forwards none,
	// and the audio never leaves the proxy. The operator otherwise just
	// sees the mount go "degraded" then "dead" with no explanation.
	logger.L.Infow("Source disconnected", "mount", mount, "bytes_in", totalIn.Load())
	s.dispatchWebhook("source_disconnect", map[string]interface{}{
		"mount": mount,
	})
	s.Relay.RemoveStream(mount)
}

// looksLikeUnknownMount reports whether a 404 for this path should count
// toward the vuln-scanner lockout. Anything that is configured as a stream
// (even if no source is currently connected) is a legitimate listener URL;
// browser prefetch paths with static file extensions are also ignored.
func (s *Server) looksLikeUnknownMount(mount string) bool {
	// Known configured mount — always legitimate.
	if _, ok := s.Config.Mounts[mount]; ok {
		return false
	}
	if _, ok := s.Config.AdvancedMounts[mount]; ok {
		return false
	}
	if _, ok := s.Config.VisibleMounts[mount]; ok {
		return false
	}
	if _, ok := s.Config.FallbackMounts[mount]; ok {
		return false
	}
	for _, u := range s.Config.Users {
		if _, ok := u.Mounts[mount]; ok {
			return false
		}
	}
	// Browser prefetch paths — not a stream attempt.
	lower := strings.ToLower(mount)
	if strings.HasPrefix(lower, "/.well-known/") {
		return false
	}
	staticSuffixes := []string{
		".ico", ".png", ".jpg", ".jpeg", ".gif", ".svg", ".webp",
		".css", ".js", ".map", ".json", ".xml", ".txt", ".webmanifest",
		".woff", ".woff2", ".ttf",
	}
	for _, ext := range staticSuffixes {
		if strings.HasSuffix(lower, ext) {
			return false
		}
	}
	return true
}

// isOggContentType returns true if the given HTTP Content-Type indicates an
// Ogg-container stream (Vorbis, Opus, FLAC-in-Ogg, etc.).
func isOggContentType(ct string) bool {
	ct = strings.ToLower(strings.TrimSpace(ct))
	if ct == "" {
		return false
	}
	// Strip any "; charset=..." suffix.
	if idx := strings.Index(ct, ";"); idx >= 0 {
		ct = strings.TrimSpace(ct[:idx])
	}
	switch ct {
	case "application/ogg", "audio/ogg", "audio/opus", "audio/vorbis":
		return true
	}
	// Also recognise vendor-specific shapes like audio/ogg; codecs=opus.
	if strings.HasPrefix(ct, "audio/ogg") || strings.HasPrefix(ct, "application/ogg") {
		return true
	}
	return false
}

func (s *Server) updateSourceMetadata(stream *relay.Stream, mount string, r *http.Request) {
	bitrate := r.Header.Get("Ice-Bitrate")
	if bitrate == "" || bitrate == "N/A" {
		audioInfo := r.Header.Get("Ice-Audio-Info")
		if audioInfo != "" {
			parts := strings.Split(audioInfo, ";")
			for _, part := range parts {
				if strings.HasPrefix(strings.TrimSpace(part), "bitrate=") {
					bitrate = strings.TrimPrefix(strings.TrimSpace(part), "bitrate=")
					break
				}
			}
		}
	}
	isPublic := r.Header.Get("Ice-Public") == "1"
	isVisible := s.Config.VisibleMounts[mount]

	if !isAlreadyMP3(r.Header.Get("Content-Type")) {
		s.TranscoderM.EnsureAutoMP3Transcoders(mount, s.Config.AutoTranscodeMP3Bitrates, s.Config.Transcoders)
	}

	// Per-mount NameOverride from AdvancedMounts: rebrand a stream
	// without poking the encoder. Empty / unset = use the source's
	// Ice-Name as before.
	iceName := r.Header.Get("Ice-Name")
	if adv, ok := s.Config.AdvancedMounts[mount]; ok && adv != nil && adv.NameOverride != "" {
		iceName = adv.NameOverride
	}

	if stream.UpdateMetadata(iceName, r.Header.Get("Ice-Description"), r.Header.Get("Ice-Genre"), r.Header.Get("Ice-Url"), bitrate, r.Header.Get("Content-Type"), isPublic, isVisible) {
		s.dispatchWebhook("metadata_update", map[string]interface{}{
			"mount":        mount,
			"name":         stream.Name,
			"description":  stream.Description,
			"genre":        stream.Genre,
			"current_song": stream.CurrentSong,
		})
	}
}

func (s *Server) handleListener(w http.ResponseWriter, r *http.Request) {
	clientIP := s.clientIP(r)
	if s.isBanned(clientIP) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	// A disabled mount refuses sources (handleSource checks the same
	// map); it must refuse listeners too, or "disabled" only means
	// "nobody new may broadcast".
	if s.Config.DisabledMounts[r.URL.Path] {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	if s.RelayM.HLS(r.URL.Path) != nil {
		http.Redirect(w, r, r.URL.EscapedPath()+"/playlist.m3u8", http.StatusTemporaryRedirect)
		return
	}
	originalMount := r.URL.Path
	mount := originalMount

	if s.Relay.History != nil {
		s.Relay.History.RecordUA(r.Header.Get("User-Agent"), "listener")
	}

	w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	if s.Config.LowLatencyMode {
		w.Header().Set("X-Accel-Buffering", "no")
	}

	flusher, _ := w.(http.Flusher)
	// The subscriber id must stay unique per CONNECTION, so it keeps the
	// raw RemoteAddr (which carries the peer port); only the logged/geo
	// identity is resolved through the trusted-proxy chain.
	id := r.RemoteAddr + "-" + fmt.Sprintf("%d", time.Now().UnixNano())
	logger.L.Infow("Listener connected", "mount", mount, "ip", clientIP, "ua", r.Header.Get("User-Agent"))
	defer logger.L.Infow("Listener disconnected", "mount", mount, "ip", clientIP)

	recoveryTicker := time.NewTicker(10 * time.Second)
	defer recoveryTicker.Stop()

	var primaryFirstSeen time.Time
	icy := &icyState{}

	// served flips once headers + data have gone to this client. It
	// decides what "both primary and fallback are down" means: for a
	// listener mid-stream we wait for either to return (they already
	// have a response; players don't reconnect on their own), but for a
	// fresh connection we answer 404 like a fallback-less mount would.
	// Previously every connection took the wait path, so a station with
	// a fallback configured and both mounts down held every listener
	// request open forever with no headers, never noticed the client
	// hanging up (the loop checked s.done but not r.Context()), and
	// parked one goroutine plus a ticker per player reconnect.
	served := false
	var outageSince time.Time
	const maxOutageWait = 2 * time.Minute

	for {
		select {
		case <-s.done:
			return
		case <-r.Context().Done():
			return
		default:
		}

		if mount != originalMount {
			if _, ok := s.Relay.GetStream(originalMount); ok {
				if primaryFirstSeen.IsZero() {
					primaryFirstSeen = time.Now()
				}
				if time.Since(primaryFirstSeen) >= fallbackHysteresis {
					logger.L.Infow("Primary stream stable, recovering from fallback",
						"mount", originalMount,
						"stable_for", time.Since(primaryFirstSeen),
					)
					mount = originalMount
					primaryFirstSeen = time.Time{}
				}
			} else {
				primaryFirstSeen = time.Time{}
			}
		}

		stream, ok := s.Relay.GetStream(mount)
		if !ok {
			// Follow the fallback only once per pass. FallbackMounts is
			// operator-edited and nothing rejects a cycle (/a -> /b and
			// /b -> /a); with both down the old code hopped between them
			// with no sleep and no response, at 100% of a core, logging
			// "falling back" thousands of times a second.
			fallback, hasFallback := s.Config.FallbackMounts[mount]
			if hasFallback && fallback != mount && mount == originalMount {
				logger.L.Infow("Primary stream down, falling back", "from", mount, "to", fallback)
				mount = fallback
				continue
			}
			if mount != originalMount {
				mount = originalMount
				if served {
					if outageSince.IsZero() {
						outageSince = time.Now()
					}
					if time.Since(outageSince) > maxOutageWait {
						logger.L.Infow("Listener: primary and fallback down too long, dropping", "mount", originalMount)
						return
					}
					select {
					case <-r.Context().Done():
						return
					case <-s.done:
						return
					case <-time.After(1 * time.Second):
					}
					continue
				}
				// Fresh connection with nothing to fall back to: report it.
			}
			// Only count as a scan attempt when the mount is something
			// we've never known — a configured mount that's currently
			// offline is a legitimate listener, not an attacker probing
			// paths. Similarly, obvious non-stream prefetch paths
			// (favicon.ico, manifest.json, *.png …) don't deserve a ban.
			if s.looksLikeUnknownMount(mount) {
				s.recordScanAttempt(clientIP, mount)
			}
			http.NotFound(w, r)
			return
		}

		metaint := 0
		if r.Header.Get("Icy-MetaData") == "1" && !stream.IsOgg() {
			metaint = 16000
			w.Header().Set("icy-metaint", "16000")
		}
		// ICY metadata headers — populated for all listeners regardless of
		// metaint negotiation so non-shoutcast clients (browsers, players)
		// can still surface the station name in their UI. Field reads are
		// single-string copies — same race profile the rest of this file
		// already accepts.
		icyName := stream.Name
		if icyName == "" {
			icyName = s.Config.PageTitle
		}
		icyGenre := stream.Genre
		icyURL := stream.URL
		icyDesc := stream.Description
		icyBR := stream.Bitrate
		icyPub := stream.Public
		w.Header().Set("icy-name", icyName)
		if icyGenre != "" {
			w.Header().Set("icy-genre", icyGenre)
		}
		if icyURL != "" {
			w.Header().Set("icy-url", icyURL)
		}
		if icyDesc != "" {
			w.Header().Set("icy-description", icyDesc)
		}
		if icyBR != "" {
			w.Header().Set("icy-br", icyBR)
		}
		if icyPub {
			w.Header().Set("icy-pub", "1")
		} else {
			w.Header().Set("icy-pub", "0")
		}

		if s.Config.MaxListeners > 0 && stream.ListenersCount() >= s.Config.MaxListeners {
			http.Error(w, "Server Full", http.StatusServiceUnavailable)
			return
		}

		w.Header().Set("Content-Type", stream.ContentType)
		if mount != originalMount {
			w.Header().Set("X-Stream-Status", "fallback")
		} else {
			w.Header().Set("X-Stream-Status", "primary")
		}
		if flusher != nil {
			flusher.Flush()
		}

		served = true
		outageSince = time.Time{}
		if !s.serveStreamData(w, r, stream, id, originalMount, mount, recoveryTicker, metaint, icy) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// fallbackHysteresis is how long the primary mount must be back before a
// listener on its fallback is moved across. Shared by handleListener and
// serveStreamData so the two agree on when a switch is due.
const fallbackHysteresis = 30 * time.Second

// icyState carries the ICY metadata cadence across re-subscribes.
// bytesSentSinceMeta used to be a local, reset to 0 every time
// serveStreamData was re-entered (fallback switch, post-flush recovery).
// The client counts bytes from ITS side and expects a metadata block
// after exactly metaint of them, so restarting our counter mid-connection
// put the block in the wrong place and the client parsed audio as a title
// (audible click plus garbage metadata) from then on.
type icyState struct {
	bytesSentSinceMeta int
}

// maxBurstSize bounds the per-mount burst an admin can configure. The burst
// is a prefix of the mount's circular buffer, so anything beyond it is
// meaningless; the cap keeps a mistyped value from being stored.
const maxBurstSize = 8 * 1024 * 1024

func (s *Server) serveStreamData(w http.ResponseWriter, r *http.Request, stream *relay.Stream, id, originalMount, currentMount string, recoveryTicker *time.Ticker, metaint int, icy *icyState) bool {
	// Burst size defaults to 512 KiB but can be overridden per mount via
	// AdvancedMounts.BurstSize (the "Advanced Mount Settings" UI field).
	// At typical listener bitrates (128–320 kbps) this puts 10–30 seconds
	// of audio into the client's cache on connect, so a ~5 s network stall
	// no longer drains the player's buffer and forces a reconnect.
	burst := 512 * 1024
	if adv, ok := s.Config.AdvancedMounts[currentMount]; ok && adv != nil && adv.BurstSize > 0 {
		burst = adv.BurstSize
		if burst > maxBurstSize {
			burst = maxBurstSize
		}
	}
	offset, signal := stream.Subscribe(id, burst)
	defer stream.Unsubscribe(id)

	// Geo-track this listener for the dashboard map. The full
	// (city, country, lat, lon) tuple is captured here (synchronous
	// mmdb lookup, sub-millisecond) so the deferred Remove uses the
	// SAME tuple we registered with — avoids races where the lookup
	// might briefly differ across calls (DB swap mid-listen) and
	// double-counts.
	listenerGeo := s.GeoTracker.Add(s.clientIP(r), currentMount)
	defer s.GeoTracker.Remove(listenerGeo, currentMount)

	// For Ogg streams (Opus / Vorbis / FLAC-in-Ogg) route all output through
	// a per-listener Ogg page rewriter. It regenerates the bitstream serial,
	// resets the page sequence, and rebases the granule so the listener sees
	// a clean timeline starting near zero — without this, replaying the
	// cached BOS/Tags pages in front of live audio causes a multi-minute
	// granule jump and strict decoders fill the gap with silence / robotic
	// concealment.
	var out io.Writer = w
	var oggRewriter *relay.OggPageRewriter
	if stream.IsOggStream {
		oggRewriter = relay.NewOggPageRewriter(w)
		out = oggRewriter
	}

	if oggHead := stream.GetOggHead(); oggHead != nil {
		if _, err := out.Write(oggHead); err != nil {
			return false
		}
		logger.L.Debugf("Ogg Listener %s: Sending stored headers (%d bytes), then starting burst at %d", id, len(oggHead), offset)
	}

	// Respect the stream's minimum valid offset — set whenever the
	// source reconfigures its codec mid-stream. Without this a listener
	// that subscribes right after an OBS reconfig replays pre-reconfig
	// bytes (old SPS/PPS) and the decoder dies as soon as the new
	// parameters activate.
	if min := stream.GetMinListenerOffset(); min > offset {
		offset = min
	}

	// For raw H.264 video listeners, seek back to the most recent
	// keyframe (so playback doesn't start on a P-frame whose reference
	// frames aren't in the listener's buffer) and prepend the cached
	// SPS/PPS Annex-B headers. Without this the decoder spends the
	// first GOP spamming "non-existing PPS" / "mmco: unref short
	// failure" errors until the next keyframe cycles through.
	isH264, videoHeaders := stream.VideoInfo()
	if isH264 {
		if kf := stream.Buffer.LatestKeyframe(); kf >= 0 && kf > offset {
			offset = kf
		}
		if len(videoHeaders) > 0 {
			if _, err := out.Write(videoHeaders); err != nil {
				return false
			}
			logger.L.Debugf("H264 Listener %s: Sent SPS/PPS (%d bytes), starting at keyframe %d", id, len(videoHeaders), offset)
		}
	}

	// Per-write deadline. Without it, a Write to a slow / dead /
	// half-disconnected listener blocks forever — the handler
	// goroutine sits in TCP-write-blocked state, the listener slot
	// stays registered on the stream, and the conn ends up in
	// CLOSE_WAIT. With many of those accumulating, the runtime ran
	// out of usable handler slots and NEW HTTPS requests started
	// timing out wholesale (recurring "i/o timeout" symptom).
	//
	// 30 s is conservative — typical TCP send to a healthy listener
	// returns in <1 ms; 30 s only fires when the kernel send buffer
	// is full and not draining (i.e. the receiver is gone). On
	// deadline expiry Write returns an error → we exit the handler →
	// Unsubscribe runs → the conn cleans up.
	rc := http.NewResponseController(w)
	const writeTimeout = 30 * time.Second

	// 64 KiB read chunk: we flush after draining the buffer on each signal,
	// so a larger chunk means fewer syscalls / TCP writes per second without
	// adding latency. 4 KiB was causing tiny-segment writes whenever the
	// source broadcast fast.
	buf := make([]byte, 64*1024)
	flusher, _ := w.(http.Flusher)

	lastSong := ""

	consecutiveSkips := 0
	maxConsecutiveSkips := 5

	// Flush-generation tracker. If the stream owner bumps the flush
	// generation (e.g. transcoder encoder restart after a source
	// flap), we snap our offset forward to MinListenerOffset so the
	// listener doesn't replay the stale buffer contents from before
	// the gap. Read once at subscribe time so we only react to bumps
	// that happen AFTER we started reading.
	lastFlushGen := stream.FlushGen()
	var primaryUpSince time.Time

	for {
		select {
		case <-s.done:
			return false
		case <-r.Context().Done():
			return false
		case <-recoveryTicker.C:
			// Hand control back only once the primary has been up long
			// enough that handleListener will really switch to it.
			// Returning on the first tick meant a re-subscribe every 10 s
			// for the whole 30 s hysteresis window — each one re-bursts
			// and re-aligns the listener's offset, so the audio hiccupped
			// three times before anything changed.
			if currentMount != originalMount {
				if _, ok := s.Relay.GetStream(originalMount); ok {
					if primaryUpSince.IsZero() {
						primaryUpSince = time.Now()
					}
					if time.Since(primaryUpSince) >= fallbackHysteresis {
						return true
					}
				} else {
					primaryUpSince = time.Time{}
				}
			}
		case _, ok := <-signal:
			if !ok {
				return true
			}
			if g := stream.FlushGen(); g != lastFlushGen {
				lastFlushGen = g
				if min := stream.GetMinListenerOffset(); min > offset {
					offset = min
					// Reset the ICY meta-interval counter so the
					// 16000-byte boundary stays aligned to the new
					// post-flush byte stream.
					icy.bytesSentSinceMeta = 0
				}
			}
			for {
				readLimit := len(buf)
				if metaint > 0 {
					remaining := metaint - icy.bytesSentSinceMeta
					if remaining < readLimit {
						readLimit = remaining
					}
				}

				n, next, skipped := stream.Buffer.ReadAt(offset, buf[:readLimit])
				if skipped && stream.IsOggStream {
					consecutiveSkips++
					if consecutiveSkips >= maxConsecutiveSkips {
						logger.L.Warnw("Slow listener disconnected (ogg sync skip)",
							"id", id, "mount", currentMount,
							"consecutive_skips", consecutiveSkips,
						)
						return false
					}
					offset = stream.Buffer.FindNextPageBoundaryLocked(next)
					continue
				}
				if n == 0 {
					break
				}
				if skipped {
					atomic.AddInt64(&stream.BytesDropped, next-offset)
					consecutiveSkips++
					if consecutiveSkips >= maxConsecutiveSkips {
						logger.L.Warnw("Slow listener disconnected",
							"id", id, "mount", currentMount,
							"consecutive_skips", consecutiveSkips,
						)
						return false
					}
				} else {
					consecutiveSkips = 0
				}
				offset = next

				_ = rc.SetWriteDeadline(time.Now().Add(writeTimeout))
				if _, err := out.Write(buf[:n]); err != nil {
					return false
				}

				if metaint > 0 {
					icy.bytesSentSinceMeta += n
					if icy.bytesSentSinceMeta >= metaint {
						currentSong := stream.GetCurrentSong()
						meta := ""
						if currentSong != lastSong {
							meta = fmt.Sprintf("StreamTitle='%s';", currentSong)
							lastSong = currentSong
						}

						// The ICY length byte counts 16-byte blocks, so
						// the block can hold at most 255*16 = 4080 bytes.
						// A longer title overflowed byte(l) and the client
						// then read the tail of the title as audio —
						// a burst of noise and a desynchronised stream.
						const maxICYMeta = 255 * 16
						if len(meta) > maxICYMeta {
							meta = meta[:maxICYMeta-2] + "';"
						}
						l := (len(meta) + 15) / 16
						res := make([]byte, 1+l*16)
						res[0] = byte(l)
						copy(res[1:], meta)

						_ = rc.SetWriteDeadline(time.Now().Add(writeTimeout))
						if _, err := w.Write(res); err != nil {
							return false
						}
						icy.bytesSentSinceMeta = 0
					}
				}

				atomic.AddInt64(&s.Relay.BytesOut, int64(n))
				atomic.AddInt64(&stream.BytesOut, int64(n))
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
	}
}

// visibleStreamList builds the StreamInfo array the landing and explore
// pages are bootstrapped with. Both pages used to build it separately and
// had drifted: explore's copy omitted has_video, so a video mount rendered
// there as audio-only and its player opened without picture.
func (s *Server) visibleStreamList() []map[string]interface{} {
	allStreams := s.Relay.Snapshot()
	videoMounts := make(map[string]bool)
	for _, st := range allStreams {
		if strings.HasSuffix(st.MountName, "/video") {
			videoMounts[strings.TrimSuffix(st.MountName, "/video")] = true
		}
	}
	var streamList []map[string]interface{}
	for _, st := range allStreams {
		if st.Visible {
			streamList = append(streamList, map[string]interface{}{
				"mount":     st.MountName,
				"title":     st.CurrentSong,
				"artist":    st.Name,
				"format":    st.ContentType,
				"bitrate":   st.Bitrate,
				"listeners": st.ListenersCount,
				"live":      st.SourceIP != "",
				"has_video": videoMounts[st.MountName] || s.RelayM.HLS(st.MountName) != nil,
			})
		}
	}
	return streamList
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	pageData := s.BasePageData("")
	pageData["streams"] = s.visibleStreamList()
	s.shell.Render(w, "landing", s.Config.PageTitle, pageData)
}

// isAlreadyMP3 returns true if the Content-Type header advertises an MP3
// stream — an auto MP3 transcoder of an mp3 source is wasted CPU.
func isAlreadyMP3(contentType string) bool {
	ct := strings.ToLower(contentType)
	return ct == "audio/mpeg" || ct == "audio/mp3" || strings.HasPrefix(ct, "audio/mpeg;")
}
