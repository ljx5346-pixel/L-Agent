package desktop

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/windows"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
)

const (
	tokenHeaderName   = "X-MyAgent-Token"
	bridgeRPCTimeout  = 30 * time.Second
	maxRPCBodyBytes   = 16 << 20 // 16 MiB
	sseSubscriberBuf  = 256
	sseHeartbeatEvery = 25 * time.Second
)

// subscribeTopics 是桌面宿主启动时订阅的全部事件主题；涵盖 M0/M1 基础与会话、
// M3 渠道中心增量刷新、M4 内置终端、M4 任务下发/切片/日志观察以及本地设计工作台预览事件。
var subscribeTopics = []string{
	api.TopicConfigChanged,
	api.TopicWorkspaceChanged,
	api.TopicStatusChanged,
	api.TopicDaemonStopping,
	api.TopicEventsOverflow,
	api.TopicSessionCreated,
	api.TopicSessionUpdated,
	api.TopicSessionStream,
	api.TopicSessionEvent,
	api.TopicSessionApproval,
	api.TopicSessionQuestion,
	api.TopicDispatchUpdated,
	api.TopicDispatchFinished,
	api.TopicTaskUpdated,
	api.TopicTaskFinished,
	api.TopicSlicesChanged,
	api.TopicLogwatchLine,
	api.TopicLogwatchStatus,
	api.TopicProvidersChanged,
	api.TopicProviderLogin,
	api.TopicLedgerUpdated,
	api.TopicLedgerComm,
	api.TopicRefreshLog,
	api.TopicTerminalOutput,
	api.TopicTerminalStatus,
	api.TopicTerminalList,
	// 本地设计工作台预览事件：桌面端经 SSE 接收 design.preview.open 后认领并在分屏标签中嵌入独立预览源。
	api.TopicDesignPreviewOpen,
	api.TopicDesignPreviewStatus,
	api.TopicDesignPreviewClosed,
	api.TopicDesignRuntimeStatus,
	api.TopicDesignRuntimeBuild,
	api.TopicDesignRuntimeDiagnostics,
	api.TopicScheduleChanged,
	api.TopicWeixinChanged,
	// 下发器管理会话流式输出与日志事件。
	api.TopicExecutorsSessionStream,
	api.TopicExecutorsSessionEvent,
	// 多窗口单占互斥：daemon 在目录冲突时向占用窗口推送 window.focus 请求置顶激活。
	api.TopicWindowFocus,
	// 任务档案与选型：策略版本、决策与档案变更以及验收评价修订。
	api.TopicSelectionPolicyChanged,
	api.TopicSelectionDecisionChanged,
	api.TopicSelectionArchiveChanged,
	api.TopicTaskReviewChanged,
}

type bridgeConfig struct {
	initialPath string
	gallery     bool
	devURL      string
	conn        *connManager
	log         *slog.Logger
}

type bootstrapResponse struct {
	InitialPath string `json:"initialPath"`
	Gallery     bool   `json:"gallery"`
	Connected   bool   `json:"connected"`
	// Origin 是宿主自身来源，供前端校验窗口消息与认领归属。
	Origin string `json:"origin"`
	// WindowID 是本窗口实例标识（不含端口），认领预览事件时回传。
	WindowID string `json:"windowId"`
	// Workspace 是当前窗口已确认打开的工作目录真实根路径；空串表示尚未选择目录。
	Workspace string `json:"workspace"`
	// 以下字段仅在独立子窗启动时填充，供前端识别窗口身份与承载目标。
	IsPopout       bool   `json:"isPopout,omitempty"`
	PopoutID       string `json:"popoutId,omitempty"`
	PaneID         string `json:"paneId,omitempty"`
	Kind           string `json:"kind,omitempty"`
	DesignID       string `json:"designId,omitempty"`
	DesignRevision int    `json:"designRevision,omitempty"`
	// PaneProps 透传独立窗口创建时携带的其余窗格类型专属标识符（sessionId、termId 等）。
	PaneProps map[string]string `json:"paneProps,omitempty"`
}

type rpcHTTPRequest struct {
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

type rpcHTTPError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

type rpcHTTPResponse struct {
	Result json.RawMessage `json:"result,omitempty"`
	Error  *rpcHTTPError   `json:"error,omitempty"`
}

type windowTitleRequest struct {
	Title    string `json:"title"`
	WindowID string `json:"windowId"`
	PopoutID string `json:"popoutId"`
}

// windowNewRequest 是新桌面窗口请求的请求体。前端 openNewWindow 发送 path，
// 架构文档记作 workspacePath，两个键都接受，避免任一调用方失效。
type windowNewRequest struct {
	Path          string `json:"path"`
	WorkspacePath string `json:"workspacePath"`
}

// bridge 是只监听 127.0.0.1:0 的本地回环 HTTP/SSE 桥接服务。
type bridge struct {
	cfg       bridgeConfig
	log       *slog.Logger
	token     string
	baseURL   string
	devOrigin string
	dist      fs.FS
	fileSrv   http.Handler

	ln         net.Listener
	server     *http.Server
	owner      atomic.Uintptr
	popouts    *popoutManager
	moveWindow func()
	// focusWindow 与 closeWindow 由桌面宿主注入：响应 window.focus 置顶主窗、切换目录后优雅关闭本窗。
	focusWindow func()
	closeWindow func()
	picking     atomic.Bool
	started     atomic.Bool
	serveDone   chan struct{}
	closed      chan struct{}
	closeOnce   sync.Once

	titleMu  sync.RWMutex
	setTitle func(string)

	subsMu sync.RWMutex
	subs   map[chan api.Event]*streamQueue

	// 本轮窗口标识只在内存中生成：随机后缀不含端口且每次启动都不同，
	// 用于设计稿标签去重与认领归属，不写入布局持久化数据。
	windowID string

	// designWorkspace 是当前窗口打开的工作目录，设计稿请求以此为边界校验；
	// designMu 串行化工作目录切换与开稿请求，避免切换项目时串稿。
	designMu        sync.RWMutex
	designWorkspace string

	previewMu     sync.Mutex
	previewLeases map[string]string
}

func newBridge(cfg bridgeConfig) (*bridge, error) {
	if cfg.log == nil {
		cfg.log = slog.New(slog.DiscardHandler)
	}
	dist, err := distFS()
	if err != nil {
		return nil, fmt.Errorf("desktop: load embedded dist: %w", err)
	}
	token, err := generateToken()
	if err != nil {
		return nil, fmt.Errorf("desktop: generate bridge token: %w", err)
	}

	var devOrigin string
	if strings.TrimSpace(cfg.devURL) != "" {
		u, err := url.Parse(strings.TrimSpace(cfg.devURL))
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, fmt.Errorf("desktop: invalid dev-url %q", cfg.devURL)
		}
		devOrigin = u.Scheme + "://" + u.Host
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("desktop: listen loopback: %w", err)
	}

	windowID, err := generateWindowID()
	if err != nil {
		_ = ln.Close()
		return nil, fmt.Errorf("desktop: generate window id: %w", err)
	}

	b := &bridge{
		cfg:             cfg,
		log:             cfg.log,
		token:           token,
		baseURL:         "http://" + ln.Addr().String(),
		devOrigin:       devOrigin,
		dist:            dist,
		fileSrv:         http.FileServer(http.FS(dist)),
		ln:              ln,
		serveDone:       make(chan struct{}),
		closed:          make(chan struct{}),
		subs:            make(map[chan api.Event]*streamQueue),
		windowID:        windowID,
		designWorkspace: normalizeWorkspacePath(cfg.initialPath),
		previewLeases:   make(map[string]string),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/bootstrap", b.handleBootstrap)
	mux.HandleFunc("/api/rpc", b.handleRPC)
	mux.HandleFunc("/api/events", b.handleEvents)
	mux.HandleFunc("/api/window/control", b.handleWindowControl)
	mux.HandleFunc("/api/window/title", b.handleWindowTitle)
	mux.HandleFunc("/api/window/monitors", b.handleWindowMonitors)
	mux.HandleFunc("/api/window/popout/open", b.handlePopoutOpen)
	mux.HandleFunc("/api/window/popout/ready", b.handlePopoutReady)
	mux.HandleFunc("/api/window/popout/focus", b.handlePopoutFocus)
	mux.HandleFunc("/api/window/popout/control", b.handlePopoutControl)
	mux.HandleFunc("/api/window/popout/bounds", b.handlePopoutBounds)
	mux.HandleFunc("/api/window/popout/dock", b.handlePopoutDock)
	mux.HandleFunc("/api/window/popout/close", b.handlePopoutClose)
	mux.HandleFunc("/api/window/popout/state", b.handlePopoutState)
	mux.HandleFunc("/api/window/popout/list", b.handlePopoutList)
	mux.HandleFunc("/api/window/clipboard-files", b.handleClipboardFiles)
	mux.HandleFunc("/api/window/slice-detail", b.handleSliceDetail)
	mux.HandleFunc("/api/window/target", b.handleTarget)
	mux.HandleFunc("/api/window/paste-image", b.handlePasteImage)
	mux.HandleFunc("/api/window/folder", b.handleFolder)
	mux.HandleFunc("/api/window/new", b.openWorkspaceWith(b.spawnDesktopWindow))
	mux.HandleFunc("/api/window/switch", b.handleWindowSwitch)
	mux.HandleFunc("/api/window/vscode", b.openWorkspaceWith(openInVSCode))
	mux.HandleFunc("/api/window/explorer", b.openWorkspaceWith(openInExplorer))
	mux.HandleFunc("/api/design/", b.handleDesign)
	mux.HandleFunc("/api/sessions/", b.handleSessionAttachment)
	mux.HandleFunc("/", b.handleStatic)

	b.server = &http.Server{
		Handler:           b.requireLoopbackHost(mux),
		ReadHeaderTimeout: 10 * time.Second,
	}
	return b, nil
}

// requireLoopbackHost 拒绝 Host 不是本桥接监听地址的请求，阻断 DNS 重绑定。
func (b *bridge) requireLoopbackHost(next http.Handler) http.Handler {
	addr := b.ln.Addr().String()
	_, port, _ := net.SplitHostPort(addr)
	local := net.JoinHostPort("localhost", port)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != addr && !strings.EqualFold(r.Host, local) {
			writeJSONError(w, http.StatusForbidden, http.StatusForbidden, "forbidden host")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func generateToken() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

// Start 在后台协程启动本地 HTTP 服务。
func (b *bridge) Start() {
	if !b.started.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer close(b.serveDone)
		if err := b.server.Serve(b.ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			b.log.Error("本地桥接服务异常退出", "err", err.Error())
		}
	}()
}

// URL 返回本地桥接基址（例如 http://127.0.0.1:54321）。
func (b *bridge) URL() string { return b.baseURL }

// Token 返回本次启动生成的 32 字节随机十六进制令牌。
func (b *bridge) Token() string { return b.token }

// SetTitleHandler 注册更新原生窗口标题的回调。
func (b *bridge) SetTitleHandler(fn func(string)) {
	b.titleMu.Lock()
	b.setTitle = fn
	b.titleMu.Unlock()
}

// Broadcast 将事件非阻塞广播给所有活跃 SSE 订阅者。
func (b *bridge) Broadcast(ev api.Event) {
	if ev.Topic == api.TopicWindowFocus {
		b.handleWindowFocusEvent(ev)
	}
	b.subsMu.RLock()
	defer b.subsMu.RUnlock()
	for ch, queue := range b.subs {
		overflow := &queue.overflow
		if ev.Topic == api.TopicLogwatchLine {
			ch = queue.lines
			overflow = &queue.logOverflow
		}
		select {
		case ch <- ev:
		default:
			if !overflow.Swap(true) {
				b.log.Warn("SSE 缓冲已满，通知窗口补读", "topic", ev.Topic, "seq", ev.Seq)
			}
		}
	}
}

// Close 优雅关闭所有 SSE 流与本地 HTTP 服务，超时后强制断开残留连接避免退出卡死。
func (b *bridge) Close() {
	b.closeOnce.Do(func() {
		close(b.closed)
		if b.started.Load() {
			ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
			defer cancel()
			if err := b.server.Shutdown(ctx); err != nil {
				_ = b.server.Close()
			}
			select {
			case <-b.serveDone:
			case <-time.After(1 * time.Second):
				_ = b.server.Close()
			}
			return
		}
		_ = b.ln.Close()
	})
}

func (b *bridge) verifyToken(got string) bool {
	if len(got) != len(b.token) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(b.token)) == 1
}

// applyCORS 处理同源与 DevURL 跨源访问；非法来源与 OPTIONS 预检在此直接响应并返回 true。
func (b *bridge) applyCORS(w http.ResponseWriter, r *http.Request) bool {
	origin := r.Header.Get("Origin")
	allowed := origin == "" || origin == b.baseURL || (b.devOrigin != "" && origin == b.devOrigin)
	if origin != "" && allowed {
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Vary", "Origin")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, "+tokenHeaderName+", X-MyAgent-Window-Id, X-MyAgent-Popout-Id")
	}
	if !allowed {
		w.WriteHeader(http.StatusForbidden)
		return true
	}
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return true
	}
	return false
}

func (b *bridge) handleBootstrap(w http.ResponseWriter, r *http.Request) {
	if b.applyCORS(w, r) {
		return
	}
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	// 令牌只经宿主导航地址下发；本接口不得向未持有令牌的调用方发放任何身份信息。
	if !b.verifyToken(r.Header.Get(tokenHeaderName)) {
		writeJSONError(w, http.StatusUnauthorized, http.StatusUnauthorized, "unauthorized")
		return
	}
	connected := b.cfg.conn != nil && b.cfg.conn.Connected()
	workspace := b.currentWorkspace()
	resp := bootstrapResponse{
		InitialPath: b.cfg.initialPath,
		Gallery:     b.cfg.gallery,
		Connected:   connected,
		Origin:      b.publicOrigin(),
		WindowID:    b.windowID,
		Workspace:   workspace,
	}
	if popoutID := b.resolveBootstrapPopoutID(r); popoutID != "" && b.popouts != nil {
		if info, ok := b.popouts.lookupByPopoutID(popoutID); ok {
			resp.WindowID = info.WindowID
			resp.IsPopout = true
			resp.PopoutID = info.PopoutID
			resp.PaneID = info.PaneID
			resp.Kind = info.Kind
			resp.DesignID = info.DesignID
			resp.DesignRevision = info.DesignRevision
			resp.PaneProps = info.PaneProps
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, resp)
}

func (b *bridge) resolveBootstrapPopoutID(r *http.Request) string {
	if id := strings.TrimSpace(r.URL.Query().Get("popoutId")); id != "" {
		return id
	}
	if id := strings.TrimSpace(r.Header.Get("X-MyAgent-Popout-Id")); id != "" {
		return id
	}
	ref := strings.TrimSpace(r.Header.Get("Referer"))
	if ref == "" {
		return ""
	}
	u, err := url.Parse(ref)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	refOrigin := u.Scheme + "://" + u.Host
	if refOrigin != b.baseURL && (b.devOrigin == "" || refOrigin != b.devOrigin) {
		return ""
	}
	return strings.TrimSpace(u.Query().Get("popoutId"))
}

func (b *bridge) handleRPC(w http.ResponseWriter, r *http.Request) {
	if b.applyCORS(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !b.verifyToken(r.Header.Get(tokenHeaderName)) {
		writeJSONError(w, http.StatusUnauthorized, http.StatusUnauthorized, "unauthorized")
		return
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRPCBodyBytes))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, api.ErrInvalidRequest, err.Error())
		return
	}
	var req rpcHTTPRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, api.ErrParse, err.Error())
		return
	}
	if strings.TrimSpace(req.Method) == "" {
		writeJSONError(w, http.StatusBadRequest, api.ErrInvalidRequest, "method is required")
		return
	}

	var c *rpc.Client
	if b.cfg.conn != nil {
		c = b.cfg.conn.Client()
	}
	if c == nil {
		writeJSON(w, http.StatusOK, rpcHTTPResponse{
			Error: &rpcHTTPError{Code: api.ErrInternal, Message: "daemon disconnected"},
		})
		return
	}

	params := req.Params
	if len(bytes.TrimSpace(params)) == 0 {
		params = json.RawMessage("{}")
	}

	timeout := bridgeRPCTimeout
	// 项目初始化可包含一次完整的模型生成和多次本地工具调用。
	if req.Method == api.WorkspaceSetup.Name {
		timeout = 5 * time.Minute
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	method := api.Method[json.RawMessage, json.RawMessage]{Name: req.Method}
	res, err := rpc.Call(ctx, c, method, params)
	if err != nil {
		var rpcErr *rpc.Error
		if errors.As(err, &rpcErr) {
			writeJSON(w, http.StatusOK, rpcHTTPResponse{
				Error: &rpcHTTPError{Code: rpcErr.Code, Message: rpcErr.Message, Data: rpcErr.Data},
			})
			return
		}
		writeJSON(w, http.StatusOK, rpcHTTPResponse{
			Error: &rpcHTTPError{Code: api.ErrInternal, Message: err.Error()},
		})
		return
	}
	if len(res) == 0 {
		res = json.RawMessage("null")
	}
	writeJSON(w, http.StatusOK, rpcHTTPResponse{Result: res})
}

func (b *bridge) handleEvents(w http.ResponseWriter, r *http.Request) {
	if b.applyCORS(w, r) {
		return
	}
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	tok := r.URL.Query().Get("token")
	if tok == "" {
		tok = r.Header.Get(tokenHeaderName)
	}
	if !b.verifyToken(tok) {
		writeJSONError(w, http.StatusUnauthorized, http.StatusUnauthorized, "unauthorized")
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSONError(w, http.StatusInternalServerError, api.ErrInternal, "streaming unsupported")
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	ch := make(chan api.Event, sseSubscriberBuf)
	queue := &streamQueue{lines: make(chan api.Event, sseSubscriberBuf)}
	b.subsMu.Lock()
	b.subs[ch] = queue
	b.subsMu.Unlock()
	defer func() {
		b.subsMu.Lock()
		delete(b.subs, ch)
		b.subsMu.Unlock()
	}()

	initTopic := TopicBridgeDisconnected
	if b.cfg.conn != nil && b.cfg.conn.Connected() {
		initTopic = TopicBridgeConnected
	}
	if err := writeSSEEvent(w, api.Event{Topic: initTopic}); err != nil {
		return
	}
	flusher.Flush()

	heartbeat := time.NewTicker(sseHeartbeatEvery)
	defer heartbeat.Stop()
	// 每帧最多发送一批日志，控制事件和终端输出不等待批次攒满。
	logs := time.NewTicker(16 * time.Millisecond)
	defer logs.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-b.closed:
			return
		case <-heartbeat.C:
			if _, err := io.WriteString(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case <-logs.C:
			n := len(queue.lines)
			lost := queue.logOverflow.Swap(false)
			if n == 0 && !lost {
				continue
			}
			batch := make([]json.RawMessage, 0, n)
			for range n {
				batch = append(batch, (<-queue.lines).Data)
			}
			data, err := json.Marshal(struct {
				Lines []json.RawMessage `json:"lines"`
				Lost  bool              `json:"lost"`
			}{batch, lost})
			if err != nil || writeSSEEvent(w, api.Event{Topic: api.TopicLogwatchLine, Data: data}) != nil {
				return
			}
			flusher.Flush()
		case ev := <-ch:
			if err := writeSSEEvent(w, ev); err != nil {
				return
			}
			// 慢窗口可能连溢出通知都收不到，直接在下一次成功写出时补发一次。
			if queue.overflow.Swap(false) {
				if err := writeSSEEvent(w, api.Event{Topic: api.TopicEventsOverflow}); err != nil {
					return
				}
			}
			flusher.Flush()
		}
	}
}

// 每个窗口单独记录两类丢失，日志拥塞时只补读日志流。
type streamQueue struct {
	lines       chan api.Event
	overflow    atomic.Bool
	logOverflow atomic.Bool
}

func (b *bridge) authorizeWindowRequest(w http.ResponseWriter, r *http.Request) bool {
	if b.applyCORS(w, r) {
		return false
	}
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, http.StatusMethodNotAllowed, "method not allowed")
		return false
	}
	if !b.verifyToken(r.Header.Get(tokenHeaderName)) {
		writeJSONError(w, http.StatusUnauthorized, http.StatusUnauthorized, "unauthorized")
		return false
	}

	return true
}

func (b *bridge) handleWindowTitle(w http.ResponseWriter, r *http.Request) {
	if !b.authorizeWindowRequest(w, r) {
		return
	}
	var req windowTitleRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, api.ErrInvalidRequest, err.Error())
		return
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = "L"
	}

	targetWindowID := strings.TrimSpace(req.WindowID)
	if targetWindowID == "" {
		targetWindowID = strings.TrimSpace(r.URL.Query().Get("windowId"))
	}
	if targetWindowID == "" {
		targetWindowID = strings.TrimSpace(r.Header.Get("X-MyAgent-Window-Id"))
	}
	targetPopoutID := strings.TrimSpace(req.PopoutID)
	if targetPopoutID == "" {
		targetPopoutID = strings.TrimSpace(r.URL.Query().Get("popoutId"))
	}
	if targetPopoutID == "" {
		targetPopoutID = strings.TrimSpace(r.Header.Get("X-MyAgent-Popout-Id"))
	}
	if targetPopoutID != "" || (targetWindowID != "" && targetWindowID != b.windowID) {
		if b.popouts == nil {
			writeJSONError(w, http.StatusConflict, http.StatusConflict, "独立窗口宿主尚未就绪")
			return
		}
		found, err := b.popouts.setTitle(r.Context(), targetPopoutID, targetWindowID, title)
		if err != nil {
			writeJSONError(w, http.StatusConflict, http.StatusConflict, err.Error())
			return
		}
		if !found {
			writeJSONError(w, http.StatusNotFound, http.StatusNotFound, "未找到对应独立窗口")
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}

	b.titleMu.RLock()
	fn := b.setTitle
	b.titleMu.RUnlock()
	if fn != nil {
		fn(title)
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (b *bridge) openWorkspaceWith(open func(string) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if b.applyCORS(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		if !b.verifyToken(r.Header.Get(tokenHeaderName)) {
			writeJSONError(w, http.StatusUnauthorized, http.StatusUnauthorized, "unauthorized")
			return
		}

		var req windowNewRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, api.ErrInvalidRequest, err.Error())
			return
		}
		workspacePath := strings.TrimSpace(req.Path)
		if workspacePath == "" {
			workspacePath = strings.TrimSpace(req.WorkspacePath)
		}

		if err := open(workspacePath); err != nil {
			writeJSONError(w, http.StatusInternalServerError, api.ErrInternal, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}
}

// windowSwitchRequest 是 POST /api/window/switch 的请求体；path 与 workspacePath 都接受，
// 空串表示切回“选择工作目录”初始页。
type windowSwitchRequest struct {
	Path          string `json:"path"`
	WorkspacePath string `json:"workspacePath"`
}

// claimWindowWorkspace 以本窗标识向 daemon 申领工作目录登记；空 workspacePath 表示释放本窗登记。
func (b *bridge) claimWindowWorkspace(ctx context.Context, workspacePath string, focusOnConflict bool) (api.WindowClaimResult, error) {
	var c *rpc.Client
	if b.cfg.conn != nil {
		c = b.cfg.conn.Client()
	}
	if c == nil {
		return api.WindowClaimResult{}, errors.New("daemon disconnected")
	}
	callCtx, cancel := context.WithTimeout(ctx, bridgeRPCTimeout)
	defer cancel()
	return rpc.Call(callCtx, c, api.WindowClaim, api.WindowClaimParams{
		WindowID:        b.windowID,
		WorkspacePath:   workspacePath,
		FocusOnConflict: focusOnConflict,
	})
}

// handleWindowFocusEvent 处理 daemon 下发的 window.focus 事件：仅当负载指向本窗口时才置顶激活主窗。
func (b *bridge) handleWindowFocusEvent(ev api.Event) {
	if len(ev.Data) == 0 {
		return
	}
	var payload api.WindowFocusEvent
	if err := json.Unmarshal(ev.Data, &payload); err != nil {
		b.log.Warn("解析 window.focus 事件失败", "err", err.Error())
		return
	}
	if strings.TrimSpace(payload.WindowID) != b.windowID {
		return
	}
	if b.focusWindow != nil {
		b.focusWindow()
	}
}

// reclaimWorkspaceOnReconnect 在 daemon 连接就绪或重连后重申领本窗当前工作区，
// 避免 daemon 重启或断线重连后丢失目录登记。
func (b *bridge) reclaimWorkspaceOnReconnect() {
	workspace := b.currentWorkspace()
	if workspace == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), bridgeRPCTimeout)
		defer cancel()
		res, err := b.claimWindowWorkspace(ctx, workspace, false)
		if err != nil {
			b.log.Warn("重连后重新申领工作区失败", "workspace", workspace, "err", err.Error())
			return
		}
		if res.Conflict {
			b.log.Warn("重连后重新申领工作区发生冲突", "workspace", workspace, "owner", res.OwnerWindowID)
		}
	}()
}

// claimInitialWorkspace 在创建窗口前为启动参数指定的工作目录申领单占登记；
// 返回 conflict 为 true 时说明该目录已被另一在线窗口打开，调用方应优雅退出。
func (b *bridge) claimInitialWorkspace(ctx context.Context, workspacePath string) (conflict bool, err error) {
	res, err := b.claimWindowWorkspace(ctx, workspacePath, true)
	if err != nil {
		return false, err
	}
	return res.Conflict, nil
}

// handleWindowSwitch 以“拉起新进程 + 优雅关闭当前窗口”的方式切换工作区。
// 目标目录已被其他窗口占用时只激活对方窗口，本窗保持打开。
func (b *bridge) handleWindowSwitch(w http.ResponseWriter, r *http.Request) {
	if !b.authorizeWindowRequest(w, r) {
		return
	}
	var req windowSwitchRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, api.ErrInvalidRequest, err.Error())
		return
	}
	raw := strings.TrimSpace(req.Path)
	if raw == "" {
		raw = strings.TrimSpace(req.WorkspacePath)
	}
	target := normalizeWorkspacePath(raw)
	current := b.currentWorkspace()

	if target != "" {
		if err := validateWorkspaceDirectory(target); err != nil {
			writeJSONError(w, http.StatusBadRequest, api.ErrInvalidParams, err.Error())
			return
		}
		if strings.EqualFold(target, current) {
			writeJSON(w, http.StatusOK, map[string]any{"switched": false, "workspace": current})
			return
		}
	}

	if target != "" {
		occupied, ownerWindowID := b.workspaceOccupiedByOther(r.Context(), target)
		if occupied {
			// 用本窗 windowID 申领目标目录会直接冲突且不改动本窗已有登记，同时按需广播 window.focus 激活对方窗口。
			if _, err := b.claimWindowWorkspace(r.Context(), target, true); err != nil {
				b.log.Warn("激活占用窗口失败", "workspace", target, "owner", ownerWindowID, "err", err.Error())
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"switched":        false,
				"focusedExisting": true,
				"workspace":       target,
			})
			return
		}
	}

	if err := b.spawnDesktopWindow(target); err != nil {
		writeJSONError(w, http.StatusInternalServerError, api.ErrInternal, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"switched": true, "workspace": target})
	// 延迟一小段时间再关闭本窗，确保上面的 HTTP 响应先发回前端。
	go func() {
		time.Sleep(100 * time.Millisecond)
		if b.closeWindow != nil {
			b.closeWindow()
		}
	}()
}

// workspaceOccupiedByOther 查询目标目录是否已被其他在线窗口精确占用。
func (b *bridge) workspaceOccupiedByOther(ctx context.Context, target string) (bool, string) {
	var c *rpc.Client
	if b.cfg.conn != nil {
		c = b.cfg.conn.Client()
	}
	if c == nil {
		return false, ""
	}
	callCtx, cancel := context.WithTimeout(ctx, bridgeRPCTimeout)
	defer cancel()
	res, err := rpc.Call(callCtx, c, api.WindowResolveWorkspace, api.WindowResolveWorkspaceParams{Path: target})
	if err != nil {
		b.log.Warn("查询工作区占用失败，按未占用处理", "workspace", target, "err", err.Error())
		return false, ""
	}
	if !res.Matched || strings.EqualFold(res.WindowID, b.windowID) {
		return false, ""
	}
	if !strings.EqualFold(normalizeWorkspacePath(res.WorkspacePath), target) {
		return false, ""
	}
	return true, res.WindowID
}

func validateWorkspaceDirectory(workspacePath string) error {
	if info, err := os.Stat(workspacePath); err != nil || !info.IsDir() || !filepath.IsAbs(workspacePath) {
		return fmt.Errorf("工作目录不可用：%s", workspacePath)
	}

	return nil
}

func openInExplorer(workspacePath string) error {
	if err := validateWorkspaceDirectory(workspacePath); err != nil {
		return err
	}
	cmd := exec.Command("explorer.exe", workspacePath)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动文件资源管理器失败：%w", err)
	}
	// 资源管理器可能复用已有窗口，异步等待启动进程退出以回收句柄。
	go func() { _ = cmd.Wait() }()
	return nil
}

func openInVSCode(workspacePath string) error {
	if err := validateWorkspaceDirectory(workspacePath); err != nil {
		return err
	}

	return launchCode("--new-window", workspacePath)
}

func launchCode(args ...string) error {
	// Windows 安装器把 bin 下的 code.cmd 加入 PATH。直接启动上一级的 Code.exe，避免目录名被命令解释器展开。
	var candidates []string
	if cli, err := exec.LookPath("code.cmd"); err == nil {
		candidates = append(candidates, filepath.Join(filepath.Dir(cli), "..", "Code.exe"))
	}
	if exe, err := exec.LookPath("Code.exe"); err == nil {
		candidates = append(candidates, exe)
	}
	for _, root := range []string{filepath.Join(os.Getenv("LOCALAPPDATA"), "Programs"), os.Getenv("ProgramFiles")} {
		if filepath.IsAbs(root) {
			candidates = append(candidates, filepath.Join(root, "Microsoft VS Code", "Code.exe"))
		}
	}
	for _, exe := range candidates {
		if info, err := os.Stat(exe); err != nil || info.IsDir() {
			continue
		}
		cmd := exec.Command(exe, args...)
		if err := cmd.Start(); err != nil {
			return fmt.Errorf("启动 VS Code 失败：%w", err)
		}
		go func() { _ = cmd.Wait() }()
		return nil
	}
	return errors.New("未找到 VS Code，请安装或将其 bin 目录加入 PATH")
}

// spawnDesktopWindow 以独立子进程拉起一个新的桌面窗口：
// 工作目录作为位置参数传入，devURL 模式下透传 --dev-url 让新窗口连同一个前端开发服务器。
func (b *bridge) spawnDesktopWindow(workspacePath string) error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("无法确定可执行文件路径：%w", err)
	}

	args := make([]string, 0, 3)
	if strings.TrimSpace(b.cfg.devURL) != "" {
		args = append(args, "--dev-url", b.cfg.devURL)
	}
	if workspacePath != "" {
		args = append(args, workspacePath)
	}

	cmd := exec.Command(exe, args...)
	// 与 daemon start 一样脱离当前进程启动：新窗口不继承控制台，关闭发起窗口不会带走它。
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP,
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动新桌面窗口失败：%w", err)
	}
	// 不等待子进程退出，但必须 Wait 回收句柄，否则每开一个窗口泄漏一个进程句柄。
	go func() { _ = cmd.Wait() }()
	return nil
}

func (b *bridge) handleSessionAttachment(w http.ResponseWriter, r *http.Request) {
	if b.applyCORS(w, r) {
		return
	}
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	tok := r.URL.Query().Get("token")
	if tok == "" {
		tok = r.Header.Get(tokenHeaderName)
	}
	if !b.verifyToken(tok) {
		writeJSONError(w, http.StatusUnauthorized, http.StatusUnauthorized, "unauthorized")
		return
	}

	rest := strings.TrimPrefix(r.URL.Path, "/api/sessions/")
	parts := strings.Split(rest, "/")
	if len(parts) != 3 || parts[1] != "attachments" {
		writeJSONError(w, http.StatusNotFound, http.StatusNotFound, "not found")
		return
	}
	sessionID, attachmentID := parts[0], parts[2]
	if !isSafeIdentifier(sessionID) || !isSafeIdentifier(attachmentID) {
		writeJSONError(w, http.StatusBadRequest, api.ErrInvalidParams, "invalid sessionId or attachmentId")
		return
	}

	var c *rpc.Client
	if b.cfg.conn != nil {
		c = b.cfg.conn.Client()
	}
	if c == nil {
		writeJSONError(w, http.StatusServiceUnavailable, api.ErrInternal, "daemon disconnected")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), bridgeRPCTimeout)
	defer cancel()
	res, err := rpc.Call(ctx, c, api.SessionAttachmentGet, api.SessionAttachmentGetParams{
		SessionID:    sessionID,
		AttachmentID: attachmentID,
	})
	if err != nil {
		status := http.StatusInternalServerError
		code := api.ErrInternal
		var rpcErr *rpc.Error
		if errors.As(err, &rpcErr) {
			code = rpcErr.Code
			switch rpcErr.Code {
			case api.ErrInvalidParams:
				status = http.StatusBadRequest
			case api.ErrSessionNotFound, api.ErrRequestNotFound:
				status = http.StatusNotFound
			}
		}
		writeJSONError(w, status, code, err.Error())
		return
	}

	raw, err := base64.StdEncoding.DecodeString(res.DataBase64)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, api.ErrInternal, "invalid attachment payload")
		return
	}

	mediaType := strings.TrimSpace(res.MediaType)
	if mediaType == "" {
		mediaType = "application/octet-stream"
	}
	baseMIME := strings.ToLower(mediaType)
	if idx := strings.IndexByte(baseMIME, ';'); idx >= 0 {
		baseMIME = strings.TrimSpace(baseMIME[:idx])
	}
	if baseMIME == "image/svg+xml" || baseMIME == "text/html" || baseMIME == "application/xhtml+xml" {
		writeJSONError(w, http.StatusUnsupportedMediaType, api.ErrInvalidParams, "unsupported attachment media type")
		return
	}

	w.Header().Set("Content-Type", mediaType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	w.Header().Set("Content-Length", strconv.Itoa(len(raw)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}

func isSafeIdentifier(id string) bool {
	if len(id) == 0 || len(id) > 128 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if !isAlphaNum && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

func (b *bridge) handleStatic(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		writeJSONError(w, http.StatusNotFound, http.StatusNotFound, "not found")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeJSONError(w, http.StatusMethodNotAllowed, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	clean := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	if clean != "" {
		if info, err := fs.Stat(b.dist, clean); err == nil && !info.IsDir() {
			b.fileSrv.ServeHTTP(w, r)
			return
		}
	}

	// SPA 回退到 index.html。
	data, err := fs.ReadFile(b.dist, "index.html")
	if err != nil {
		http.Error(w, "index.html not found", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}

func writeSSEEvent(w io.Writer, ev api.Event) error {
	payload, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	if ev.Seq > 0 {
		if _, err := fmt.Fprintf(w, "id: %d\n", ev.Seq); err != nil {
			return err
		}
	}
	_, err = fmt.Fprintf(w, "data: %s\n\n", payload)
	return err
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONError(w http.ResponseWriter, status, code int, msg string) {
	writeJSON(w, status, rpcHTTPResponse{
		Error: &rpcHTTPError{Code: code, Message: msg},
	})
}

/* ==================== 本地设计工作台桥接 ==================== */

// designRequest 是前端调用设计稿桥接接口的统一请求体。
// WorkspacePath 是本窗口当前工作目录，Host 是发起调用的页面 Origin；
// 两者都只用于与宿主记录交叉校验，不作为越权凭据。
type designRequest struct {
	WorkspacePath string `json:"workspacePath"`
	Host          string `json:"host"`
	WindowID      string `json:"windowId"`
	ID            string `json:"id"`
	Revision      int    `json:"revision"`
	LeaseID       string `json:"leaseId"`
	OpenID        string `json:"openId"`
	SessionID     string `json:"sessionId"`
	Page          string `json:"page"`
	LeaseOwner    string `json:"leaseOwner"`
	Target        string `json:"target"`
	ForceBrowser  bool   `json:"forceBrowser"`
	Offline       bool   `json:"offline"`
	Async         bool   `json:"async"`
	// 以下字段供 S14 历史、恢复与分叉控制接口使用。
	ExpectedRevision int    `json:"expectedRevision"`
	Name             string `json:"name"`
}

// designResponse 是设计稿桥接接口的统一响应体，错误时 Error 非空。
type designResponse struct {
	Result json.RawMessage `json:"result,omitempty"`
	Error  *rpcHTTPError   `json:"error,omitempty"`
}

// generateWindowID 生成本轮窗口实例标识：随机 16 进制后缀不含临时端口，每次启动唯一。
func generateWindowID() (string, error) {
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return "win-" + hex.EncodeToString(raw[:]), nil
}

// normalizeWorkspacePath 统一工作目录写法，便于跨平台比较；空串保持空串。
func normalizeWorkspacePath(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if abs, err := filepath.Abs(trimmed); err == nil {
		trimmed = abs
	}
	return filepath.Clean(trimmed)
}

// currentWorkspace 返回当前窗口已确认打开的工作目录。
func (b *bridge) currentWorkspace() string {
	b.designMu.RLock()
	defer b.designMu.RUnlock()
	return b.designWorkspace
}

// publicOrigin 返回本窗口页面自身的来源：开发模式取 devURL，生产模式取本地桥接基址。
// 该来源随端口变化，只用于运行时来源校验，不写入持久化布局。
func (b *bridge) publicOrigin() string {
	if b.devOrigin != "" {
		return b.devOrigin
	}
	return b.baseURL
}

// handleDesign 接入设计稿工作台桥接：稿件列表、打开预览、领取/释放租约、状态、打开认领与会话绑定。
func (b *bridge) handleDesign(w http.ResponseWriter, r *http.Request) {
	if b.applyCORS(w, r) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !b.verifyToken(r.Header.Get(tokenHeaderName)) {
		writeJSONError(w, http.StatusUnauthorized, http.StatusUnauthorized, "unauthorized")
		return
	}
	req, err := decodeDesignRequest(w, r)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, api.ErrInvalidRequest, err.Error())
		return
	}

	action := strings.TrimPrefix(r.URL.Path, "/api/design/")
	switch action {
	case "list":
		b.designList(w, r, req)
	case "open":
		b.designOpen(w, r, req)
	case "claim":
		b.designClaim(w, r, req)
	case "lease/close":
		b.designCloseLease(w, r, req)
	case "status":
		b.designStatus(w, r, req)
	case "history":
		b.designHistory(w, r, req)
	case "snapshot":
		b.designSnapshot(w, r, req)
	case "restore":
		b.designRestore(w, r, req)
	case "fork":
		b.designFork(w, r, req)
	case "session":
		b.designBindSession(w, req)
	default:
		writeJSONError(w, http.StatusNotFound, http.StatusNotFound, "not found")
	}
}

func decodeDesignRequest(w http.ResponseWriter, r *http.Request) (designRequest, error) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	if err != nil {
		return designRequest{}, err
	}
	var req designRequest
	if len(bytes.TrimSpace(body)) > 0 {
		if err := json.Unmarshal(body, &req); err != nil {
			return designRequest{}, fmt.Errorf("invalid request body: %w", err)
		}
	}
	return req, nil
}

// authorizeWorkspace 校验请求携带的工作目录与宿主记录一致；调用方只能操作当前窗口的工作区。
func (b *bridge) authorizeWorkspace(req designRequest) (string, error) {
	current := b.currentWorkspace()
	if current == "" {
		return "", errors.New("当前窗口尚未打开工作目录")
	}
	got := normalizeWorkspacePath(req.WorkspacePath)
	if got == "" {
		return current, nil
	}
	if !strings.EqualFold(got, current) {
		return "", errors.New("请求的工作目录与当前窗口不一致")
	}
	return current, nil
}

// verifyCallerOriginAndWindow 校验页面 Origin 与窗口实例标识（含主窗口与已注册的独立窗口）。
func (b *bridge) verifyCallerOriginAndWindow(host, windowID string) bool {
	if trimmed := strings.TrimSpace(host); trimmed != "" && trimmed != b.publicOrigin() {
		return false
	}
	if trimmed := strings.TrimSpace(windowID); trimmed != "" {
		if trimmed == b.windowID {
			return true
		}
		if b.popouts != nil {
			if _, ok := b.popouts.lookupByWindowID(trimmed); ok {
				return true
			}
		}
		return false
	}
	return true
}

// verifyHost 在请求显式携带页面 Origin 或窗口标识时，校验其与宿主自身或活动独立窗口一致。
// 页面 Origin 由浏览器在 CORS 允许范围内决定，窗口标识由宿主 bootstrap 下发，两者都不可伪造。
func (b *bridge) verifyHost(req designRequest) bool {
	return b.verifyCallerOriginAndWindow(req.Host, req.WindowID)
}

func (b *bridge) callerWindowID(req designRequest) string {
	if trimmed := strings.TrimSpace(req.WindowID); trimmed != "" {
		return trimmed
	}
	return b.windowID
}

func (b *bridge) designClient() (*rpc.Client, error) {
	var c *rpc.Client
	if b.cfg.conn != nil {
		c = b.cfg.conn.Client()
	}
	if c == nil {
		return nil, errors.New("daemon disconnected")
	}
	return c, nil
}

// designList 列出当前工作区的设计稿，前端只展示该工作区的稿件，避免跨项目串稿。
func (b *bridge) designList(w http.ResponseWriter, r *http.Request, req designRequest) {
	b.designMu.RLock()
	defer b.designMu.RUnlock()
	workspace, err := b.authorizeWorkspace(req)
	if err != nil {
		writeJSONError(w, http.StatusConflict, api.ErrInvalidRequest, err.Error())
		return
	}
	if !b.verifyHost(req) {
		writeJSONError(w, http.StatusForbidden, api.ErrInvalidRequest, "来源与桌面窗口不一致")
		return
	}
	c, err := b.designClient()
	if err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, api.ErrInternal, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), bridgeRPCTimeout)
	defer cancel()
	res, err := rpc.Call(ctx, c, api.DesignList, api.DesignListParams{WorkspacePath: workspace})
	if err != nil {
		writeDesignRPCError(w, err)
		return
	}
	out := res
	if out.Items == nil {
		out.Items = []api.DesignSummary{}
	}
	writeJSON(w, http.StatusOK, designResponse{Result: mustRawJSON(out)})
}

// designOpen 打开或聚焦稿件预览：向 daemon 申请独立预览源，并把本窗口记为调用方与允许嵌入来源。
func (b *bridge) designOpen(w http.ResponseWriter, r *http.Request, req designRequest) {
	b.designMu.RLock()
	defer b.designMu.RUnlock()
	workspace, err := b.authorizeWorkspace(req)
	if err != nil {
		writeJSONError(w, http.StatusConflict, api.ErrInvalidRequest, err.Error())
		return
	}
	if !b.verifyHost(req) {
		writeJSONError(w, http.StatusForbidden, api.ErrInvalidRequest, "来源与桌面窗口不一致")
		return
	}
	if strings.TrimSpace(req.ID) == "" {
		writeJSONError(w, http.StatusBadRequest, api.ErrInvalidParams, "id is required")
		return
	}
	c, err := b.designClient()
	if err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, api.ErrInternal, err.Error())
		return
	}

	callerID := b.callerWindowID(req)
	leaseOwner := strings.TrimSpace(req.LeaseOwner)
	target := normalizeDesignTarget(req.Target)
	if leaseOwner == "" && (target == api.DesignPreviewTargetNone || target == api.DesignPreviewTargetDesktop) {
		// 桌面内嵌或认领路径由调用方所在窗口持有租约，关闭标签时再释放。
		leaseOwner = "desktop:" + callerID
	}
	ctx, cancel := context.WithTimeout(r.Context(), bridgeRPCTimeout)
	defer cancel()
	params := api.DesignPreviewOpenParams{
		WorkspacePath:  workspace,
		ID:             strings.TrimSpace(req.ID),
		Revision:       req.Revision,
		Target:         target,
		SessionID:      strings.TrimSpace(req.SessionID),
		Page:           strings.TrimSpace(req.Page),
		LeaseOwner:     leaseOwner,
		AllowedOrigins: []string{b.publicOrigin()},
		Offline:        req.Offline,
		Async:          req.Async,
		ForceBrowser:   req.ForceBrowser,
	}
	res, err := rpc.Call(ctx, c, api.DesignPreviewOpen, params)
	if err != nil {
		writeDesignRPCError(w, err)
		return
	}
	if res.LeaseID != "" {
		b.previewMu.Lock()
		b.previewLeases[res.LeaseID] = res.PreviewKey
		b.previewMu.Unlock()
	}
	writeJSON(w, http.StatusOK, designResponse{Result: mustRawJSON(res)})
}

// designClaim 认领 design.preview.open 事件：以当前窗口标识与来源提交认领，并登记返回的预览租约。
func (b *bridge) designClaim(w http.ResponseWriter, r *http.Request, req designRequest) {
	b.designMu.RLock()
	defer b.designMu.RUnlock()
	workspace, err := b.authorizeWorkspace(req)
	if err != nil {
		writeJSONError(w, http.StatusConflict, api.ErrInvalidRequest, err.Error())
		return
	}
	if !b.verifyHost(req) {
		writeJSONError(w, http.StatusForbidden, api.ErrInvalidRequest, "来源与桌面窗口不一致")
		return
	}
	if strings.TrimSpace(req.OpenID) == "" {
		writeJSONError(w, http.StatusBadRequest, api.ErrInvalidParams, "openId is required")
		return
	}
	c, err := b.designClient()
	if err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, api.ErrInternal, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), bridgeRPCTimeout)
	defer cancel()
	callerID := b.callerWindowID(req)
	res, err := rpc.Call(ctx, c, api.DesignPreviewClaim, api.DesignPreviewClaimParams{
		WorkspacePath: workspace,
		OpenID:        strings.TrimSpace(req.OpenID),
		ID:            strings.TrimSpace(req.ID),
		Revision:      req.Revision,
		WindowID:      callerID,
		Origin:        b.publicOrigin(),
	})
	if err != nil {
		writeDesignRPCError(w, err)
		return
	}
	if res.Claimed && res.LeaseID != "" {
		b.previewMu.Lock()
		b.previewLeases[res.LeaseID] = res.OpenID
		b.previewMu.Unlock()
	}
	writeJSON(w, http.StatusOK, designResponse{Result: mustRawJSON(res)})
}

// designCloseLease 释放本窗口持有的预览租约，只允许释放经本桥接登记的租约。
func (b *bridge) designCloseLease(w http.ResponseWriter, r *http.Request, req designRequest) {
	b.designMu.RLock()
	defer b.designMu.RUnlock()
	if _, err := b.authorizeWorkspace(req); err != nil {
		writeJSONError(w, http.StatusConflict, api.ErrInvalidRequest, err.Error())
		return
	}
	if !b.verifyHost(req) {
		writeJSONError(w, http.StatusForbidden, api.ErrInvalidRequest, "来源与桌面窗口不一致")
		return
	}
	leaseID := strings.TrimSpace(req.LeaseID)
	if leaseID == "" {
		writeJSONError(w, http.StatusBadRequest, api.ErrInvalidParams, "leaseId is required")
		return
	}
	b.previewMu.Lock()
	_, owned := b.previewLeases[leaseID]
	if owned {
		delete(b.previewLeases, leaseID)
	}
	b.previewMu.Unlock()
	if !owned {
		writeJSONError(w, http.StatusNotFound, api.ErrInvalidParams, "lease not found in this window")
		return
	}
	c, err := b.designClient()
	if err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, api.ErrInternal, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), bridgeRPCTimeout)
	defer cancel()
	res, err := rpc.Call(ctx, c, api.DesignPreviewClose, api.DesignPreviewCloseParams{LeaseID: leaseID})
	if err != nil {
		writeDesignRPCError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, designResponse{Result: mustRawJSON(res)})
}

// designStatus 查询稿件或修订在当前窗口下的预览状态。
func (b *bridge) designStatus(w http.ResponseWriter, r *http.Request, req designRequest) {
	b.designMu.RLock()
	defer b.designMu.RUnlock()
	workspace, err := b.authorizeWorkspace(req)
	if err != nil {
		writeJSONError(w, http.StatusConflict, api.ErrInvalidRequest, err.Error())
		return
	}
	if !b.verifyHost(req) {
		writeJSONError(w, http.StatusForbidden, api.ErrInvalidRequest, "来源与桌面窗口不一致")
		return
	}
	if strings.TrimSpace(req.ID) == "" {
		writeJSONError(w, http.StatusBadRequest, api.ErrInvalidParams, "id is required")
		return
	}
	c, err := b.designClient()
	if err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, api.ErrInternal, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), bridgeRPCTimeout)
	defer cancel()
	res, err := rpc.Call(ctx, c, api.DesignPreviewStatus, api.DesignPreviewStatusParams{
		WorkspacePath: workspace,
		ID:            strings.TrimSpace(req.ID),
		Revision:      req.Revision,
	})
	if err != nil {
		writeDesignRPCError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, designResponse{Result: mustRawJSON(res)})
}

// designBindSession 记录本窗口实际打开并确认的工作目录：前端在 workspace.open 成功后调用，
// 使设计稿列表与打开请求严格限定在当前工作区，切换项目时旧项目稿件不会串入新窗口。
func (b *bridge) designBindSession(w http.ResponseWriter, req designRequest) {
	if !b.verifyHost(req) {
		writeJSONError(w, http.StatusForbidden, api.ErrInvalidRequest, "来源与桌面窗口不一致")
		return
	}
	next := normalizeWorkspacePath(req.WorkspacePath)
	if next == "" {
		writeJSONError(w, http.StatusBadRequest, api.ErrInvalidParams, "workspacePath is required")
		return
	}
	// 绑定目录前先向 daemon 申领单占登记：目录已被其他在线窗口占用时返回 409 并提示已切到对应窗口。
	if res, err := b.claimWindowWorkspace(context.Background(), next, true); err != nil {
		b.log.Warn("申领工作目录失败", "workspace", next, "err", err.Error())
	} else if res.Conflict {
		writeJSON(w, http.StatusConflict, designResponse{Error: &rpcHTTPError{
			Code:    api.ErrInvalidRequest,
			Message: "该目录已在另一个 L 窗口打开，已为你切到对应窗口",
			Data:    map[string]any{"focusedExisting": true, "ownerWindowId": res.OwnerWindowID},
		}})
		return
	}
	var staleLeases []string
	b.designMu.Lock()
	prev := b.designWorkspace
	if !strings.EqualFold(prev, next) {
		// 工作目录切换时取走上一项目的预览租约登记，稍后释放，旧项目预览不会留在新窗口。
		b.previewMu.Lock()
		for leaseID := range b.previewLeases {
			staleLeases = append(staleLeases, leaseID)
		}
		clear(b.previewLeases)
		b.previewMu.Unlock()
	}
	b.designWorkspace = next
	b.designMu.Unlock()

	if !strings.EqualFold(prev, next) && b.popouts != nil {
		// 切换工作目录时关闭上一工作区的独立窗口，防止旧项目内容与位置记忆串入新工作区。
		go b.popouts.closeWorkspacePopouts(context.Background(), next, "workspace_changed")
	}

	if len(staleLeases) > 0 {
		if c, err := b.designClient(); err == nil {
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), bridgeRPCTimeout)
				defer cancel()
				for _, leaseID := range staleLeases {
					_, _ = rpc.Call(ctx, c, api.DesignPreviewClose, api.DesignPreviewCloseParams{
						LeaseID:   leaseID,
						Immediate: true,
					})
				}
			}()
		}
	}
	writeJSON(w, http.StatusOK, designResponse{Result: mustRawJSON(map[string]any{
		"workspace": b.currentWorkspace(),
		"windowId":  b.windowID,
	})})
}

// writeDesignRPCError 把 daemon 的 RPC 错误按 HTTP 语义回写为统一响应体。
func writeDesignRPCError(w http.ResponseWriter, err error) {
	status := http.StatusBadGateway
	code := api.ErrInternal
	var rpcErr *rpc.Error
	if errors.As(err, &rpcErr) {
		code = rpcErr.Code
		status = http.StatusOK
		switch rpcErr.Code {
		case api.ErrInvalidParams, api.ErrInvalidRequest, api.ErrParse:
			status = http.StatusBadRequest
		case api.ErrPathNotDir:
			status = http.StatusBadRequest
		case api.ErrDesignNotFound:
			status = http.StatusNotFound
		case api.ErrDesignConflict:
			status = http.StatusConflict
		case api.ErrDesignRuntimeUnavailable, api.ErrDesignEnvUnavailable:
			status = http.StatusServiceUnavailable
		case api.ErrDesignBuildFailed:
			status = http.StatusUnprocessableEntity
		}
	}
	writeJSON(w, status, designResponse{Error: &rpcHTTPError{Code: code, Message: err.Error()}})
}

// designHistory 读取稿件的历史版本与方案列表（design.info 历史详情），供 S14 使用。
func (b *bridge) designHistory(w http.ResponseWriter, r *http.Request, req designRequest) {
	b.designMu.RLock()
	defer b.designMu.RUnlock()
	workspace, err := b.authorizeWorkspace(req)
	if err != nil {
		writeJSONError(w, http.StatusConflict, api.ErrInvalidRequest, err.Error())
		return
	}
	if !b.verifyHost(req) {
		writeJSONError(w, http.StatusForbidden, api.ErrInvalidRequest, "来源与桌面窗口不一致")
		return
	}
	id := strings.TrimSpace(req.ID)
	if id == "" {
		writeJSONError(w, http.StatusBadRequest, api.ErrInvalidParams, "id is required")
		return
	}
	c, err := b.designClient()
	if err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, api.ErrInternal, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), bridgeRPCTimeout)
	defer cancel()
	res, err := rpc.Call(ctx, c, api.DesignHistoryInfo, api.DesignInfoParams{ID: id, WorkspacePath: workspace})
	if err != nil {
		writeDesignRPCError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, designResponse{Result: mustRawJSON(res)})
}

// designSnapshot 为当前稿保存一次版本快照，需携带调用者最后看到的修订。
func (b *bridge) designSnapshot(w http.ResponseWriter, r *http.Request, req designRequest) {
	b.designMu.RLock()
	defer b.designMu.RUnlock()
	workspace, err := b.authorizeWorkspace(req)
	if err != nil {
		writeJSONError(w, http.StatusConflict, api.ErrInvalidRequest, err.Error())
		return
	}
	if !b.verifyHost(req) {
		writeJSONError(w, http.StatusForbidden, api.ErrInvalidRequest, "来源与桌面窗口不一致")
		return
	}
	id := strings.TrimSpace(req.ID)
	if id == "" {
		writeJSONError(w, http.StatusBadRequest, api.ErrInvalidParams, "id is required")
		return
	}
	c, err := b.designClient()
	if err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, api.ErrInternal, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), bridgeRPCTimeout)
	defer cancel()
	res, err := rpc.Call(ctx, c, api.DesignSnapshot, api.DesignSnapshotParams{
		WorkspacePath:    workspace,
		ID:               id,
		ExpectedRevision: req.ExpectedRevision,
	})
	if err != nil {
		writeDesignRPCError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, designResponse{Result: mustRawJSON(res)})
}

// designRestore 把稿件恢复到指定历史版本（先保存当前变更再形成新修订）。
func (b *bridge) designRestore(w http.ResponseWriter, r *http.Request, req designRequest) {
	b.designMu.RLock()
	defer b.designMu.RUnlock()
	workspace, err := b.authorizeWorkspace(req)
	if err != nil {
		writeJSONError(w, http.StatusConflict, api.ErrInvalidRequest, err.Error())
		return
	}
	if !b.verifyHost(req) {
		writeJSONError(w, http.StatusForbidden, api.ErrInvalidRequest, "来源与桌面窗口不一致")
		return
	}
	id := strings.TrimSpace(req.ID)
	if id == "" {
		writeJSONError(w, http.StatusBadRequest, api.ErrInvalidParams, "id is required")
		return
	}
	c, err := b.designClient()
	if err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, api.ErrInternal, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), bridgeRPCTimeout)
	defer cancel()
	res, err := rpc.Call(ctx, c, api.DesignRestore, api.DesignRestoreParams{
		DesignSnapshotParams: api.DesignSnapshotParams{
			WorkspacePath:    workspace,
			ID:               id,
			ExpectedRevision: req.ExpectedRevision,
		},
		Revision: req.Revision,
	})
	if err != nil {
		writeDesignRPCError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, designResponse{Result: mustRawJSON(res)})
}

// designFork 从指定历史版本分叉出独立方案稿件，可指定新显示名。
func (b *bridge) designFork(w http.ResponseWriter, r *http.Request, req designRequest) {
	b.designMu.RLock()
	defer b.designMu.RUnlock()
	workspace, err := b.authorizeWorkspace(req)
	if err != nil {
		writeJSONError(w, http.StatusConflict, api.ErrInvalidRequest, err.Error())
		return
	}
	if !b.verifyHost(req) {
		writeJSONError(w, http.StatusForbidden, api.ErrInvalidRequest, "来源与桌面窗口不一致")
		return
	}
	id := strings.TrimSpace(req.ID)
	if id == "" {
		writeJSONError(w, http.StatusBadRequest, api.ErrInvalidParams, "id is required")
		return
	}
	c, err := b.designClient()
	if err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, api.ErrInternal, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), bridgeRPCTimeout)
	defer cancel()
	res, err := rpc.Call(ctx, c, api.DesignFork, api.DesignForkParams{
		DesignRestoreParams: api.DesignRestoreParams{
			DesignSnapshotParams: api.DesignSnapshotParams{
				WorkspacePath:    workspace,
				ID:               id,
				ExpectedRevision: req.ExpectedRevision,
			},
			Revision: req.Revision,
		},
		Name: strings.TrimSpace(req.Name),
	})
	if err != nil {
		writeDesignRPCError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, designResponse{Result: mustRawJSON(res)})
}

// normalizeDesignTarget 归一化预览打开目标；缺省为 none，由桌面端自行嵌入展示。
func normalizeDesignTarget(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case api.DesignPreviewTargetAuto:
		return api.DesignPreviewTargetAuto
	case api.DesignPreviewTargetDesktop:
		return api.DesignPreviewTargetDesktop
	case api.DesignPreviewTargetBrowser:
		return api.DesignPreviewTargetBrowser
	case api.DesignPreviewTargetNone:
		return api.DesignPreviewTargetNone
	default:
		return api.DesignPreviewTargetNone
	}
}

// mustRawJSON 序列化桥接结果，序列化失败时返回空 JSON 对象，避免写出非法响应。
func mustRawJSON(v any) json.RawMessage {
	raw, err := json.Marshal(v)
	if err != nil {
		return json.RawMessage("{}")
	}
	return json.RawMessage(raw)
}

/* ==================== 独立窗口与多屏生命周期桥接 ==================== */

func (b *bridge) decodeJSONBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, api.ErrInvalidRequest, err.Error())
		return false
	}
	if len(bytes.TrimSpace(body)) > 0 {
		if err := json.Unmarshal(body, dst); err != nil {
			writeJSONError(w, http.StatusBadRequest, api.ErrInvalidRequest, fmt.Sprintf("invalid request body: %v", err))
			return false
		}
	}
	return true
}

func (b *bridge) verifyPopoutAccess(w http.ResponseWriter, host, windowID, workspacePath string, requireWorkspace bool) (string, bool) {
	if !b.verifyCallerOriginAndWindow(host, windowID) {
		writeJSONError(w, http.StatusForbidden, api.ErrInvalidRequest, "来源与桌面窗口不一致")
		return "", false
	}
	if requireWorkspace || strings.TrimSpace(workspacePath) != "" {
		ws, err := b.authorizeWorkspace(designRequest{WorkspacePath: workspacePath})
		if err != nil {
			writeJSONError(w, http.StatusConflict, api.ErrInvalidRequest, err.Error())
			return "", false
		}
		return ws, true
	}
	return b.currentWorkspace(), true
}

func (b *bridge) requirePopoutsReady(w http.ResponseWriter) bool {
	if b.popouts != nil {
		return true
	}
	writeJSONError(w, http.StatusServiceUnavailable, api.ErrInternal, "独立窗口宿主尚未就绪")
	return false
}

func (b *bridge) authorizePopoutControl(w http.ResponseWriter, r *http.Request, requireWorkspace bool) (PopoutControlRequest, bool) {
	if !b.authorizeWindowRequest(w, r) {
		return PopoutControlRequest{}, false
	}
	w.Header().Set("Cache-Control", "no-store")
	var req PopoutControlRequest
	if !b.decodeJSONBody(w, r, &req) {
		return PopoutControlRequest{}, false
	}
	if !b.requirePopoutsReady(w) {
		return PopoutControlRequest{}, false
	}
	if _, ok := b.verifyPopoutAccess(w, req.Host, req.WindowID, req.WorkspacePath, requireWorkspace); !ok {
		return PopoutControlRequest{}, false
	}
	return req, true
}

func (b *bridge) handleWindowMonitors(w http.ResponseWriter, r *http.Request) {
	if !b.authorizeWindowRequest(w, r) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	monitors := listMonitors()
	resp := map[string]any{
		"monitors": monitors,
	}
	if owner := b.owner.Load(); owner != 0 {
		if st := lookupMainFrame(owner); st != nil {
			resp["main"] = st.snapshotBounds()
		}
	}
	if b.popouts != nil {
		resp["popouts"] = b.popouts.list()
	}
	writeJSON(w, http.StatusOK, resp)
}

func (b *bridge) handlePopoutOpen(w http.ResponseWriter, r *http.Request) {
	if !b.authorizeWindowRequest(w, r) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	var req PopoutOpenRequest
	if !b.decodeJSONBody(w, r, &req) {
		return
	}
	if !b.requirePopoutsReady(w) {
		return
	}
	workspace, ok := b.verifyPopoutAccess(w, req.Host, req.WindowID, req.WorkspacePath, true)
	if !ok {
		return
	}
	res, status, err := b.popouts.open(r.Context(), workspace, req)
	if err != nil {
		writeJSONError(w, status, status, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (b *bridge) handlePopoutReady(w http.ResponseWriter, r *http.Request) {
	req, ok := b.authorizePopoutControl(w, r, true)
	if !ok {
		return
	}
	readyOK := true
	if req.OK != nil {
		readyOK = *req.OK
	}
	info, status, err := b.popouts.markReady(r.Context(), req.PopoutID, req.WindowID, readyOK, req.Error)
	if err != nil {
		writeJSONError(w, status, status, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     readyOK,
		"closed": !readyOK,
		"window": info,
	})
}

func (b *bridge) handlePopoutFocus(w http.ResponseWriter, r *http.Request) {
	req, ok := b.authorizePopoutControl(w, r, true)
	if !ok {
		return
	}
	info, status, err := b.popouts.control(r.Context(), req.PopoutID, req.WindowID, "focus")
	if err != nil {
		writeJSONError(w, status, status, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"window": info})
}

func (b *bridge) handlePopoutControl(w http.ResponseWriter, r *http.Request) {
	req, ok := b.authorizePopoutControl(w, r, false)
	if !ok {
		return
	}
	action := strings.TrimSpace(req.Action)
	if action == "" {
		action = strings.TrimSpace(r.URL.Query().Get("action"))
	}
	info, status, err := b.popouts.control(r.Context(), req.PopoutID, req.WindowID, action)
	if err != nil {
		writeJSONError(w, status, status, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"window": info})
}

func (b *bridge) handlePopoutBounds(w http.ResponseWriter, r *http.Request) {
	req, ok := b.authorizePopoutControl(w, r, true)
	if !ok {
		return
	}
	if req.Bounds == nil {
		info, found := b.popouts.lookupByPopoutOrWindow(req.PopoutID, req.WindowID)
		if !found {
			writeJSONError(w, http.StatusNotFound, http.StatusNotFound, "未找到对应独立窗口")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"window": info, "migrated": false})
		return
	}
	info, migrated, status, err := b.popouts.setBounds(r.Context(), req.PopoutID, req.WindowID, *req.Bounds)
	if err != nil {
		writeJSONError(w, status, status, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"window": info, "migrated": migrated})
}

func (b *bridge) handlePopoutDock(w http.ResponseWriter, r *http.Request) {
	req, ok := b.authorizePopoutControl(w, r, true)
	if !ok {
		return
	}
	info, status, err := b.popouts.dock(r.Context(), req.PopoutID, req.WindowID)
	if err != nil {
		writeJSONError(w, status, status, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "reason": "dock", "window": info})
}

func (b *bridge) handlePopoutClose(w http.ResponseWriter, r *http.Request) {
	req, ok := b.authorizePopoutControl(w, r, false)
	if !ok {
		return
	}
	info, status, err := b.popouts.close(r.Context(), req.PopoutID, req.WindowID, req.Reason)
	if err != nil {
		writeJSONError(w, status, status, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "window": info})
}

func (b *bridge) handlePopoutState(w http.ResponseWriter, r *http.Request) {
	req, ok := b.authorizePopoutControl(w, r, false)
	if !ok {
		return
	}
	info, found := b.popouts.lookupByPopoutOrWindow(req.PopoutID, req.WindowID)
	if !found {
		writeJSONError(w, http.StatusNotFound, http.StatusNotFound, "未找到对应独立窗口")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"window": info})
}

func (b *bridge) handlePopoutList(w http.ResponseWriter, r *http.Request) {
	if _, ok := b.authorizePopoutControl(w, r, false); !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"windows": b.popouts.list()})
}
