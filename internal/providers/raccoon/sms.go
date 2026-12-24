// Raccoon 短信登录链路（保留给需要滑块验证的交互式场景）。
//
// 翻译自 JetHub（MIT License, Copyright (c) 2026 Jet）的 src/raccoon-oauth.ts
// （`sendRaccoonSmsCode` / `loginRaccoonWithSmsCode`）。
//
// # 为什么它是次选、且不在 Login() 里自动走
//
// `send_sms` **强制阿里云滑块**（`100006 captcha_verify_error`）：必须先由浏览器完成
// 一次人机验证并拿到 `captcha_param`，本包的 `Login(ctx, onProgress)` 契约没有回传
// 用户输入的通道，故扫码是默认路径。本文件提供可独立调用的两步式入口，供将来把
// 短信表单接进界面时直接复用（能力已实测，不是占位实现）。
//
// # 三条实测约束
//
//   - 手机号必须 **AES-128-CFB** 加密（否则 `100003 params_encryted_error`）。
//   - `nation_code` 初版只做 **86（大陆）**：客户端下拉有 86/852/853/81，但
//     `100002 params_invalid_error` **无法区分**「号码格式错」与「该区号不支持」，
//     故不做未验证的猜测。调用方传其他区号会被显式拒绝。
//   - 「图形验证码过期」与「号码非法」是两个不同的业务码，文案必须分开：前者要用户
//     重新过滑块，后者要用户检查号码。
package raccoon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/ljx5346-pixel/L-Agent/internal/providers/core"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// 短信链路的业务错误码。
const (
	// smsParamsInvalid 表示参数非法（号码格式或验证码错）。
	smsParamsInvalid = 100002
	// smsParamsEncryptedError 表示手机号未加密或加密格式不对。
	smsParamsEncryptedError = 100003
	// smsCaptchaVerifyError 表示滑块验证码过期，需重新过验证。
	smsCaptchaVerifyError = 100006
	// smsNationCode 是唯一支持的区号（大陆）。
	smsNationCode = "86"
)

// SendSMSCode 下发短信验证码。
//
// `captchaParam` 是阿里云滑块验证的产物，**必需**（否则 `100006`）。手机号在发送前
// 按客户端算法做 AES-128-CFB 加密。
func (p *Provider) SendSMSCode(ctx context.Context, phone, captchaParam string) error {
	phone = strings.TrimSpace(phone)
	if phone == "" {
		return &core.ProviderError{
			Kind:         core.ErrProviderNotFound,
			Provider:     providerID,
			Message:      "手机号为空",
			FriendlyHint: "请输入要接收验证码的手机号",
		}
	}
	encrypted, err := encryptPhone(phone, nil)
	if err != nil {
		return core.NewTransientNetworkError(providerID, 0, false, "手机号加密失败", err)
	}
	payload, err := json.Marshal(map[string]string{
		"captcha_param": strings.TrimSpace(captchaParam),
		"nation_code":   smsNationCode,
		"phone":         encrypted,
	})
	if err != nil {
		return core.NewTransientNetworkError(providerID, 0, false, "编码短信请求失败", err)
	}
	status, raw, doErr := p.doJSON(ctx, http.MethodPost,
		buildEndpoint(authPrefix, "/send_sms"), payload, nil)
	if doErr != nil {
		return doErr
	}
	env := parseEnvelope(json.RawMessage(raw), status)
	return smsFailure(env, "下发短信验证码失败")
}

// LoginWithSMSCode 用手机号 + 短信验证码完成登录。
//
// 成功后返回与扫码路径同形的凭据（含 refresh_token，可静默续期）。
func (p *Provider) LoginWithSMSCode(ctx context.Context, phone, smsCode string) (*core.LoginResult, error) {
	phone = strings.TrimSpace(phone)
	smsCode = strings.TrimSpace(smsCode)
	if phone == "" || smsCode == "" {
		return nil, &core.ProviderError{
			Kind:         core.ErrProviderNotFound,
			Provider:     providerID,
			Message:      "手机号或验证码为空",
			FriendlyHint: "请输入手机号与收到的短信验证码",
		}
	}
	encrypted, err := encryptPhone(phone, nil)
	if err != nil {
		return nil, core.NewTransientNetworkError(providerID, 0, false, "手机号加密失败", err)
	}
	payload, err := json.Marshal(map[string]string{
		"nation_code": smsNationCode,
		"phone":       encrypted,
		"sms_code":    smsCode,
	})
	if err != nil {
		return nil, core.NewTransientNetworkError(providerID, 0, false, "编码登录请求失败", err)
	}
	status, raw, doErr := p.doJSON(ctx, http.MethodPost,
		buildEndpoint(authPrefix, "/login_with_sms"), payload, nil)
	if doErr != nil {
		return nil, doErr
	}
	env := parseEnvelope(json.RawMessage(raw), status)
	if failErr := smsFailure(env, "短信登录失败"); failErr != nil {
		return nil, failErr
	}
	cred, ok := credentialFromEnvelope(env.Data)
	if !ok {
		return nil, core.NewAuthExpiredError(providerID, "", "",
			"登录响应缺少访问令牌，请重新发起登录", errors.New("missing access_token"))
	}
	// 手机号即身份：写进凭据，供多账号消歧（服务端下发的 name 是自动生成的默认名）。
	cred.Phone = phone
	return p.finishLogin(ctx, cred)
}

// finishLogin 补全用户信息、尽力领取一次性登录奖励，并统计额度。
//
// 扫码、回环授权与短信三条路径共用：三条都必须产出同形的凭据，否则同一批账号在
// 续期、额度与展示上会出现多套行为。
func (p *Provider) finishLogin(ctx context.Context, cred credential) (*core.LoginResult, error) {
	if strings.TrimSpace(cred.AccessToken) == "" {
		return nil, core.NewAuthExpiredError(providerID, "", "",
			"登录响应缺少访问令牌，请重新发起登录", errors.New("missing access_token"))
	}
	// 业务会话确认 + 用户信息：失败都不阻塞登录（登录已经成功了）。
	p.ensureSessionConfirmed(ctx, cred)
	if info, ok := p.fetchUserInfo(ctx, cred); ok {
		cred.UserID = firstNonEmpty(info.UserID, cred.UserID)
		cred.Nickname = firstNonEmpty(info.Nickname, cred.Nickname)
		cred.OfficeIdentity = firstNonEmpty(info.OfficeIdentity, cred.OfficeIdentity)
		cred.Phone = firstNonEmpty(cred.Phone, info.Phone)
	}
	// 一次性桌面端登录奖励（3000 分）：幂等，失败不影响登录成功。
	if _, rewardErr := p.claimLoginReward(ctx, cred); rewardErr != nil {
		_ = rewardErr
	}
	// 尽力触发当日每日积分结算（办公端 setting_info 的副作用，按天幂等）。
	// 这不是「签到」：该产品**没有**可调用的签到接口，服务端只在办公端这条只读
	// GET 被调用时顺带结算当日额度。失败同样不影响登录。
	_ = p.officeDailyGrant(ctx, cred)

	raw, err := core.MarshalCredential(cred)
	if err != nil {
		return nil, err
	}
	result := &core.LoginResult{
		Credential:  raw,
		Refreshable: cred.isRefreshable(),
		ExpiresAt:   cred.expiresAtMs(),
		Nickname:    cred.displayNameOf(""),
	}
	if quota, quotaErr := p.probeQuota(ctx, credentialAccount(result), raw); quotaErr == nil {
		result.Quota = quota
	}
	return result, nil
}

// credentialAccount 构造一个仅带渠道标识的账号占位（登录期还没有账号 id）。
func credentialAccount(result *core.LoginResult) store.ProviderAccount {
	return store.ProviderAccount{Provider: providerID, ID: result.AccountID}
}

// smsFailure 把短信链路的业务错误码翻成可操作的中文提示。
//
// 两个码必须分开：`100006` 是滑块过期（重过验证），`100002` 是号码/验证码错
// （检查输入）。合并成一句会让用户在两件完全不同的事之间瞎试。
func smsFailure(env envelope, fallback string) error {
	if env.ok() {
		return nil
	}
	switch env.Code {
	case smsCaptchaVerifyError:
		return &core.ProviderError{
			Kind:         core.ErrProviderNotFound,
			Provider:     providerID,
			StatusCode:   env.Code,
			Message:      "图形验证码校验失败",
			FriendlyHint: "滑块验证已过期，请重新完成人机验证后再下发验证码",
		}
	case smsParamsInvalid:
		return &core.ProviderError{
			Kind:         core.ErrProviderNotFound,
			Provider:     providerID,
			StatusCode:   env.Code,
			Message:      "手机号或验证码不正确",
			FriendlyHint: "请检查手机号（当前仅支持中国大陆 86）与短信验证码是否正确",
		}
	case smsParamsEncryptedError:
		return &core.ProviderError{
			Kind:         core.ErrProviderNotFound,
			Provider:     providerID,
			StatusCode:   env.Code,
			Message:      "手机号加密格式不被接受",
			FriendlyHint: "手机号未按客户端约定的 AES-128-CFB 格式加密，请重试",
		}
	}
	return core.NewTransientNetworkError(providerID, http.StatusBadRequest, false,
		fallback+"："+env.errorText(fallback), nil)
}
