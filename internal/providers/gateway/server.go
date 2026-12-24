// 独立本地 OpenAI 兼容网关：只绑定本机回环地址，凭本机生成的访问令牌鉴权，
// 对外提供 GET /v1/models 与 POST /v1/chat/completions。
//
// 翻译/借鉴自 JetHub（MIT License, Copyright (c) 2026 Jet）的 openai-gateway/。
// 本包只依赖 internal/llm、internal/store、internal/providers/aggregate、
// internal/providers/core 与 internal/providers/ledger。
package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/providers/aggregate"
	"github.com/ljx5346-pixel/L-Agent/internal/providers/ledger"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// 请求头：调用方用它把本笔请求归到某个任务身份下，账本据此累加任务用量。
const (
	HeaderTaskID    = "X-MyAgent-Task-ID"
	HeaderTaskTitle = "X-MyAgent-Task-Title"
)

// maxBodyBytes 是请求体上限（32 MiB），超出返回 413 而不是断开连接：
// 把「请求过大」伪装成网络故障会让排查方向彻底跑偏。
const maxBodyBytes = 300 << 20

// shutdownGrace 是关闭监听后等待在途请求自行收尾的窗口；超时才强制断开。
const shutdownGrace = 3 * time.Second

// ErrNotRunning 表示网关尚未启动或已停止。
var ErrNotRunning = errors.New("本地网关未在运行")

// Status 是网关的运行状态。
type Status struct {
	// Enabled 是配置里的期望状态。
	Enabled bool `json:"enabled"`
	// Running 表示此刻正在监听。
	Running bool `json:"running"`
	// Host 与 Port 是监听地址。
	Host string `json:"host"`
	Port int    `json:"port"`
	// AllowLan 表示是否允许局域网访问（true 时监听 0.0.0.0）。
	AllowLan bool `json:"allowLan"`
	// BaseURL 是 OpenAI 兼容基址，形如 http://127.0.0.1:8327/v1。
	BaseURL string `json:"baseUrl"`
	// TokenMasked 是脱敏后的访问令牌，用于界面展示。
	TokenMasked string `json:"tokenMasked"`
	// Token 是可复制的完整令牌，只在用户主动查看网关状态时下发。
	Token string `json:"token"`
	// APIKeyFile 是令牌文件路径。
	APIKeyFile string `json:"apiKeyFile"`
	// Error 是启动失败原因，正常运行时为空串。
	Error string `json:"error"`
}

// Logger 是网关的诊断日志出口，缺省丢弃。
type Logger struct {
	Info  func(msg string)
	Warn  func(msg string)
	Error func(msg string)
}

// Options 配置网关。
type Options struct {
	// Config 是监听地址与令牌文件配置。
	Config store.GatewayConfig
	// Engine 是聚合通道引擎，必填。
	Engine *aggregate.Engine
	// Ledger 是 Token 用量账本；为空时不记账。
	Ledger *ledger.Service
	// Logger 可选。
	Logger Logger
	// Now 可注入时钟，缺省 time.Now。
	Now func() time.Time
}

// Server 是本地 OpenAI 兼容网关。
type Server struct {
	cfg    store.GatewayConfig
	engine *aggregate.Engine
	ledger *ledger.Service
	log    Logger
	now    func() time.Time

	token TokenSource

	mu       sync.Mutex
	srv      *http.Server
	listener net.Listener
	running  bool
	lastErr  string
}

// New 创建网关实例并就绪访问令牌；令牌文件不存在时立即生成，
// 这样网关未启动时用户也能拿到令牌去配置外部客户端。
func New(opts Options) (*Server, error) {
	if opts.Engine == nil {
		return nil, errors.New("网关需要聚合通道引擎")
	}
	if err := validateBindHost(opts.Config.Host, opts.Config.AllowLan); err != nil {
		return nil, err
	}
	port := opts.Config.Port
	if port <= 0 {
		port = store.DefaultGatewayPort
	}
	host := strings.TrimSpace(opts.Config.Host)
	if host == "" {
		host = store.DefaultGatewayHost
	}
	keyFile := strings.TrimSpace(opts.Config.APIKeyFile)
	if keyFile == "" {
		keyFile = store.DefaultGatewayAPIKeyFile
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	token, err := LoadOrCreateToken(keyFile)
	if err != nil {
		return nil, err
	}

	return &Server{
		cfg: store.GatewayConfig{
			Enabled:    opts.Config.Enabled,
			Host:       host,
			Port:       port,
			APIKeyFile: keyFile,
			AllowLan:   opts.Config.AllowLan,
		},
		engine: opts.Engine,
		ledger: opts.Ledger,
		log:    opts.Logger,
		now:    nowFn,
		token:  token,
	}, nil
}

// validateBindHost 校验监听地址：只允许本机回环地址；仅在显式允许局域网访问时接受 0.0.0.0。
func validateBindHost(host string, allowLan bool) error {
	switch strings.TrimSpace(host) {
	case "", "127.0.0.1", "localhost", "::1":
		return nil
	case "0.0.0.0":
		if !allowLan {
			return fmt.Errorf("%w: 监听 0.0.0.0 需要先开启 allow_lan", store.ErrInvalidConfig)
		}
		return nil
	default:
		return fmt.Errorf("%w: 网关只允许监听本机回环地址（或 allow_lan=true 时监听 0.0.0.0），实际为 %q", store.ErrInvalidConfig, host)
	}
}

// effectiveHost 返回实际绑定的地址：允许局域网访问时绑定 0.0.0.0，否则绑定配置的回环地址。
func (s *Server) effectiveHost() string {
	if s.cfg.AllowLan {
		return "0.0.0.0"
	}
	host := strings.TrimSpace(s.cfg.Host)
	if host == "" || host == "0.0.0.0" {
		return store.DefaultGatewayHost
	}
	return host
}

// listenAddr 返回当前配置对应的实际监听地址。
func (s *Server) listenAddr() string {
	return net.JoinHostPort(s.effectiveHost(), strconv.Itoa(s.cfg.Port))
}

// Start 启动监听；已运行时直接返回。
func (s *Server) Start() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running {
		return nil
	}
	return s.startLocked()
}

// startLocked 在已持有锁的前提下启动监听。
func (s *Server) startLocked() error {
	addr := s.listenAddr()
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		s.lastErr = err.Error()
		return fmt.Errorf("监听 %s: %w", addr, err)
	}
	// 端口被占用时保持配置值不变：端点配置里的基址必须与实际监听端口一致，
	// 否则用户照着界面复制地址却连不上。
	srv := &http.Server{
		Handler:           http.HandlerFunc(s.handle),
		ReadHeaderTimeout: 30 * time.Second,
	}
	s.srv = srv
	s.listener = ln
	s.running = true
	s.lastErr = ""

	go func() {
		if serveErr := srv.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			s.mu.Lock()
			if s.srv == srv {
				s.lastErr = serveErr.Error()
				s.running = false
			}
			s.mu.Unlock()
			s.logError("本地网关监听异常退出：" + serveErr.Error())
		}
	}()
	s.logInfo(fmt.Sprintf("本地网关已监听 %s", s.BaseURL()))
	return nil
}

// Close 停止监听；先给在途请求排水窗口，超时强制断开，保证一定在有限时间内返回。
func (s *Server) Close() error {
	s.mu.Lock()
	srv := s.srv
	s.srv = nil
	s.listener = nil
	s.running = false
	s.mu.Unlock()
	if srv == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		// 排水超时：强制断开在途连接，避免调用方永久等待。
		_ = srv.Close()
	}
	s.logInfo("本地网关已关闭")
	return nil
}

// BaseURL 返回 OpenAI 兼容基址。
func (s *Server) BaseURL() string {
	host := s.effectiveHost()
	if host == "::1" {
		host = "[::1]"
	}
	return "http://" + host + ":" + strconv.Itoa(s.cfg.Port) + "/v1"
}

// Status 返回运行态、监听地址、脱敏令牌与完整令牌。
func (s *Server) Status() Status {
	s.mu.Lock()
	running := s.running
	lastErr := s.lastErr
	host := s.effectiveHost()
	allowLan := s.cfg.AllowLan
	port := s.cfg.Port
	enabled := s.cfg.Enabled
	s.mu.Unlock()
	baseHost := host
	if baseHost == "::1" {
		baseHost = "[::1]"
	}
	return Status{
		Enabled:     enabled,
		Running:     running,
		Host:        host,
		Port:        port,
		AllowLan:    allowLan,
		BaseURL:     "http://" + baseHost + ":" + strconv.Itoa(port) + "/v1",
		TokenMasked: MaskToken(s.token.Value),
		Token:       s.token.Value,
		APIKeyFile:  s.token.Path,
		Error:       lastErr,
	}
}

// Apply 根据最新配置动态启停或换绑监听，无需重建网关实例。
// 换绑时先释放旧监听端口让新监听立即接管，旧实例在后台排水，已建立的连接不中断。
func (s *Server) Apply(cfg store.GatewayConfig) error {
	if err := validateBindHost(cfg.Host, cfg.AllowLan); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	s.cfg.Enabled = cfg.Enabled
	s.cfg.AllowLan = cfg.AllowLan
	s.cfg.Host = cfg.Host
	if s.cfg.Port == 0 {
		s.cfg.Port = cfg.Port
	}
	if s.cfg.Host == "" {
		s.cfg.Host = store.DefaultGatewayHost
	}

	if !s.cfg.Enabled {
		if !s.running {
			s.lastErr = ""
			return nil
		}
		oldSrv := s.srv
		s.srv = nil
		s.listener = nil
		s.running = false
		s.lastErr = ""
		if oldSrv != nil {
			go s.drainServer(oldSrv)
		}
		s.logInfo("本地网关已停止监听")
		return nil
	}

	desiredAddr := s.listenAddr()
	if s.running && s.listener != nil && s.listener.Addr().String() == desiredAddr {
		s.lastErr = ""
		return nil
	}

	oldSrv := s.srv
	oldListener := s.listener
	s.srv = nil
	s.listener = nil
	s.running = false
	// 旧监听先停止 accept 并释放端口，新监听随即接管；旧实例在后台排水。
	if oldListener != nil {
		_ = oldListener.Close()
	}
	if err := s.startLocked(); err != nil {
		// 换绑失败时尽量恢复旧地址监听，避免网关凭空消失。
		if oldSrv != nil {
			go s.drainServer(oldSrv)
		}
		return err
	}
	if oldSrv != nil {
		go s.drainServer(oldSrv)
	}
	return nil
}

// drainServer 给旧实例的在途请求留出收尾窗口，超时后强制关闭。
func (s *Server) drainServer(srv *http.Server) {
	ctx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		_ = srv.Close()
	}
}

// Token 返回令牌来源，供进程内直连客户端复用同一枚令牌。
func (s *Server) Token() TokenSource {
	return s.token
}

func (s *Server) logInfo(msg string) {
	if s.log.Info != nil {
		s.log.Info(msg)
	}
}

func (s *Server) logWarn(msg string) {
	if s.log.Warn != nil {
		s.log.Warn(msg)
	}
}

func (s *Server) logError(msg string) {
	if s.log.Error != nil {
		s.log.Error(msg)
	}
}

// handle 是统一入口：鉴权 → 路由 → OpenAI 风格错误。
func (s *Server) handle(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, "+HeaderTaskID+", "+HeaderTaskTitle)
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if !s.authorized(r) {
		writeError(w, http.StatusUnauthorized, "Missing or invalid API key", "authentication_error", "invalid_api_key")
		return
	}

	path := r.URL.Path
	switch {
	case path == "/v1/models" && r.Method == http.MethodGet:
		s.handleModels(w, r)
	case path == "/v1/reasoning-efforts" && r.Method == http.MethodGet:
		s.handleReasoningEfforts(w, r)
	case path == "/v1/chat/completions" && r.Method == http.MethodPost:
		s.handleChat(w, r)
	case path == "/v1/responses" && r.Method == http.MethodPost:
		s.handleResponses(w, r)
	default:
		writeError(w, http.StatusNotFound, "Not found", "invalid_request_error", "not_found")
	}
}

// authorized 校验 Authorization: Bearer <token>，逐字比较，不接受任何其它方案。
func (s *Server) authorized(r *http.Request) bool {
	const scheme = "Bearer "
	value := r.Header.Get("Authorization")
	if !strings.HasPrefix(value, scheme) {
		return false
	}
	return strings.TrimSpace(value[len(scheme):]) == s.token.Value
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, message, errType, code string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]any{
			"message": message,
			"type":    errType,
			"code":    code,
		},
	})
}

// gatewayError 承载要回给客户端的 OpenAI 风格错误。
type gatewayError struct {
	status  int
	message string
	errType string
	code    string
}

func (e *gatewayError) Error() string { return e.message }

func newGatewayError(status int, message, errType, code string) *gatewayError {
	return &gatewayError{status: status, message: message, errType: errType, code: code}
}

// writeGatewayError 把任意错误翻成 OpenAI 风格错误。
// 渠道限流与额度耗尽翻成 429，凭据失效翻成 401，其余按上游状态码或 502 处理。
func (s *Server) writeGatewayError(w http.ResponseWriter, err error) {
	var ge *gatewayError
	if errors.As(err, &ge) {
		writeError(w, ge.status, ge.message, ge.errType, ge.code)
		return
	}
	status, errType, code := classifyUpstream(err)
	writeError(w, status, err.Error(), errType, code)
}
