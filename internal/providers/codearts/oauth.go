// CodeArts 的 OAuth（PKCE + DPoP）与凭据形状。
//
// 翻译自 JetHub（MIT License, Copyright (c) 2026 Jet）的 src/oauth.ts。
//
// 三条实测约束（JetHub 记录，改之前必须先读）：
//   - DPoP 证明的 `iat` 必须**回退 60 秒**：RFC 9449 只要求它「足够接近当前时间」，
//     而本机时钟偏快十几秒就会让 STS 以 `STS5.1804 DPoP proof issued in the future`
//     拒绝整个登录流程，且用户看到的只有一句「登录失败」。
//   - `refresh_token` 一次性轮换：`STS5.1806`（已被消费）与 `invalid_grant` 必须归
//     终态，否则账号永远停在「可续期」上反复静默失败。
//   - `InvalidDPoPHeader` **不是**终态：它说的是「这次证明没通过校验」，与
//     refresh_token 还能不能用无关；把它当终态会把材料完好的账号一步标死。
package codearts

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/providers/core"
)

// 令牌端点使用的授权类型常量。
const (
	grantAuthorizationCode = "authorization_code"
	grantRefreshToken      = "refresh_token"
)

// errRefreshTokenExpired 表示 refresh_token 已不可用，续期必须停机。
// 网关层据 errors.Is 判定终态并写入 reauth_required。
var errRefreshTokenExpired = errors.New("refresh_token 已失效")

// pkcePair 是一次 PKCE 校验的验证器与挑战。
type pkcePair struct {
	CodeVerifier  string
	CodeChallenge string
}

// jwkPublic 是 ES256 公钥的 JWK 表示。
type jwkPublic struct {
	Kty string `json:"kty"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

// jwkPrivate 是 ES256 私钥的 JWK 表示，仅私钥材料额外带 D。
type jwkPrivate struct {
	jwkPublic
	D string `json:"d"`
}

// dpopKeyPair 是 DPoP 用的 ES256 密钥对；私钥随凭据持久化，公钥从私钥重建。
type dpopKeyPair struct {
	Private jwkPrivate
	Public  jwkPublic
}

// codeartsCredential 是加密落盘的凭据正文。
type codeartsCredential struct {
	// AccessKeyID 是华为云 AK，参与每一次请求签名。
	AccessKeyID string `json:"access_key_id"`
	// SecretAccessKey 是华为云 SK，只在本地参与 HMAC 计算，绝不出现在日志与错误里。
	SecretAccessKey string `json:"secret_access_key"`
	// SecurityToken 是临时安全令牌，随每次请求以 x-security-token 头发送。
	SecurityToken string `json:"security_token"`
	// ExpiresAt 是 STS 下发的到期时刻（ISO 8601 带时区），空串表示未知。
	ExpiresAt string `json:"expires_at,omitempty"`
	// RefreshToken 是一次性轮换令牌：兑换成功后本地必须立刻回写新值。
	RefreshToken string `json:"refresh_token,omitempty"`
	// CodeVerifier 是登录时的 PKCE 验证器，续期请求必须原样回传。
	CodeVerifier string `json:"code_verifier,omitempty"`
	// DpopPrivateKeyJWK 是登录时生成的 DPoP 私钥，续期必须使用同一把。
	DpopPrivateKeyJWK *jwkPrivate `json:"dpop_private_key_jwk,omitempty"`
	// UserID / DomainID / UserName 仅用于账号展示与排查，缺失不影响调用。
	UserID   string `json:"user_id,omitempty"`
	DomainID string `json:"domain_id,omitempty"`
	UserName string `json:"user_name,omitempty"`
}

// tokenCredentials 是 STS 响应里的临时凭据三元组。
type tokenCredentials struct {
	AccessKeyID     string `json:"access_key_id"`
	SecretAccessKey string `json:"secret_access_key"`
	SecurityToken   string `json:"security_token"`
	Expiration      string `json:"expiration"`
}

// tokenResponse 是 STS /v1/oauth2/tokens 的响应体；错误字段与成功字段互斥。
type tokenResponse struct {
	Credentials  *tokenCredentials `json:"credentials"`
	RefreshToken string            `json:"refresh_token"`
	Error        string            `json:"error"`
	ErrorCode    string            `json:"error_code"`
	ErrorMsg     string            `json:"error_msg"`
	Message      string            `json:"message"`
}

// generatePkcePair 生成 PKCE 配对：验证器 48 字节 base64url，挑战为其 SHA-256。
func generatePkcePair() (pkcePair, error) {
	buf := make([]byte, 48)
	if _, err := rand.Read(buf); err != nil {
		return pkcePair{}, fmt.Errorf("生成 PKCE 随机数失败: %w", err)
	}
	verifier := base64.RawURLEncoding.EncodeToString(buf)
	sum := sha256.Sum256([]byte(verifier))
	return pkcePair{
		CodeVerifier:  verifier,
		CodeChallenge: base64.RawURLEncoding.EncodeToString(sum[:]),
	}, nil
}

// generateDpopKeyPair 生成 ES256（P-256）密钥对。
func generateDpopKeyPair() (dpopKeyPair, error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return dpopKeyPair{}, fmt.Errorf("生成 DPoP 密钥失败: %w", err)
	}
	return keyPairFromEcdsa(priv), nil
}

// keyPairFromEcdsa 把 *ecdsa.PrivateKey 转成 JWK 形态。
func keyPairFromEcdsa(priv *ecdsa.PrivateKey) dpopKeyPair {
	size := (priv.Curve.Params().BitSize + 7) / 8
	pub := jwkPublic{
		Kty: "EC",
		Crv: "P-256",
		X:   base64.RawURLEncoding.EncodeToString(padBytes(priv.X.Bytes(), size)),
		Y:   base64.RawURLEncoding.EncodeToString(padBytes(priv.Y.Bytes(), size)),
	}
	return dpopKeyPair{
		Private: jwkPrivate{
			jwkPublic: pub,
			D:         base64.RawURLEncoding.EncodeToString(padBytes(priv.D.Bytes(), size)),
		},
		Public: pub,
	}
}

// keyPairFromStoredJwk 从持久化的私钥 JWK 重建密钥对（公钥取私钥里的 x/y）。
func keyPairFromStoredJwk(jwk *jwkPrivate) (dpopKeyPair, error) {
	if jwk == nil || jwk.Kty != "EC" || jwk.D == "" || jwk.X == "" || jwk.Y == "" {
		return dpopKeyPair{}, errors.New("DPoP 私钥 JWK 形状不合法")
	}
	return dpopKeyPair{
		Private: *jwk,
		Public:  jwkPublic{Kty: jwk.Kty, Crv: jwk.Crv, X: jwk.X, Y: jwk.Y},
	}, nil
}

// ecdsaKey 把私钥 JWK 还原为可签名的 *ecdsa.PrivateKey。
func (k dpopKeyPair) ecdsaKey() (*ecdsa.PrivateKey, error) {
	x, err := decodeB64URLInt(k.Private.X)
	if err != nil {
		return nil, fmt.Errorf("DPoP 公钥 x 解析失败: %w", err)
	}
	y, err := decodeB64URLInt(k.Private.Y)
	if err != nil {
		return nil, fmt.Errorf("DPoP 公钥 y 解析失败: %w", err)
	}
	d, err := decodeB64URLInt(k.Private.D)
	if err != nil {
		return nil, fmt.Errorf("DPoP 私钥 d 解析失败: %w", err)
	}
	curve := elliptic.P256()
	if !curve.IsOnCurve(x, y) {
		return nil, errors.New("DPoP 公钥不在 P-256 曲线上")
	}
	return &ecdsa.PrivateKey{
		PublicKey: ecdsa.PublicKey{Curve: curve, X: x, Y: y},
		D:         d,
	}, nil
}

// signDpopJWS 用持久化的 DPoP 私钥签发 ES256 JWS（htm = HTTP 方法，htu = 完整 URL）。
func (k dpopKeyPair) signDpopJWS(now func() time.Time, htm, htu string) (string, error) {
	key, err := k.ecdsaKey()
	if err != nil {
		return "", err
	}
	jti := make([]byte, 32)
	if _, err := rand.Read(jti); err != nil {
		return "", fmt.Errorf("生成 DPoP jti 失败: %w", err)
	}
	payload := map[string]any{
		"htm": strings.ToUpper(htm),
		"htu": htu,
		// 回退 60 秒抵消本机时钟偏快；偏慢时也只是更旧几十秒，仍在 RFC 9449 的容许窗口内。
		"iat": now().Unix() - dpopIatSkewBackoffSeconds,
		"jti": base64.RawURLEncoding.EncodeToString(jti),
	}
	header := map[string]any{
		"alg": "ES256",
		"typ": "dpop+jwt",
		"jwk": k.Public,
	}
	headerJSON, err := json.Marshal(header)
	if err != nil {
		return "", fmt.Errorf("编码 DPoP 头失败: %w", err)
	}
	payloadJSON, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("编码 DPoP 载荷失败: %w", err)
	}
	signingInput := base64.RawURLEncoding.EncodeToString(headerJSON) + "." +
		base64.RawURLEncoding.EncodeToString(payloadJSON)
	digest := sha256.Sum256([]byte(signingInput))
	r, s, err := ecdsa.Sign(rand.Reader, key, digest[:])
	if err != nil {
		return "", fmt.Errorf("DPoP 签名失败: %w", err)
	}
	size := (key.Curve.Params().BitSize + 7) / 8
	sig := append(padBytes(r.Bytes(), size), padBytes(s.Bytes(), size)...)
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

// requestToken 向 STS 发起一次带 DPoP 的令牌请求。
// 失败时区分「一次性令牌已消费」的终态与其余可重试错误。
func (p *Provider) requestToken(
	ctx context.Context,
	body map[string]string,
	keyPair dpopKeyPair,
) (*tokenResponse, error) {
	form := url.Values{}
	for k, v := range body {
		form.Set(k, v)
	}
	dpop, err := keyPair.signDpopJWS(p.now, http.MethodPost, stsTokenEndpoint)
	if err != nil {
		return nil, err
	}

	reqCtx, cancel := context.WithTimeout(ctx, defaultTokenTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, stsTokenEndpoint,
		bytes.NewReader([]byte(form.Encode())))
	if err != nil {
		return nil, fmt.Errorf("构造令牌请求失败: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("DPoP", dpop)

	resp, err := p.httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, core.NewTransientNetworkError(providerID, 0, true,
			"连接华为云 STS 失败，请检查网络或代理后重试", err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, defaultMaxResponseBytes))
	if err != nil {
		return nil, fmt.Errorf("读取令牌响应失败: %w", err)
	}
	var data tokenResponse
	parseErr := json.Unmarshal(raw, &data)
	if resp.StatusCode >= 200 && resp.StatusCode < 300 && parseErr == nil && data.Credentials != nil {
		return &data, nil
	}
	return nil, classifyTokenFailure(resp.StatusCode, raw, parseErr)
}

// classifyTokenFailure 把令牌端点的失败归成终态或可重试两类。
//
// 终态判据只认「refresh_token 自己失效」的信号：`invalid_grant`、
// `ExpiredRefreshToken`、`STS5.1806` 与报文里的 `refresh token has been used`。
// 报文措辞兜底那条腿是刻意保留的：上游若改字段名，只有它能接住。
func classifyTokenFailure(status int, raw []byte, parseErr error) error {
	var data tokenResponse
	text := strings.TrimSpace(string(raw))
	if parseErr != nil {
		_ = json.Unmarshal(raw, &data)
	}
	code := strings.TrimSpace(data.ErrorCode)
	message := strings.TrimSpace(data.ErrorMsg)
	if message == "" {
		message = strings.TrimSpace(data.Message)
	}
	if message == "" {
		if data.Error != "" {
			message = data.Error
		} else if text != "" {
			message = text
		}
	}
	if len(message) > 400 {
		message = message[:400] + "..."
	}

	if data.Error == "invalid_grant" ||
		strings.Contains(code, "ExpiredRefreshToken") ||
		strings.Contains(code, "STS5.1806") ||
		charSequenceContainsFold(message, "refresh token has been used") ||
		charSequenceContainsFold(message, "refresh_token has been used") {
		return core.NewAuthExpiredError(providerID, "", code,
			"刷新令牌已被使用或已过期（华为云一次性轮换），请在渠道中心重新登录该账号",
			fmt.Errorf("%w: HTTP %d %s %s", errRefreshTokenExpired, status, code, message))
	}
	if status == http.StatusTooManyRequests {
		return core.NewRateLimitError(providerID, "", 0, 0,
			"换取令牌触发限流，请稍后重试", errors.New(message))
	}
	if status >= 500 || status == 0 {
		return core.NewTransientNetworkError(providerID, status, false,
			"华为云 STS 暂时不可用，系统将自动退避重试", errors.New(message))
	}
	return core.NewTransientNetworkError(providerID, status, false,
		"换取令牌失败："+message, errors.New(message))
}

// charSequenceContainsFold 判断 text 是否包含 sub（忽略 ASCII 大小写）。
func charSequenceContainsFold(text, sub string) bool {
	return strings.Contains(strings.ToLower(text), strings.ToLower(sub))
}

// credentialExpiresAtMs 解析凭据里的到期时刻，读不出返回 0（= 未知，不主动空转续期）。
func credentialExpiresAtMs(cred codeartsCredential) int64 {
	value := strings.TrimSpace(cred.ExpiresAt)
	if value == "" {
		return 0
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05Z07:00"} {
		if ts, err := time.Parse(layout, value); err == nil {
			return ts.UnixMilli()
		}
	}
	return 0
}

// padBytes 把大整数字节左补零到固定宽度（ECDSA 的 r/s 与坐标必须定长）。
func padBytes(src []byte, size int) []byte {
	if len(src) >= size {
		return src
	}
	out := make([]byte, size)
	copy(out[size-len(src):], src)
	return out
}

// decodeB64URLInt 把 base64url 编码的字节串还原为大整数。
func decodeB64URLInt(encoded string) (*big.Int, error) {
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil {
		return nil, err
	}
	return new(big.Int).SetBytes(raw), nil
}
