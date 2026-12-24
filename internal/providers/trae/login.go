// Trae 浏览器授权登录（回环回调 + 令牌兑换）。
//
// 翻译自 JetHub（MIT License, Copyright (c) 2026 Jet）的 src/trae-oauth.ts。
//
// 三条实测约束：
//   - 回调**没有** `code`：它直接回传 `refreshToken` / `userInfo` / `userJwt`，
//     参数名是 `auth_callback_url`。按 OAuth 惯例去找 `?code=` 会让解析恒失败，
//     表现为「登录页一直停在认证中」。
//   - **无效回调也必须落定结果**：解析失败的分支只写响应就 return 会让等待方
//     永远挂起（前端也就永远拿不到 done），症状与「回调解析错了」一模一样。
//   - 回环必须绑 `127.0.0.1` 且先 listen 拿到实际端口再构造回调地址：绑所有网卡
//     会让同局域网机器也能投递伪造回调；而端口被占用时回退系统随机端口后，
//     回调地址必须跟著改，否则回调会打到没人监听的地址上。
package trae

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/providers/core"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// callbackResult 是回环回调一次投递的结果。
type callbackResult struct {
	info       callbackInfo
	err        error
	rawRequest string
}

// callbackServer 是一次性回环回调监听器。
type callbackServer struct {
	ln      net.Listener
	server  *http.Server
	port    int
	results chan callbackResult
	once    sync.Once
}

// startCallbackServer 在 127.0.0.1 上启动一次性回调服务器。
//
// 先试首选端口，被占用（EADDRINUSE / EACCES）时回退系统随机端口；随机端口若低于
// 1024（浏览器会拒收该 redirect）则按失败处理，让调用方给出一句有下一步的话，
// 而不是丢一个页面会拒收的链接给用户。
func startCallbackServer(preferredPort int) (*callbackServer, error) {
	ln, err := listenLoopback(preferredPort)
	if err != nil {
		return nil, err
	}
	addr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		_ = ln.Close()
		return nil, errors.New("无法解析本地监听端口")
	}
	if addr.Port < minCallbackPort {
		_ = ln.Close()
		return nil, fmt.Errorf("本地回调端口 %d 低于浏览器可接受的下限 %d，请释放 %d 端口后重试",
			addr.Port, minCallbackPort, preferredPort)
	}

	cs := &callbackServer{
		ln:      ln,
		port:    addr.Port,
		results: make(chan callbackResult, 1),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != callbackPath && r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		// ⚠️ 任何分支都必须落定结果：解析失败只写响应就 return，会让等待方永久挂起。
		info, parseErr := parseCallback(r.URL.String())
		if parseErr != nil {
			writeCallbackPage(w, http.StatusBadRequest, false, parseErr.Error())
			cs.deliver(callbackResult{err: parseErr, rawRequest: r.URL.String()})
			return
		}
		writeCallbackPage(w, http.StatusOK, true, "已收到 Trae 授权，正在换取凭据…可以关闭此页面。")
		cs.deliver(callbackResult{info: info, rawRequest: r.URL.String()})
	})
	cs.server = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if serveErr := cs.server.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			cs.deliver(callbackResult{err: serveErr})
		}
	}()
	return cs, nil
}

// listenLoopback 优先绑定指定端口，被占用时回退系统随机端口。
func listenLoopback(port int) (net.Listener, error) {
	if port < 0 || port > 65535 {
		return nil, fmt.Errorf("非法端口号: %d", port)
	}
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err == nil {
		return ln, nil
	}
	if port > 0 {
		if fallback, fallbackErr := net.Listen("tcp", "127.0.0.1:0"); fallbackErr == nil {
			return fallback, nil
		}
	}
	return nil, fmt.Errorf("启动本地回调服务失败（端口 %d 不可用）: %w", port, err)
}

// URL 返回回调地址（用**实际**监听端口拼），形如 http://127.0.0.1:18080/authorize。
func (s *callbackServer) URL() string {
	return fmt.Sprintf("http://127.0.0.1:%d%s", s.port, callbackPath)
}

// Port 返回实际监听端口。
func (s *callbackServer) Port() int { return s.port }

// Wait 等待回调到达、监听异常或 ctx 结束。
func (s *callbackServer) Wait(ctx context.Context) (callbackResult, error) {
	select {
	case res := <-s.results:
		return res, nil
	case <-ctx.Done():
		return callbackResult{}, ctx.Err()
	}
}

// Close 关闭监听器，重复调用安全。
func (s *callbackServer) Close() error {
	var err error
	s.once.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		err = s.server.Shutdown(ctx)
		if err != nil {
			_ = s.ln.Close()
		}
	})
	return err
}

// deliver 投递一次回调结果（只会成功一次）。
func (s *callbackServer) deliver(res callbackResult) {
	select {
	case s.results <- res:
	default:
	}
}

// writeCallbackPage 给浏览器写一个面向用户的中文结果页。
func writeCallbackPage(w http.ResponseWriter, status int, ok bool, message string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	title := "Trae 登录失败"
	badge := "✗ 授权未完成"
	if ok {
		title = "Trae 登录成功"
		badge = "✓ 授权完成"
	}
	_, _ = io.WriteString(w, fmt.Sprintf(`<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8"><title>%s</title>
<style>body{margin:0;min-height:100vh;display:flex;align-items:center;justify-content:center;
background:#0a0d12;color:#f0f4f9;font-family:"Segoe UI","Microsoft YaHei",sans-serif}
.card{max-width:460px;padding:28px 32px;background:#141b26;border:1px solid #5d7290;border-radius:6px;text-align:center}
h1{margin:0 0 10px;font-size:20px}p{margin:0;color:#b1bccb;font-size:14px;line-height:1.6;word-break:break-word}</style>
</head><body><div class="card"><h1>%s %s</h1><p>%s</p></div></body></html>`,
		title, badge, title, escapeHTML(message)))
}

// login 执行完整的浏览器授权登录：起回环 → 打开授权页 → 等回调 → 兑换令牌。
func (p *Provider) login(ctx context.Context, onProgress core.ProgressFunc) (*core.LoginResult, error) {
	emit := func(progress core.LoginProgress) {
		if onProgress != nil {
			progress.Done = false
			onProgress(progress)
		}
	}

	emit(core.LoginProgress{Step: 1, Message: "正在生成 Trae 设备指纹与授权参数"})
	machineID, err := generateMachineID()
	if err != nil {
		return nil, err
	}
	deviceID, err := generateDeviceID()
	if err != nil {
		return nil, err
	}

	server, err := startCallbackServer(p.callbackPort)
	if err != nil {
		return nil, core.NewTransientNetworkError(providerID, 0, true,
			"无法启动本地回调服务（端口可能已被占用），请释放端口后重新发起登录", err)
	}
	defer func() { _ = server.Close() }()

	loginURL := buildLoginURL(machineID, deviceID, server.URL())
	emit(core.LoginProgress{
		Step:      2,
		Message:   "请使用 Trae 账号在浏览器中完成登录授权",
		VerifyURL: loginURL,
	})
	if openErr := p.openBrowser(loginURL); openErr != nil {
		// 打不开浏览器不是致命错误：VerifyURL 已推给前端，用户可自行复制打开。
		emit(core.LoginProgress{
			Step:         2,
			Message:      "无法自动打开浏览器，请手动复制链接完成授权",
			VerifyURL:    loginURL,
			FriendlyHint: "复制上方链接到浏览器打开，用 Trae 账号完成登录授权",
		})
	}

	waitCtx, cancel := context.WithTimeout(ctx, p.loginTimeout)
	defer cancel()
	emit(core.LoginProgress{Step: 3, Message: "等待浏览器完成 Trae 授权回调"})
	result, err := server.Wait(waitCtx)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, core.NewTransientNetworkError(providerID, 0, false,
				"等待授权超时（约 10 分钟），请重新发起登录并在浏览器中及时完成授权", err)
		}
		return nil, fmt.Errorf("本地回调服务异常: %w", err)
	}
	if result.err != nil {
		emit(core.LoginProgress{
			Step:         3,
			Message:      "授权回调无效",
			FriendlyHint: result.err.Error(),
		})
		return nil, core.NewAuthExpiredError(providerID, "", "",
			"授权回调无效："+result.err.Error()+"，请重新发起登录", result.err)
	}

	emit(core.LoginProgress{Step: 4, Message: "正在换取 Trae 访问令牌"})
	cred, err := p.credentialFromCallback(ctx, result.info, machineID, deviceID)
	if err != nil {
		return nil, err
	}
	raw, err := core.MarshalCredential(cred)
	if err != nil {
		return nil, err
	}

	emit(core.LoginProgress{Step: 5, Message: "正在查询账号额度"})
	loginResult := &core.LoginResult{
		Credential:  raw,
		Refreshable: cred.isRefreshable(),
		ExpiresAt:   cred.ExpiresAt,
		Nickname:    cred.displayNameOf(cred.UID),
	}
	if quota, quotaErr := p.probeQuota(ctx, store.ProviderAccount{Provider: providerID}, raw); quotaErr == nil {
		loginResult.Quota = quota
	}

	emit(core.LoginProgress{Step: 6, Message: "登录成功"})
	return loginResult, nil
}

// credentialFromCallback 用回调解出的凭证换取最终凭据。
//
// 两条分支（对齐参考实现）：有 refreshToken 走 ExchangeToken（并轮换 refresh）；
// 无 refreshToken 时直接用 userJwt.Token 兜底。随后用 GetUserInfo 补齐 uid 与
// 脱敏联系方式，**失败不阻塞**（回退回调里的值）。
func (p *Provider) credentialFromCallback(
	ctx context.Context,
	info callbackInfo,
	machineID, deviceID string,
) (traeCredential, error) {
	var exchange exchangeResult
	if strings.TrimSpace(info.RefreshToken) != "" {
		result, err := p.exchangeToken(ctx, info.RefreshToken, oauthHost)
		if err != nil {
			return traeCredential{}, err
		}
		exchange = result
	} else {
		// 无 refreshToken：直接用回调带的 access token，账号不可静默续期。
		exchange = exchangeResult{AccessToken: info.AccessToken}
	}
	if strings.TrimSpace(exchange.AccessToken) == "" {
		return traeCredential{}, core.NewAuthExpiredError(providerID, "", "",
			"换 token 后没有拿到访问令牌，请重新发起登录", errMissingToken)
	}

	userInfo := userInfoResult{
		UID:          info.UID,
		ScreenName:   fixNicknameMojibake(info.Nickname, info.UID),
		EnterpriseID: info.TenantID,
	}
	if fetched, ok := p.fetchUserInfo(ctx, exchange.AccessToken, oauthHost); ok {
		userInfo = userInfoResult{
			UID:          firstNonEmpty(fetched.UID, userInfo.UID),
			ScreenName:   firstNonEmpty(fetched.ScreenName, userInfo.ScreenName),
			EnterpriseID: firstNonEmpty(fetched.EnterpriseID, userInfo.EnterpriseID),
			Phone:        fetched.Phone,
			Email:        fetched.Email,
		}
	}
	if strings.TrimSpace(userInfo.UID) == "" {
		return traeCredential{}, core.NewAuthExpiredError(providerID, "", "",
			"无法确定 Trae 账号标识（回调 userInfo 与 GetUserInfo 均为空），请重新发起登录",
			errors.New("missing uid"))
	}
	return buildCredential(exchange, userInfo, machineID, deviceID, p.now().UnixMilli()), nil
}

// escapeHTML 转义 HTML 文本节点里的五个特殊字符。
func escapeHTML(text string) string {
	replacer := strings.NewReplacer(
		"&", "&amp;",
		"<", "&lt;",
		">", "&gt;",
		`"`, "&quot;",
		"'", "&#39;",
	)
	return replacer.Replace(text)
}
