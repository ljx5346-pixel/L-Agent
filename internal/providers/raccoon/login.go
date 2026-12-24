// Raccoon 扫码登录（IAM 票据 + 轮询状态机）。
//
// 翻译自 JetHub（MIT License, Copyright (c) 2026 Jet）的 src/raccoon-oauth.ts 与
// src/raccoon-authorize.ts。
//
// # 为什么走扫码而不是官方桌面端链路
//
// 官方链路是「网页授权 → `office-raccoon://auth/callback?code=` → 换码」。本实现收不到
// 那个自定义协议回调（它不是浏览器能投递的 http 路径），且授权页的回调地址写死在
// web bundle 里、改不成 localhost。故可行路径是**服务端签发的扫码票据**：
//
//	POST /api/iam/v1/auth/mp/qrcode       → {qrcode_code, scan_path, expires_in, poll_interval}
//	POST /api/iam/v1/auth/mp/qrcode/login → {status: pending|logging|success|canceled, …}
//
// # 票据状态机与两个过期码
//
//	pending  → 继续轮询
//	logging  → 用户已扫码，等确认（带 expired_at）
//	success  → 带 access_token / refresh_token
//	canceled → 用户在手机上取消
//	expired  → **我们合成的终态**：401 AUTH_QRCODE_INVALID 或 410 AUTH_QRCODE_EXPIRED
//
// ⚠️ 两个过期码**不能合并**：401 表示「传进来的 code 根本不是 IAM 签发的」，
// 410 表示「这张票曾经有效但已过 expires_in」。但两者都必须让页面重新签发 ——
// 只认 401 会让「票过期」被当成「继续等」，页面转圈到 5 分钟超时。
// 反向对照：**5xx 绝不能被当成过期**（否则上游抖一下就会无限重签），故只认精确的
// 401/410，不写 `status >= 400`。
package raccoon

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/providers/core"
)

// qrTicket 是一次扫码会话的**服务端签发**票据。
type qrTicket struct {
	// Code 是服务端签发的 `qrcode_code`（形如 `qr-<uuidv7>`）。
	Code string
	// ScanPath 是二维码落地页路径（服务端下发，形如 `/login/mp`）。
	ScanPath string
	// ExpiresIn 是本张二维码的有效期。
	ExpiresIn time.Duration
	// PollInterval 是服务端要求的轮询间隔。
	PollInterval time.Duration
}

// qrPollResult 是一次轮询的结果。
type qrPollResult struct {
	// Status 取 pending / logging / canceled / success / expired。
	Status string
	// AccessToken / RefreshToken 仅在 success 时存在。
	AccessToken  string
	RefreshToken string
	// ExpiresAt 是令牌过期时刻（Unix 毫秒），0 表示未知。
	ExpiresAt int64
	// LoggingAt 是 logging 状态下二维码的有效期（原始文本，仅供展示）。
	LoggingAt string
}

// createQrTicket 向 IAM 申请一张扫码票据。
//
// 依据官网登录组件：`POST /auth/mp/qrcode`，返回
// `{qrcode_code: 'qr-…', scan_path: '/login/mp', expires_in: 300, poll_interval: 2}`
// （后两者的单位都是**秒**）。
//
// ⚠️ 签发失败必须**抛出**（绝不退回本地随机 code）：本地随机 code 在新端点上 100%
// 被拒，静默退回只会把「明确失败」变成「一直转圈」。
func (p *Provider) createQrTicket(ctx context.Context) (qrTicket, error) {
	status, raw, err := p.doJSON(ctx, http.MethodPost,
		buildEndpoint(iamPrefix, iamQrCreatePath), []byte("{}"), nil)
	if err != nil {
		return qrTicket{}, err
	}
	env := parseIAMEnvelope(json.RawMessage(raw), status)
	if env.Code != iamOKCode || env.Data == nil {
		code := env.Code
		if code == "" {
			code = "HTTP " + itoa(status)
		}
		detail := ""
		if env.Message != "" {
			detail = "：" + env.Message
		}
		return qrTicket{}, core.NewTransientNetworkError(providerID, status, false,
			"申请扫码二维码失败（"+code+"）"+detail, nil)
	}
	code := strings.TrimSpace(readString(env.Data, "qrcode_code"))
	if code == "" {
		return qrTicket{}, core.NewTransientNetworkError(providerID, status, false,
			"申请扫码二维码失败（响应里没有 qrcode_code）", nil)
	}
	scanPath := strings.TrimSpace(readString(env.Data, "scan_path"))
	// 必须拒绝协议相对 URL（`//evil.example/steal`）：它同样以 `/` 开头，但
	// `url.Parse` 会把 origin 换成外域 ⇒ 二维码指向攻击者。
	if !strings.HasPrefix(scanPath, "/") || strings.HasPrefix(scanPath, "//") {
		return qrTicket{}, core.NewTransientNetworkError(providerID, status, false,
			"申请扫码二维码失败（响应里没有可用的 scan_path）", nil)
	}
	expiresInSec := readFloat(env.Data, "expires_in")
	if expiresInSec <= 0 {
		expiresInSec = float64(qrTicketMaxExpirySec / 12)
	}
	if expiresInSec > qrTicketMaxExpirySec {
		expiresInSec = qrTicketMaxExpirySec
	}
	pollSec := readFloat(env.Data, "poll_interval")
	if pollSec <= 0 {
		pollSec = p.pollInterval.Seconds()
	}
	if pollSec > qrPollMaxIntervalSec {
		pollSec = qrPollMaxIntervalSec
	}
	if pollSec < qrPollMinIntervalSec {
		pollSec = qrPollMinIntervalSec
	}
	return qrTicket{
		Code:         code,
		ScanPath:     scanPath,
		ExpiresIn:    time.Duration(expiresInSec * float64(time.Second)),
		PollInterval: time.Duration(pollSec * float64(time.Second)),
	}, nil
}

// qrScanURL 构造二维码承载的登录页 URL。
//
// 依据官网：`new URL(scan_path, qrOrigin)` 后清空查询串，再 set
// `code` / `appname` / `source`。
//
// ⚠️ 该页面在实测中**全部 404**（`/login/mp` 与变体都是 `__next_error__`），
// `scan_path` 疑似是小程序页面路径被误用于 web 端。我们仍按官方拼法生成（页面恢复
// 后自然可用），但登录提示必须同时给出「用手机 App 扫码」的兜底说明。
func qrScanURL(ticket qrTicket) string {
	parsed, err := url.Parse(ticket.ScanPath)
	if err != nil {
		return apiBase + "/" + strings.TrimLeft(ticket.ScanPath, "/")
	}
	if parsed.IsAbs() {
		return ticket.ScanPath
	}
	out, err := url.Parse(apiBase)
	if err != nil {
		return apiBase + ticket.ScanPath
	}
	out.Path = ticket.ScanPath
	out.RawQuery = ""
	query := out.Query()
	query.Set("code", ticket.Code)
	query.Set("appname", "商汤小浣熊官网")
	query.Set("source", "platform")
	out.RawQuery = query.Encode()
	return out.String()
}

// pollQrLogin 轮询一次扫码登录状态。
//
// ⚠️ 除**精确的 401/410 过期码**外，任何异常都降级为 `pending`：轮询是 2 秒一次的
// 循环，偶发失败不应中断整个登录流程；而把未知状态误判成 success 会拿到空 token
// 卡死，误判成 canceled 则会让用户正在扫的二维码被无故刷新。
func (p *Provider) pollQrLogin(ctx context.Context, code string) qrPollResult {
	payload, err := json.Marshal(map[string]string{"qrcode_code": code})
	if err != nil {
		return qrPollResult{Status: qrStatusPending}
	}
	status, raw, doErr := p.doJSON(ctx, http.MethodPost,
		buildEndpoint(iamPrefix, iamQrLoginPath), payload, nil)
	if doErr != nil {
		return qrPollResult{Status: qrStatusPending}
	}
	env := parseIAMEnvelope(json.RawMessage(raw), status)
	// 二维码失效：401（乱码/伪造）与 410（真过期）都要重新签发。
	if env.Code == iamQrInvalidCode || env.Code == iamQrExpiredCode ||
		status == http.StatusUnauthorized || status == http.StatusGone {
		return qrPollResult{Status: "expired"}
	}
	if env.Code != iamOKCode || env.Data == nil {
		return qrPollResult{Status: qrStatusPending}
	}
	switch readString(env.Data, "status") {
	case qrStatusCanceled:
		return qrPollResult{Status: qrStatusCanceled}
	case qrStatusLogging:
		return qrPollResult{
			Status:    qrStatusLogging,
			LoggingAt: readString(env.Data, "expired_at"),
		}
	case qrStatusSuccess:
		accessToken := strings.TrimSpace(readString(env.Data, "access_token"))
		// 缺 token 的 success 视为未完成：否则会产出空凭据并让流程卡死。
		if accessToken == "" {
			return qrPollResult{Status: qrStatusPending}
		}
		return qrPollResult{
			Status:       qrStatusSuccess,
			AccessToken:  accessToken,
			RefreshToken: readString(env.Data, "refresh_token"),
			ExpiresAt:    jwtExpiresAtMs(accessToken),
		}
	default:
		return qrPollResult{Status: qrStatusPending}
	}
}

// login 执行浏览器授权登录：启动本地回环回调服务 → 打开官方授权页 → 等待回调 →
// 换取凭据 → 确认业务会话 → 补用户信息与额度。
//
// ⚠️ 不再默认走 IAM 扫码票据（`POST /api/iam/v1/auth/mp/qrcode`）：该接口虽然仍会
// 签发票据，但其落地页 `/login/mp` 自 2026-11-04 起全部 404，用户扫码只会看到 404。
// 与 JetHub 最新实现对齐，主路径统一走官方客户端同款的 `/authorize` + 回环回调链路。
func (p *Provider) login(ctx context.Context, onProgress core.ProgressFunc) (*core.LoginResult, error) {
	emit := func(progress core.LoginProgress) {
		if onProgress != nil {
			progress.Done = false
			onProgress(progress)
		}
	}
	return p.loginWithAuthorize(ctx, emit)
}

// waitForScan 轮询扫码状态直到成功、取消、过期或超时。
//
// 过期不是终点：票据过期时自动重签一次（用户可能只是扫码慢了一点），重签后仍过期
// 才如实报错。总时长受 loginTimeout 约束。
func (p *Provider) waitForScan(ctx context.Context, ticket qrTicket) (qrPollResult, error) {
	deadline := p.now().Add(p.loginTimeout)
	resigned := false
	interval := ticket.PollInterval
	if interval <= 0 {
		interval = p.pollInterval
	}
	for p.now().Before(deadline) {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return qrPollResult{}, ctxErr
		}
		result := p.pollQrLogin(ctx, ticket.Code)
		switch result.Status {
		case qrStatusSuccess:
			return result, nil
		case qrStatusCanceled:
			return qrPollResult{}, core.NewAuthExpiredError(providerID, "", "",
				"扫码登录已在手机端取消，请重新发起登录", errors.New("login canceled"))
		case "expired":
			if resigned {
				return qrPollResult{}, core.NewAuthExpiredError(providerID, "", "",
					"二维码已过期，请重新发起登录", errors.New("qr expired"))
			}
			// 自动重签一次：用户可能只是扫码慢了一点。重签失败按原错误抛出。
			next, err := p.createQrTicket(ctx)
			if err != nil {
				return qrPollResult{}, err
			}
			ticket = next
			resigned = true
			if next.PollInterval > 0 {
				interval = next.PollInterval
			}
		}
		if sleepErr := sleepCtx(ctx, interval); sleepErr != nil {
			return qrPollResult{}, sleepErr
		}
	}
	return qrPollResult{}, core.NewTransientNetworkError(providerID, 0, false,
		"扫码登录等待已超时，请重新发起登录", errors.New("login timeout"))
}

// userInfo 是 user_info 端点归一化后的字段。
type userInfo struct {
	UserID         string
	Nickname       string
	OfficeIdentity string
	Phone          string
}

// fetchUserInfo 拉取用户信息（展示用）。
//
// 失败返回 false 而不抛错：它只用于昵称展示与多账号消歧，不该因为一个附加接口失败
// 而让整个登录流程失败（登录已经成功了）。
func (p *Provider) fetchUserInfo(ctx context.Context, cred credential) (userInfo, bool) {
	status, raw, err := p.doJSON(ctx, http.MethodGet,
		buildEndpoint(authPrefix, userInfoPath), nil, headers(cred, false))
	if err != nil || !isSuccessStatus(status) {
		return userInfo{}, false
	}
	env := parseEnvelope(json.RawMessage(raw), status)
	if !env.ok() || env.Data == nil {
		return userInfo{}, false
	}
	return userInfo{
		UserID:         readString(env.Data, "id"),
		Nickname:       readString(env.Data, "name"),
		OfficeIdentity: readString(env.Data, "office_identity"),
		Phone:          readString(env.Data, "phone"),
	}, true
}

// randomHex 生成 n 个字节的十六进制串（2n 个字符）。
func randomHex(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("生成随机标识失败: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// humanDuration 把时长格式化成「约 N 分钟」这类可读文本。
func humanDuration(d time.Duration) string {
	if d <= 0 {
		return "数分钟"
	}
	if d < time.Minute {
		return strconv.Itoa(int(d.Seconds())) + " 秒"
	}
	return strconv.Itoa(int(d.Minutes())) + " 分钟"
}
