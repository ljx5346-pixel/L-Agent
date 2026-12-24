// 本文件部分设计与实现翻译/借鉴自 JetHub（MIT License, Copyright (c) 2026 Jet）：
// src/buddy.ts。
package buddy

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/providers/core"
)

// credential 是持久化的 CodeBuddy 系凭据，由 core.Pool 加密落盘。
//
// 令牌外的字段全部可选：磁盘上既有老版本写入的部分凭据，也有企业版多出的
// enterprise_id，缺字段时按空值处理而不是解析失败。
type credential struct {
	// AccessToken 是对话与额度请求的 Bearer 令牌。
	AccessToken string `json:"access_token"`
	// RefreshToken 是静默续期令牌；为空表示该账号不可续期（只能重新登录）。
	RefreshToken string `json:"refresh_token"`
	// ExpiresAt 是原始过期时刻（毫秒时间戳字符串，或 ISO 8601）。
	ExpiresAt string `json:"expires_at,omitempty"`
	// RefreshExpiresAt 是 refresh_token 的过期时刻，形态同 ExpiresAt。
	RefreshExpiresAt string `json:"refresh_expires_at,omitempty"`
	TokenType        string `json:"token_type,omitempty"`
	Scope            string `json:"scope,omitempty"`
	// Domain 是登录时站点的快照，仅在产品未声明 APIDomain 时兜底 X-Domain。
	Domain string `json:"domain,omitempty"`
	UserID string `json:"user_id,omitempty"`
	// Nickname 优先取 login/account 的 nickname，缺失时回落到 JWT 声明（实测常为空）。
	Nickname     string `json:"nickname,omitempty"`
	EnterpriseID string `json:"enterprise_id,omitempty"`
	AccountType  string `json:"account_type,omitempty"`
}

// tokenData 是 auth/token 与 auth/token/refresh 响应 data 段的解析结果。
type tokenData struct {
	AccessToken      string
	RefreshToken     string
	ExpiresAtMs      int64
	RefreshExpiresMs int64
	TokenType        string
	Scope            string
	Domain           string
}

// accountData 是 login/account 响应 data 段的解析结果。
type accountData struct {
	UID          string
	Nickname     string
	EnterpriseID string
	AccountType  string
}

// expiresAtMs 解析凭据的绝对过期时刻（毫秒）；解析不出时返回 0。
//
// 实测上游 /v2/plugin/auth/token 只回相对秒数 expiresIn，故凭据里的 expires_at 可能为空；
// 此时回落到 access_token 这个 JWT 的 exp 声明——它同样是权威的过期时刻。
func (c credential) expiresAtMs() int64 {
	if ms := parseTimeMs(c.ExpiresAt); ms > 0 {
		return ms
	}
	return jwtClaimMs(c.AccessToken, "exp")
}

// refreshable 表示凭据是否携带可静默续期的 refresh_token。
func (c credential) refreshable() bool {
	return strings.TrimSpace(c.RefreshToken) != ""
}

// issuedAtMs 返回 access_token 的 iat（毫秒），读不到返回 0。
//
// 它是续期调度判定「距上次刷新多久」的唯一依据：本渠道 access_token 有效期以天计，
// 只按「距过期不足 1 小时」触发会让 refresh_token 闲置数十天而被服务端作废。
func (c credential) issuedAtMs() int64 {
	return jwtClaimMs(c.AccessToken, "iat")
}

// decodeCredential 把 core 传入的密文正文解析为凭据结构。
//
// providerID 只用于错误归属：两个产品共用一个实现，缺 access_token 时提示必须指向
// 发起调用的那个渠道，否则用户会在错误的面板里找账号。
func decodeCredential(providerID string, cred core.Credential) (credential, error) {
	c, err := core.UnmarshalCredential[credential](cred)
	if err != nil {
		return credential{}, err
	}
	if strings.TrimSpace(c.AccessToken) == "" {
		return credential{}, core.NewAuthExpiredError(providerID, "", "",
			"本地凭据缺少 access_token，请在渠道中心重新登录该账号", nil)
	}
	return c, nil
}

// encodeCredential 把凭据编码为可交给 core.Pool 加密保存的 JSON。
func encodeCredential(c credential) (core.Credential, error) {
	return core.MarshalCredential(c)
}

// jwtClaimMs 读取 JWT payload 中某个数值声明并换算为毫秒；非 JWT 或解析失败返回 0。
//
// 只做 payload 的 base64url 解码，不验签——该值仅用于展示与续期调度，不参与安全判定。
func jwtClaimMs(token, claim string) int64 {
	payload, ok := jwtPayload(token)
	if !ok {
		return 0
	}
	raw, ok := payload[claim]
	if !ok {
		return 0
	}
	value, ok := raw.(float64)
	if !ok || value <= 0 {
		return 0
	}
	return int64(value * 1000)
}

// jwtStringClaim 读取 JWT payload 中的字符串声明，按顺序返回第一个非空值。
func jwtStringClaim(token string, claims ...string) string {
	payload, ok := jwtPayload(token)
	if !ok {
		return ""
	}
	for _, claim := range claims {
		if s, ok := payload[claim].(string); ok {
			if trimmed := stripControlChars(s); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

// jwtPayload 解码 JWT 的 payload 段；段数不足或 JSON 非法时返回 false。
func jwtPayload(token string) (map[string]any, bool) {
	parts := strings.Split(strings.TrimSpace(token), ".")
	if len(parts) < 2 {
		return nil, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return nil, false
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, false
	}
	return payload, true
}

// timeLayouts 是上游可能下发的绝对时刻形态；不带时区的按 UTC 解析。
var timeLayouts = []string{
	"2006-01-02T15:04:05Z07:00",
	"2006-01-02T15:04:05",
	"2006-01-02 15:04:05",
	"2006-01-02 15:04:05Z07:00",
}

// parseTimeMs 把绝对时刻解析为毫秒时间戳；纯数字按秒/毫秒自适应，解析失败返回 0。
func parseTimeMs(raw string) int64 {
	text := strings.TrimSpace(raw)
	if text == "" {
		return 0
	}
	if matched, _ := regexp.MatchString(`^\d+$`, text); matched {
		value, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			return 0
		}
		// 1e12 是毫秒与秒的分界：早于 2001 年的毫秒时间戳不可能出现。
		if value > 1_000_000_000_000 {
			return value
		}
		return value * 1000
	}
	for _, layout := range timeLayouts {
		if t, err := time.Parse(layout, text); err == nil {
			return t.UnixMilli()
		}
	}
	return 0
}

// controlChars 匹配 CR/LF/Tab 等控制字符。
//
// 上游的 scope 字段会下发多行文本（如 "profile\n offline_access"），控制字符留在凭据里
// 会让落盘 JSON 变成非法形状，读回时整个凭据解析失败——表现为有效期与昵称「丢失」。
var controlChars = regexp.MustCompile(`[\x00-\x1F\x7F]+`)

// stripControlChars 去掉控制字符并把连续空白折叠为单个空格。
func stripControlChars(value string) string {
	cleaned := controlChars.ReplaceAllString(value, " ")
	return strings.Join(strings.Fields(cleaned), " ")
}

// readString 从 JSON 对象安全读取字符串字段，兼容上游把时间戳下发成数字。
func readString(source map[string]any, key string) string {
	switch value := source[key].(type) {
	case string:
		return stripControlChars(value)
	case float64:
		return strconv.FormatInt(int64(value), 10)
	case json.Number:
		return value.String()
	default:
		return ""
	}
}

// readNumber 从 JSON 对象安全读取数值字段，兼容数字型字符串。
func readNumber(source map[string]any, key string) (float64, bool) {
	switch value := source[key].(type) {
	case float64:
		return value, true
	case json.Number:
		if f, err := value.Float64(); err == nil {
			return f, true
		}
	case string:
		if f, err := strconv.ParseFloat(strings.TrimSpace(value), 64); err == nil {
			return f, true
		}
	}
	return 0, false
}

// readBool 从 JSON 对象读取布尔字段。
func readBool(source map[string]any, key string) bool {
	value, ok := source[key].(bool)
	return ok && value
}

// asObject 断言 JSON 值为对象。
func asObject(value any) (map[string]any, bool) {
	object, ok := value.(map[string]any)
	return object, ok && object != nil
}

// asArray 断言 JSON 值为数组。
func asArray(value any) ([]any, bool) {
	items, ok := value.([]any)
	return items, ok
}

// parseTokenData 解析令牌数据。
//
// 上游只给相对秒数（expiresIn / refreshExpiresIn）时，以 access_token 的 iat 为基准换算，
// 缺 iat 时退回当前时刻：否则凭据的 expires_at 会一直是空串，界面显示「有效期未知」。
func parseTokenData(data map[string]any) tokenData {
	access := readString(data, "accessToken")
	return tokenData{
		AccessToken:      access,
		RefreshToken:     readString(data, "refreshToken"),
		ExpiresAtMs:      absoluteExpiryMs(data, "expiresAt", "expiresIn", access),
		RefreshExpiresMs: absoluteExpiryMs(data, "refreshExpiresAt", "refreshExpiresIn", access),
		TokenType:        firstNonEmpty(readString(data, "tokenType"), "Bearer"),
		Scope:            readString(data, "scope"),
		Domain:           readString(data, "domain"),
	}
}

// absoluteExpiryMs 取绝对过期时刻（毫秒）；只有相对秒数时用 access_token 的 iat 换算。
func absoluteExpiryMs(data map[string]any, absoluteKey, relativeKey, accessToken string) int64 {
	if ms := parseTimeMs(readString(data, absoluteKey)); ms > 0 {
		return ms
	}
	seconds, ok := readNumber(data, relativeKey)
	if !ok || seconds <= 0 {
		return 0
	}
	baseMs := jwtClaimMs(accessToken, "iat")
	if baseMs <= 0 {
		baseMs = time.Now().UnixMilli()
	}
	return baseMs + int64(seconds*1000)
}

// parseAccountData 解析账户数据；账户类型缺失时按 personal 处理。
func parseAccountData(data map[string]any) accountData {
	return accountData{
		UID:          readString(data, "uid"),
		Nickname:     readString(data, "nickname"),
		EnterpriseID: readString(data, "enterpriseId"),
		AccountType:  firstNonEmpty(readString(data, "type"), "personal"),
	}
}

// buildCredential 组合令牌与账户数据为可持久化凭据。
//
// 昵称回退顺序：login/account 的 nickname → JWT nickname → JWT preferred_username → JWT name。
// 实测 login/account 的 nickname 恒为空，真正的昵称只在 access_token 的声明里。
func buildCredential(token tokenData, account accountData) credential {
	return credential{
		AccessToken:      token.AccessToken,
		RefreshToken:     token.RefreshToken,
		ExpiresAt:        millisToString(token.ExpiresAtMs),
		RefreshExpiresAt: millisToString(token.RefreshExpiresMs),
		TokenType:        token.TokenType,
		Scope:            token.Scope,
		Domain:           token.Domain,
		UserID:           firstNonEmpty(account.UID, jwtStringClaim(token.AccessToken, "sub")),
		Nickname: firstNonEmpty(
			account.Nickname,
			jwtStringClaim(token.AccessToken, "nickname", "preferred_username", "name"),
		),
		EnterpriseID: account.EnterpriseID,
		AccountType:  account.AccountType,
	}
}

// millisToString 把毫秒时间戳转成凭据里的字符串形态；0 保持空串（表示未知）。
func millisToString(ms int64) string {
	if ms <= 0 {
		return ""
	}
	return strconv.FormatInt(ms, 10)
}

// firstNonEmpty 返回第一个非空字符串，全空时返回空串。
func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// decorateLoginURL 按产品配置追加登录 URL 参数。
//
// 国际版需要额外的 version 与 loginSessionId：后者由客户端生成、仅用于服务端日志追踪
// （实测无校验语义）。platform/state/路径全部来自服务端下发的 authUrl，不得重建 URL。
func decorateLoginURL(authURL string, p product) string {
	if !p.AppendSessionParams {
		return authURL
	}
	parsed, err := url.Parse(authURL)
	if err != nil {
		return authURL
	}
	query := parsed.Query()
	if p.PluginVersion != "" {
		query.Set("version", p.PluginVersion)
	}
	query.Set("loginSessionId", randomUUID())
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

// isDeepSeekModel 判断是否为 DeepSeek 系模型（前缀匹配，不区分大小写）。
//
// DeepSeek 系「开思考」必须同时带 thinking:{type:enabled} 与 reasoning_effort 档位，
// 缺任一上游都按不思考应答；其余模型族走各自形态，不需要该开关。
func isDeepSeekModel(modelID string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(modelID)), "deepseek")
}
