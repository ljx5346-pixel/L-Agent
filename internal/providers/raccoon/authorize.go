// Raccoon 官方授权页 + 回环回调链路（默认主登录路径）。
//
// 翻译自 JetHub（MIT License, Copyright (c) 2026 Jet）的 src/raccoon-authorize.ts 与
// src/raccoon-oauth.ts 的 `exchangeRaccoonAuthorizationCode`。
//
// # 链路
//
//	打开 https://xiaohuanxiong.com/authorize?login_source=desktop&appname=…&desktop_callback=loopback
//	         &redirect=http://127.0.0.1:<port>/auth/callback&state=<64 hex>
//	用户在官方网页内完成登录（手机号或页面自带的微信扫码）并确认授权，页面顶层导航回跳 →
//	本地回环接收端校验 `?code=<授权码>&state=<回显>` → 换码
//
// # 为什么它是主路径
//
// 官方桌面端 2026-11-05 构建已改走 `/authorize` 授权页，原有的扫码确认页 `/login/mp`
// 自 2026-11-04 起全部 404（IAM 签发仍返回 200，导致旧扫码路径拿到的是死链）。
// 官方 `/authorize` 页支持 `desktop_callback=loopback`，可把一次性授权码投递到本机
// `127.0.0.1:<port>/auth/callback`。
//
// # 五条实测约束（全部来自参考实现的取证，别凭直觉改）
//
//   - 参数名**多一个键整条链接就作废**（页面解析器判 null），故只放白名单里的键。
//   - 回环地址必须是 `http://127.0.0.1:<4~5 位端口>/auth/callback`（页面用它自己的正则校验）。
//   - `state` 必须是 **64 位小写 hex**，且回调里原样回显。
//   - `Origin` **只在存在时**才校验：官方页面用顶层层级导航投递，而顶层导航**不发
//     Origin** —— 改成「必须存在」会让真浏览器里 100% 收不到回调。
//   - 单枚授权码只能用一次；上游重放回 `200035`（该码不存在/已过期/已消费），只能重开一轮。
package raccoon

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/providers/core"
)

// authorizeAppName 是授权页上显示的「申请授权的应用」名。
//
// 官方页面对三个 appname 有白名单（办公小浣熊客户端 / 商汤小浣熊客户端 /
// Office Raccoon），其余名字也能解析但确认文案会照抄那个未知字符串，故默认用实测
// 走通的那个。
const authorizeAppName = "办公小浣熊客户端"

// authorizeParamNames 是官方页面解析器接受的**全部**参数名（多一个键整条链接作废）。
var authorizeParamNames = []string{
	"login_source", "appname", "state", "redirect", "ide", "org", "lang", "desktop_callback",
}

// loopbackRedirectShape 是官方页面自己那条回环地址正则。
//
// 页面会拒收的 redirect 只会**在投递那一刻**解析失败 ⇒ 那种 URL 是「看着能点、
// 点了没反应」的死路。故发出之前先自己拒掉。
var loopbackRedirectShape = regexp.MustCompile(`^http://127\.0\.0\.1:[1-9][0-9]{3,4}/auth/callback$`)

// buildAuthorizeURL 构造浏览器登录的授权页地址。
//
// 每个参数都在**发出之前**按官方页面的规则自查；不合规就返回错误（带具名原因），
// 让调用方能给出一句有下一步的话，而不是丢一个页面会拒收的链接给用户。
func buildAuthorizeURL(port int, state string) (string, error) {
	if port < 1024 || port > 65535 {
		return "", errors.New("授权页回环端口必须是 1024..65535 的整数")
	}
	redirect := fmt.Sprintf("http://127.0.0.1:%d%s", port, loopbackCallbackPath)
	if !loopbackRedirectShape.MatchString(redirect) {
		return "", errors.New("回环地址必须是 http://127.0.0.1:<4~5 位端口>/auth/callback")
	}
	if !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(state) {
		return "", errors.New("授权 state 必须是 64 位小写 hex")
	}

	parsed, err := url.Parse(apiBase)
	if err != nil {
		return "", fmt.Errorf("解析网关地址失败: %w", err)
	}
	if parsed.Scheme != "https" {
		return "", errors.New("网关地址必须是 https")
	}
	parsed.Path = authorizePath
	parsed.RawQuery = ""
	query := parsed.Query()
	query.Set("login_source", "desktop")
	query.Set("appname", authorizeAppName)
	query.Set("desktop_callback", "loopback")
	query.Set("redirect", redirect)
	query.Set("state", state)
	parsed.RawQuery = query.Encode()

	// 自查：造出来的参数名必须全在官方白名单里（多一个键整条链接作废）。
	for key := range parsed.Query() {
		if !containsString(authorizeParamNames, key) {
			return "", fmt.Errorf("授权参数名 %s 不在官方页面白名单里", key)
		}
	}
	return parsed.String(), nil
}

// containsString 判断切片里是否含指定字符串。
func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

// authorizeReceiver 是一次回环授权接收端。
type authorizeReceiver struct {
	ln           net.Listener
	server       *http.Server
	port         int
	state        string
	authorizeURL string
	results      chan authorizeResult
	consumed     atomic.Bool
}

// authorizeResult 是一次回调投递的结果（授权码只在成功且校验通过时出现）。
type authorizeResult struct {
	Code   string
	Reason string
	Err    error
}

// startAuthorizeReceiver 启动回环接收端并返回接收端句柄。
//
// 端口只有在操作系统分配之后才知道（传 0 表示随机），故调用方必须在把 URL 交给
// 浏览器**之前** await 它 —— 那时接收端已经在听，不存在「页面往一个还不是我们的
// 端口跳」的窗口。
func startAuthorizeReceiver(ctx context.Context, preferredPort int) (*authorizeReceiver, error) {
	state, err := randomState()
	if err != nil {
		return nil, err
	}
	ln, err := listenLoopbackAuthorize(preferredPort)
	if err != nil {
		return nil, err
	}
	addr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		_ = ln.Close()
		return nil, errors.New("无法解析回环监听端口")
	}
	// 官方页面拒收 < 1024 的端口 ⇒ 整条链是死路，直接关掉并报错。
	if addr.Port < 1024 {
		_ = ln.Close()
		return nil, fmt.Errorf("回环端口 %d 低于授权页可接受的下限 1024", addr.Port)
	}
	authorizeURL, err := buildAuthorizeURL(addr.Port, state)
	if err != nil {
		_ = ln.Close()
		return nil, err
	}

	receiver := &authorizeReceiver{
		ln:           ln,
		port:         addr.Port,
		state:        state,
		authorizeURL: authorizeURL,
		results:      make(chan authorizeResult, 1),
	}
	authority := fmt.Sprintf("127.0.0.1:%d", addr.Port)
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if receiver.consumed.Load() {
			// 一次性：有效回调被取走后，端口对后续请求一律回 409，不得再投递。
			writePlain(w, http.StatusConflict, "used")
			return
		}
		result := validateAuthorizeRequest(r, receiver.state, authority, apiBase)
		if result.Code == "" {
			// 拒绝非回调请求（如浏览器的 /favicon.ico 或异常探针）后继续等待真正回调，
			// 绝不终止本轮登录。
			writePlain(w, http.StatusBadRequest, "rejected: "+result.Reason)
			return
		}
		if !receiver.consumed.CompareAndSwap(false, true) {
			writePlain(w, http.StatusConflict, "used")
			return
		}
		// 先把 200 写出去再关服务：硬拆会把 socket 掐在半截，浏览器会读成「登录失败」。
		writePlain(w, http.StatusOK, "authorized")
		receiver.deliver(result)
	})
	receiver.server = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		IdleTimeout:       20 * time.Second,
		MaxHeaderBytes:    8192,
	}
	go func() {
		if serveErr := receiver.server.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			receiver.deliver(authorizeResult{Reason: "serve", Err: serveErr})
		}
	}()
	_ = ctx
	return receiver, nil
}

// listenLoopbackAuthorize 只绑 127.0.0.1（绑所有网卡会让同局域网机器也能投递伪造回调）。
func listenLoopbackAuthorize(port int) (net.Listener, error) {
	if port < 0 || port > 65535 {
		return nil, fmt.Errorf("非法端口号: %d", port)
	}
	return net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
}

// validateAuthorizeRequest 校验回调请求并取出授权码。
//
// 每条拒绝都**说规则的名字、不说它的输入**：`code` 的值就是凭据，绝不能出现在响应体
// 或日志里。两条「头存在才查」的判据是必需的，不要按「安全加固」的直觉改成必须存在。
func validateAuthorizeRequest(r *http.Request, expectedState, expectedAuthority, expectedOrigin string) authorizeResult {
	if r.Method != http.MethodGet {
		return authorizeResult{Reason: "method"}
	}
	if expectedAuthority != "" && r.Host != expectedAuthority {
		return authorizeResult{Reason: "host"}
	}
	if r.RemoteAddr != "" {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil || host != "127.0.0.1" {
			return authorizeResult{Reason: "source"}
		}
	}
	if r.URL.Path != loopbackCallbackPath {
		return authorizeResult{Reason: "path"}
	}
	// 只有 `code` / `state` 两个键，且各出现一次。
	for key := range r.URL.Query() {
		if key != "code" && key != "state" {
			return authorizeResult{Reason: "keys"}
		}
	}
	if len(r.URL.Query()["state"]) != 1 || len(r.URL.Query()["code"]) != 1 {
		return authorizeResult{Reason: "keys"}
	}
	rawLen := len(r.RequestURI)
	if rawLen == 0 {
		rawLen = len(r.URL.String())
	}
	if rawLen > authorizeCallbackMaxLength {
		return authorizeResult{Reason: "length"}
	}
	// `Origin` / `Sec-Fetch-Dest` **只在存在时**才校验：顶层层级导航不发 Origin，
	// 改成「必须存在」会让真浏览器里 100% 收不到回调。
	if origin := r.Header.Get("Origin"); origin != "" && origin != expectedOrigin {
		return authorizeResult{Reason: "origin"}
	}
	if dest := r.Header.Get("Sec-Fetch-Dest"); dest != "" && dest != "document" {
		return authorizeResult{Reason: "fetch-dest"}
	}
	receivedState := r.URL.Query().Get("state")
	// `^[a-f0-9]{64}$` 预判是承重的：等长比较对不等长输入会越界/抛错，
	// 拒绝原因会从 `state` 退化成 `url`（诊断信息丢失）。
	if !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(receivedState) ||
		subtle.ConstantTimeCompare([]byte(receivedState), []byte(expectedState)) != 1 {
		return authorizeResult{Reason: "state"}
	}
	code := strings.TrimSpace(r.URL.Query().Get("code"))
	if code == "" || len(code) > authorizeCodeMaxLength || containsControl(code) {
		return authorizeResult{Reason: "code"}
	}
	return authorizeResult{Code: code}
}

// containsControl 判断字符串里是否含控制字符。
func containsControl(text string) bool {
	for _, char := range text {
		if char < 0x20 || char == 0x7f {
			return true
		}
	}
	return false
}

// deliver 投递一次结果（只会成功一次）。
func (r *authorizeReceiver) deliver(result authorizeResult) {
	select {
	case r.results <- result:
	default:
	}
}

// Wait 等待回调到达或 ctx 结束。
func (r *authorizeReceiver) Wait(ctx context.Context) (authorizeResult, error) {
	select {
	case result := <-r.results:
		if result.Err != nil {
			return result, result.Err
		}
		return result, nil
	case <-ctx.Done():
		return authorizeResult{}, ctx.Err()
	}
}

// Close 关闭接收端，重复调用安全。
func (r *authorizeReceiver) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return r.server.Shutdown(ctx)
}

// writePlain 写一个纯文本响应（不回显任何凭据）。
func writePlain(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Connection", "close")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}

// randomState 生成 64 位小写 hex 的 CSRF state。
func randomState() (string, error) {
	buf := make([]byte, authorizeStateBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// exchangeAuthorizeCode 用授权码换凭据。
//
// 成功门（官方那道门，逐字重述）：必须有 `access_token`，且满足二者之一 ——
// 一枚**有效**的 IAM 令牌，或一枚 refresh token。差一点就是拒绝 + 具名原因，
// **绝不**产出半截凭据（存下半个凭据 = 存下一个轮换之后什么都不剩的东西）。
func (p *Provider) exchangeAuthorizeCode(ctx context.Context, code string) (credential, error) {
	payload, err := json.Marshal(map[string]string{"authorization_code": strings.TrimSpace(code)})
	if err != nil {
		return credential{}, core.NewTransientNetworkError(providerID, 0, false, "编码换码请求失败", err)
	}
	status, raw, doErr := p.doJSON(ctx, http.MethodPost,
		buildEndpoint(authPrefix, "/login_with_authorization_code"), payload,
		map[string]string{"Content-Type": "application/json"})
	if doErr != nil {
		return credential{}, doErr
	}
	env := parseEnvelope(json.RawMessage(raw), status)
	if status == http.StatusUnauthorized {
		return credential{}, core.NewAuthExpiredError(providerID, "", "",
			"授权码已失效，请重新发起登录", errors.New("session dead"))
	}
	if env.Code == authCodeNotFound {
		return credential{}, core.NewAuthExpiredError(providerID, "", "",
			"授权码不存在或已被使用，请重新发起登录", errors.New("authorization_code_not_found_error"))
	}
	if !isSuccessStatus(status) || !env.ok() {
		return credential{}, core.NewTransientNetworkError(providerID, status, false,
			"换取授权码失败", errors.New(env.errorText("换码失败")))
	}
	cred, ok := credentialFromEnvelope(env.Data)
	if !ok {
		return credential{}, core.NewAuthExpiredError(providerID, "", "",
			"授权码换取的凭据缺少访问令牌，请重新发起登录", errors.New("missing access_token"))
	}
	// 成功门（与 JetHub `exchangeRaccoonAuthorizationCode` 一致）：
	// IAM 令牌须通过 iss/sub/exp 校验（不要求 refresh_token）；
	// legacy 令牌必须带非空 refresh_token，否则落地就是「过期即死」。
	if isIAMToken(cred.AccessToken) {
		if !iamTokenIsValid(cred.AccessToken, iamIssuer, p.now()) {
			return credential{}, core.NewAuthExpiredError(providerID, "", "",
				"授权码换取的 IAM 令牌无效或已过期，请重新发起登录",
				errors.New("token_invalid"))
		}
	} else if !cred.isRefreshable() {
		return credential{}, core.NewAuthExpiredError(providerID, "", "",
			"授权码换取的凭据缺少 refresh_token，请重新发起登录",
			errors.New("refresh_missing"))
	}
	return cred, nil
}

// loginWithAuthorize 走官方授权页 + 回环回调完成登录。
func (p *Provider) loginWithAuthorize(ctx context.Context, emit func(core.LoginProgress)) (*core.LoginResult, error) {
	emit(core.LoginProgress{Step: 1, Message: "正在启动本地授权回调服务"})
	receiver, err := startAuthorizeReceiver(ctx, 0)
	if err != nil {
		return nil, core.NewTransientNetworkError(providerID, 0, true,
			"无法启动本地授权回调服务（端口不可用），请稍后重试", err)
	}
	defer func() { _ = receiver.Close() }()

	emit(core.LoginProgress{
		Step:         2,
		Message:      "正在打开浏览器，请在小浣熊授权页完成登录",
		VerifyURL:    receiver.authorizeURL,
		FriendlyHint: "在打开的网页中用手机号或微信扫码登录并点击确认授权；如未自动打开可复制上方链接",
	})
	if openErr := p.openBrowser(receiver.authorizeURL); openErr != nil {
		emit(core.LoginProgress{
			Step:         2,
			Message:      "无法自动打开浏览器，请手动复制链接完成授权",
			VerifyURL:    receiver.authorizeURL,
			FriendlyHint: "复制上方链接到浏览器打开，用手机号或微信扫码登录并确认授权",
		})
	}

	emit(core.LoginProgress{Step: 3, Message: "等待浏览器授权回调"})
	timeout := p.loginTimeout
	if timeout <= 0 {
		timeout = authorizeTimeout
	}
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	result, waitErr := receiver.Wait(waitCtx)
	if waitErr != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(waitErr, context.DeadlineExceeded) {
			return nil, core.NewTransientNetworkError(providerID, 0, false,
				"等待授权超时，请重新发起登录", waitErr)
		}
		return nil, fmt.Errorf("本地授权回调异常: %w", waitErr)
	}
	if result.Code == "" {
		return nil, core.NewAuthExpiredError(providerID, "", "",
			"授权回调未携带有效授权码（"+result.Reason+"），请重新发起登录",
			errors.New(result.Reason))
	}

	emit(core.LoginProgress{Step: 4, Message: "正在换取小浣熊凭据"})
	cred, err := p.exchangeAuthorizeCode(ctx, result.Code)
	if err != nil {
		return nil, err
	}
	if deviceID, genErr := randomHex(16); genErr == nil {
		cred.DeviceID = deviceID
	}
	emit(core.LoginProgress{Step: 5, Message: "正在确认会话并查询账号信息"})
	loginResult, err := p.finishLogin(ctx, cred)
	if err != nil {
		return nil, err
	}
	emit(core.LoginProgress{Step: 6, Message: "登录成功"})
	return loginResult, nil
}
