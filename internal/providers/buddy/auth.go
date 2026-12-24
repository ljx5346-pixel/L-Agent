// 本文件部分设计与实现翻译/借鉴自 JetHub（MIT License, Copyright (c) 2026 Jet）：
// src/buddy-oauth.ts、src/buddy-auth.ts。
package buddy

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/providers/core"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// refreshKeepAliveWindow 是「距上次签发满多久就主动续期一次」的窗口。
//
// 本渠道 access_token 的有效期以**天**计（实测 60 / 30 / 28 天三批且在持续收缩），
// 而续期调度的 lead-time 判据只在「距过期不足 1 小时」放行 ⇒ 28 天里每一轮扫描都被跳过
// ⇒ refresh_token 闲置 28 天后被服务端作废（实测 401 / code 12153），用户只能重新登录。
// 叠加本窗口后判据变成「距上次刷新满 7 天就续一次」，refresh_token 始终在闲置窗口内被使用。
const refreshKeepAliveWindow = 7 * 24 * time.Hour

// loginStep 是一次登录流程要推送的步骤进度。
type loginStep struct {
	// Message 是面向用户的中文步骤说明。
	Message string
	// VerifyURL 非空时附带可手动打开的授权地址。
	VerifyURL string
	// FriendlyHint 非空时作为补充提示。
	FriendlyHint string
}

// login 执行交互式登录：取 auth state → 打开浏览器 → 轮询 token → 轮询账户。
//
// 进度通过 onProgress 逐步推送，每一步都带中文说明，让用户在等待浏览器授权时知道
// 当前处于哪个阶段（轮询最长 5 分钟，没有进度会让人以为卡死）。
func (p *provider) login(ctx context.Context, onProgress core.ProgressFunc) (*core.LoginResult, error) {
	report := func(step loginStep) {
		if onProgress == nil {
			return
		}
		onProgress(core.LoginProgress{
			Message:      step.Message,
			VerifyURL:    step.VerifyURL,
			FriendlyHint: step.FriendlyHint,
		})
	}

	report(loginStep{
		Message:      "正在获取登录授权地址…",
		FriendlyHint: "稍后会自动打开系统默认浏览器，请在浏览器中完成授权",
	})
	state, authURL, err := p.fetchAuthState(ctx)
	if err != nil {
		return nil, err
	}

	loginURL := decorateLoginURL(authURL, p.product)
	report(loginStep{
		Message:      "请在浏览器中完成授权",
		VerifyURL:    loginURL,
		FriendlyHint: "若浏览器未自动打开，请复制该链接手动访问；授权完成后无需回到本窗口",
	})
	// 浏览器拉起失败不中断登录：用户仍可复制链接手动打开，这是 JetHub 侧同款取舍。
	if err := p.openBrowser(loginURL); err != nil {
		report(loginStep{
			Message:      "无法自动打开浏览器，请手动复制授权链接",
			VerifyURL:    loginURL,
			FriendlyHint: fmt.Sprintf("打开浏览器失败：%v", err),
		})
	}

	report(loginStep{
		Message:      "等待浏览器授权完成…",
		FriendlyHint: "正在轮询授权结果，最长等待 5 分钟",
	})
	token, err := p.loopToken(ctx)
	if err != nil {
		return nil, err
	}

	report(loginStep{
		Message:      "授权成功，正在读取账号信息…",
		FriendlyHint: "正在获取昵称与账户类型",
	})
	account, err := p.loopAccount(ctx, state, token)
	if err != nil {
		return nil, err
	}

	cred := buildCredential(token, account)
	raw, err := encodeCredential(cred)
	if err != nil {
		return nil, err
	}

	return &core.LoginResult{
		AccountID:   cred.UserID,
		Nickname:    firstNonEmpty(cred.Nickname, cred.UserID),
		Credential:  raw,
		Refreshable: cred.refreshable(),
		ExpiresAt:   cred.expiresAtMs(),
	}, nil
}

// fetchAuthState 取本次登录的 state 与授权地址。
func (p *provider) fetchAuthState(ctx context.Context) (string, string, error) {
	rawURL := p.product.Endpoint + pathAuthState + "?" + platformQueryKey + "=" +
		url.QueryEscape(p.product.Platform)
	headers := map[string]string{
		headerDomain:           p.product.APIDomain,
		headerNoAuthorization:  "true",
		headerNoUserID:         "true",
		headerNoEnterpriseID:   "true",
		headerNoDepartmentInfo: "true",
		"User-Agent":           p.product.UserAgent,
	}
	result, err := requestJSON(ctx, p.http, http.MethodPost, rawURL, headers, nil, stateRequestTimeout)
	if err != nil {
		return "", "", transportFailure(p.product.ID, err)
	}
	if result.Status != http.StatusOK {
		return "", "", core.NewTransientNetworkError(p.product.ID, result.Status, false,
			"获取登录地址失败，请检查网络或代理设置后重试", fmt.Errorf("%s", result.bodyDigest()))
	}
	data, ok := result.responseData()
	if !ok {
		return "", "", transientUnparsable(p.product, "登录地址响应缺少 data 字段")
	}
	state := readString(data, "state")
	authURL := readString(data, "authUrl")
	if state == "" {
		return "", "", transientUnparsable(p.product, "登录地址响应缺少 state 字段")
	}
	if authURL == "" {
		return "", "", transientUnparsable(p.product, "登录地址响应缺少 authUrl 字段")
	}
	return state, authURL, nil
}

// loopToken 轮询授权令牌。
//
// 业务码 11217 表示 token 尚未就绪，继续轮询；网络错误同样继续轮询而不中断登录
// （对齐 IDE 的 loop_get_token）。ctx 取消或总超时立即返回。
func (p *provider) loopToken(ctx context.Context) (tokenData, error) {
	deadline := p.now().Add(p.loginTimeout)
	rawURL := p.product.Endpoint + pathAuthToken
	headers := map[string]string{
		headerNoAuthorization: "true",
		"User-Agent":          p.product.UserAgent,
	}
	for {
		if err := p.waitPoll(ctx, deadline, "获取授权令牌超时，请重新发起登录"); err != nil {
			return tokenData{}, err
		}
		result, err := requestJSON(ctx, p.http, http.MethodGet, rawURL, headers, nil, requestTimeout)
		if err != nil {
			if ctx.Err() != nil {
				return tokenData{}, ctx.Err()
			}
			// 网络错误继续轮询：单次抖动不该让用户重新走一遍浏览器授权。
			continue
		}
		if result.Status == http.StatusOK {
			if data, ok := result.responseData(); ok {
				token := parseTokenData(data)
				if token.AccessToken == "" {
					return tokenData{}, transientUnparsable(p.product, "授权令牌响应缺少 accessToken")
				}
				return token, nil
			}
			continue
		}
		if code, ok := result.responseCode(); ok && code == codeTokenNotReady {
			continue
		}
		return tokenData{}, core.NewTransientNetworkError(p.product.ID, result.Status, false,
			"获取授权令牌失败，请重新发起登录", fmt.Errorf("%s", result.bodyDigest()))
	}
}

// loopAccount 轮询登录账户信息。
//
// 业务码 12151 表示账户信息尚未完成，继续轮询。X-Domain 优先取服务端本次下发的
// token.domain（它是刚签发的权威值），为空时回落到产品域名。
func (p *provider) loopAccount(ctx context.Context, state string, token tokenData) (accountData, error) {
	deadline := p.now().Add(p.loginTimeout)
	rawURL := p.product.Endpoint + pathLoginAccount + "?state=" + url.QueryEscape(state)
	headers := map[string]string{
		headerDomain:         firstNonEmpty(token.Domain, p.product.APIDomain),
		"Authorization":      "Bearer " + token.AccessToken,
		headerNoUserID:       "true",
		headerNoEnterpriseID: "true",
		"User-Agent":         p.product.UserAgent,
	}
	for {
		if err := p.waitPoll(ctx, deadline, "获取账号信息超时，请重新发起登录"); err != nil {
			return accountData{}, err
		}
		result, err := requestJSON(ctx, p.http, http.MethodGet, rawURL, headers, nil, requestTimeout)
		if err != nil {
			if ctx.Err() != nil {
				return accountData{}, ctx.Err()
			}
			continue
		}
		if result.Status == http.StatusOK {
			if data, ok := result.responseData(); ok {
				return parseAccountData(data), nil
			}
			continue
		}
		if code, ok := result.responseCode(); ok && code == codeAccountNotReady {
			continue
		}
		return accountData{}, core.NewTransientNetworkError(p.product.ID, result.Status, false,
			"获取账号信息失败，请重新发起登录", fmt.Errorf("%s", result.bodyDigest()))
	}
}

// waitPoll 在每次轮询前等待一个间隔，并检查总超时与 ctx 取消。
func (p *provider) waitPoll(ctx context.Context, deadline time.Time, timeoutMessage string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !p.now().Before(deadline) {
		return core.NewTransientNetworkError(p.product.ID, 0, false, timeoutMessage, nil)
	}
	timer := time.NewTimer(p.pollEvery)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// refresh 使用既有凭据执行静默续期。
//
// 两个判据决定「这次该不该发续期请求」：
//   - 距过期不足 1 小时（常规临期续期）；
//   - 距上次签发已满 7 天（保活续期，防止 refresh_token 被闲置作废）。
//
// 两者都不满足时返回原凭据并标记为跳过，让调度器把下次检查推后而不刷错误。
func (p *provider) refresh(ctx context.Context, acc store.ProviderAccount,
	cred core.Credential) (*core.RefreshResult, error) {
	c, err := decodeCredential(p.product.ID, cred)
	if err != nil {
		return nil, err
	}
	if !c.refreshable() {
		return nil, core.NewAuthExpiredError(p.product.ID, acc.ID, "no_refresh_token",
			"该账号凭据不含 refresh_token，无法静默续期，请在渠道中心重新登录", nil)
	}

	nowMs := p.now().UnixMilli()
	if !p.shouldRefresh(c, nowMs) {
		return &core.RefreshResult{
			ExpiresAt: c.expiresAtMs(),
			Nickname:  c.Nickname,
		}, nil
	}

	token, err := p.refreshToken(ctx, c)
	if err != nil {
		return nil, err
	}
	updated := mergeRefresh(c, token)
	raw, err := encodeCredential(updated)
	if err != nil {
		return nil, err
	}
	refreshable := updated.refreshable()
	return &core.RefreshResult{
		Credential:  raw,
		Refreshable: &refreshable,
		ExpiresAt:   updated.expiresAtMs(),
		Nickname:    updated.Nickname,
	}, nil
}

// shouldRefresh 判断是否该发起一次续期请求。
func (p *provider) shouldRefresh(c credential, nowMs int64) bool {
	if expiresAt := c.expiresAtMs(); expiresAt > 0 && expiresAt-nowMs <= core.DefaultRefreshLeadWindow.Milliseconds() {
		return true
	}
	if issuedAt := c.issuedAtMs(); issuedAt > 0 && nowMs-issuedAt >= refreshKeepAliveWindow.Milliseconds() {
		return true
	}
	// 两个时刻都解析不出时按「该续」处理：fail-open 退回改造前的行为，
	// 而不是让一条读不出 JWT 的凭据永久不被续期。
	return c.expiresAtMs() == 0 && c.issuedAtMs() == 0
}

// refreshToken 请求新的访问令牌。
//
// refresh_token 经 X-Refresh-Token 头提交；401/403 或报文明确为 expired/invalid 时
// 归为终态凭据失效（停止续期并提示重新登录），其余按临时故障退避重试。
func (p *provider) refreshToken(ctx context.Context, c credential) (tokenData, error) {
	headers := p.checkinHeaders(c)
	headers[headerDomain] = p.product.APIDomain
	headers["User-Agent"] = p.product.UserAgent
	headers["Authorization"] = "Bearer " + c.AccessToken
	headers[headerRefreshToken] = c.RefreshToken
	headers[headerAuthRefreshSource] = refreshSourceName

	result, err := requestJSON(ctx, p.http, http.MethodPost,
		p.product.Endpoint+pathAuthRefresh, headers, nil, requestTimeout)
	if err != nil {
		return tokenData{}, transportFailure(p.product.ID, err)
	}
	if result.Status != http.StatusOK {
		return tokenData{}, p.classifyRefreshFailure(result)
	}
	data, ok := result.responseData()
	if !ok {
		return tokenData{}, transientUnparsable(p.product, "续期响应缺少 data 字段")
	}
	token := parseTokenData(data)
	if token.AccessToken == "" {
		return tokenData{}, transientUnparsable(p.product, "续期响应缺少 accessToken")
	}
	return token, nil
}

// classifyRefreshFailure 把续期失败映射为渠道标准错误。
//
// 终态判定用 core.IsTerminalRefreshFailure 而不是自写词表：本仓已有「宁可漏判（下轮重试）、
// 绝不误判（把健康账号标死）」的分类器，另写一份必然漂移。
func (p *provider) classifyRefreshFailure(result *httpResult) error {
	body := ""
	if result != nil {
		body = strings.ToLower(string(result.Body))
	}
	if isQuotaExhaustedBody(body) {
		return core.NewQuotaExhaustedError(p.product.ID, "", "", 0, "", fmt.Errorf("%s", result.bodyDigest()))
	}
	failure := core.RefreshFailureFromResponse(p.product.ID, "续期", result.Status, jsonBody(result))
	if core.IsTerminalRefreshFailure(failure) || hasCode(body, codeRefreshInvalid) {
		return core.NewAuthExpiredError(p.product.ID, "", firstNonEmpty(result.responseMessage(), "invalid_grant"),
			"刷新令牌已失效，请在渠道中心重新登录该账号", fmt.Errorf("%s", result.bodyDigest()))
	}
	return failure
}

// jsonBody 把响应体解析成 map，供 core.RefreshFailureFromResponse 提取 OAuth 错误字段。
func jsonBody(result *httpResult) map[string]any {
	if result == nil || result.JSON == nil {
		return nil
	}
	return result.JSON
}

// mergeRefresh 用续期结果更新凭据。
//
// 除令牌与到期时刻外的字段全部保留：昵称、user_id、enterprise_id 只在登录时下发，
// 续期响应里没有，覆盖掉会让账号卡片失去昵称并让额度请求丢掉企业头。
func mergeRefresh(previous credential, token tokenData) credential {
	updated := previous
	updated.AccessToken = token.AccessToken
	if token.RefreshToken != "" {
		updated.RefreshToken = token.RefreshToken
	}
	if token.ExpiresAtMs > 0 {
		updated.ExpiresAt = millisToString(token.ExpiresAtMs)
	}
	if token.RefreshExpiresMs > 0 {
		updated.RefreshExpiresAt = millisToString(token.RefreshExpiresMs)
	}
	if token.TokenType != "" {
		updated.TokenType = token.TokenType
	}
	if token.Scope != "" {
		updated.Scope = token.Scope
	}
	// 后端未返回 domain 时保留原值，否则跨区迁移过的账号会丢掉身份域名。
	if token.Domain != "" {
		updated.Domain = token.Domain
	}
	return updated
}
