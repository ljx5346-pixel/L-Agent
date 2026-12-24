// CodeArts 登录与静默续期。
//
// 翻译自 JetHub（MIT License, Copyright (c) 2026 Jet）的 src/login.ts 与 src/oauth.ts。
//
// 登录链路（对齐 CodeArts Agent 插件的 buildLoginUrl / startOAuthCallbackServer）：
//
//	授权页：https://codearts.huaweicloud.com/portal/authorize
//	          ?theme=2&locale=zh-cn&uri_scheme=codearts-agent&client_id=codearts-agent
//	          &port=<回环端口>&code_challenge=<PKCE 挑战>&code_challenge_method=SHA-256
//	          &ticket_id=<随机>&plugin-name=snap_AIIDE&plugin-version=5.2.0
//	回调落点：http://127.0.0.1:<port>/oauth/callback?code=...
//	换取凭据：POST https://sts.cn-north-4.myhuaweicloud.com/v1/oauth2/tokens（DPoP）
//
// 三条不能省的约束：
//   - `code_challenge_method` 必须是 `SHA-256`（**不是** RFC 缩写 `S256`），portal 以此
//     识别 OAuth 授权，错值会静默回退旧 ticket 流程；
//   - 回环端口必须 ≥ 10000，低端口会被 portal 直接拒绝；
//   - 授权 URL **不要**带 `auth_callback_url`：portal 仅凭 `port` 构造回调，
//     多余的该参数会被视为异常并回退旧流程。
package codearts

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/ljx5346-pixel/L-Agent/internal/providers/browser"
	"github.com/ljx5346-pixel/L-Agent/internal/providers/core"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// buildLoginURL 构造 portal 授权页地址；port 是本地回环回调端口。
func buildLoginURL(port int, pkce pkcePair, ticketID string) string {
	query := url.Values{}
	query.Set("theme", oauthTheme)
	query.Set("locale", oauthLocale)
	query.Set("uri_scheme", oauthClientID)
	query.Set("client_id", oauthClientID)
	query.Set("port", fmt.Sprintf("%d", port))
	query.Set("code_challenge", pkce.CodeChallenge)
	query.Set("code_challenge_method", "SHA-256")
	query.Set("ticket_id", ticketID)
	query.Set("plugin-name", loginPluginName)
	query.Set("plugin-version", loginPluginVersion)
	return portalAuthorizeBase + "?" + query.Encode()
}

// login 执行完整的交互式登录：起回环回调 → 打开授权页 → 等 code → 换凭据。
func (p *Provider) login(ctx context.Context, onProgress core.ProgressFunc) (*core.LoginResult, error) {
	emit := func(progress core.LoginProgress) {
		if onProgress != nil {
			progress.Done = false
			onProgress(progress)
		}
	}

	emit(core.LoginProgress{Step: 1, Message: "正在准备华为云授权参数"})
	pkce, err := generatePkcePair()
	if err != nil {
		return nil, err
	}
	keyPair, err := generateDpopKeyPair()
	if err != nil {
		return nil, err
	}
	ticketID, err := randomTicketID()
	if err != nil {
		return nil, err
	}

	server, err := p.listenCallback()
	if err != nil {
		return nil, err
	}
	defer func() { _ = server.Close() }()

	loginURL := buildLoginURL(server.Port(), pkce, ticketID)
	emit(core.LoginProgress{
		Step:      2,
		Message:   "请在浏览器中完成华为云登录并授权",
		VerifyURL: loginURL,
	})
	if err := p.openBrowser(loginURL); err != nil {
		// 打不开浏览器不是致命错误：VerifyURL 已推给前端，用户可自行复制打开。
		emit(core.LoginProgress{
			Step:         2,
			Message:      "无法自动打开浏览器，请手动复制链接完成授权",
			VerifyURL:    loginURL,
			FriendlyHint: "复制上方链接到浏览器打开，完成华为云登录授权",
		})
	}

	waitCtx, cancel := context.WithTimeout(ctx, p.loginTimeout)
	defer cancel()
	emit(core.LoginProgress{Step: 3, Message: "等待浏览器授权回调"})
	result, err := server.Wait(waitCtx)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, core.NewTransientNetworkError(providerID, 0, false,
				"等待授权超时，请重新发起登录并在浏览器中及时完成授权", err)
		}
		return nil, fmt.Errorf("本地回调服务异常: %w", err)
	}
	if result.Error != "" {
		reason := result.ErrorDescription
		if reason == "" {
			reason = result.Error
		}
		emit(core.LoginProgress{Step: 3, Message: "授权未完成", FriendlyHint: "授权页面返回：" + reason})
		return nil, core.NewAuthExpiredError(providerID, "", result.Error,
			"授权未完成："+reason+"，请重新发起登录", errors.New(reason))
	}
	if strings.TrimSpace(result.Code) == "" {
		return nil, core.NewAuthExpiredError(providerID, "", "",
			"授权回调未携带授权码，请重新发起登录", errors.New("missing code"))
	}

	emit(core.LoginProgress{Step: 4, Message: "正在换取华为云临时凭据"})
	token, err := p.exchangeAuthorizationCode(ctx, result.Code, pkce.CodeVerifier, server.Port(), keyPair)
	if err != nil {
		return nil, err
	}

	cred := codeartsCredential{
		AccessKeyID:       token.Credentials.AccessKeyID,
		SecretAccessKey:   token.Credentials.SecretAccessKey,
		SecurityToken:     token.Credentials.SecurityToken,
		ExpiresAt:         token.Credentials.Expiration,
		RefreshToken:      token.RefreshToken,
		CodeVerifier:      pkce.CodeVerifier,
		DpopPrivateKeyJWK: &keyPair.Private,
	}
	if cred.AccessKeyID == "" || cred.SecretAccessKey == "" || cred.SecurityToken == "" {
		return nil, core.NewAuthExpiredError(providerID, "", "",
			"华为云未返回完整凭据，请重新发起登录", errors.New("incomplete credentials"))
	}
	rawCred, err := core.MarshalCredential(cred)
	if err != nil {
		return nil, err
	}

	emit(core.LoginProgress{Step: 5, Message: "正在探测账号积分额度"})
	loginResult := &core.LoginResult{
		Credential:  rawCred,
		Refreshable: strings.TrimSpace(cred.RefreshToken) != "",
		ExpiresAt:   credentialExpiresAtMs(cred),
		Nickname:    cred.UserName,
	}
	if quota, quotaErr := p.probeQuota(ctx, store.ProviderAccount{Provider: providerID}, rawCred); quotaErr == nil {
		loginResult.Quota = quota
	}

	emit(core.LoginProgress{Step: 6, Message: "登录成功"})
	return loginResult, nil
}

// listenCallback 按候选端口依次尝试起本地回环回调服务，全部占用时退到系统随机端口。
//
// portal 要求回调端口 ≥ 10000：低端口会被直接拒绝，故随机端口拿到低位时按失败处理，
// 由调用方提示用户显式指定端口。
func (p *Provider) listenCallback() (*browser.CallbackServer, error) {
	var triedPorts []int
	for _, port := range p.callbackPorts {
		triedPorts = append(triedPorts, port)
		server, err := browser.StartCallbackServer(browser.CallbackOptions{
			Port:         port,
			Path:         oauthRedirectPath,
			ProviderName: displayName,
		})
		if err == nil {
			return server, nil
		}
	}
	server, err := browser.StartCallbackServer(browser.CallbackOptions{
		Port:               0,
		Path:               oauthRedirectPath,
		ProviderName:       displayName,
		FallbackRandomPort: true,
	})
	if err != nil {
		return nil, fmt.Errorf("启动本地授权回调服务失败（已尝试端口 %v）: %w", triedPorts, err)
	}
	if server.Port() < minCallbackPort {
		_ = server.Close()
		return nil, fmt.Errorf("本地授权回调端口 %d 低于 portal 要求的 %d，请在 Options.CallbackPorts 指定可用端口", //nolint:lll
			server.Port(), minCallbackPort)
	}
	return server, nil
}

// exchangeAuthorizationCode 用授权码换取临时凭据。
func (p *Provider) exchangeAuthorizationCode(
	ctx context.Context,
	code, codeVerifier string,
	port int,
	keyPair dpopKeyPair,
) (*tokenResponse, error) {
	return p.requestToken(ctx, map[string]string{
		"client_id":     oauthClientID,
		"code":          code,
		"code_verifier": codeVerifier,
		"grant_type":    grantAuthorizationCode,
		"redirect_uri":  fmt.Sprintf("http://127.0.0.1:%d%s", port, oauthRedirectPath),
	}, keyPair)
}

// refresh 用一次性 refresh_token 换取新的 AK/SK/security_token。
//
// 关键约束：兑换成功即意味着旧 refresh_token 已在服务端被消费，因此本函数返回的
// 新凭据必须被网关立即覆盖写入；写入失败会让本地永久停在死令牌上。
func (p *Provider) refresh(
	ctx context.Context,
	acc store.ProviderAccount,
	cred core.Credential,
) (*core.RefreshResult, error) {
	decoded, err := core.UnmarshalCredential[codeartsCredential](cred)
	if err != nil {
		return nil, core.NewAuthExpiredError(providerID, acc.ID, "",
			"本地凭据无法解析，请在渠道中心重新登录该账号", err)
	}
	if strings.TrimSpace(decoded.RefreshToken) == "" {
		return nil, core.NewAuthExpiredError(providerID, acc.ID, "",
			"该账号不支持静默续期，请在渠道中心重新登录", errors.New("missing refresh_token"))
	}
	if strings.TrimSpace(decoded.CodeVerifier) == "" {
		return nil, core.NewAuthExpiredError(providerID, acc.ID, "",
			"凭据缺少 PKCE 验证器，请在渠道中心重新登录", errors.New("missing code_verifier"))
	}
	keyPair, err := keyPairFromStoredJwk(decoded.DpopPrivateKeyJWK)
	if err != nil {
		return nil, core.NewAuthExpiredError(providerID, acc.ID, "",
			"凭据缺少可用的 DPoP 密钥，请在渠道中心重新登录", err)
	}

	token, err := p.requestToken(ctx, map[string]string{
		"client_id":     oauthClientID,
		"code_verifier": decoded.CodeVerifier,
		"grant_type":    grantRefreshToken,
		"refresh_token": decoded.RefreshToken,
	}, keyPair)
	if err != nil {
		return nil, err
	}

	next := decoded
	next.AccessKeyID = token.Credentials.AccessKeyID
	next.SecretAccessKey = token.Credentials.SecretAccessKey
	next.SecurityToken = token.Credentials.SecurityToken
	next.ExpiresAt = token.Credentials.Expiration
	if strings.TrimSpace(token.RefreshToken) != "" {
		next.RefreshToken = token.RefreshToken
	}
	// PKCE 验证器与 DPoP 私钥不在续期响应里，必须沿用：丢了会让下一次续期立刻失败。
	next.CodeVerifier = decoded.CodeVerifier
	next.DpopPrivateKeyJWK = decoded.DpopPrivateKeyJWK

	raw, err := core.MarshalCredential(next)
	if err != nil {
		return nil, err
	}
	refreshable := true
	result := &core.RefreshResult{
		Credential:  raw,
		Refreshable: &refreshable,
		ExpiresAt:   credentialExpiresAtMs(next),
		Nickname:    next.UserName,
	}
	if quota, quotaErr := p.probeQuota(ctx, acc, raw); quotaErr == nil {
		result.Quota = quota
	}
	return result, nil
}

// randomTicketID 生成一次登录的随机票据标识（32 字节十六进制）。
func randomTicketID() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("生成登录票据失败: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// normalizeUserAgent 去掉会触发华为云网关 403（TM.00000001 网络繁忙）的宿主 UA。
//
// 实测（JetHub 2026-11-16）：同一份签名与请求体，带 `deepseek-harness/…` UA 的请求
// 回 HTTP 403，不带（运行时默认 UA）就是 200。该 403 会被归成认证失败，症状是
// 「每次排第一、每次几秒内失败、然后静默换号」。故推理请求显式清空 UA。
func stripUserAgent(req *http.Request) {
	req.Header.Del("User-Agent")
}

// jsonBody 把任意值编码为 JSON 字节。
func jsonBody(v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("编码请求体失败: %w", err)
	}
	return raw, nil
}
