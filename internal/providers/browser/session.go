// 轻量级 Chromium/Edge CDP 网页登录会话驱动。
//
// 部分设计与实现翻译/借鉴自 JetHub（MIT License, Copyright (c) 2026 Jet）：
// chromium-session.ts。
// 关键工程防护：
//   - 探测空闲回环端口 + 校验 /json/version 返回端口，避免误连旧实例造成进程树泄漏；
//   - Windows 下纳入 Job Object（KILL_ON_JOB_CLOSE）确保多进程浏览器整棵退出；
//   - 监听子进程早退（含 Chrome++ 退出码 0 封装检测）立刻失败而非干等超时；
//   - 隔离临时 --user-data-dir 并在关闭时带退避重试清理。
package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var zeroTime time.Time

// CDPEvent 表示一条由浏览器主动推送的 CDP 事件消息（无 id）。
type CDPEvent struct {
	Method    string          `json:"method"`
	Params    json.RawMessage `json:"params"`
	SessionID string          `json:"sessionId,omitempty"`
}

// CDPEventHandler 是 CDP 事件订阅回调。
type CDPEventHandler func(CDPEvent)

// Cookie 表示经浏览器级 Storage.getCookies 读取到的 Cookie 条目（含 HttpOnly）。
type Cookie struct {
	Name     string  `json:"name"`
	Value    string  `json:"value"`
	Domain   string  `json:"domain"`
	Path     string  `json:"path"`
	Expires  float64 `json:"expires"`
	HTTPOnly bool    `json:"httpOnly"`
	Secure   bool    `json:"secure"`
	SameSite string  `json:"sameSite,omitempty"`
}

type cdpPending struct {
	ch chan cdpReply
}

type cdpReply struct {
	result json.RawMessage
	err    error
}

// CDPClient 管理与本机 Chromium 调试端口之间的 JSON-RPC 双向通道。
type CDPClient struct {
	ws     *wsConn
	nextID atomic.Int64

	mu        sync.Mutex
	pending   map[int64]*cdpPending
	listeners map[int]CDPEventHandler
	nextSubID int
	closed    bool
	done      chan struct{}
}

func newCDPClient(ws *wsConn) *CDPClient {
	c := &CDPClient{
		ws:        ws,
		pending:   make(map[int64]*cdpPending),
		listeners: make(map[int]CDPEventHandler),
		done:      make(chan struct{}),
	}
	go c.readLoop()
	return c
}

// Send 发送一条 CDP 命令并等待响应。
// 页面级命令必须传入由 Target.attachToTarget(flatten=true) 获得的 sessionID；
// 浏览器级命令（如 Target.* / Storage.getCookies / Browser.*）传空串。
func (c *CDPClient) Send(ctx context.Context, method string, params any, sessionID string) (json.RawMessage, error) {
	id := c.nextID.Add(1)
	if params == nil {
		params = map[string]any{}
	}
	req := struct {
		ID        int64  `json:"id"`
		Method    string `json:"method"`
		Params    any    `json:"params"`
		SessionID string `json:"sessionId,omitempty"`
	}{
		ID:        id,
		Method:    method,
		Params:    params,
		SessionID: sessionID,
	}
	encoded, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}

	p := &cdpPending{ch: make(chan cdpReply, 1)}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, errors.New("CDP 连接已关闭")
	}
	c.pending[id] = p
	c.mu.Unlock()

	if err := c.ws.WriteText(encoded); err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, fmt.Errorf("发送 CDP %s 失败: %w", method, err)
	}

	select {
	case rep := <-p.ch:
		return rep.result, rep.err
	case <-c.done:
		return nil, fmt.Errorf("CDP %s 中断：连接已关闭", method)
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, fmt.Errorf("CDP %s 超时或已取消: %w", method, ctx.Err())
	}
}

// Subscribe 订阅浏览器推送的 CDP 事件，返回幂等退订函数。
func (c *CDPClient) Subscribe(fn CDPEventHandler) func() {
	if fn == nil {
		return func() {}
	}
	c.mu.Lock()
	c.nextSubID++
	subID := c.nextSubID
	c.listeners[subID] = fn
	c.mu.Unlock()
	return func() {
		c.mu.Lock()
		delete(c.listeners, subID)
		c.mu.Unlock()
	}
}

// Close 关闭 CDP 连接并唤醒所有等待中的命令。
func (c *CDPClient) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	pending := c.pending
	c.pending = make(map[int64]*cdpPending)
	c.mu.Unlock()

	for _, p := range pending {
		select {
		case p.ch <- cdpReply{err: errors.New("CDP 连接已关闭")}:
		default:
		}
	}
	return c.ws.Close()
}

func (c *CDPClient) readLoop() {
	defer close(c.done)
	for {
		raw, err := c.ws.ReadText()
		if err != nil {
			_ = c.Close()
			return
		}
		var frame struct {
			ID        *int64          `json:"id"`
			Method    string          `json:"method"`
			Params    json.RawMessage `json:"params"`
			SessionID string          `json:"sessionId"`
			Result    json.RawMessage `json:"result"`
			Error     json.RawMessage `json:"error"`
		}
		if json.Unmarshal(raw, &frame) != nil {
			continue
		}
		if frame.ID == nil {
			if frame.Method != "" {
				c.dispatchEvent(CDPEvent{
					Method:    frame.Method,
					Params:    frame.Params,
					SessionID: frame.SessionID,
				})
			}
			continue
		}
		c.mu.Lock()
		p, ok := c.pending[*frame.ID]
		if ok {
			delete(c.pending, *frame.ID)
		}
		c.mu.Unlock()
		if !ok {
			continue
		}
		if len(frame.Error) > 0 && string(frame.Error) != "null" {
			p.ch <- cdpReply{err: fmt.Errorf("CDP 错误: %s", string(frame.Error))}
		} else {
			p.ch <- cdpReply{result: frame.Result}
		}
	}
}

func (c *CDPClient) dispatchEvent(ev CDPEvent) {
	c.mu.Lock()
	handlers := make([]CDPEventHandler, 0, len(c.listeners))
	for _, fn := range c.listeners {
		handlers = append(handlers, fn)
	}
	c.mu.Unlock()
	for _, fn := range handlers {
		func() {
			defer func() { _ = recover() }()
			fn(ev)
		}()
	}
}

// SessionOptions 配置受管 Chromium/Edge 登录会话。
type SessionOptions struct {
	// ExecutablePath 可选；为空时自动探测本机 Chrome / Edge。
	ExecutablePath string
	// DebugPort 为 0 时自动探测空闲回环端口。
	DebugPort int
	// HideWindow 为 true 时将窗口移出屏幕并从任务栏隐藏（用于静默验证码/后台任务）；
	// 交互式网页登录请设为 false 让用户可见操作。
	HideWindow bool
	// InitialURL 启动浏览器时打开的初始页面地址（可选）。
	InitialURL string
	// WindowSize 窗口尺寸 "宽,高"，默认 "1280,900"。
	WindowSize string
	// ProfilePrefix 临时用户目录前缀，默认 "myagent-browser-"。
	ProfilePrefix string
	// ReadyTimeout 等待 CDP 调试端口就绪的超时，默认 30 秒。
	ReadyTimeout time.Duration
	// ExtraArgs 追加传递给浏览器的命令行参数。
	ExtraArgs []string
}

// Session 表示一个受管本机 Chromium/Edge 会话及其 CDP 调试通道。
// 使用完毕必须调用 Close 终止进程树并清理临时用户目录。
type Session struct {
	Browser    BrowserInfo
	DebugPort  int
	ProfileDir string
	CDP        *CDPClient

	cmd        *exec.Cmd
	job        *processJob
	exitCh     chan error
	mu         sync.Mutex
	closed     bool
	exited     bool
	exitErr    error
}

// StartSession 启动隔离临时配置的本机 Edge/Chrome 实例并建立 CDP 调试连接。
func StartSession(ctx context.Context, opts SessionOptions) (*Session, error) {
	var info BrowserInfo
	if strings.TrimSpace(opts.ExecutablePath) != "" {
		info = BrowserInfo{
			Path:   strings.TrimSpace(opts.ExecutablePath),
			Name:   browserDisplayName(opts.ExecutablePath),
			IsEdge: IsEdgeExecutable(opts.ExecutablePath),
		}
	} else {
		var err error
		info, err = FindBrowser("")
		if err != nil {
			return nil, err
		}
	}

	port := opts.DebugPort
	if port <= 0 {
		var err error
		port, err = pickFreeLoopbackPort()
		if err != nil {
			return nil, fmt.Errorf("分配空闲浏览器调试端口失败: %w", err)
		}
	}

	prefix := strings.TrimSpace(opts.ProfilePrefix)
	if prefix == "" {
		prefix = "myagent-browser-"
	}
	profileDir, err := os.MkdirTemp("", prefix)
	if err != nil {
		return nil, fmt.Errorf("创建临时浏览器配置目录失败: %w", err)
	}

	winSize := strings.TrimSpace(opts.WindowSize)
	if winSize == "" {
		winSize = "1280,900"
	}

	args := []string{
		fmt.Sprintf("--remote-debugging-port=%d", port),
		fmt.Sprintf("--user-data-dir=%s", profileDir),
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-background-networking",
		"--disable-sync",
		"--disable-features=Translate",
		"--lang=zh-CN",
		"--window-size=" + winSize,
	}
	if opts.HideWindow {
		args = append(args, "--window-position=-32000,-32000")
	}
	if strings.TrimSpace(opts.InitialURL) != "" {
		args = append(args, strings.TrimSpace(opts.InitialURL))
	}
	args = append(args, opts.ExtraArgs...)

	cmd := exec.Command(info.Path, args...)
	job, err := startBrowserProcess(cmd, opts.HideWindow)
	if err != nil {
		removeDirWithRetry(profileDir)
		return nil, &BrowserDeploymentError{
			Kind:         DeploySpawnFailed,
			Message:      fmt.Sprintf("启动浏览器 %s 失败", info.Path),
			FriendlyHint: "无法启动本机浏览器，请确认浏览器安装完整或更换 MYAGENT_CHROME_PATH",
			Cause:        err,
		}
	}

	sess := &Session{
		Browser:    info,
		DebugPort:  port,
		ProfileDir: profileDir,
		cmd:        cmd,
		job:        job,
		exitCh:     make(chan error, 1),
	}

	go func() {
		waitErr := cmd.Wait()
		sess.mu.Lock()
		sess.exited = true
		sess.exitErr = waitErr
		sess.mu.Unlock()
		sess.exitCh <- waitErr
		close(sess.exitCh)
	}()

	readyTimeout := opts.ReadyTimeout
	if readyTimeout <= 0 {
		readyTimeout = 30 * time.Second
	}
	readyCtx, cancelReady := context.WithTimeout(ctx, readyTimeout)
	defer cancelReady()

	wsURL, err := sess.waitForDebuggerURL(readyCtx)
	if err != nil {
		_ = sess.Close()
		return nil, err
	}

	ws, err := dialLocalWS(readyCtx, wsURL)
	if err != nil {
		_ = sess.Close()
		return nil, err
	}
	sess.CDP = newCDPClient(ws)

	if opts.HideWindow && cmd.Process != nil {
		go hideWindowFromTaskbar(cmd.Process.Pid)
	}
	return sess, nil
}

func (s *Session) waitForDebuggerURL(ctx context.Context) (string, error) {
	endpoint := fmt.Sprintf("http://127.0.0.1:%d/json/version", s.DebugPort)
	httpClient := &http.Client{Timeout: 2 * time.Second}
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case waitErr := <-s.exitCh:
			// 退出码 0 也视作异常（常见于 Chrome++ 等拉起外部进程后自行退出的封装 exe）。
			hint := "浏览器进程异常提前退出，请重试或通过 MYAGENT_CHROME_PATH 指定标准 Chrome/Edge 可执行文件"
			if waitErr == nil {
				hint = "浏览器启动器以退出码 0 提前退出（如便携封装版 Chrome++），请改用标准安装版 Chrome 或 Edge"
			}
			return "", &BrowserDeploymentError{
				Kind:         DeploySpawnFailed,
				Message:      fmt.Sprintf("浏览器进程在调试端口就绪前已退出（%s）", s.Browser.Path),
				FriendlyHint: hint,
				Cause:        waitErr,
			}
		case <-ctx.Done():
			return "", &BrowserDeploymentError{
				Kind:         DeploySpawnFailed,
				Message:      fmt.Sprintf("等待浏览器 CDP 调试端口 %d 就绪超时", s.DebugPort),
				FriendlyHint: "浏览器启动超时，请检查安全软件拦截或尝试关闭残留浏览器后重试",
				Cause:        ctx.Err(),
			}
		default:
		}

		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		resp, err := httpClient.Do(req)
		if err == nil {
			body, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			_ = resp.Body.Close()
			if readErr == nil && resp.StatusCode == http.StatusOK {
				var payload struct {
					WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
				}
				if json.Unmarshal(body, &payload) == nil && payload.WebSocketDebuggerURL != "" {
					// 二次防线：确认应答端口确为本次分配端口，防端口抢占导致连上旧实例。
					if !strings.Contains(payload.WebSocketDebuggerURL, fmt.Sprintf(":%d/", s.DebugPort)) {
						return "", fmt.Errorf("调试端口 %d 应答的实例端口不匹配（%s），已中止以防进程泄漏",
							s.DebugPort, payload.WebSocketDebuggerURL)
					}
					return payload.WebSocketDebuggerURL, nil
				}
			}
		}

		select {
		case <-ticker.C:
		case <-ctx.Done():
		}
	}
}

// Exited 报告浏览器主进程是否已经自行退出（例如用户手动关闭了登录窗口）。
func (s *Session) Exited() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.exited
}

// ExitedCh 返回在浏览器进程退出时关闭的只读信号通道，便于登录轮询提前感知关窗。
func (s *Session) ExitedCh() <-chan error {
	return s.exitCh
}

// NewPage 通过 CDP Target.createTarget + attachToTarget(flatten=true) 打开新标签页并返回 targetID 与 sessionID。
func (s *Session) NewPage(ctx context.Context, rawURL string) (targetID, sessionID string, err error) {
	if s.CDP == nil {
		return "", "", errors.New("浏览器会话未就绪")
	}
	if rawURL == "" {
		rawURL = "about:blank"
	}
	createdRaw, err := s.CDP.Send(ctx, "Target.createTarget", map[string]any{"url": rawURL}, "")
	if err != nil {
		return "", "", err
	}
	var created struct {
		TargetID string `json:"targetId"`
	}
	if err := json.Unmarshal(createdRaw, &created); err != nil || created.TargetID == "" {
		return "", "", errors.New("创建浏览器标签页失败：缺少 targetId")
	}

	attachedRaw, err := s.CDP.Send(ctx, "Target.attachToTarget", map[string]any{
		"targetId": created.TargetID,
		"flatten":  true,
	}, "")
	if err != nil {
		return created.TargetID, "", err
	}
	var attached struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.Unmarshal(attachedRaw, &attached); err != nil || attached.SessionID == "" {
		return created.TargetID, "", errors.New("附加到浏览器标签页失败：缺少 sessionId")
	}
	return created.TargetID, attached.SessionID, nil
}

// Navigate 让指定页面会话跳转到目标 URL。
func (s *Session) Navigate(ctx context.Context, sessionID, rawURL string) error {
	if s.CDP == nil {
		return errors.New("浏览器会话未就绪")
	}
	_, err := s.CDP.Send(ctx, "Page.navigate", map[string]any{"url": rawURL}, sessionID)
	return err
}

// EvalJS 在指定页面会话中执行 JS 表达式（支持 await Promise）并返回结果的 JSON 编码值。
func (s *Session) EvalJS(ctx context.Context, sessionID, expression string) (json.RawMessage, error) {
	if s.CDP == nil {
		return nil, errors.New("浏览器会话未就绪")
	}
	raw, err := s.CDP.Send(ctx, "Runtime.evaluate", map[string]any{
		"expression":    expression,
		"returnByValue": true,
		"awaitPromise":  true,
	}, sessionID)
	if err != nil {
		return nil, err
	}
	var evalResp struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		ExceptionDetails json.RawMessage `json:"exceptionDetails"`
	}
	if err := json.Unmarshal(raw, &evalResp); err != nil {
		return nil, err
	}
	if len(evalResp.ExceptionDetails) > 0 && string(evalResp.ExceptionDetails) != "null" {
		return nil, fmt.Errorf("页面脚本执行异常: %s", string(evalResp.ExceptionDetails))
	}
	return evalResp.Result.Value, nil
}

// GetCookies 经浏览器级 Storage.getCookies 读取全部或按域名/URL 过滤的 Cookie（含 HttpOnly）。
func (s *Session) GetCookies(ctx context.Context, filterDomains ...string) ([]Cookie, error) {
	if s.CDP == nil {
		return nil, errors.New("浏览器会话未就绪")
	}
	raw, err := s.CDP.Send(ctx, "Storage.getCookies", map[string]any{}, "")
	if err != nil {
		return nil, err
	}
	var resp struct {
		Cookies []Cookie `json:"cookies"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, err
	}
	if len(filterDomains) == 0 {
		return resp.Cookies, nil
	}
	out := make([]Cookie, 0, len(resp.Cookies))
	for _, c := range resp.Cookies {
		for _, dom := range filterDomains {
			if strings.HasSuffix(strings.ToLower(c.Domain), strings.ToLower(dom)) {
				out = append(out, c)
				break
			}
		}
	}
	return out, nil
}

// WaitForURL 轮询页面当前 location.href 直到 match 返回 true、用户关闭浏览器或 ctx 取消。
func (s *Session) WaitForURL(ctx context.Context, sessionID string, match func(string) bool, pollInterval time.Duration) (string, error) {
	if match == nil {
		return "", errors.New("match 回调不能为空")
	}
	if pollInterval <= 0 {
		pollInterval = 500 * time.Millisecond
	}
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	for {
		if s.Exited() {
			return "", errors.New("登录浏览器窗口已被关闭")
		}
		if val, err := s.EvalJS(ctx, sessionID, "window.location.href"); err == nil {
			var href string
			if json.Unmarshal(val, &href) == nil && match(href) {
				return href, nil
			}
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-s.exitCh:
			return "", errors.New("登录浏览器窗口已被关闭")
		case <-ticker.C:
		}
	}
}

// Close 关闭 CDP 连接、终止整个浏览器进程树并带退避重试清理临时配置目录。
func (s *Session) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	cdp := s.CDP
	job := s.job
	profileDir := s.ProfileDir
	s.CDP = nil
	s.job = nil
	s.ProfileDir = ""
	s.mu.Unlock()

	if cdp != nil {
		_ = cdp.Close()
	}
	if job != nil {
		job.terminate()
		job.close()
	}
	if s.cmd != nil && s.cmd.Process != nil {
		_ = s.cmd.Process.Kill()
	}
	if profileDir != "" {
		removeDirWithRetry(profileDir)
	}
	return nil
}

func pickFreeLoopbackPort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	addr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		return 0, errors.New("无法解析空闲 TCP 端口")
	}
	return addr.Port, nil
}

func removeDirWithRetry(dir string) {
	delays := []time.Duration{0, 100 * time.Millisecond, 400 * time.Millisecond, 1200 * time.Millisecond}
	for _, d := range delays {
		if d > 0 {
			time.Sleep(d)
		}
		if err := os.RemoveAll(dir); err == nil {
			return
		}
	}
}
