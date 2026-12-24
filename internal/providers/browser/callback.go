// 本地回环 OAuth 回调监听服务器，仅监听 127.0.0.1（随机或指定端口），
// 接收授权码 code / state 并返回面向用户的友好中文 HTML 结果页。
package browser

import (
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// CallbackOptions 配置本地回环 OAuth 回调服务器。
type CallbackOptions struct {
	// Port 为 0 时由系统分配空闲端口（127.0.0.1:0）；非 0 时优先绑定该端口。
	Port int
	// FallbackRandomPort 为 true 且指定 Port 被占用时，自动回落到 127.0.0.1:0。
	FallbackRandomPort bool
	// Path 是回调路由路径，默认 "/oauth/callback"。
	Path string
	// ExpectedState 非空时校验回调 query/form 中的 state 一致，防 CSRF 串号。
	ExpectedState string
	// ProviderName 用于渲染中文结果页中的渠道标题，默认 "MyAgent"。
	ProviderName string
	// SuccessHTML / ErrorHTML 可选自定义 HTML 响应体。
	SuccessHTML string
	ErrorHTML   string
}

// CallbackResult 承载浏览器重定向回本地端口的完整 OAuth 回调参数。
type CallbackResult struct {
	Code             string
	State            string
	Error            string
	ErrorDescription string
	Query            url.Values
	RawURL           string
	Method           string
	Body             []byte
}

// CallbackServer 管理一次性本地回环 OAuth 回调监听生命周期。
type CallbackServer struct {
	ln       net.Listener
	server   *http.Server
	port     int
	path     string
	resultCh chan *CallbackResult
	errCh    chan error
	once     sync.Once
	closed   sync.Once
}

// StartCallbackServer 启动只监听 127.0.0.1 的本地 OAuth 回调 HTTP 服务器。
func StartCallbackServer(opts CallbackOptions) (*CallbackServer, error) {
	path := strings.TrimSpace(opts.Path)
	if path == "" {
		path = "/oauth/callback"
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}

	ln, err := listenLoopback(opts.Port, opts.FallbackRandomPort)
	if err != nil {
		return nil, fmt.Errorf("启动本地 OAuth 回调服务失败: %w", err)
	}
	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		_ = ln.Close()
		return nil, errors.New("无法解析本地监听端口")
	}

	cs := &CallbackServer{
		ln:       ln,
		port:     tcpAddr.Port,
		path:     path,
		resultCh: make(chan *CallbackResult, 1),
		errCh:    make(chan error, 1),
	}

	providerTitle := strings.TrimSpace(opts.ProviderName)
	if providerTitle == "" {
		providerTitle = "MyAgent"
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/favicon.ico" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		// 仅接受目标回调路径（或根路径作为兼容回退）。
		if r.URL.Path != path && r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}

		res := parseCallbackRequest(r)

		if res.Error != "" {
			desc := res.ErrorDescription
			if desc == "" {
				desc = res.Error
			}
			writeHTML(w, http.StatusOK, chooseHTML(opts.ErrorHTML, defaultErrorHTML(providerTitle, "授权未完成："+desc)))
			cs.deliver(res)
			return
		}

		if opts.ExpectedState != "" && res.State != opts.ExpectedState {
			writeHTML(w, http.StatusBadRequest, chooseHTML(opts.ErrorHTML, defaultErrorHTML(providerTitle, "授权校验 state 不匹配，请返回 MyAgent 重新发起登录")))
			return
		}

		writeHTML(w, http.StatusOK, chooseHTML(opts.SuccessHTML, defaultSuccessHTML(providerTitle)))
		cs.deliver(res)
	})

	cs.server = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		if serveErr := cs.server.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			select {
			case cs.errCh <- serveErr:
			default:
			}
		}
	}()

	return cs, nil
}

// URL 返回完整的本地回环回调地址，形如 http://127.0.0.1:18080/oauth/callback。
func (s *CallbackServer) URL() string {
	return fmt.Sprintf("http://127.0.0.1:%d%s", s.port, s.path)
}

// Port 返回实际监听的本地回环端口号。
func (s *CallbackServer) Port() int {
	return s.port
}

// Wait 阻塞等待回调到达、服务端异常或 ctx 取消/超时。
func (s *CallbackServer) Wait(ctx context.Context) (*CallbackResult, error) {
	select {
	case res := <-s.resultCh:
		return res, nil
	case err := <-s.errCh:
		return nil, err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Close 优雅关闭回调监听服务器，重复调用安全。
func (s *CallbackServer) Close() error {
	var closeErr error
	s.closed.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		closeErr = s.server.Shutdown(ctx)
		if closeErr != nil {
			_ = s.ln.Close()
		}
	})
	return closeErr
}

func (s *CallbackServer) deliver(res *CallbackResult) {
	s.once.Do(func() {
		s.resultCh <- res
	})
}

func listenLoopback(port int, fallbackRandom bool) (net.Listener, error) {
	if port < 0 || port > 65535 {
		return nil, fmt.Errorf("非法端口号: %d", port)
	}
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	ln, err := net.Listen("tcp", addr)
	if err == nil {
		return ln, nil
	}
	if port > 0 && fallbackRandom {
		return net.Listen("tcp", "127.0.0.1:0")
	}
	return nil, err
}

func parseCallbackRequest(r *http.Request) *CallbackResult {
	query := r.URL.Query()
	var body []byte
	if r.Body != nil {
		body, _ = io.ReadAll(io.LimitReader(r.Body, 1<<20))
	}
	if r.Method == http.MethodPost && strings.Contains(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
		if form, err := url.ParseQuery(string(body)); err == nil {
			for k, vals := range form {
				if _, exists := query[k]; !exists {
					query[k] = vals
				}
			}
		}
	}
	return &CallbackResult{
		Code:             firstQueryValue(query, "code", "auth_code", "token"),
		State:            firstQueryValue(query, "state", "login_trace_id"),
		Error:            query.Get("error"),
		ErrorDescription: firstQueryValue(query, "error_description", "error_msg", "message"),
		Query:            query,
		RawURL:           r.URL.String(),
		Method:           r.Method,
		Body:             body,
	}
}

func firstQueryValue(q url.Values, keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(q.Get(k)); v != "" {
			return v
		}
	}
	return ""
}

func writeHTML(w http.ResponseWriter, status int, doc string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, doc)
}

func chooseHTML(custom, fallback string) string {
	if strings.TrimSpace(custom) != "" {
		return custom
	}
	return fallback
}

func defaultSuccessHTML(providerTitle string) string {
	safeTitle := html.EscapeString(providerTitle)
	return fmt.Sprintf(`<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>%s 登录成功</title>
<style>
  body { margin: 0; min-height: 100vh; display: flex; align-items: center; justify-content: center;
         background: #0a0d12; color: #f0f4f9; font-family: "Segoe UI", "Microsoft YaHei", sans-serif; }
  .card { max-width: 420px; padding: 28px 32px; background: #141b26; border: 1px solid #5d7290;
          border-radius: 6px; text-align: center; }
  .badge { display: inline-block; padding: 4px 12px; margin-bottom: 14px; border-radius: 4px;
           background: #11301f; color: #5fd38a; font-size: 13px; font-weight: 600; }
  h1 { margin: 0 0 10px; font-size: 20px; font-weight: 600; }
  p { margin: 0; color: #b1bccb; font-size: 14px; line-height: 1.6; }
</style>
</head>
<body>
  <div class="card">
    <div class="badge">✓ 授权完成</div>
    <h1>%s 登录成功</h1>
    <p>MyAgent 已收到授权回调并正在加密保存凭据，您可以安全关闭此浏览器标签页并返回桌面端。</p>
  </div>
</body>
</html>`, safeTitle, safeTitle)
}

func defaultErrorHTML(providerTitle, reason string) string {
	safeTitle := html.EscapeString(providerTitle)
	safeReason := html.EscapeString(reason)
	return fmt.Sprintf(`<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>%s 登录未完成</title>
<style>
  body { margin: 0; min-height: 100vh; display: flex; align-items: center; justify-content: center;
         background: #0a0d12; color: #f0f4f9; font-family: "Segoe UI", "Microsoft YaHei", sans-serif; }
  .card { max-width: 460px; padding: 28px 32px; background: #141b26; border: 1px solid #b4413a;
          border-radius: 6px; text-align: center; }
  .badge { display: inline-block; padding: 4px 12px; margin-bottom: 14px; border-radius: 4px;
           background: #3d1c1f; color: #ff7b72; font-size: 13px; font-weight: 600; }
  h1 { margin: 0 0 10px; font-size: 20px; font-weight: 600; }
  p { margin: 0; color: #b1bccb; font-size: 14px; line-height: 1.6; word-break: break-word; }
</style>
</head>
<body>
  <div class="card">
    <div class="badge">✗ 登录未完成</div>
    <h1>%s 授权失败</h1>
    <p>%s</p>
  </div>
</body>
</html>`, safeTitle, safeTitle, safeReason)
}
