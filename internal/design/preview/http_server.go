package preview

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	designrt "github.com/ljx5346-pixel/L-Agent/internal/design/runtime"
)

const (
	previewPrefix      = "/__myagent_preview/"
	previewClientJS    = previewPrefix + "client.js"
	previewEventsPath  = previewPrefix + "events"
	previewStatusPath  = previewPrefix + "status"
	maxHTMLInjectBytes = 16 << 20
	sseHeartbeatPeriod = 25 * time.Second
)

const clientScriptBody = `(() => {
  let mode = 'top';
  try {
    mode = window.self === window.top ? 'top' : 'embed';
  } catch {
    mode = 'embed';
  }
  const es = new EventSource('/__myagent_preview/events?mode=' + encodeURIComponent(mode));
  let initialMode = null;
  es.addEventListener('state', (ev) => {
    try {
      const payload = JSON.parse(ev.data);
      if (initialMode === null) {
        initialMode = payload.servingMode;
        return;
      }
      if (initialMode !== 'live' && payload.servingMode === 'live') {
        window.location.reload();
        return;
      }
      if (payload.reload) {
        window.location.reload();
      }
    } catch {}
  });
})();
`

// 预览客户端选取协议（供 S11 桌面窗格接入）：
//   - 来源：预览页只接受 event.source === window.parent 且 event.origin 在目标 allowedOrigins 内的消息；
//     宿主只向预览 iframe 发送 { type: "myagent:selection", action: "start" | "stop" }。
//   - 默认关闭：未显式收到 start 前不描边、不拦截任何页面交互；allowedOrigins 为空时不注入选取脚本。
//   - 选区有效期：从 start 起有效，直到 stop、Esc、SPA 导航、整页重载、关闭预览或目标节点被移除；
//     失效后自动移除监听与高亮，不写入用户源码。
//   - 预览页回传 { type: "myagent:selection", event: "ready" | "active" | "selected", pageToken,
//     revision, historical, renderedGeneration, selector, tag, role, text, rect, href, timestamp }；
//     S11 必须校验 origin、source、pageToken、revision 与 renderedGeneration，拒绝陈旧或跨稿消息。

type sseStatePayload struct {
	ID                 string `json:"id,omitempty"`
	ServingMode        string `json:"servingMode"`
	Status             string `json:"status"`
	Revision           int    `json:"revision"`
	Historical         bool   `json:"historical"`
	SourceGeneration   int64  `json:"sourceGeneration"`
	ArtifactGeneration int64  `json:"artifactGeneration"`
	Reload             bool   `json:"reload,omitempty"`
}

type sseClient struct {
	ch   chan sseStatePayload
	mode string
}

// Target 代表单个选定稿件（或只读历史版本）的独立回环预览服务器与租约状态。
type Target struct {
	mgr        *Manager
	key        string
	id         string
	name       string
	workspace  string
	dir        string
	revision   int
	historical bool

	ln        net.Listener
	server    *http.Server
	origin    string
	baseURL   string
	serveDone chan struct{}
	closedCh  chan struct{}

	// browserOpenMu 串行化同一预览目标的浏览器唤起与去重判断，防止并发打开多个标签页。
	browserOpenMu sync.Mutex

	mu                    sync.Mutex
	closed                bool
	allowedOrigins        []string
	devURL                string
	status                string
	hasArtifact           bool
	artifactDir           string
	sourceGen             int64
	artifactGen           int64
	artifactStale         bool
	envIssue              *designrt.EnvIssue
	diagnostics           []designrt.Diagnostic
	updatedAt             int64
	runtimeLeaseID        string
	callerLeases          map[string]struct{}
	subs                  map[*sseClient]struct{}
	activeClients         int
	browserClients        int
	embedClients          int
	lastBrowserLaunch     time.Time
	browserLaunchInFlight bool
	disconnectTimer       *time.Timer
	initialConnectTimer   *time.Timer
}

func newTarget(mgr *Manager, key, id, name, workspace, dir string, revision int, historical bool, allowedOrigins []string) (*Target, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("监听独立预览端口失败: %w", err)
	}
	origin := "http://" + ln.Addr().String()
	t := &Target{
		mgr:            mgr,
		key:            key,
		id:             id,
		name:           name,
		workspace:      workspace,
		dir:            dir,
		revision:       revision,
		historical:     historical,
		ln:             ln,
		origin:         origin,
		baseURL:        origin + "/",
		serveDone:      make(chan struct{}),
		closedCh:       make(chan struct{}),
		allowedOrigins: sanitizeAllowedOrigins(allowedOrigins),
		status:         designrt.StatusIdle,
		callerLeases:   make(map[string]struct{}),
		subs:           make(map[*sseClient]struct{}),
		updatedAt:      time.Now().UnixMilli(),
	}
	t.server = &http.Server{
		Handler:           http.HandlerFunc(t.serveHTTP),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		defer close(t.serveDone)
		if err := t.server.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			if mgr.logger != nil {
				mgr.logger.Warn("独立预览服务异常退出", "key", key, "err", err)
			}
		}
	}()
	return t, nil
}

func (t *Target) Origin() string { return t.origin }
func (t *Target) URL() string    { return t.baseURL }

// BeginBrowserOpen 串行判定是否需要唤起系统浏览器；若当前已有活跃浏览器页或刚触发打开则去重返回。
func (t *Target) BeginBrowserOpen(force bool) (shouldLaunch bool, deduplicated bool) {
	t.browserOpenMu.Lock()
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		t.browserOpenMu.Unlock()
		return false, false
	}
	if !force && (t.browserClients > 0 || (!t.lastBrowserLaunch.IsZero() && time.Since(t.lastBrowserLaunch) < t.mgr.browserDedupWindow)) {
		t.mu.Unlock()
		t.browserOpenMu.Unlock()
		return false, true
	}
	t.browserLaunchInFlight = true
	t.mu.Unlock()
	return true, false
}

// FinishBrowserOpen 结束一次浏览器唤起并更新去重时间戳。须与 BeginBrowserOpen(true) 配对调用。
func (t *Target) FinishBrowserOpen(success bool) {
	t.mu.Lock()
	t.browserLaunchInFlight = false
	if success && !t.closed {
		t.lastBrowserLaunch = time.Now()
	}
	t.mu.Unlock()
	t.browserOpenMu.Unlock()
}

func (t *Target) addAllowedOrigins(origins []string) {
	clean := sanitizeAllowedOrigins(origins)
	if len(clean) == 0 {
		return
	}
	t.mu.Lock()
	t.allowedOrigins = mergeOriginLists(t.allowedOrigins, clean)
	t.mu.Unlock()
}

func (t *Target) closeServer() {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return
	}
	t.closed = true
	if t.disconnectTimer != nil {
		t.disconnectTimer.Stop()
		t.disconnectTimer = nil
	}
	if t.initialConnectTimer != nil {
		t.initialConnectTimer.Stop()
		t.initialConnectTimer = nil
	}
	close(t.closedCh)
	t.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = t.server.Shutdown(ctx)
	<-t.serveDone
}

func (t *Target) serveHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case previewClientJS:
		t.handleClientJS(w, r)
		return
	case previewEventsPath:
		t.handleEvents(w, r)
		return
	case previewStatusPath:
		t.handleStatusJSON(w, r)
		return
	}

	if strings.HasPrefix(r.URL.Path, previewPrefix) {
		t.writeErrorResponse(w, http.StatusNotFound, "not found")
		return
	}

	t.mu.Lock()
	historical := t.historical
	devURL := t.devURL
	hasArtifact := t.hasArtifact
	artifactDir := t.artifactDir
	origins := slices.Clone(t.allowedOrigins)
	t.mu.Unlock()

	if !historical && devURL != "" {
		if isWebSocketUpgrade(r) {
			t.proxyWebSocket(w, r, devURL, origins)
			return
		}
		if t.proxyHTTPToDev(w, r, devURL, origins) {
			return
		}
	}

	if hasArtifact && artifactDir != "" {
		t.serveStaticArtifact(w, r, artifactDir, origins, historical)
		return
	}

	t.serveDiagnosticStatusPage(w, r, origins)
}

func (t *Target) handleClientJS(w http.ResponseWriter, r *http.Request) {
	t.mu.Lock()
	origins := slices.Clone(t.allowedOrigins)
	isLive := !t.historical && t.devURL != ""
	meta := selectionMeta{
		Origins:            origins,
		Revision:           t.revision,
		Historical:         t.historical,
		RenderedGeneration: t.artifactGen,
	}
	if isLive {
		meta.RenderedGeneration = t.sourceGen
	}
	t.mu.Unlock()

	applySecurityHeaders(w.Header(), t.origin, origins, isLive)
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = io.WriteString(w, buildPreviewClientScript(meta))
	}
}

func (t *Target) handleStatusJSON(w http.ResponseWriter, r *http.Request) {
	t.mu.Lock()
	origins := slices.Clone(t.allowedOrigins)
	snap := t.statusSnapshotLocked()
	t.mu.Unlock()

	applySecurityHeaders(w.Header(), t.origin, origins, snap.ServingMode == ModeLive)
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(sseStatePayload{
		ID:                 snap.ID,
		ServingMode:        snap.ServingMode,
		Status:             snap.Status,
		Revision:           snap.Revision,
		Historical:         snap.Historical,
		SourceGeneration:   snap.SourceGeneration,
		ArtifactGeneration: snap.ArtifactGeneration,
	})
}

func (t *Target) handleEvents(w http.ResponseWriter, r *http.Request) {
	t.mu.Lock()
	origins := slices.Clone(t.allowedOrigins)
	isLive := !t.historical && t.devURL != ""
	t.mu.Unlock()

	applySecurityHeaders(w.Header(), t.origin, origins, isLive)
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	reqOrigin := strings.TrimSpace(r.Header.Get("Origin"))
	if reqOrigin != "" && reqOrigin != t.origin && !slices.Contains(origins, reqOrigin) {
		http.Error(w, "forbidden origin", http.StatusForbidden)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	mode := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("mode")))
	if mode != "embed" {
		mode = "top"
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	client := &sseClient{
		ch:   make(chan sseStatePayload, 16),
		mode: mode,
	}

	initialPayload, statusSnap := t.registerClient(client)
	defer t.unregisterClient(client)

	if err := writePreviewSSE(w, "state", initialPayload); err != nil {
		return
	}
	flusher.Flush()
	t.mgr.emitStatus(statusSnap)

	heartbeat := time.NewTicker(sseHeartbeatPeriod)
	defer heartbeat.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-t.closedCh:
			return
		case <-heartbeat.C:
			if _, err := io.WriteString(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case payload := <-client.ch:
			if err := writePreviewSSE(w, "state", payload); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func (t *Target) registerClient(c *sseClient) (sseStatePayload, Status) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.disconnectTimer != nil {
		t.disconnectTimer.Stop()
		t.disconnectTimer = nil
	}
	if t.initialConnectTimer != nil {
		t.initialConnectTimer.Stop()
		t.initialConnectTimer = nil
	}
	t.subs[c] = struct{}{}
	t.activeClients++
	if c.mode == "embed" {
		t.embedClients++
	} else {
		t.browserClients++
	}
	return t.sseStateLocked(false), t.statusSnapshotLocked()
}

func (t *Target) unregisterClient(c *sseClient) {
	t.mu.Lock()
	if _, ok := t.subs[c]; !ok {
		t.mu.Unlock()
		return
	}
	delete(t.subs, c)
	if t.activeClients > 0 {
		t.activeClients--
	}
	if c.mode == "embed" {
		if t.embedClients > 0 {
			t.embedClients--
		}
	} else {
		if t.browserClients > 0 {
			t.browserClients--
		}
		if t.browserClients == 0 {
			// 浏览器页已关闭，清除去重窗口以便后续显式或重新打开新标签。
			t.lastBrowserLaunch = time.Time{}
		}
	}
	shouldScheduleGrace := !t.closed && t.activeClients == 0 && len(t.callerLeases) == 0 && t.runtimeLeaseID != ""
	if shouldScheduleGrace {
		t.scheduleDisconnectReleaseLocked(t.mgr.disconnectGrace)
	}
	snap := t.statusSnapshotLocked()
	t.mu.Unlock()

	t.mgr.emitStatus(snap)
}

func (t *Target) scheduleDisconnectReleaseLocked(delay time.Duration) {
	if t.disconnectTimer != nil {
		t.disconnectTimer.Stop()
	}
	t.disconnectTimer = time.AfterFunc(delay, func() {
		t.releaseIfDisconnected("disconnected")
	})
}

func (t *Target) scheduleInitialConnectTimeoutLocked(delay time.Duration) {
	if t.initialConnectTimer != nil {
		t.initialConnectTimer.Stop()
	}
	t.initialConnectTimer = time.AfterFunc(delay, func() {
		t.releaseIfDisconnected("connect_timeout")
	})
}

func (t *Target) releaseIfDisconnected(reason string) {
	t.mu.Lock()
	if t.closed || t.activeClients > 0 || len(t.callerLeases) > 0 || t.runtimeLeaseID == "" {
		t.mu.Unlock()
		return
	}
	leaseID := t.runtimeLeaseID
	t.runtimeLeaseID = ""
	t.devURL = ""
	t.disconnectTimer = nil
	t.initialConnectTimer = nil
	if t.status != designrt.StatusError {
		t.status = designrt.StatusIdle
	}
	t.updatedAt = time.Now().UnixMilli()
	snap := t.statusSnapshotLocked()
	closedEv := ClosedEvent{
		ID:            t.id,
		WorkspacePath: t.workspace,
		Revision:      t.revision,
		Historical:    t.historical,
		PreviewKey:    t.key,
		Reason:        reason,
		Timestamp:     t.updatedAt,
	}
	t.mu.Unlock()

	if leaseID != "" && t.mgr.runtime != nil {
		_, _ = t.mgr.runtime.CloseLease(leaseID, false)
	}
	t.mgr.emitStatus(snap)
	t.mgr.emitClosed(closedEv)
}

func (t *Target) broadcastState(reload bool) {
	t.mu.Lock()
	payload := t.sseStateLocked(reload)
	clients := make([]*sseClient, 0, len(t.subs))
	for c := range t.subs {
		clients = append(clients, c)
	}
	t.mu.Unlock()

	for _, c := range clients {
		select {
		case c.ch <- payload:
		default:
		}
	}
}

func (t *Target) sseStateLocked(reload bool) sseStatePayload {
	return sseStatePayload{
		ServingMode:        t.servingModeLocked(),
		Status:             t.status,
		Revision:           t.revision,
		Historical:         t.historical,
		SourceGeneration:   t.sourceGen,
		ArtifactGeneration: t.artifactGen,
		Reload:             reload,
	}
}

func (t *Target) servingModeLocked() string {
	if t.historical {
		if t.hasArtifact && t.artifactDir != "" {
			return ModeHistorical
		}
		return ModeStatus
	}
	if t.devURL != "" {
		return ModeLive
	}
	if t.hasArtifact && t.artifactDir != "" {
		return ModeStatic
	}
	return ModeStatus
}

func (t *Target) statusSnapshotLocked() Status {
	return Status{
		ID:                 t.id,
		Name:               t.name,
		WorkspacePath:      t.workspace,
		Dir:                t.dir,
		Revision:           t.revision,
		Historical:         t.historical,
		PreviewKey:         t.key,
		URL:                t.baseURL,
		DevURL:             t.devURL,
		Origin:             t.origin,
		ServingMode:        t.servingModeLocked(),
		Status:             t.status,
		ActiveClients:      t.activeClients,
		BrowserClients:     t.browserClients,
		EmbedClients:       t.embedClients,
		HasArtifact:        t.hasArtifact,
		ArtifactDir:        t.artifactDir,
		ArtifactEntry:      artifactEntryPath(t.hasArtifact, t.artifactDir),
		SourceGeneration:   t.sourceGen,
		ArtifactGeneration: t.artifactGen,
		ArtifactStale:      t.artifactStale,
		EnvIssue:           cloneEnvIssue(t.envIssue),
		Diagnostics:        slices.Clone(t.diagnostics),
		UpdatedAt:          t.updatedAt,
	}
}

func (t *Target) proxyHTTPToDev(w http.ResponseWriter, r *http.Request, devURL string, origins []string) bool {
	targetURL, err := url.Parse(devURL)
	if err != nil || targetURL.Host == "" {
		return false
	}

	proxyFailed := false
	proxy := &httputil.ReverseProxy{
		Director: func(req *http.Request) {
			req.URL.Scheme = targetURL.Scheme
			req.URL.Host = targetURL.Host
			req.Host = targetURL.Host
			req.Header.Del("Accept-Encoding")
			if req.Header.Get("Origin") == t.origin {
				req.Header.Set("Origin", targetURL.Scheme+"://"+targetURL.Host)
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			applySecurityHeaders(resp.Header, t.origin, origins, true)
			if resp.StatusCode == http.StatusOK && isHTMLContentType(resp.Header.Get("Content-Type")) {
				raw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxHTMLInjectBytes+1))
				_ = resp.Body.Close()
				if readErr != nil {
					return readErr
				}
				if len(raw) <= maxHTMLInjectBytes {
					raw = injectPreviewClientScript(raw)
				}
				resp.Body = io.NopCloser(bytes.NewReader(raw))
				resp.ContentLength = int64(len(raw))
				resp.Header.Set("Content-Length", strconv.Itoa(len(raw)))
			}
			return nil
		},
		ErrorHandler: func(rw http.ResponseWriter, req *http.Request, proxyErr error) {
			proxyFailed = true
		},
	}

	// 探测或写入前若无法连接 Vite（例如 Vite 刚崩溃重启），回退到静态产物或状态页。
	rec := &fallbackDetectWriter{w: w}
	proxy.ServeHTTP(rec, r)
	if proxyFailed && !rec.wroteHeader {
		return false
	}
	return true
}

type fallbackDetectWriter struct {
	w           http.ResponseWriter
	wroteHeader bool
}

func (f *fallbackDetectWriter) Header() http.Header { return f.w.Header() }
func (f *fallbackDetectWriter) WriteHeader(code int) {
	f.wroteHeader = true
	f.w.WriteHeader(code)
}
func (f *fallbackDetectWriter) Write(p []byte) (int, error) {
	f.wroteHeader = true
	return f.w.Write(p)
}
func (f *fallbackDetectWriter) Flush() {
	if fl, ok := f.w.(http.Flusher); ok {
		fl.Flush()
	}
}

func (t *Target) proxyWebSocket(w http.ResponseWriter, r *http.Request, devURL string, origins []string) {
	targetURL, err := url.Parse(devURL)
	if err != nil || targetURL.Host == "" {
		t.writeErrorResponse(w, http.StatusBadGateway, "upstream unavailable")
		return
	}
	reqOrigin := strings.TrimSpace(r.Header.Get("Origin"))
	if reqOrigin != "" && reqOrigin != t.origin && !slices.Contains(origins, reqOrigin) {
		t.writeErrorResponse(w, http.StatusForbidden, "forbidden websocket origin")
		return
	}

	backendConn, err := net.DialTimeout("tcp", targetURL.Host, 5*time.Second)
	if err != nil {
		t.writeErrorResponse(w, http.StatusBadGateway, "websocket upstream unreachable")
		return
	}

	outReq := r.Clone(r.Context())
	outReq.URL.Scheme = targetURL.Scheme
	outReq.URL.Host = targetURL.Host
	outReq.Host = targetURL.Host
	if reqOrigin != "" {
		outReq.Header.Set("Origin", targetURL.Scheme+"://"+targetURL.Host)
	}

	if err := outReq.Write(backendConn); err != nil {
		_ = backendConn.Close()
		t.writeErrorResponse(w, http.StatusBadGateway, "websocket handshake failed")
		return
	}

	rc := http.NewResponseController(w)
	clientConn, clientBuf, err := rc.Hijack()
	if err != nil {
		_ = backendConn.Close()
		t.writeErrorResponse(w, http.StatusInternalServerError, "websocket hijack unsupported")
		return
	}

	go tunnelWS(backendConn, clientConn, clientBuf)
}

func tunnelWS(backendConn, clientConn net.Conn, clientBuf *bufio.ReadWriter) {
	defer backendConn.Close()
	defer clientConn.Close()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		if clientBuf != nil && clientBuf.Reader.Buffered() > 0 {
			n := clientBuf.Reader.Buffered()
			if pre, err := clientBuf.Reader.Peek(n); err == nil {
				_, _ = backendConn.Write(pre)
				_, _ = clientBuf.Reader.Discard(n)
			}
		}
		_, _ = io.Copy(backendConn, clientConn)
		if tc, ok := backendConn.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(clientConn, backendConn)
		if tc, ok := clientConn.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
	}()
	wg.Wait()
}

func (t *Target) serveStaticArtifact(w http.ResponseWriter, r *http.Request, artifactDir string, origins []string, historical bool) {
	applySecurityHeaders(w.Header(), t.origin, origins, false)
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	root, err := os.OpenRoot(artifactDir)
	if err != nil {
		t.serveDiagnosticStatusPage(w, r, origins)
		return
	}
	defer root.Close()

	clean := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	if clean == "" || clean == "index.html" {
		t.serveStaticIndex(w, r, root)
		return
	}

	if info, statErr := root.Stat(clean); statErr == nil && !info.IsDir() {
		f, openErr := root.Open(clean)
		if openErr == nil {
			defer f.Close()
			ext := filepath.Ext(clean)
			if ct := resolveMimeType(ext); ct != "" {
				w.Header().Set("Content-Type", ct)
			}
			if strings.HasPrefix(clean, "assets/") {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			} else {
				w.Header().Set("Cache-Control", "no-cache")
			}
			http.ServeContent(w, r, clean, info.ModTime(), f)
			return
		}
	}

	// SPA 路由回退到 index.html；带扩展名的缺失静态资源返回 404，避免把 JS/CSS 错误当作 HTML。
	if path.Ext(clean) == "" {
		t.serveStaticIndex(w, r, root)
		return
	}
	http.NotFound(w, r)
}

func (t *Target) serveStaticIndex(w http.ResponseWriter, r *http.Request, root *os.Root) {
	f, err := root.Open("index.html")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxHTMLInjectBytes+1))
	if err != nil {
		http.Error(w, "failed to read index.html", http.StatusInternalServerError)
		return
	}
	if len(raw) <= maxHTMLInjectBytes {
		raw = injectPreviewClientScript(raw)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(raw)
	}
}

func (t *Target) serveDiagnosticStatusPage(w http.ResponseWriter, r *http.Request, origins []string) {
	t.mu.Lock()
	snap := t.statusSnapshotLocked()
	t.mu.Unlock()

	applySecurityHeaders(w.Header(), t.origin, origins, false)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")

	var b strings.Builder
	b.WriteString("<!doctype html><html lang=\"zh-CN\"><head><meta charset=\"utf-8\">")
	b.WriteString("<title>")
	b.WriteString(html.EscapeString(snap.Name))
	b.WriteString(" - 预览状态</title>")
	b.WriteString("<style>body{font-family:system-ui,-apple-system,sans-serif;margin:32px;background:#0f172a;color:#e2e8f0;line-height:1.6}main{max-width:760px;margin:0 auto;background:#1e293b;border:1px solid #334155;border-radius:10px;padding:24px}h1{font-size:18px;margin:0 0 8px}p{margin:6px 0;color:#cbd5e1}pre{background:#020617;padding:12px;border-radius:6px;overflow:auto;color:#fca5a5}.badge{display:inline-block;padding:2px 8px;border-radius:999px;background:#334155;font-size:12px}</style>")
	b.WriteString("</head><body><main>")
	b.WriteString("<h1>")
	b.WriteString(html.EscapeString(snap.Name))
	b.WriteString("</h1>")
	b.WriteString(fmt.Sprintf(`<p><span class="badge">status: %s</span> <span class="badge">revision: %d</span></p>`,
		html.EscapeString(snap.Status), snap.Revision))
	if snap.EnvIssue != nil {
		b.WriteString("<p>环境问题：")
		b.WriteString(html.EscapeString(snap.EnvIssue.Message))
		b.WriteString("</p>")
	}
	if len(snap.Diagnostics) > 0 {
		b.WriteString("<h2>编译与运行诊断</h2>")
		for _, d := range snap.Diagnostics {
			b.WriteString("<pre>")
			loc := d.File
			if d.Line > 0 {
				loc = fmt.Sprintf("%s:%d:%d", d.File, d.Line, d.Column)
			}
			if loc != "" {
				b.WriteString(html.EscapeString(loc) + "\n")
			}
			b.WriteString(html.EscapeString(d.Message))
			if d.Frame != "" {
				b.WriteString("\n" + html.EscapeString(d.Frame))
			}
			b.WriteString("</pre>")
		}
	} else {
		b.WriteString("<p>正在准备独立预览环境，就绪后将自动加载页面...</p>")
	}
	b.WriteString(`<script src="` + previewClientJS + `" defer></script>`)
	b.WriteString("</main></body></html>")

	statusCode := http.StatusOK
	if snap.Status == designrt.StatusError && len(snap.Diagnostics) > 0 {
		statusCode = http.StatusServiceUnavailable
	}
	w.WriteHeader(statusCode)
	if r.Method != http.MethodHead {
		_, _ = io.WriteString(w, b.String())
	}
}

func (t *Target) writeErrorResponse(w http.ResponseWriter, code int, msg string) {
	t.mu.Lock()
	origins := slices.Clone(t.allowedOrigins)
	t.mu.Unlock()
	applySecurityHeaders(w.Header(), t.origin, origins, false)
	http.Error(w, msg, code)
}

func applySecurityHeaders(h http.Header, previewOrigin string, allowedOrigins []string, isLive bool) {
	h.Del("Server")
	h.Del("X-Powered-By")
	h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
	h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
	h.Set("Content-Security-Policy", buildCSP(previewOrigin, allowedOrigins, isLive))
	if len(allowedOrigins) == 0 {
		h.Set("X-Frame-Options", "SAMEORIGIN")
	} else {
		h.Del("X-Frame-Options")
	}
}

func buildCSP(previewOrigin string, allowedOrigins []string, isLive bool) string {
	ancestors := append([]string{"'self'"}, allowedOrigins...)
	scriptSrc := "'self'"
	connectSrc := "'self'"
	if isLive {
		scriptSrc = "'self' 'unsafe-inline'"
		wsOrigin := strings.Replace(previewOrigin, "http://", "ws://", 1)
		connectSrc = fmt.Sprintf("'self' %s %s", wsOrigin, previewOrigin)
	}
	return strings.Join([]string{
		"default-src 'self'",
		"script-src " + scriptSrc,
		"style-src 'self' 'unsafe-inline'",
		"img-src 'self' data: blob:",
		"font-src 'self' data:",
		"connect-src " + connectSrc,
		"object-src 'none'",
		"base-uri 'self'",
		"frame-ancestors " + strings.Join(ancestors, " "),
	}, "; ")
}

func sanitizeAllowedOrigins(origins []string) []string {
	out := make([]string, 0, len(origins))
	seen := make(map[string]struct{}, len(origins))
	for _, raw := range origins {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		u, err := url.Parse(trimmed)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Path != "" && u.Path != "/" {
			continue
		}
		if strings.ContainsAny(trimmed, "; \t\r\n") {
			continue
		}
		canon := u.Scheme + "://" + u.Host
		if _, ok := seen[canon]; !ok {
			seen[canon] = struct{}{}
			out = append(out, canon)
		}
	}
	return out
}

func mergeOriginLists(a, b []string) []string {
	if len(b) == 0 {
		return a
	}
	seen := make(map[string]struct{}, len(a)+len(b))
	out := make([]string, 0, len(a)+len(b))
	for _, item := range a {
		if _, ok := seen[item]; !ok {
			seen[item] = struct{}{}
			out = append(out, item)
		}
	}
	for _, item := range b {
		if _, ok := seen[item]; !ok {
			seen[item] = struct{}{}
			out = append(out, item)
		}
	}
	return out
}

func isWebSocketUpgrade(r *http.Request) bool {
	if !strings.EqualFold(strings.TrimSpace(r.Header.Get("Upgrade")), "websocket") {
		return false
	}
	for _, part := range strings.Split(r.Header.Get("Connection"), ",") {
		if strings.EqualFold(strings.TrimSpace(part), "upgrade") {
			return true
		}
	}
	return false
}

func isHTMLContentType(ct string) bool {
	ct = strings.ToLower(strings.TrimSpace(ct))
	if idx := strings.IndexByte(ct, ';'); idx >= 0 {
		ct = strings.TrimSpace(ct[:idx])
	}
	return ct == "text/html" || ct == "application/xhtml+xml"
}

func injectPreviewClientScript(raw []byte) []byte {
	if bytes.Contains(raw, []byte(previewClientJS)) {
		return raw
	}
	tag := []byte(`<script src="` + previewClientJS + `" defer></script>`)
	lower := bytes.ToLower(raw)
	if idx := bytes.LastIndex(lower, []byte("</body>")); idx >= 0 {
		out := make([]byte, 0, len(raw)+len(tag))
		out = append(out, raw[:idx]...)
		out = append(out, tag...)
		out = append(out, raw[idx:]...)
		return out
	}
	if idx := bytes.LastIndex(lower, []byte("</head>")); idx >= 0 {
		out := make([]byte, 0, len(raw)+len(tag))
		out = append(out, raw[:idx]...)
		out = append(out, tag...)
		out = append(out, raw[idx:]...)
		return out
	}
	out := make([]byte, 0, len(raw)+len(tag))
	out = append(out, raw...)
	out = append(out, tag...)
	return out
}

func writePreviewSSE(w io.Writer, event string, payload sseStatePayload) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, raw)
	return err
}

func resolveMimeType(ext string) string {
	switch strings.ToLower(ext) {
	case ".js", ".mjs":
		return "application/javascript; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".html", ".htm":
		return "text/html; charset=utf-8"
	case ".svg":
		return "image/svg+xml"
	case ".json":
		return "application/json; charset=utf-8"
	case ".wasm":
		return "application/wasm"
	}
	return mime.TypeByExtension(ext)
}

func cloneEnvIssue(in *designrt.EnvIssue) *designrt.EnvIssue {
	if in == nil {
		return nil
	}
	cp := *in
	return &cp
}

var _ = fs.ErrNotExist
