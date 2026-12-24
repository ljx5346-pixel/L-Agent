// 千问办公的凭据形状、设备码登录与续期。
//
// 翻译自 JetHub（MIT License, Copyright (c) 2026 Jet）的 src/qoder.ts 与
// src/qoder-oauth.ts（千问办公与 Qoder 共用账号体系，登录协议同源）。
//
// 设备码流程（不起本地监听端口，故没有端口泄漏与回调伪造问题）：
//
//	① 生成 PKCE（verifier 43~128 字符，challenge = base64url(SHA-256(verifier))，**去 padding**）
//	② 打开 `{gateway}/users/sign-in?biz_variant=qoderwork&oauth_callback=<编码后的授权页>`
//	③ 轮询 `{gateway}/api/v1/deviceToken/poll?nonce&verifier&challenge_method=S256`
//	   —— **404 表示「用户尚未完成授权」，必须继续轮询**（该端点在网关白名单里，
//	   任意不存在的路径返回 401 而不是 404，故 404 是业务层的「会话未就绪」）
//	④ 拿到 token 后补一次 `/api/v1/userinfo` 取昵称（设备码响应里没有 user_name）
//
// 续期：`POST {gateway}/api/v1/deviceToken/refresh`，只发 refresh_token 与 machine_id
// （官方实现里 machine_token 来自本插件没有的 UMID 子系统）。
package qwenwork

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/providers/core"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// pkceAlphabet 是 RFC 7636 的 unreserved 字符集（66 个），与官方实现一致。
const pkceAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-._~"

// pkcePair 是一次 PKCE 校验的明文验证器与挑战。
type pkcePair struct {
	Verifier  string
	Challenge string
}

// deviceSession 是一次设备码登录会话。
type deviceSession struct {
	pkce pkcePair
	// nonce 是一次性随机串，轮询请求必须原样回传。
	nonce string
	// machineID 是本包生成并随凭据持久化的设备标识；续期请求体需要它。
	machineID string
}

// qwenworkCredential 是加密落盘的凭据正文。
type qwenworkCredential struct {
	// SecurityOauthToken 与 AccessToken 双写同值：官方取用顺序是
	// `security_oauth_token ?? access_token`，双写可兼容两条路径。
	SecurityOauthToken string `json:"security_oauth_token"`
	AccessToken        string `json:"access_token"`
	RefreshToken       string `json:"refresh_token,omitempty"`
	// ExpireTime 是访问令牌到期时刻（Unix 毫秒），0 表示未知（保守视为未过期，交给 401 判定）。
	ExpireTime int64 `json:"expire_time,omitempty"`
	// RefreshTokenExpireTime 是 refresh_token 到期时刻（Unix 毫秒），0 表示未知。
	RefreshTokenExpireTime int64 `json:"refresh_token_expire_time,omitempty"`
	// MachineID 必须持久化：续期请求体需要它，且它参与服务端的设备绑定。
	MachineID string `json:"machine_id"`
	// UID 是用户 id，仅用于会话密钥缓存键（续期不变）与排查。
	UID string `json:"uid,omitempty"`
	// Nickname 是展示名，登录后由 userinfo 补齐。
	Nickname string `json:"nickname,omitempty"`
}

// tokenPayload 是设备码响应/续期响应归一化后的载荷。
type tokenPayload struct {
	AccessToken           string
	RefreshToken          string
	ExpiresAt             int64
	RefreshTokenExpiresAt int64
	UID                   string
	UserName              string
}

// createDeviceSession 生成一次设备登录会话；machineID 为空时随机生成。
func createDeviceSession(machineID string) (deviceSession, error) {
	pkce, err := createPkce()
	if err != nil {
		return deviceSession{}, err
	}
	nonce, err := randomUUID()
	if err != nil {
		return deviceSession{}, err
	}
	if machineID == "" {
		machineID, err = randomUUID()
		if err != nil {
			return deviceSession{}, err
		}
	}
	return deviceSession{pkce: pkce, nonce: nonce, machineID: machineID}, nil
}

// createPkce 生成 PKCE 配对：verifier 长度取 43..128，challenge 去 padding。
func createPkce() (pkcePair, error) {
	buf := make([]byte, 1)
	if _, err := rand.Read(buf); err != nil {
		return pkcePair{}, fmt.Errorf("生成 PKCE 随机数失败: %w", err)
	}
	length := 43 + int(buf[0])%86
	raw := make([]byte, length)
	if _, err := rand.Read(raw); err != nil {
		return pkcePair{}, fmt.Errorf("生成 PKCE 验证器失败: %w", err)
	}
	var verifier strings.Builder
	verifier.Grow(length)
	for _, b := range raw {
		verifier.WriteByte(pkceAlphabet[int(b)%len(pkceAlphabet)])
	}
	sum := sha256.Sum256([]byte(verifier.String()))
	return pkcePair{
		Verifier:  verifier.String(),
		Challenge: base64.RawURLEncoding.EncodeToString(sum[:]),
	}, nil
}

// randomUUID 生成 RFC 4122 版本 4 的随机 UUID 字符串。
func randomUUID() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("生成随机标识失败: %w", err)
	}
	buf[6] = (buf[6] & 0x0f) | 0x40
	buf[8] = (buf[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", buf[0:4], buf[4:6], buf[6:8], buf[8:10], buf[10:16]), nil
}

// buildAuthURL 构造浏览器授权 URL。
//
// `client_id` 必须用 prod 值（用成 test 值会让服务端在授权回调阶段拒绝）。
// 千问办公额外套一层 sign-in 页：官方客户端先开登录页，登录后由 oauth_callback
// 跳到真正的授权页。
func buildAuthURL(session deviceSession) string {
	auth := url.Values{}
	auth.Set("challenge", session.pkce.Challenge)
	auth.Set("challenge_method", "S256")
	auth.Set("nonce", session.nonce)
	auth.Set("machine_id", session.machineID)
	auth.Set("client_id", clientID)
	auth.Set("redirect_uri", redirectURI)
	inner := gatewayBase + deviceSelectPath + "?" + auth.Encode()

	wrap := url.Values{}
	wrap.Set("biz_variant", loginPageBizVariant)
	wrap.Set("oauth_callback", inner)
	return loginPageBase + "?" + wrap.Encode()
}

// buildPollURL 构造设备码轮询 URL。
//
// 必须挂 gatewayBase：qwenwork 的授权页、轮询、续期全部在同一域，写错 host 会让登录
// 永远失败。
func buildPollURL(session deviceSession) string {
	query := url.Values{}
	query.Set("nonce", session.nonce)
	query.Set("verifier", session.pkce.Verifier)
	query.Set("challenge_method", "S256")
	return gatewayBase + pollPath + "?" + query.Encode()
}

// loginUserCode 由 nonce 派生 8 位大写短代码，供前端展示「正在等待哪一次登录」。
//
// 只取 nonce 的前 8 个十六进制字符并转大写：它不含凭据信息，也不会被上游解释，
// 纯粹用于日志与界面上的这一次登录对账。
func loginUserCode(nonce string) string {
	trimmed := strings.ToUpper(strings.ReplaceAll(nonce, "-", ""))
	if len(trimmed) > 8 {
		trimmed = trimmed[:8]
	}
	return trimmed
}

// parseTokenPayload 解析设备码/续期响应。
//
// 登录响应用 `token`、续期响应用 `device_token`，故两者都认；垃圾输入返回空 AccessToken
// 而不抛错，由调用方判定失败。
func parseTokenPayload(value json.RawMessage) tokenPayload {
	var source map[string]any
	if err := json.Unmarshal(value, &source); err != nil {
		return tokenPayload{}
	}
	return tokenPayload{
		AccessToken:           readStringField(source, "token", "device_token", "access_token"),
		RefreshToken:          readStringField(source, "refresh_token", "refreshToken"),
		ExpiresAt:             readTimestampField(source, "expires_at", "expiresAt"),
		RefreshTokenExpiresAt: readTimestampField(source, "refresh_token_expires_at", "refreshTokenExpiresAt"),
		UID:                   readStringField(source, "user_id", "userId"),
		UserName:              readStringField(source, "user_name", "userName"),
	}
}

// readStringField 依次尝试多个键，返回第一个非空字符串。
func readStringField(source map[string]any, keys ...string) string {
	for _, key := range keys {
		if value, ok := source[key].(string); ok && value != "" {
			return value
		}
	}
	return ""
}

// readTimestampField 把时间值解析成 Unix 毫秒；10 位视为秒，13 位视为毫秒。
//
// 无法解析返回 0： 「没有过期时间」与「1970 年过期」是两回事，不能填 0 冒充已过期。
func readTimestampField(source map[string]any, keys ...string) int64 {
	for _, key := range keys {
		value, ok := source[key]
		if !ok {
			continue
		}
		switch v := value.(type) {
		case float64:
			if v <= 0 {
				continue
			}
			if v < 1e12 {
				return int64(v * 1000)
			}
			return int64(v)
		case string:
			if strings.TrimSpace(v) == "" {
				continue
			}
			if ts, err := time.Parse(time.RFC3339Nano, v); err == nil {
				return ts.UnixMilli()
			}
		}
	}
	return 0
}

// buildCredential 由 token 载荷与设备标识组装凭据。
func buildCredential(payload tokenPayload, machineID, nickname string) qwenworkCredential {
	name := strings.TrimSpace(nickname)
	if name == "" {
		name = payload.UserName
	}
	return qwenworkCredential{
		SecurityOauthToken:     payload.AccessToken,
		AccessToken:            payload.AccessToken,
		RefreshToken:           payload.RefreshToken,
		ExpireTime:             payload.ExpiresAt,
		RefreshTokenExpireTime: payload.RefreshTokenExpiresAt,
		MachineID:              machineID,
		UID:                    payload.UID,
		Nickname:               name,
	}
}

// bearerToken 返回 Bearer 令牌（security_oauth_token 优先，与官方实现一致）。
func (c qwenworkCredential) bearerToken() string {
	if t := strings.TrimSpace(c.SecurityOauthToken); t != "" {
		return t
	}
	return strings.TrimSpace(c.AccessToken)
}

// isRefreshable 判断凭据是否可静默续期（判据只「有 refresh_token」，与是否过期无关）。
func (c qwenworkCredential) isRefreshable() bool {
	return strings.TrimSpace(c.RefreshToken) != ""
}

// isExpired 判断访问令牌是否已过期；无过期时间时保守视为未过期（交给服务端 401 判定）。
func (c qwenworkCredential) isExpired(nowMs int64) bool {
	return c.ExpireTime > 0 && c.ExpireTime <= nowMs
}

// login 执行完整的设备码登录：生成参数 → 打开授权页 → 轮询 → 补昵称 → 探测额度。
func (p *Provider) login(ctx context.Context, onProgress core.ProgressFunc) (*core.LoginResult, error) {
	emit := func(progress core.LoginProgress) {
		if onProgress != nil {
			progress.Done = false
			onProgress(progress)
		}
	}

	emit(core.LoginProgress{Step: 1, Message: "正在生成千问办公授权参数"})
	session, err := createDeviceSession("")
	if err != nil {
		return nil, err
	}
	loginURL := buildAuthURL(session)
	// 千问办公的协议**没有服务端下发的 user_code**（它靠浏览器里的登录态 + 轮询取令牌），
	// 故这里的 UserCode 取本机生成的登录票据短代码：前端据此展示「正在等待哪一次登录」，
	// 用户报障时也能与日志对账。真正要复制给用户的是 VerifyURL。
	userCode := loginUserCode(session.nonce)

	emit(core.LoginProgress{
		Step:      2,
		Message:   "请使用千问办公账号扫码或登录授权",
		VerifyURL: loginURL,
		UserCode:  userCode,
	})
	if err := p.openBrowser(loginURL); err != nil {
		emit(core.LoginProgress{
			Step:         2,
			Message:      "无法自动打开浏览器，请手动复制链接完成授权",
			VerifyURL:    loginURL,
			UserCode:     userCode,
			FriendlyHint: "复制上方链接到浏览器打开，用千问办公账号完成登录授权",
		})
	}

	emit(core.LoginProgress{Step: 3, Message: "等待浏览器完成授权"})
	payload, err := p.pollDeviceToken(ctx, session)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(payload.AccessToken) == "" {
		return nil, core.NewAuthExpiredError(providerID, "", "",
			"登录响应缺少访问令牌，请重新发起登录", errors.New("missing access_token"))
	}

	cred := buildCredential(payload, session.machineID, "")
	emit(core.LoginProgress{Step: 4, Message: "正在获取账号信息"})
	if nickname, nameErr := p.fetchNickname(ctx, cred); nameErr == nil && nickname != "" {
		cred.Nickname = nickname
	}

	raw, err := core.MarshalCredential(cred)
	if err != nil {
		return nil, err
	}
	result := &core.LoginResult{
		Credential:  raw,
		Refreshable: cred.isRefreshable(),
		ExpiresAt:   cred.ExpireTime,
		Nickname:    cred.Nickname,
	}

	emit(core.LoginProgress{Step: 5, Message: "正在查询账号积分"})
	if quota, quotaErr := p.probeQuota(ctx, store.ProviderAccount{Provider: providerID}, raw); quotaErr == nil {
		result.Quota = quota
	}

	emit(core.LoginProgress{Step: 6, Message: "登录成功"})
	return result, nil
}

// pollDeviceToken 轮询设备码端点直到拿到 token 或超时。
//
// 404 表示「用户尚未完成授权」必须继续轮询；其余非 2xx 视为服务端异常立即抛错
// （那是故障，不是「等用户」）；网络失败容忍 pollMaxFailures 次。
func (p *Provider) pollDeviceToken(ctx context.Context, session deviceSession) (tokenPayload, error) {
	pollURL := buildPollURL(session)
	deadline := p.now().Add(p.loginTimeout)
	failures := 0
	serverErrorPrefix := "千问办公登录服务返回异常"

	for p.now().Before(deadline) {
		if err := ctx.Err(); err != nil {
			return tokenPayload{}, err
		}
		resp, err := p.getJSON(ctx, pollURL, nil)
		if err != nil {
			if ctx.Err() != nil {
				return tokenPayload{}, ctx.Err()
			}
			failures++
			if failures >= pollMaxFailures {
				return tokenPayload{}, core.NewTransientNetworkError(providerID, 0, true,
					fmt.Sprintf("无法连接千问办公登录服务（连续 %d 次失败）", failures), err)
			}
			if sleepErr := sleepCtx(ctx, p.pollInterval); sleepErr != nil {
				return tokenPayload{}, sleepErr
			}
			continue
		}
		failures = 0
		switch {
		case resp.Status == http.StatusNotFound:
			if sleepErr := sleepCtx(ctx, p.pollInterval); sleepErr != nil {
				return tokenPayload{}, sleepErr
			}
			continue
		case resp.Status < 200 || resp.Status >= 300:
			return tokenPayload{}, core.NewTransientNetworkError(providerID, resp.Status, false,
				fmt.Sprintf("%s（HTTP %d）", serverErrorPrefix, resp.Status), nil)
		}
		payload := parseTokenPayload(resp.Body)
		if payload.AccessToken != "" {
			return payload, nil
		}
		if sleepErr := sleepCtx(ctx, p.pollInterval); sleepErr != nil {
			return tokenPayload{}, sleepErr
		}
	}
	return tokenPayload{}, core.NewTransientNetworkError(providerID, 0, false,
		"登录等待已超时，请重新发起登录", errors.New("login timeout"))
}

// fetchNickname 取用户展示名。
//
// 失败返回空串而不抛错：昵称只是展示信息，拿不到不该让登录整体失败（与过期时间
// 读不到时的处理同原则）。
func (p *Provider) fetchNickname(ctx context.Context, cred qwenworkCredential) (string, error) {
	resp, err := p.getJSON(ctx, gatewayBase+userInfoPath, map[string]string{
		"Authorization": "Bearer " + cred.bearerToken(),
	})
	if err != nil {
		return "", err
	}
	if resp.Status < 200 || resp.Status >= 300 {
		return "", fmt.Errorf("userinfo HTTP %d", resp.Status)
	}
	var body struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(resp.Body, &body); err != nil {
		return "", err
	}
	return strings.TrimSpace(body.Name), nil
}

// refresh 用 refresh_token 静默续期。
//
// 续期响应里没有 machine_id / uid / nickname，必须沿用旧值：丢了会让下一次续期缺少
// 设备标识。
func (p *Provider) refresh(
	ctx context.Context,
	acc store.ProviderAccount,
	cred core.Credential,
) (*core.RefreshResult, error) {
	decoded, err := core.UnmarshalCredential[qwenworkCredential](cred)
	if err != nil {
		return nil, core.NewAuthExpiredError(providerID, acc.ID, "",
			"本地凭据无法解析，请在渠道中心重新登录该账号", err)
	}
	if !decoded.isRefreshable() {
		return nil, core.NewAuthExpiredError(providerID, acc.ID, "",
			"该账号不支持静默续期，请在渠道中心重新登录", errors.New("missing refresh_token"))
	}
	if strings.TrimSpace(decoded.MachineID) == "" {
		return nil, core.NewAuthExpiredError(providerID, acc.ID, "",
			"凭据缺少设备标识，请在渠道中心重新登录", errors.New("missing machine_id"))
	}

	body, err := json.Marshal(map[string]string{
		"refresh_token": decoded.RefreshToken,
		"machine_id":    decoded.MachineID,
	})
	if err != nil {
		return nil, fmt.Errorf("编码续期请求失败: %w", err)
	}
	resp, err := p.postJSON(ctx, gatewayBase+refreshPath, body, nil)
	if err != nil {
		return nil, err
	}
	if resp.Status == http.StatusUnauthorized || resp.Status == http.StatusForbidden {
		return nil, core.NewAuthExpiredError(providerID, acc.ID, "",
			"续期被拒绝，请在渠道中心重新登录该账号", errors.New(truncateText(resp.Body, 200)))
	}
	if resp.Status == http.StatusTooManyRequests {
		return nil, core.NewRateLimitError(providerID, "", 0, 0,
			"续期请求触发限流，系统将稍后自动重试", nil)
	}
	if resp.Status < 200 || resp.Status >= 300 {
		return nil, core.NewTransientNetworkError(providerID, resp.Status, false,
			"续期请求暂时失败，系统将自动退避重试", errors.New(truncateText(resp.Body, 200)))
	}

	payload := parseTokenPayload(resp.Body)
	if payload.AccessToken == "" {
		return nil, core.NewTransientNetworkError(providerID, resp.Status, false,
			"续期响应缺少访问令牌，系统将自动重试", errors.New("missing access_token"))
	}

	next := buildCredential(payload, decoded.MachineID, decoded.Nickname)
	if next.RefreshToken == "" {
		// 续期响应没带新 refresh_token 时沿用旧的，避免把可续期凭据变成不可续期。
		next.RefreshToken = decoded.RefreshToken
		next.RefreshTokenExpireTime = decoded.RefreshTokenExpireTime
	}
	if next.UID == "" {
		next.UID = decoded.UID
	}
	if next.Nickname == "" {
		next.Nickname = decoded.Nickname
	}

	rawCred, err := core.MarshalCredential(next)
	if err != nil {
		return nil, err
	}
	refreshable := true
	result := &core.RefreshResult{
		Credential:  rawCred,
		Refreshable: &refreshable,
		ExpiresAt:   next.ExpireTime,
		Nickname:    next.Nickname,
	}
	if quota, quotaErr := p.probeQuota(ctx, acc, rawCred); quotaErr == nil {
		result.Quota = quota
	}
	return result, nil
}

// jsonResponse 是一次非流式请求的原始响应。
type jsonResponse struct {
	Status int
	Body   json.RawMessage
}

// getJSON 发起 GET 并读取响应体（带产品头族与可选附加头）。
func (p *Provider) getJSON(ctx context.Context, rawURL string, headers map[string]string) (*jsonResponse, error) {
	reqCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, fmt.Errorf("构造请求失败: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	applyExtraHeaders(req)
	return p.doJSON(req)
}

// postJSON 发起 POST 并读取响应体。
func (p *Provider) postJSON(
	ctx context.Context,
	rawURL string,
	body []byte,
	headers map[string]string,
) (*jsonResponse, error) {
	reqCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, rawURL, bytesReader(body))
	if err != nil {
		return nil, fmt.Errorf("构造请求失败: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	applyExtraHeaders(req)
	return p.doJSON(req)
}

// doJSON 执行请求并把响应体读成 JSON（非 JSON 时保留原文，由调用方按状态码判定）。
func (p *Provider) doJSON(req *http.Request) (*jsonResponse, error) {
	resp, err := p.httpClient.Do(req)
	if err != nil {
		if req.Context().Err() != nil {
			return nil, req.Context().Err()
		}
		return nil, core.NewTransientNetworkError(providerID, 0, true,
			"连接千问办公网关失败，请检查网络或代理后重试", err)
	}
	defer resp.Body.Close()
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if readErr != nil {
		return nil, core.NewTransientNetworkError(providerID, resp.StatusCode, true,
			"读取响应失败", readErr)
	}
	if len(raw) == 0 {
		return &jsonResponse{Status: resp.StatusCode}, nil
	}
	return &jsonResponse{Status: resp.StatusCode, Body: json.RawMessage(raw)}, nil
}

// sleepCtx 等待指定时长，可被 ctx 取消。
func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// truncateText 按字符截断文本，供错误详情复用（不会切断中文）。
func truncateText(raw []byte, maxRunes int) string {
	return truncateRunes(strings.TrimSpace(string(raw)), maxRunes)
}

// truncateRunes 按字符（而非字节）截断。
func truncateRunes(s string, maxRunes int) string {
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes])
}
