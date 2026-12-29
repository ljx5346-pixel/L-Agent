// Raccoon 凭据形状、过期判定、手机号加密与静默续期。
//
// 翻译自 JetHub（MIT License, Copyright (c) 2026 Jet）的 src/raccoon.ts
// （凭据结构 / `decodeJwtExpMs` / `raccoonCredentialExpiresAtMs` /
// `encryptRaccoonPhone`）与 src/raccoon-oauth.ts（`refreshRaccoonCredential`）。
//
// 三条实测约束：
//   - 过期判定必须**回退解析 JWT 的 `exp`**：`expires_at` 是可选字段，老凭据或手工
//     导入的凭据可能没有它。只读 `expires_at` 会让过期判定**恒为 false**，于是续期
//     永远跳过这些账号 —— 表现为「凭据悄悄过期、续期从不触发」，全程无任何报错。
//   - 续期响应可能**只返回新的 access_token**（不带新 refresh_token），此时必须
//     保留旧值，否则续期一次就把账号变成不可续期。
//   - 手机号必须 AES-128-CFB 加密（密钥 16 字节，写成 aes-256-cfb 会因长度不足抛错）；
//     输出是 `Base64(iv ‖ ciphertext)`。CFB 是流密码，填充开关不影响输出。
package raccoon

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/providers/core"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// credential 是加密落盘的凭据正文。
type credential struct {
	// AccessToken 是 JWT，随每次请求以 Bearer 发送。
	//
	// ⚠️ 字段名必须是 `access_token`：账号池按该字段反查账号 id（与参考实现同键）。
	AccessToken string `json:"access_token"`
	// RefreshToken 是续期令牌；服务端可能不轮换它，故续期时要保留旧值。
	RefreshToken string `json:"refresh_token,omitempty"`
	// ExpiresAt 是过期时刻（Unix 毫秒），由 JWT 的 exp 推算。
	ExpiresAt int64 `json:"expires_at,omitempty"`
	// OfficeIdentity 是 `personal` 或组织码（随 `X-Org-Code` 头下发）。
	OfficeIdentity string `json:"office_identity,omitempty"`
	// UserID 是用户 id（账号去重与排查用）。
	UserID string `json:"user_id,omitempty"`
	// Nickname 是展示名。
	//
	// ⚠️ 服务端的 `name` 是**自动生成的默认名**（实测本机账号为 `RaccoonAva`，即
	// 「Raccoon」+ 随机串），微信扫码不回传微信昵称 ⇒ 它不适合做多账号区分。
	Nickname string `json:"nickname,omitempty"`
	// Phone 是绑定手机号，多账号消歧唯一可靠的依据。
	Phone string `json:"phone,omitempty"`
	// DeviceID 是设备指纹（32 位 hex），随 `X-Client-Device-ID` 下发。
	DeviceID string `json:"device_id,omitempty"`
}

// UnmarshalJSON 容忍 expires_at 为数字、数字字符串或 RFC3339 时间串（外部导入的凭据形状不一）。
func (c *credential) UnmarshalJSON(data []byte) error {
	type plain credential
	aux := struct {
		*plain
		ExpiresAt json.RawMessage `json:"expires_at"`
	}{plain: (*plain)(c)}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	c.ExpiresAt = 0
	raw := strings.Trim(strings.TrimSpace(string(aux.ExpiresAt)), "\"")
	if raw == "" || raw == "null" {
		return nil
	}
	if n, err := strconv.ParseInt(raw, 10, 64); err == nil {
		c.ExpiresAt = n
		return nil
	}
	if ts, err := time.Parse(time.RFC3339, raw); err == nil {
		c.ExpiresAt = ts.UnixMilli()
	}
	// 无法识别则按未知处理，回退 JWT exp。
	return nil
}

// isRefreshable 判断凭据是否可静默续期（该产品**有** refresh 端点）。
func (c credential) isRefreshable() bool {
	return strings.TrimSpace(c.RefreshToken) != ""
}

// expiresAtMs 返回凭据的过期时刻，取值优先级 `expires_at` → JWT 的 `exp`。
//
// 返回 0 表示「未知」而不是「已过期」：无过期信息时宁可拿一个可能过期的凭据去试
// （服务端会回 401，我们能识别并续期），也不要凭猜测阻止用户使用。
func (c credential) expiresAtMs() int64 {
	if strings.TrimSpace(c.AccessToken) == "" {
		return 0
	}
	if c.ExpiresAt > 0 {
		return c.ExpiresAt
	}
	return jwtExpiresAtMs(c.AccessToken)
}

// isExpired 判断凭据是否已过期；无任何过期信息时视为**不过期**。
func (c credential) isExpired(nowMs int64) bool {
	expiresAt := c.expiresAtMs()
	return expiresAt > 0 && expiresAt <= nowMs
}

// displayNameOf 返回账号展示名：昵称 + 手机号尾号（缺一则回退另一个）。
//
// 服务端的名字是自动生成的默认名，多账号会重名；手机号尾号是唯一可靠的区分依据
// （与参考实现的「名字 + 手机尾号」口径一致）。
func (c credential) displayNameOf(fallback string) string {
	name := strings.TrimSpace(c.Nickname)
	phone := strings.TrimSpace(c.Phone)
	suffix := ""
	if len(phone) >= 4 {
		suffix = phone[len(phone)-4:]
	}
	switch {
	case name != "" && suffix != "":
		return name + "（" + suffix + "）"
	case name != "":
		return name
	case suffix != "":
		return "小浣熊" + suffix
	default:
		return fallback
	}
}

// jwtExpiresAtMs 解码 JWT 的 `exp` 并换算成毫秒。
//
// **只解码、不验签**：这里只关心「什么时候该续期」，签名由服务端校验。
// 任何解析失败都返回 0（= 未知），让调用方降级而不是崩掉。
func jwtExpiresAtMs(token string) int64 {
	claims := jwtClaims(token)
	if claims == nil {
		return 0
	}
	raw, ok := claims["exp"]
	if !ok {
		return 0
	}
	var seconds float64
	switch value := raw.(type) {
	case float64:
		seconds = value
	case json.Number:
		parsed, err := value.Float64()
		if err != nil {
			return 0
		}
		seconds = parsed
	default:
		return 0
	}
	if seconds <= 0 {
		return 0
	}
	return int64(seconds) * 1000
}

// jwtClaims 解出 JWT 的 payload 声明集合；非法输入返回 nil。
func jwtClaims(token string) map[string]any {
	parts := strings.Split(strings.TrimSpace(token), ".")
	if len(parts) < 2 {
		return nil
	}
	raw, err := base64URLDecode(parts[1])
	if err != nil {
		return nil
	}
	var claims map[string]any
	if err := json.Unmarshal(raw, &claims); err != nil {
		return nil
	}
	return claims
}

// isIAMToken 判断令牌是否为 IAM 形态（JWT 的 `iss` 以 `/iam` 结尾）。
//
// ⚠️ **不验签**：签名由服务端负责校验；这里只决定「是否需要业务会话确认」。
// 2026-11-14 起扫码登录迁到 IAM，由此换回的令牌**不能直接调用业务 API**，必须先
// 执行一次业务会话确认；而迁移之前签发的旧令牌不是 IAM 形态、本来就能直接调。
func isIAMToken(token string) bool {
	claims := jwtClaims(token)
	if claims == nil {
		return false
	}
	issuer, ok := claims["iss"].(string)
	return ok && strings.HasSuffix(issuer, iamIssuerSuffix)
}

// iamTokenIsValid 校验 IAM 令牌的基本声明（对齐 JetHub `raccoonIamTokenIsValid`）：
// 同一个 issuer（裸 host + `/iam`，无 scheme）、非空 `sub`、未来的有限 `exp`。
func iamTokenIsValid(token, expectedIssuer string, now time.Time) bool {
	claims := jwtClaims(token)
	if claims == nil {
		return false
	}
	issuer, ok := claims["iss"].(string)
	if !ok || issuer != expectedIssuer {
		return false
	}
	sub, ok := claims["sub"].(string)
	if !ok || strings.TrimSpace(sub) == "" {
		return false
	}
	expMs := jwtExpiresAtMs(token)
	return expMs > now.UnixMilli()
}

// encryptPhone 加密手机号，供短信登录使用。
//
// 算法照抄客户端：`key = UTF8("senseraccoon2023")`（16 字节 ⇒ AES-128）、
// `iv = 随机 16 字节`、`mode = CFB`、输出 `Base64(iv ‖ ciphertext)`。
//
// ⚠️ 必须**显式**用 AES-128：密钥是 16 字节，写成 AES-256 会因长度不足而抛错。
// ⚠️ 显式关掉 padding 以对齐客户端的 NoPadding：CFB 是流密码，填充开关不影响输出，
// 关掉只是让语义与客户端一致，避免读者误以为有填充。
func encryptPhone(phone string, iv []byte) (string, error) {
	key := []byte(phoneCipherSecret)
	if len(key) != phoneCipherKeyBytes {
		return "", errors.New("手机号加密密钥长度不是 16 字节")
	}
	nonce := iv
	if len(nonce) == 0 {
		nonce = make([]byte, phoneIVBytes)
		if _, err := rand.Read(nonce); err != nil {
			return "", err
		}
	}
	if len(nonce) != phoneIVBytes {
		return "", errors.New("手机号加密 IV 长度不是 16 字节")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	ciphertext := make([]byte, len(phone))
	cipher.NewCFBEncrypter(block, nonce).XORKeyStream(ciphertext, []byte(phone))
	out := make([]byte, 0, len(nonce)+len(ciphertext))
	out = append(out, nonce...)
	out = append(out, ciphertext...)
	return base64.StdEncoding.EncodeToString(out), nil
}

// refresh 用 refresh_token 静默续期。
func (p *Provider) refresh(
	ctx context.Context,
	acc store.ProviderAccount,
	cred core.Credential,
) (*core.RefreshResult, error) {
	decoded, err := core.UnmarshalCredential[credential](cred)
	if err != nil {
		return nil, core.NewAuthExpiredError(providerID, acc.ID, "",
			"本地凭据无法解析，请在渠道中心重新登录该账号", err)
	}
	if !decoded.isRefreshable() {
		return nil, core.NewAuthExpiredError(providerID, acc.ID, "",
			"该账号不支持静默续期（缺少 refresh_token），请在渠道中心重新登录",
			errors.New("missing refresh_token"))
	}

	payload, err := json.Marshal(map[string]string{"refresh_token": decoded.RefreshToken})
	if err != nil {
		return nil, core.NewTransientNetworkError(providerID, 0, false, "编码续期请求失败", err)
	}
	status, raw, doErr := p.doJSON(ctx, http.MethodPost,
		buildEndpoint(authPrefix, refreshPath), payload, headers(decoded, false))
	if doErr != nil {
		return nil, doErr
	}
	env := parseEnvelope(raw, status)
	if status == http.StatusUnauthorized || env.Code == authVerifyError {
		p.ForgetConfirmed(decoded.AccessToken)
		return nil, core.NewAuthExpiredError(providerID, acc.ID, "",
			"登录态已过期，请在渠道中心重新登录该账号",
			errors.New(env.errorText("续期被拒绝")))
	}
	if !env.ok() {
		return nil, core.NewTransientNetworkError(providerID, status, false,
			"续期请求暂时失败，系统将自动退避重试", errors.New(env.errorText("续期失败")))
	}

	next := decoded
	accessToken := readString(env.Data, "access_token")
	if accessToken == "" {
		return nil, core.NewTransientNetworkError(providerID, status, false,
			"续期响应缺少访问令牌，系统将自动重试", errors.New("missing access_token"))
	}
	if decoded.AccessToken != "" && decoded.AccessToken != accessToken {
		p.ForgetConfirmed(decoded.AccessToken)
	}
	next.AccessToken = accessToken
	// 服务端可能不返回新 refresh_token，此时必须保留旧值。
	if refresh := readString(env.Data, "refresh_token"); refresh != "" {
		next.RefreshToken = refresh
	}
	if expires := jwtExpiresAtMs(accessToken); expires > 0 {
		next.ExpiresAt = expires
	}
	if identity := readString(env.Data, "office_identity"); identity != "" {
		next.OfficeIdentity = identity
	}

	rawCred, err := core.MarshalCredential(next)
	if err != nil {
		return nil, err
	}
	refreshable := next.isRefreshable()
	result := &core.RefreshResult{
		Credential:  rawCred,
		Refreshable: &refreshable,
		ExpiresAt:   next.expiresAtMs(),
		Nickname:    next.displayNameOf(acc.Nickname),
	}
	if quota, quotaErr := p.probeQuota(ctx, acc, rawCred); quotaErr == nil {
		result.Quota = quota
	}
	return result, nil
}

// credentialFromEnvelope 从成功信封里取出凭据；缺 access_token 时返回 false。
//
// 绝不产出半截凭据：存下半个凭据 = 存下一个轮换之后什么都不剩的东西。
func credentialFromEnvelope(data map[string]json.RawMessage) (credential, bool) {
	if data == nil {
		return credential{}, false
	}
	accessToken := strings.TrimSpace(readString(data, "access_token"))
	if accessToken == "" {
		return credential{}, false
	}
	return credential{
		AccessToken:    accessToken,
		RefreshToken:   readString(data, "refresh_token"),
		ExpiresAt:      jwtExpiresAtMs(accessToken),
		OfficeIdentity: readString(data, "office_identity"),
	}, true
}
