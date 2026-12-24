// Trae 额度查询（积分余额、资源包与到期时间）。
//
// 翻译自 JetHub（MIT License, Copyright (c) 2026 Jet）的 src/trae-credits.ts
// （`fetchTraeCreditBalance` / `parseEntUsage`）。
//
// # 协议
//
//	POST {ugHost}/trae/api/v2/pay/ide_user_ent_usage
//	body {"require_usage": true, "req_source": 2}
//	响应 {"user_entitlement_pack_list": [{entitlement_base_info: {quota: {credits_limit},
//	      display_desc}, usage: {credits_amount}, expire_time}]}
//
// 五条实测约束：
//   - **必须**带 `require_usage: true`（空 body 拿不到 `usage`，余额会恒等于额度，
//     表现为「永远满额」）；`req_source: 2` 与官方客户端一致。
//   - 一个资源包 = 一条 `pack_list` 条目：`remaining = credits_limit - credits_amount`。
//   - 包名取 `entitlement_base_info.display_desc`（实测「每月登录赠送」/「签到奖励」/
//     「免费」），**不是** `base.name`（后者实测恒为空，会全部回退成「资源包」）。
//   - 到期取条目级 `expire_time`（**秒级** Unix 时间戳），必须 `×1000`；
//     拿不到（0/缺失）就不写到期，前端显示「永久」。
//   - `pack_list` **字段缺失/不是数组**与「确实是空数组」必须分开：后者在该产品上
//     确凿等于 0 余额（全新账号 / 额度耗尽后服务端清空），报成「查询失败」会把
//     一个没钱但健康的账号引导成「请检查凭据」。
package trae

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/ljx5346-pixel/L-Agent/internal/providers/core"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

func (p *Provider) DailyCheckin(ctx context.Context, acc store.ProviderAccount, rawCred core.Credential) (*core.CheckinResult, error) {
	ctx = core.WithAccountProxy(ctx, acc.ProxyURL)
	cred, err := core.UnmarshalCredential[traeCredential](rawCred)
	if err != nil {
		return nil, err
	}
	if cred.UID == "" || cred.AccessToken == "" {
		return nil, errors.New("签到凭据缺少用户标识或访问令牌")
	}
	request := func(path string) (map[string]json.RawMessage, error) {
		headers, err := traeCheckinHeaders(cred)
		if err != nil {
			return nil, err
		}
		status, raw, err := p.doJSON(ctx, http.MethodPost, joinURL(ugHost, path), []byte("{}"), headers)
		if err != nil {
			return nil, err
		}
		if !isSuccessStatus(status) {
			return nil, fmt.Errorf("签到请求 HTTP %d: %s", status, truncateText(raw, 200))
		}
		body := parseRawObject(raw)
		if body == nil {
			return nil, errors.New("签到响应不是 JSON 对象")
		}
		if rawCode, ok := body["code"]; ok {
			var number json.Number
			if err := json.Unmarshal(rawCode, &number); err != nil {
				return nil, errors.New("签到响应业务码无效")
			}
			code, err := strconv.ParseInt(string(number), 10, 64)
			if err != nil || code != 0 {
				return nil, fmt.Errorf("签到失败（code=%s）：%s", number, firstNonEmpty(readString(body, "message"), readString(body, "msg")))
			}
		}
		return body, nil
	}
	status, err := request("/trae/api/v2/ug/checkin_credits/status")
	if err != nil {
		return nil, err
	}
	if checked := readBool(status, "checked_in"); checked != nil && *checked {
		return &core.CheckinResult{AlreadyClaimed: true, Unit: "积分", Message: "今天已签到"}, nil
	}
	if active := readBool(status, "enable"); active != nil && !*active {
		return nil, errors.New("当前签到活动未启用")
	}
	if _, err := request("/trae/api/v2/ug/checkin_credits/claim"); err != nil {
		return nil, err
	}
	result := &core.CheckinResult{Claimed: true, Unit: "积分"}
	// 领取响应没有积分数，成功后从状态接口读取实际奖励；补查失败不改变领取结果。
	if updated, err := request("/trae/api/v2/ug/checkin_credits/status"); err == nil {
		result.Amount = readFloat(updated, "credits")
	} else {
		result.Message = "签到成功，但奖励金额查询失败"
	}
	return result, nil
}

func traeCheckinHeaders(cred traeCredential) (map[string]string, error) {
	seed := func(salt string) [32]byte { return sha256.Sum256(append([]byte(salt+":"+cred.UID), 0, 0, 0, 0)) }
	device := seed("devid")
	var digits strings.Builder
	for _, b := range device[:15] {
		digits.WriteByte('0' + b%10)
	}
	market := seed("market")
	market[6] = market[6]&0x0f | 0x40
	market[8] = market[8]&0x3f | 0x80
	m := hex.EncodeToString(market[:16])
	session := seed("sess")
	trace, err := randomHex(8)
	if err != nil {
		return nil, err
	}
	requestID, err := randomHex(16)
	if err != nil {
		return nil, err
	}
	requestID = requestID[:12] + "4" + requestID[13:16] + "8" + requestID[17:]
	requestID = requestID[:8] + "-" + requestID[8:12] + "-" + requestID[12:16] + "-" + requestID[16:20] + "-" + requestID[20:]
	return map[string]string{
		"Content-Type": "application/json", "Accept": "*/*", "Accept-Language": "zh-CN", "User-Agent": checkinUserAgent,
		"Authorization": "Cloud-IDE-JWT " + cred.AccessToken, "X-Market-Client-Id": "VSCode 1.107.1",
		"X-Market-User-Id": m[:8] + "-" + m[8:12] + "-" + m[12:16] + "-" + m[16:20] + "-" + m[20:],
		"X-User-Region":    "CN", "X-Device-Id": digits.String(), "X-Lgw-Req-Sdk-Type": "3", "Package-Type": "stable_cn",
		"X-Lscbd-Aid": "787976", "X-Lscbd-Platform": "windows", "App-Version": ideVersion,
		"X-Tt-Trace-Id": "00-" + trace + "-01", "Vscode-Sessionid": hex.EncodeToString(session[:]), "X-Request-Id": requestID,
		"Sec-Fetch-Dest": "empty", "Sec-Fetch-Mode": "no-cors", "Sec-Fetch-Site": "none",
	}, nil
}

// creditPackage 是资源包的展示形态（写入 QuotaInfo.Extra）。
type creditPackage struct {
	Name      string  `json:"name"`
	Remaining float64 `json:"remaining"`
	Total     float64 `json:"total"`
	Used      float64 `json:"used"`
	Active    bool    `json:"active"`
	ExpiresAt int64   `json:"expiresAt,omitempty"`
}

// probeQuota 查询积分余额与资源包到期时刻。
func (p *Provider) probeQuota(
	ctx context.Context,
	acc store.ProviderAccount,
	cred core.Credential,
) (*core.QuotaInfo, error) {
	decoded, err := core.UnmarshalCredential[traeCredential](cred)
	if err != nil {
		return nil, core.NewAuthExpiredError(providerID, acc.ID, "",
			"本地凭据无法解析，请在渠道中心重新登录该账号", err)
	}
	if strings.TrimSpace(decoded.AccessToken) == "" {
		return nil, core.NewAuthExpiredError(providerID, acc.ID, "",
			"凭据缺少访问令牌，请在渠道中心重新登录该账号", nil)
	}

	payload, err := json.Marshal(map[string]any{
		"require_usage": true,
		"req_source":    checkinReqSource,
	})
	if err != nil {
		return nil, core.NewTransientNetworkError(providerID, 0, false, "编码额度请求失败", err)
	}
	status, raw, doErr := p.doJSON(ctx, http.MethodPost,
		joinURL(ugHost, entUsagePath), payload, ugHeaders(decoded))
	if doErr != nil {
		return nil, doErr
	}
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return nil, core.NewAuthExpiredError(providerID, acc.ID, "",
			"额度查询被拒绝，请在渠道中心重新登录该账号",
			errors.New("HTTP "+strconv.Itoa(status)))
	case status == http.StatusTooManyRequests:
		return nil, core.NewRateLimitError(providerID, "", 0, 0,
			"额度查询触发限流，请稍后重试", nil)
	case !isSuccessStatus(status):
		return nil, core.NewTransientNetworkError(providerID, status, false,
			"额度查询失败（HTTP "+strconv.Itoa(status)+"）", errors.New(truncateText(raw, 200)))
	}

	quota, parseErr := parseEntUsage(raw, p.now().UnixMilli())
	if parseErr != nil {
		return nil, parseErr
	}
	return quota, nil
}

// parseEntUsage 解析 ide_user_ent_usage 响应。
//
// 业务码非 0 时如实带上（1005 表示套餐权益不足，需要用户换模型或换账号），
// 不把它当成「空余额」—— 那会让用户以为积分被清空。
func parseEntUsage(raw json.RawMessage, nowMs int64) (*core.QuotaInfo, error) {
	root := parseRawObject(raw)
	if len(root) == 0 {
		return nil, core.NewTransientNetworkError(providerID, 0, false,
			"额度响应无法解析（不是 JSON 对象）", nil)
	}
	if code := readInt(root, "code"); code != 0 {
		switch code {
		case 1005:
			return nil, core.NewQuotaExhaustedError(providerID, "", "", 0,
				"当前套餐不包含该额度查询（code=1005），请确认账号套餐状态", nil)
		case 4008:
			return nil, core.NewQuotaExhaustedError(providerID, "", "", 0,
				"该账号今日额度已用尽，请等待重置或切换其它账号", nil)
		}
		return nil, core.NewTransientNetworkError(providerID, 0, false,
			"额度查询返回业务错误（code="+strconv.FormatInt(code, 10)+"）", nil)
	}

	packList, isArray := readOptionalArray(root, "user_entitlement_pack_list")
	if !isArray {
		return nil, core.NewTransientNetworkError(providerID, 0, false,
			"额度响应缺少资源包列表（形状不符）", nil)
	}

	var (
		total        float64
		expiredTotal float64
		expiringSum  float64
		longTermSum  float64
		permanentSum float64
		earliestExp  int64
	)
	windowMs := core.ExpiringWindowMs()
	packages := make([]creditPackage, 0, len(packList))
	quotaPackages := make([]core.QuotaPackage, 0, len(packList))
	for _, item := range packList {
		entry := asObject(item)
		if entry == nil {
			continue
		}
		base := asObject(readRaw(entry, "entitlement_base_info"))
		if base == nil {
			continue
		}
		quota := asObject(readRaw(base, "quota"))
		if quota == nil {
			continue
		}
		limit := readFloat(quota, "credits_limit")
		if limit <= 0 {
			continue
		}
		used := 0.0
		if usage := asObject(readRaw(entry, "usage")); usage != nil {
			used = readFloat(usage, "credits_amount")
			if used < 0 {
				used = 0
			}
		}
		// 到期时间：条目级 `expire_time`，**秒级** Unix 时间戳（不乘 1000 会落在 1970 年）。
		expiresAt := int64(0)
		if seconds := readInt(entry, "expire_time"); seconds > 0 {
			expiresAt = seconds * 1000
		}
		remaining := limit - used
		if remaining < 0 {
			remaining = 0
		}
		name := firstNonEmpty(
			readString(base, "display_desc"),
			readString(entry, "display_desc"),
			"资源包")
		active := expiresAt == 0 || expiresAt > nowMs
		packages = append(packages, creditPackage{
			Name:      name,
			Remaining: roundCredits(remaining),
			Total:     roundCredits(limit),
			Used:      roundCredits(used),
			Active:    active,
			ExpiresAt: expiresAt,
		})
		quotaPackages = append(quotaPackages, core.QuotaPackage{
			Name:      name,
			Remaining: roundCredits(remaining),
			Total:     roundCredits(limit),
			Used:      roundCredits(used),
			Active:    active,
			ExpiresAt: expiresAt,
		})
		if !active {
			expiredTotal += remaining
			continue
		}
		total += remaining
		switch {
		case expiresAt == 0 || expiresAt >= permanentYearThreshold*365*24*3600*1000:
			permanentSum += remaining
		case expiresAt-nowMs < windowMs:
			expiringSum += remaining
			if earliestExp == 0 || expiresAt < earliestExp {
				earliestExp = expiresAt
			}
		default:
			longTermSum += remaining
		}
	}

	extra, marshalErr := json.Marshal(map[string]any{
		"packages":     packages,
		"expiredTotal": roundCredits(expiredTotal),
		"packCount":    len(packages),
	})
	if marshalErr != nil {
		extra = nil
	}
	quota := &core.QuotaInfo{
		Remaining:        roundCredits(total),
		Total:            roundCredits(total),
		Unit:             "积分",
		ExpiringBalance:  roundCredits(expiringSum),
		LongTermBalance:  roundCredits(longTermSum),
		PermanentBalance: roundCredits(permanentSum),
		ExpiringAt:       earliestExp,
		Packages:         quotaPackages,
		UpdatedAt:        nowMs,
		Extra:            extra,
	}
	switch {
	case quota.ExpiringBalance > 0:
		quota.Tier = core.BalanceTierExpiring
	case quota.PermanentBalance > 0 || quota.LongTermBalance > 0:
		quota.Tier = core.BalanceTierPermanent
	default:
		quota.Tier = core.BalanceTierExhausted
	}
	return quota, nil
}

// readOptionalArray 读取可选的数组字段，并区分「缺失/形状不符」与「确实是空数组」。
func readOptionalArray(source map[string]json.RawMessage, key string) ([]json.RawMessage, bool) {
	raw, ok := source[key]
	if !ok || len(raw) == 0 {
		return nil, false
	}
	var out []json.RawMessage
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, false
	}
	return out, true
}

// readFloat 读浮点字段（兼容字符串形态），读不出返回 0。
func readFloat(source map[string]json.RawMessage, key string) float64 {
	raw := readRaw(source, key)
	if len(raw) == 0 {
		return 0
	}
	var value float64
	if err := json.Unmarshal(raw, &value); err == nil {
		return value
	}
	var asString string
	if err := json.Unmarshal(raw, &asString); err == nil {
		if parsed, convErr := strconv.ParseFloat(strings.TrimSpace(asString), 64); convErr == nil {
			return parsed
		}
	}
	return 0
}

// roundCredits 把额度规整为两位小数（上游给出的是浮点余额，直接展示会有长尾）。
func roundCredits(value float64) float64 {
	if value < 0 {
		return -float64(int64(-value*100+0.5)) / 100
	}
	return float64(int64(value*100+0.5)) / 100
}
