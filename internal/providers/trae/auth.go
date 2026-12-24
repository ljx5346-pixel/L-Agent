// Trae 的凭据形状、令牌兑换与静默续期。
//
// 翻译自 JetHub（MIT License, Copyright (c) 2026 Jet）的 src/trae.ts（凭据结构、
// ExchangeToken / GetUserInfo 解析）与 src/trae-auth.ts（续期终态判定）。
//
// 两条不能省的约束：
//   - `refresh_token` 每次 `ExchangeToken` 都会**轮换**，续期后必须立刻回写；
//     沿用旧值会让下一次续期拿到「已被消费」的令牌。
//   - 续期的终态判定有**三条独立依据**（缺任一条都会让用户卡在无解的重试里）：
//     ① HTTP 401/403；② 分类为 session-dead；③ 拿到了 2xx、响应体也是 JSON，
//     却没有 access_token —— 后者不是瞬时故障，重试一万次也不会有令牌。
//     反之传输层失败与 5xx 必须是**可重试**的普通错误，否则一次网络抖动就会
//     让用户重新登录。
//
// 响应体一律**先取文本再解析**：凭据失效时网关返回 HTML 错误页，直接按 JSON
// 解析抛出的 `invalid character '<'` 对用户毫无意义，也看不出真正原因是凭据过期。
package trae

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/ljx5346-pixel/L-Agent/internal/providers/core"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// errMissingToken 表示兑换接口返回了 2xx 却没有 access_token（终态）。
var errMissingToken = errors.New("兑换接口未返回访问令牌")

// traeCredential 是加密落盘的凭据正文。
//
// 字段名与 JetHub 的 `TraeCredential` 对齐（snake_case），便于与参考实现互认。
type traeCredential struct {
	// AccessToken 是访问令牌，随每次请求以 `Cloud-IDE-JWT` 头发送。
	AccessToken string `json:"access_token"`
	// RefreshToken 是刷新令牌，**每次续期都会轮换**，续期后必须回写新值。
	RefreshToken string `json:"refresh_token,omitempty"`
	// ExpiresAt 是访问令牌到期时刻（Unix 毫秒），0 表示未知（交给 401 判定）。
	ExpiresAt int64 `json:"expires_at,omitempty"`
	// UID 是用户唯一 id，用于账号去重与设备身份派生。
	UID string `json:"uid,omitempty"`
	// Nickname 是展示名；服务端的 ScreenName 是按 uid 自动生成的默认名，多账号
	// 无法区分，故登录后会补脱敏手机号/邮箱优先展示。
	Nickname string `json:"nickname,omitempty"`
	// Phone 是脱敏手机号（形如 `130******00`），多账号消歧最有效的字段。
	Phone string `json:"phone,omitempty"`
	// Email 是脱敏邮箱，短信登录的账号为空。
	Email string `json:"email,omitempty"`
	// MachineID 是 32 位 hex 设备指纹，**续期时绝不可重新生成**：上游按它标识
	// 设备，换了可能要求重新登录。
	MachineID string `json:"machine_id"`
	// DeviceID 是 32 位 hex 设备号，**账号间必须互异**：同一天两账号共用会被
	// 「该设备已签到」拦截。
	DeviceID string `json:"device_id"`
	// EnterpriseID 是企业（租户）id，仅用于展示与排查。
	EnterpriseID string `json:"enterprise_id,omitempty"`
}

// isRefreshable 判断凭据是否可静默续期（判据只「有 refresh_token」）。
func (c traeCredential) isRefreshable() bool {
	return strings.TrimSpace(c.RefreshToken) != ""
}

// isExpired 判断访问令牌是否已过期；无到期时间时保守视为未过期（交给 401 判定）。
func (c traeCredential) isExpired(nowMs int64) bool {
	return c.ExpiresAt > 0 && c.ExpiresAt <= nowMs
}

// displayNameOf 返回账号展示名：手机号优先，其次邮箱、昵称，最后回退 uid。
//
// 服务端的 ScreenName 是按 uid 自动生成的默认名（实测 `用户26815487395` 这种），
// 多账号一屏列出来根本认不出谁是谁；`GetUserInfo` 下发的脱敏手机号末两位互异，
// 是唯一可靠的区分依据。两者都是**脱敏**形态，照原样展示，不要试图还原。
func (c traeCredential) displayNameOf(fallback string) string {
	if v := strings.TrimSpace(c.Phone); v != "" {
		return v
	}
	if v := strings.TrimSpace(c.Email); v != "" {
		return v
	}
	if v := strings.TrimSpace(c.Nickname); v != "" {
		return v
	}
	if v := strings.TrimSpace(c.UID); v != "" {
		return v
	}
	return fallback
}

// exchangeResult 是 ExchangeToken 响应归一化后的载荷。
type exchangeResult struct {
	AccessToken          string
	RefreshToken         string
	TokenExpireAt        int64
	TokenExpireDuration  int64
	RefreshTokenExpireAt int64
}

// userInfoResult 是 GetUserInfo 响应归一化后的载荷。
type userInfoResult struct {
	UID          string
	ScreenName   string
	EnterpriseID string
	Phone        string
	Email        string
}

// randomHex 生成 n 个字节的十六进制串（2n 个字符）。
func randomHex(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("生成随机标识失败: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// generateMachineID 生成 32 位 hex 设备指纹（等价 `openssl rand -hex 16`）。
func generateMachineID() (string, error) {
	return randomHex(16)
}

// generateDeviceID 生成 32 位 hex 设备号（与 machine_id 同格式、账号间互异）。
func generateDeviceID() (string, error) {
	return randomHex(16)
}

// deriveDeviceID15 由 user_id 确定性派生 15 位纯数字设备号。
//
// 上游对对话端点的 `X-Device-Id` 启用了格式校验：32 位 hex 或 16 位数字都会被
// 秒拒为 `code=4011`（伪装成限流），15 位纯数字稳定 200。派生而非随机是为了让
// 每账号确定性稳定、多账号互异，且与积分端点上报同一设备号。
func deriveDeviceID15(userID string) string {
	sum := sha256.Sum256([]byte(userID + "#devid"))
	var b strings.Builder
	b.Grow(15)
	for i := 0; i < 15; i++ {
		b.WriteByte('0' + sum[i]%10)
	}
	return b.String()
}

// machineTraceID 由 machineID + deviceID 派生登录追踪号（取拼接串尾部 16 字符）。
//
// 作用是让回调能被关联回本次登录：上游不保证回传 machine_id/device_id，
// 但会原样回传 login_trace_id。
func machineTraceID(machineID, deviceID string) string {
	joined := machineID + deviceID
	if len(joined) >= 16 {
		return joined[len(joined)-16:]
	}
	return strings.Repeat("0", 16-len(joined)) + joined
}

// buildLoginURL 构造登录门户的授权地址（对齐参考实现的完整参数集）。
//
// 参数一个都不能少：`auth_callback_url` 的名字错了（写成 callback_url /
// redirect_uri）上游拿不到回调地址，登录页会永远停在授权中；`login_trace_id`
// 是回调反查 pending 的唯一凭据；`x_*` 系列是客户端形态伪装。
func buildLoginURL(machineID, deviceID, callbackURL string) string {
	query := strings.Join([]string{
		"login_version=1",
		"auth_from=solo",
		"login_channel=native_ide",
		"plugin_version=" + pluginVersion,
		"auth_type=local",
		"client_id=" + clientID,
		"redirect=0",
		"login_trace_id=" + machineTraceID(machineID, deviceID),
		"auth_callback_url=" + callbackURL,
		"machine_id=" + machineID,
		"device_id=" + deviceID,
		"x_device_id=" + deviceID,
		"x_machine_id=" + machineID,
		"x_device_brand=" + consoleDeviceBrand,
		"x_device_type=" + consoleDeviceType,
		"x_os_version=1.0",
		"x_app_version=" + ideVersion,
		"x_app_type=stable",
	}, "&")
	return joinURL(consoleHost, "/authorization") + "?" + query
}

// parseJSONParam 解析回调里原样携带的 JSON 参数（userInfo / userJwt）。
//
// 上游的中文昵称存在**双重编码**（实测 `Óû§8847309959`），故再容错解一层
// percent-encoding。解不出对象返回 nil。
func parseJSONParam(raw string) map[string]json.RawMessage {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	candidates := []string{trimmed}
	if decoded, err := urlUnescape(trimmed); err == nil && decoded != trimmed {
		candidates = append(candidates, decoded)
	}
	for _, candidate := range candidates {
		if obj := asObject(json.RawMessage(candidate)); obj != nil {
			return obj
		}
	}
	return nil
}

// callbackInfo 是从回调 URL 解出的原始凭证。
type callbackInfo struct {
	RefreshToken string
	AccessToken  string
	UID          string
	Nickname     string
	TenantID     string
	AuthCode     string
}

// parseCallback 解析回调 URL，提取凭证字段。
//
// 回调形态是 `?refreshToken=…&userInfo={…}&userJwt={…}`：它**直接回传令牌**，
// 不是 OAuth 的 `?code=` 授权码交换。但上游并存 PKCE 新流程（回调带
// `code` / `authCodeInfo`），故两种形态都识别：只有授权码时如实报出
// 「上游走了 PKCE 流程，本实现暂不支持」，而不是含糊地说「缺少 refreshToken」。
func parseCallback(rawURL string) (callbackInfo, error) {
	query, err := parseQuery(rawURL)
	if err != nil {
		return callbackInfo{}, fmt.Errorf("回调 URL 无法解析: %w", err)
	}
	userInfo := parseJSONParam(query.get("userInfo"))
	userJwt := parseJSONParam(query.get("userJwt"))

	info := callbackInfo{
		RefreshToken: strings.TrimSpace(query.get("refreshToken")),
		UID:          firstNonEmpty(readString(userInfo, "UserID"), readString(userInfo, "userId")),
		Nickname:     readString(userInfo, "ScreenName"),
		// 回调里的字段名是 TenantID（不是 EnterpriseID）。
		TenantID: firstNonEmpty(readString(userInfo, "TenantID"), readString(userInfo, "tenantId")),
	}
	// query 缺 refreshToken 时回退 userJwt.RefreshToken；两者都缺才用 userJwt.Token 兜底。
	if info.RefreshToken == "" {
		info.RefreshToken = firstNonEmpty(readString(userJwt, "RefreshToken"), readString(userJwt, "refreshToken"))
	}
	if info.RefreshToken == "" {
		info.AccessToken = firstNonEmpty(readString(userJwt, "Token"), readString(userJwt, "token"))
	}
	// PKCE 形态：code / authCode / authCodeInfo.code（authCodeInfo 可能是纯 code 字符串）。
	authCode := firstNonEmpty(
		strings.TrimSpace(query.get("code")),
		strings.TrimSpace(query.get("authCode")),
		readString(parseJSONParam(query.get("authCodeInfo")), "code"),
		readString(parseJSONParam(query.get("authCodeInfo")), "authCode"),
		strings.TrimSpace(query.get("authCodeInfo")),
	)
	if authCode != "" {
		info.AuthCode = authCode
	}
	if info.RefreshToken == "" && info.AccessToken == "" {
		if info.AuthCode != "" {
			return callbackInfo{}, fmt.Errorf(
				"上游返回了 PKCE 授权码（code/authCodeInfo），本实现暂不支持该流程，请确认 Trae 授权页是否已切换到新流程")
		}
		return callbackInfo{}, errors.New("回调未携带 refreshToken / userJwt.Token / code")
	}
	return info, nil
}

// fixNicknameMojibake 修复回调昵称的双重编码乱码。
//
// 上游中文昵称被按 latin-1 误读一次（实测 `Óû§8847309959`）。回转编码成功的判据是
// 结果不含替换字符且全部为可见字符；修不好且不含 CJK 时回退「用户+uid 末 4 位」，
// 以免把乱码写进凭据并展示给用户。
func fixNicknameMojibake(raw, uid string) string {
	if raw == "" {
		return ""
	}
	decoded := latin1ToUTF8(raw)
	if decoded != "" && !strings.ContainsRune(decoded, '\uFFFD') && isPrintable(decoded) {
		return decoded
	}
	if !containsCJK(raw) {
		suffix := uid
		if len(suffix) > 4 {
			suffix = suffix[len(suffix)-4:]
		}
		if suffix == "" {
			return "用户"
		}
		return "用户" + suffix
	}
	return raw
}

// parseExchangeResponse 解析 ExchangeToken 响应（`{Result: {Token, RefreshToken, …}}`）。
//
// 大小写两种键名都认（上游在不同网关下发的形态不一致）；缺 Token 时返回 false，
// 由调用方判定失败 —— 不返回半截结构。
func parseExchangeResponse(body json.RawMessage) (exchangeResult, bool) {
	root := parseRawObject(body)
	result := asObject(root["Result"])
	if result == nil {
		result = asObject(root["result"])
	}
	if result == nil {
		return exchangeResult{}, false
	}
	accessToken := firstNonEmpty(
		readString(result, "Token"), readString(result, "token"), readString(result, "accessToken"))
	if accessToken == "" {
		return exchangeResult{}, false
	}
	return exchangeResult{
		AccessToken:          accessToken,
		RefreshToken:         firstNonEmpty(readString(result, "RefreshToken"), readString(result, "refreshToken")),
		TokenExpireAt:        firstNonZero(readInt(result, "TokenExpireAt"), readInt(result, "tokenExpireAt")),
		TokenExpireDuration:  firstNonZero(readInt(result, "TokenExpireDuration"), readInt(result, "tokenExpireDuration")),
		RefreshTokenExpireAt: firstNonZero(readInt(result, "RefreshExpireAt"), readInt(result, "refreshExpireAt")),
	}, true
}

// parseUserInfoResponse 解析 GetUserInfo 响应（`{Result: {UserID, ScreenName, …}}`）。
//
// ⚠️ 手机号/邮箱只下发**脱敏**形态且字段名是 `NonPlainTextMobile` /
// `NonPlainTextEmail`（不是 Mobile / Phone / Email）。
func parseUserInfoResponse(body json.RawMessage) (userInfoResult, bool) {
	root := parseRawObject(body)
	result := asObject(root["Result"])
	if result == nil {
		result = asObject(root["result"])
	}
	if result == nil {
		return userInfoResult{}, false
	}
	uid := firstNonEmpty(readString(result, "UserID"), readString(result, "userId"), readString(result, "uid"))
	if uid == "" {
		return userInfoResult{}, false
	}
	screenName := firstNonEmpty(readString(result, "ScreenName"), readString(result, "screenName"))
	if screenName == "" {
		screenName = uid
	}
	return userInfoResult{
		UID:          uid,
		ScreenName:   screenName,
		EnterpriseID: firstNonEmpty(readString(result, "EnterpriseID"), readString(result, "enterpriseId")),
		Phone:        firstNonEmpty(readString(result, "NonPlainTextMobile"), readString(result, "nonPlainTextMobile")),
		Email:        firstNonEmpty(readString(result, "NonPlainTextEmail"), readString(result, "nonPlainTextEmail")),
	}, true
}

// expiresAtFromExchange 计算凭据到期毫秒时刻。
//
// 取值顺序（对齐参考实现）：绝对值 → 相对秒数 → JWT 的 exp。都拿不到返回 0，
// 表示「未知」而不是「已过期」—— 后者会让每个请求都白跑一次续期。
func expiresAtFromExchange(exchange exchangeResult, nowMs int64) int64 {
	if exchange.TokenExpireAt > 1e12 {
		return exchange.TokenExpireAt
	}
	if exchange.TokenExpireAt > 0 {
		return exchange.TokenExpireAt * 1000
	}
	if exchange.TokenExpireDuration > 0 {
		return nowMs + exchange.TokenExpireDuration*1000
	}
	return jwtExpiresAtMs(exchange.AccessToken)
}

// buildCredential 由兑换结果与用户信息组装凭据。
func buildCredential(
	exchange exchangeResult,
	info userInfoResult,
	machineID, deviceID string,
	nowMs int64,
) traeCredential {
	return traeCredential{
		AccessToken:  exchange.AccessToken,
		RefreshToken: exchange.RefreshToken,
		ExpiresAt:    expiresAtFromExchange(exchange, nowMs),
		UID:          info.UID,
		Nickname:     info.ScreenName,
		Phone:        info.Phone,
		Email:        info.Email,
		MachineID:    machineID,
		DeviceID:     deviceID,
		EnterpriseID: info.EnterpriseID,
	}
}

// applyRefresh 用续期结果更新凭据，保留全部身份字段。
//
// `machine_id` / `device_id` / uid / 昵称 / 手机号**完全不动**：它们不在续期响应里，
// 丢了会让下一次续期缺少设备标识，也会让账号卡片上的展示信息凭空消失。
func applyRefresh(previous traeCredential, exchange exchangeResult, nowMs int64) traeCredential {
	next := previous
	next.AccessToken = exchange.AccessToken
	// 新 refresh_token 为空时沿用旧值，避免把可续期凭据变成不可续期。
	if strings.TrimSpace(exchange.RefreshToken) != "" {
		next.RefreshToken = exchange.RefreshToken
	}
	next.ExpiresAt = expiresAtFromExchange(exchange, nowMs)
	return next
}

// exchangeToken 用 refresh_token 换取新的 access/refresh 令牌。
//
// 成功返回归一化载荷；失败按**终态三条依据**分类：HTTP 401/403、分类为
// session-dead、或 2xx 却没有 access_token（`errMissingToken`）。其余（网络、
// 5xx、429）保持可重试，避免一次抖动就让用户重新登录。
func (p *Provider) exchangeToken(
	ctx context.Context,
	refreshToken string,
	host string,
) (exchangeResult, error) {
	if strings.TrimSpace(refreshToken) == "" {
		return exchangeResult{}, fmt.Errorf("%w: 缺少 refresh_token", errMissingToken)
	}
	payload := map[string]string{
		"ClientID":     clientID,
		"RefreshToken": refreshToken,
		"ClientSecret": exchangeClientSecret,
		"UserID":       "",
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return exchangeResult{}, fmt.Errorf("编码兑换请求失败: %w", err)
	}
	if strings.TrimSpace(host) == "" {
		host = oauthHost
	}
	status, raw, err := p.doJSON(ctx, http.MethodPost, joinURL(host, exchangePath), body, oauthHeaders())
	if err != nil {
		return exchangeResult{}, err
	}

	exchange, ok := parseExchangeResponse(raw)
	if !ok {
		kind := classifyHTTPError(status, string(raw))
		// 终态三条依据（任一成立即需重新登录）：
		// ① 状态码 401/403 最权威；② 分类为 session-dead；
		// ③ 2xx + 合法 JSON 却没有令牌 —— 重试一万次也不会有。
		switch {
		case status == http.StatusUnauthorized || status == http.StatusForbidden:
			return exchangeResult{}, core.NewAuthExpiredError(providerID, "", "",
				"续期被拒绝（HTTP "+fmt.Sprint(status)+"），请在渠道中心重新登录该账号", nil)
		case kind == errorSessionDead:
			return exchangeResult{}, core.NewAuthExpiredError(providerID, "", "",
				"续期返回会话失效，请在渠道中心重新登录该账号", nil)
		case isSuccessStatus(status) && jsonValid(raw):
			return exchangeResult{}, core.NewAuthExpiredError(providerID, "", "",
				"续期响应没有访问令牌，只能在渠道中心重新登录该账号", errMissingToken)
		case status == http.StatusTooManyRequests:
			return exchangeResult{}, core.NewRateLimitError(providerID, "", 0, 0,
				"续期请求触发限流，系统将稍后自动重试", nil)
		case status >= 500 || status == 0:
			return exchangeResult{}, core.NewTransientNetworkError(providerID, status, status == 0,
				"Trae 认证服务暂时不可用，系统将自动退避重试",
				errors.New(redactSecrets(truncateRunes(strings.TrimSpace(string(raw)), 200))))
		default:
			return exchangeResult{}, core.NewTransientNetworkError(providerID, status, false,
				"续期请求暂时失败，系统将自动退避重试",
				errors.New(redactSecrets(truncateRunes(strings.TrimSpace(string(raw)), 200))))
		}
	}
	return exchange, nil
}

// fetchUserInfo 拉取用户信息（昵称、脱敏手机号/邮箱）。
//
// 失败返回 false 而不抛错：它只是展示信息，拿不到不该让登录整体失败（与过期时间
// 读不到时的处理同原则）。
func (p *Provider) fetchUserInfo(ctx context.Context, accessToken, host string) (userInfoResult, bool) {
	if strings.TrimSpace(accessToken) == "" {
		return userInfoResult{}, false
	}
	if strings.TrimSpace(host) == "" {
		host = oauthHost
	}
	body, err := json.Marshal(map[string]string{"ReqSource": "IDE", "IDEVersion": ideVersion})
	if err != nil {
		return userInfoResult{}, false
	}
	headers := oauthHeaders()
	headers["X-Cloudide-Token"] = accessToken
	status, raw, err := p.doJSON(ctx, http.MethodPost, joinURL(host, userInfoPath), body, headers)
	if err != nil || !isSuccessStatus(status) {
		return userInfoResult{}, false
	}
	return parseUserInfoResponse(raw)
}

// refresh 用 refresh_token 静默续期。
func (p *Provider) refresh(
	ctx context.Context,
	acc store.ProviderAccount,
	cred core.Credential,
) (*core.RefreshResult, error) {
	decoded, err := core.UnmarshalCredential[traeCredential](cred)
	if err != nil {
		return nil, core.NewAuthExpiredError(providerID, acc.ID, "",
			"本地凭据无法解析，请在渠道中心重新登录该账号", err)
	}
	if !decoded.isRefreshable() {
		return nil, core.NewAuthExpiredError(providerID, acc.ID, "",
			"该账号不支持静默续期（缺少 refresh_token），请在渠道中心重新登录",
			errors.New("missing refresh_token"))
	}

	host := oauthHost
	exchange, err := p.exchangeToken(ctx, decoded.RefreshToken, host)
	if err != nil {
		return nil, err
	}

	next := applyRefresh(decoded, exchange, p.now().UnixMilli())
	// 续期响应不含设备标识与展示信息，沿用旧值（applyRefresh 已保留），但设备号
	// 若为空就补一个：空 device_id 会让积分端点报 9004。
	if strings.TrimSpace(next.MachineID) == "" {
		if machineID, genErr := generateMachineID(); genErr == nil {
			next.MachineID = machineID
		}
	}
	if strings.TrimSpace(next.DeviceID) == "" {
		if deviceID, genErr := generateDeviceID(); genErr == nil {
			next.DeviceID = deviceID
		}
	}

	rawCred, err := core.MarshalCredential(next)
	if err != nil {
		return nil, err
	}
	refreshable := next.isRefreshable()
	result := &core.RefreshResult{
		Credential:  rawCred,
		Refreshable: &refreshable,
		ExpiresAt:   next.ExpiresAt,
		Nickname:    next.displayNameOf(acc.Nickname),
	}
	if quota, quotaErr := p.probeQuota(ctx, acc, rawCred); quotaErr == nil {
		result.Quota = quota
	}
	return result, nil
}

// oauthHeaders 返回 ExchangeToken / GetUserInfo 的公共请求头（无签名，仅 UA）。
func oauthHeaders() map[string]string {
	return map[string]string{
		"Content-Type": "application/json",
		"Accept":       "application/json",
		"User-Agent":   productUserAgent,
	}
}

// doJSON 发起一次控制面请求并读回全部响应体。
//
// 非 2xx 也返回 body（调用方要从中提取业务码与文案），只在传输层失败时返回 error。
func (p *Provider) doJSON(
	ctx context.Context,
	method, rawURL string,
	body []byte,
	headers map[string]string,
) (int, json.RawMessage, error) {
	reqCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	var reader io.Reader
	if len(body) > 0 {
		reader = strings.NewReader(string(body))
	}
	req, err := http.NewRequestWithContext(reqCtx, method, rawURL, reader)
	if err != nil {
		return 0, nil, fmt.Errorf("构造请求失败: %w", err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := p.httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return 0, nil, ctx.Err()
		}
		return 0, nil, core.NewTransientNetworkError(providerID, 0, true,
			"连接 Trae 服务失败，请检查网络或代理后重试", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if readErr != nil {
		return resp.StatusCode, nil, core.NewTransientNetworkError(providerID, resp.StatusCode, true,
			"读取响应失败", readErr)
	}
	return resp.StatusCode, json.RawMessage(raw), nil
}

// isSuccessStatus 判断 HTTP 状态码是否属于 2xx。
func isSuccessStatus(status int) bool {
	return status >= 200 && status < 300
}

// jsonValid 判断字节是否是合法 JSON 对象（供「2xx 却没有令牌」的终态判据使用）。
//
// 复用标准库实现，同时要求顶层是对象：数组/标量不可能是令牌信封。
func jsonValid(raw []byte) bool {
	if !json.Valid(raw) {
		return false
	}
	var probe map[string]any
	return json.Unmarshal(raw, &probe) == nil && probe != nil
}
