// CodeArts 额度查询（华为云「每日签到得积分」所用的 snap-access 接口）。
//
// 翻译自 JetHub（MIT License, Copyright (c) 2026 Jet）的 src/codearts-credits.ts。
//
// 协议（逆向自码道 IDE，非猜测）：
//
//	账户/套餐  GET  {snapEngine}/snap-manager/v1/statistics/plugin   ← 裸对象响应，无信封
//
// 三条实测约束：
//   - `Agent-Type` / `X-Language` 必须在签名**之后**追加，进入 canonical request 会得到
//     401 APIG.0301 验签失败（早期误当签名头，界面直接显示「账户信息查询失败」）；
//   - 非 2xx 必须带出服务端 `error_code` / `error_msg`：只报 `HTTP 401` 会让「签名头位置错」
//     「AK 限流」「凭据过期」这些处置方式完全不同的问题看起来一模一样；
//   - 积分总额取 `usageTotalPackageCredit` 的剩余量，**不累加各分类**（分类是总额的构成
//     明细，相加会翻倍），总额 metric 还**不能**列为资源包（否则逐个包求和同样翻倍）。
package codearts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/providers/core"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

type snapEnvelope struct {
	Code    *int            `json:"code"`
	Message string          `json:"message"`
	Msg     string          `json:"msg"`
	Data    json.RawMessage `json:"data"`
}

func (p *Provider) DailyCheckin(ctx context.Context, acc store.ProviderAccount, rawCred core.Credential) (*core.CheckinResult, error) {
	ctx = core.WithAccountProxy(ctx, acc.ProxyURL)
	cred, err := core.UnmarshalCredential[codeartsCredential](rawCred)
	if err != nil {
		return nil, err
	}
	if cred.AccessKeyID == "" || cred.SecretAccessKey == "" {
		return nil, errors.New("凭据缺少 AK/SK")
	}
	accountRaw, status, err := p.signedGet(ctx, snapEngineURL+packageInfoPath, cred)
	if err != nil {
		return nil, err
	}
	if status < 200 || status >= 300 {
		return nil, classifyQuotaHTTPFailure(status, accountRaw)
	}
	var account statisticsResponse
	if err := json.Unmarshal(accountRaw, &account); err != nil {
		return nil, err
	}
	body, code, err := p.signedCheckinRequest(ctx, http.MethodGet, snapEngineURL+"/v1/ops/delivery?channel=IDE", nil, cred)
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, fmt.Errorf("活动查询失败（code=%d）", code)
	}
	var list struct {
		Items []json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(body, &list); err != nil || list.Items == nil {
		return nil, errors.New("活动响应缺少 items 数组")
	}
	var activity struct {
		CampaignID    json.RawMessage `json:"campaignId"`
		Type          string          `json:"type"`
		Claimable     bool            `json:"claimable"`
		Status        string          `json:"status"`
		BenefitAmount float64         `json:"benefitAmount"`
		Amount        float64         `json:"amount"`
		CreditAmount  float64         `json:"creditAmount"`
	}
	found := false
	for _, raw := range list.Items {
		var candidate struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(raw, &candidate) == nil && candidate.Type == "USER_LOGIN" {
			if err := json.Unmarshal(raw, &activity); err != nil {
				return nil, err
			}
			found = true
			break
		}
	}
	if !found {
		msg := "未找到每日签到活动"
		if account.Package != nil && !account.Package.IsCreditPackage {
			if account.Package.IsTokenPackage {
				msg = "Token 计费账户，不在积分活动范围"
			} else {
				msg = "非积分计费账户，不在积分活动范围"
			}
		}
		return nil, errors.New(msg)
	}
	if !activity.Claimable {
		switch activity.Status {
		case "CLAIMED", "CONFIRMED", "CONSUMED":
			return &core.CheckinResult{AlreadyClaimed: true, Unit: "积分", Message: "今天已领取"}, nil
		}
		return nil, fmt.Errorf("当前不可领取（status=%s）", activity.Status)
	}
	var campaign any
	if err := json.Unmarshal(activity.CampaignID, &campaign); err != nil || campaign == nil || campaign == "" {
		return nil, errors.New("活动缺少 campaignId")
	}
	// JetHub 将数字 campaignId 转为字符串后再提交。
	campaignID := fmt.Sprint(campaign)
	payload, _ := json.Marshal(map[string]any{"campaignId": campaignID, "channel": "IDE"})
	claimed, code, err := p.signedCheckinRequest(ctx, http.MethodPost, snapEngineURL+"/v1/ops/claim", payload, cred)
	if code == 40001 {
		return &core.CheckinResult{AlreadyClaimed: true, Unit: "积分", Message: "今天已领取"}, nil
	}
	if err != nil {
		return nil, err
	}
	var result map[string]json.RawMessage
	if err := json.Unmarshal(claimed, &result); err != nil {
		return nil, err
	}
	message := ""
	if id, ok := result["id"]; ok && string(id) != "null" {
		confirmBody, _ := json.Marshal(map[string]any{"campaignId": campaignID})
		if _, _, err := p.signedCheckinRequest(ctx, http.MethodPost, snapEngineURL+"/v1/ops/confirm", confirmBody, cred); err != nil {
			message = "领取成功，确认失败：" + err.Error()
		}
	}
	amount := activity.BenefitAmount
	if amount == 0 {
		amount = activity.Amount
	}
	if amount == 0 {
		amount = activity.CreditAmount
	}
	for _, key := range []string{"benefitAmount", "credit", "credits", "creditAmount", "amount"} {
		var value float64
		if json.Unmarshal(result[key], &value) == nil && value > 0 {
			amount = value
			break
		}
	}
	return &core.CheckinResult{Claimed: true, Amount: amount, Unit: "积分", Message: message}, nil
}

func (p *Provider) signedCheckinRequest(ctx context.Context, method, url string, body []byte, cred codeartsCredential) (json.RawMessage, int, error) {
	callCtx, cancel := context.WithTimeout(ctx, defaultRequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(callCtx, method, url, bytes.NewReader(body))
	if err != nil {
		return nil, 0, err
	}
	signer := huaweiSigner{ak: cred.AccessKeyID, sk: cred.SecretAccessKey, securityToken: cred.SecurityToken, now: p.now}
	headers, err := signer.sign(method, url, body, nil)
	if err != nil {
		return nil, 0, err
	}
	applySignHeaders(req, headers)
	// 这两个路由头必须在签名后追加，否则华为网关会拒绝验签。
	req.Header.Set("Agent-Type", signExtraAgentType)
	req.Header.Set("X-Language", signExtraLanguage)
	resp, err := p.httpClient.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, defaultMaxResponseBytes))
	if err != nil {
		return nil, 0, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, resp.StatusCode, errors.New(describeHTTPFailure(resp.StatusCode, raw))
	}
	var envelope snapEnvelope
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, 0, err
	}
	if envelope.Code == nil {
		return raw, 0, nil
	}
	if *envelope.Code != 0 {
		return nil, *envelope.Code, fmt.Errorf("业务码 %d：%s%s", *envelope.Code, envelope.Message, envelope.Msg)
	}
	if len(envelope.Data) == 0 || string(envelope.Data) == "null" {
		return nil, 0, errors.New("响应缺少 data 字段")
	}
	return envelope.Data, 0, nil
}

// creditMetricLabels 是积分 metric 名到展示名的映射。IDE 从这四项读取积分数，
// `usageTotalPackageCredit` 是总额，其余三项是构成明细。
var creditMetricLabels = map[string]string{
	"usageTotalPackageCredit":    "总积分包",
	"usageBasicPackageCredit":    "基础积分包",
	"usageOnDemandPackageCredit": "按需积分包",
	"usageBonusPackageCredit":    "赠送积分包",
}

// 总额与基础包 metric 名。基础包是唯一能拿到确切断面到期时刻的分类（随套餐周期重置），
// 赠送包的有效期是逐笔「发放日 + 30 天」，按需包按消费实时结算，都没有逐包时刻。
const (
	totalCreditMetric = "usageTotalPackageCredit"
	basicCreditMetric = "usageBasicPackageCredit"
)

// statisticsResponse 是 statistics/plugin 的响应形状（裸对象，无 {code,data} 信封）。
type statisticsResponse struct {
	Package *struct {
		IsCreditPackage bool   `json:"is_credit_package"`
		IsTokenPackage  bool   `json:"is_token_package"`
		SpecCode        string `json:"spec_code"`
		PackageNameCN   string `json:"package_name_cn"`
		PackageNameEN   string `json:"package_name_en"`
		Status          string `json:"status"`
	} `json:"package"`
	// EndDate 是套餐周期结束日（`YYYY-MM-DD`），只有基础积分包跟随它到期。
	EndDate string `json:"end_date"`
	Metrics []struct {
		Name                  string  `json:"name"`
		PackageCreditAmount   float64 `json:"package_credit_amount"`
		PackageCreditUsed     float64 `json:"package_credit_used"`
		PackageCreditRemain   float64 `json:"package_credit_remain"`
		PackageCreditExpiring float64 `json:"package_credit_expiring_amount"`
	} `json:"metrics"`
}

// probeQuota 查询账户积分余额与套餐周期到期时刻。
func (p *Provider) probeQuota(
	ctx context.Context,
	acc store.ProviderAccount,
	cred core.Credential,
) (*core.QuotaInfo, error) {
	decoded, err := core.UnmarshalCredential[codeartsCredential](cred)
	if err != nil {
		return nil, core.NewAuthExpiredError(providerID, acc.ID, "",
			"本地凭据无法解析，请在渠道中心重新登录该账号", err)
	}
	if strings.TrimSpace(decoded.AccessKeyID) == "" || strings.TrimSpace(decoded.SecretAccessKey) == "" {
		return nil, core.NewAuthExpiredError(providerID, acc.ID, "",
			"凭据缺少 AK/SK，请在渠道中心重新登录该账号", nil)
	}

	body, status, err := p.signedGet(ctx, snapEngineURL+packageInfoPath, decoded)
	if err != nil {
		return nil, err
	}
	if status < 200 || status >= 300 {
		return nil, classifyQuotaHTTPFailure(status, body)
	}
	return parseQuotaInfo(body)
}

// classifyQuotaHTTPFailure 把额度接口的非 2xx 响应归成认证类或可重试类，
// 并把服务端下发的 error_code / error_msg 带进提示。
func classifyQuotaHTTPFailure(status int, body []byte) error {
	detail := describeHTTPFailure(status, body)
	lower := strings.ToLower(detail)
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden ||
		strings.Contains(lower, "apig.0602") || strings.Contains(lower, "security token has expired"):
		return core.NewAuthExpiredError(providerID, "", "",
			"临时安全令牌已过期（"+detail+"），等待自动续期或重新登录", nil)
	case status == http.StatusTooManyRequests:
		return core.NewRateLimitError(providerID, "", 0, 0,
			"额度查询触发限流（"+detail+"），请稍后重试", nil)
	default:
		return core.NewTransientNetworkError(providerID, status, false,
			"额度查询失败（"+detail+"）", nil)
	}
}

// describeHTTPFailure 把非 2xx 响应整理成带服务端原因的说明。
//
// 华为网关的错误体里带真正原因（如 `{"error_code":"APIG.0301","error_msg":"…verify ak sk
// signature fail"}`），只写 HTTP 状态码会让完全不同的故障看起来一模一样。
func describeHTTPFailure(status int, body []byte) string {
	var parsed struct {
		ErrorCode string `json:"error_code"`
		ErrorMsg  string `json:"error_msg"`
		Message   string `json:"message"`
	}
	detail := ""
	if err := json.Unmarshal(body, &parsed); err == nil {
		detail = strings.TrimSpace(strings.Join(nonEmptyStrings(parsed.ErrorCode, parsed.ErrorMsg, parsed.Message), " "))
	} else {
		// 非 JSON（网关 HTML 错误页）：截断原文，避免把整页 HTML 塞进界面。
		detail = truncateRunes(strings.TrimSpace(string(body)), 200)
	}
	if detail == "" {
		return fmt.Sprintf("HTTP %d", status)
	}
	return fmt.Sprintf("HTTP %d：%s", status, detail)
}

// nonEmptyStrings 过滤掉空串，用于拼接错误详情。
func nonEmptyStrings(values ...string) []string {
	out := make([]string, 0, len(values))
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// truncateRunes 按字符（而非字节）截断，避免把中文切成半个字。
func truncateRunes(s string, max int) string {
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max])
}

// parseQuotaInfo 把 statistics/plugin 的裸响应解析成额度快照。
//
// 映射规则：
//   - 总额取 `usageTotalPackageCredit.package_credit_remain`，**不累加分类**；
//     总额 metric 缺失时才回退成分类求和；
//   - 没有任何 credit metric ⇒ 返回 Unknown：这表示该账户（Token 计费）没有积分口径，
//     与「有口径但余额为 0」是两件事；
//   - 只有基础包带确切的到期时刻（套餐周期结束），其余分类如实留空（到期未知 ⇒ 归永久桶，
//     保守方向是少用一个号，而不是把长期积分当即将作废烧掉）。
func parseQuotaInfo(body []byte) (*core.QuotaInfo, error) {
	var root statisticsResponse
	if err := json.Unmarshal(body, &root); err != nil {
		return nil, core.NewTransientNetworkError(providerID, 0, false,
			"额度响应无法解析（不是预期 JSON）", err)
	}

	packageName := ""
	tokenPackage := false
	if root.Package != nil {
		packageName = root.Package.PackageNameCN
		if packageName == "" {
			packageName = root.Package.PackageNameEN
		}
		tokenPackage = root.Package.IsTokenPackage
	}
	periodEndMs := parseCodeArtsDateMillis(root.EndDate)

	var (
		totalRemain   float64
		hasTotal      bool
		sawCreditItem bool
		sumRemain     float64
		sumAmount     float64
		basicRemain   float64
		expiringSum   float64
		packages      []map[string]any
	)
	for _, metric := range root.Metrics {
		label, ok := creditMetricLabels[metric.Name]
		if !ok {
			continue
		}
		sawCreditItem = true

		if metric.Name == totalCreditMetric {
			totalRemain = metric.PackageCreditRemain
			hasTotal = true
			// 只认总额 metric 上的 expiring 标量：分类上也有同名字段，累加会让临期额度翻倍。
			if metric.PackageCreditExpiring > 0 {
				expiringSum = metric.PackageCreditExpiring
			}
			// 总额**不**列为资源包：它是下面三个分类的汇总行，列进去会让求和翻倍。
			continue
		}
		if metric.PackageCreditAmount <= 0 && metric.PackageCreditRemain <= 0 {
			continue
		}
		sumRemain += metric.PackageCreditRemain
		sumAmount += metric.PackageCreditAmount
		if metric.Name == basicCreditMetric {
			basicRemain = metric.PackageCreditRemain
		}
		item := map[string]any{
			"name":      label,
			"remaining": roundCredits(metric.PackageCreditRemain),
			"total":     roundCredits(metric.PackageCreditAmount),
			"used":      roundCredits(metric.PackageCreditUsed),
		}
		if metric.Name == basicCreditMetric && periodEndMs > 0 {
			item["expiresAt"] = periodEndMs
		}
		packages = append(packages, item)
	}

	if !sawCreditItem {
		return &core.QuotaInfo{
			Unknown: true,
			Extra:   mustMarshal(map[string]any{"packageName": packageName, "tokenPackage": tokenPackage}),
		}, nil
	}

	remaining := sumRemain
	if hasTotal {
		remaining = totalRemain
	}
	// 总额取各分类下发的 `package_credit_amount` 之和；上游没给任何额度时才退回剩余量，
	// **不**把 remaining 直接当 total（那会让百分比恒为 100%，用户看不出消耗）。
	poolTotal := sumAmount
	if poolTotal <= 0 {
		poolTotal = remaining
	}
	quota := &core.QuotaInfo{
		Remaining: roundCredits(remaining),
		Total:     roundCredits(poolTotal),
		Unit:      "积分",
		ResetAt:   periodEndMs,
		Extra: mustMarshal(map[string]any{
			"packageName": packageName,
			"endDate":     root.EndDate,
			"packages":    packages,
		}),
	}
	switch {
	case expiringSum > 0:
		quota.ExpiringBalance = roundCredits(expiringSum)
		quota.ExpiringAt = periodEndMs
	case periodEndMs > 0 && basicRemain > 0:
		// 只有基础包随套餐周期作废（赠送包逐笔「发放日 + 30 天」，按需包实时结算），
		// 故临期额度只认基础包那一笔，不把整池剩余都算成明天作废。
		quota.ExpiringBalance = roundCredits(basicRemain)
		quota.ExpiringAt = periodEndMs
	default:
		quota.PermanentBalance = roundCredits(remaining)
	}
	return quota, nil
}

// mustMarshal 编码附加信息；失败时返回 nil（附加信息只用于展示，不阻断额度结果）。
func mustMarshal(v any) json.RawMessage {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return raw
}

// parseCodeArtsDateMillis 解析服务端下发的日期串（`YYYY-MM-DD` 或完整 ISO）。
//
// 纯日期按北京时间零点解释并取前一秒作为「当天结束」：服务端的语义是套餐在 end_date
// 当天结束，而按 UTC 零点解释会晚 8 小时、且日期会显示成下月 1 日。
// 解析不出返回 0（= 到期未知，归永久桶，绝不用当前时间兜底）。
func parseCodeArtsDateMillis(value string) int64 {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return 0
	}
	if len(trimmed) == len("2006-01-02") {
		if ts, err := time.Parse(time.RFC3339, trimmed+"T00:00:00+08:00"); err == nil {
			return ts.Add(-time.Second).UnixMilli()
		}
		return 0
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if ts, err := time.Parse(layout, trimmed); err == nil {
			return ts.UnixMilli()
		}
	}
	return 0
}

// roundCredits 把额度规整为两位小数；多包相加会把服务端的浮点尾数显式化。
func roundCredits(value float64) float64 {
	return math.Round(value*100) / 100
}

// signedGet 发起一次带 SDK-HMAC-SHA256 签名的 GET，返回响应体与状态码。
func (p *Provider) signedGet(ctx context.Context, rawURL string, cred codeartsCredential) ([]byte, int, error) {
	reqCtx, cancel := context.WithTimeout(ctx, defaultRequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, 0, fmt.Errorf("构造签名请求失败: %w", err)
	}
	signer := huaweiSigner{
		ak:            cred.AccessKeyID,
		sk:            cred.SecretAccessKey,
		securityToken: cred.SecurityToken,
		now:           p.now,
	}
	signed, err := signer.sign(http.MethodGet, rawURL, nil, nil)
	if err != nil {
		return nil, 0, err
	}
	applySignHeaders(req, signed)
	req.Header.Set("Agent-Type", signExtraAgentType)
	req.Header.Set("X-Language", signExtraLanguage)

	resp, err := p.httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, 0, ctx.Err()
		}
		return nil, 0, core.NewTransientNetworkError(providerID, 0, true,
			"连接华为云 snap-access 失败，请检查网络或代理后重试", err)
	}
	defer resp.Body.Close()
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, defaultMaxResponseBytes))
	if readErr != nil {
		return nil, resp.StatusCode, core.NewTransientNetworkError(providerID, resp.StatusCode, true,
			"读取额度响应失败", readErr)
	}
	return raw, resp.StatusCode, nil
}
