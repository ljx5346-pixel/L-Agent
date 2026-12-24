// Raccoon 额度查询与调用预算信息。
//
// 翻译自 JetHub（MIT License, Copyright (c) 2026 Jet）的 src/raccoon-credits.ts
// （`fetchRaccoonCreditBalance` / `raccoonDailyBatches`）与 src/raccoon-call-budget.ts。
//
// # 余额
//
//	GET /api/web/points/v1/balance
//	→ {"code":0,"data":{"available_points":6894,"reward_points":6000,
//	                     "daily_points":300,"topup_points":0,"monthly_points":0}}
//
// ⚠️ `available_points` 是核心字段：没有它就说明响应形状不对，此时**不编造数字**
// （返回错误而不是 0 —— 「查不到」与「余额为 0」是两件事，后者会引导用户去充值）。
//
// # 每日积分的到期时刻
//
// 每日池每天发 300 分、有效期 7 天、先到期先扣，故剩余额从新到旧依次落在今日、
// 昨日…… 拆批规则见 `dailyBatches`（最旧一批取零头，其余每批满 300）。
//
// 每日积分由办公端 `GET /api/web/office/v3/setting_info` 顺带结算，按天幂等；
// `/points/v1` 下的 sign_in、check_in、claim 接口均返回 404。
//
// # 调用预算
//
// 账号级 3 小时 50 次的上限见 budget.go。这里把预算读数写入额度的附加信息，
// 让界面能显示「本窗口还可调用 N 次」。
package raccoon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/providers/core"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

func (p *Provider) DailyCheckin(ctx context.Context, acc store.ProviderAccount, rawCred core.Credential) (*core.CheckinResult, error) {
	ctx = core.WithAccountProxy(ctx, acc.ProxyURL)
	cred, err := core.UnmarshalCredential[credential](rawCred)
	if err != nil {
		return nil, err
	}
	before, beforeErr := p.probeQuota(ctx, acc, rawCred)
	status, raw, err := p.doJSON(ctx, http.MethodGet, buildEndpoint(officePrefix, settingInfoPath), nil, headers(cred, true))
	if err != nil {
		return nil, err
	}
	env := parseEnvelope(json.RawMessage(raw), status)
	if !isSuccessStatus(status) || !env.ok() {
		return nil, errors.New(env.errorText("每日积分结算失败"))
	}
	after, afterErr := p.probeQuota(ctx, acc, rawCred)
	var billTotal float64
	billStatus, billRaw, billErr := p.doJSON(ctx, http.MethodGet, buildEndpoint("/api/web/points/v2", "/bills?paging.limit=100&type=income"), nil, headers(cred, false))
	if billErr == nil && isSuccessStatus(billStatus) {
		bills := parseEnvelope(json.RawMessage(billRaw), billStatus)
		if items, ok := readArray(bills.Data, "items"); bills.ok() && ok {
			localDay := func(t time.Time) string { return t.UTC().Add(8 * time.Hour).Format("2006-01-02") }
			for _, item := range items {
				entry := asObject(item)
				if readString(entry, "biz_type") != "daily_grant" {
					continue
				}
				stamp, err := time.Parse(time.RFC3339Nano, readString(entry, "created_at"))
				points := readFloat(entry, "points")
				if err == nil && localDay(stamp) == localDay(p.now()) && points > 0 {
					billTotal += points
				}
			}
		}
	}
	if beforeErr == nil && afterErr == nil && before != nil && after != nil && after.Remaining > before.Remaining {
		gained := roundCredits(after.Remaining - before.Remaining)
		if billTotal > 0 {
			return &core.CheckinResult{Claimed: true, Amount: roundCredits(billTotal), Unit: "积分"}, nil
		}
		return &core.CheckinResult{Claimed: true, Amount: gained, Unit: "积分", Message: "余额增加可能包含同期其他入账"}, nil
	}
	if billTotal > 0 {
		return &core.CheckinResult{AlreadyClaimed: true, Unit: "积分", Message: fmt.Sprintf("今日每日积分已到账 %.2f", billTotal)}, nil
	}
	toast := readString(env.Data, "point_grant_toast")
	var popupPoints float64
	if popups, ok := readArray(env.Data, "point_grant_popups"); ok {
		for _, popup := range popups {
			popupPoints += readFloat(asObject(popup), "points")
		}
	}
	if toast != "" || popupPoints > 0 {
		return &core.CheckinResult{AlreadyClaimed: true, Unit: "积分", Message: firstNonEmpty(toast, fmt.Sprintf("今日每日积分已发放 %.2f", popupPoints))}, nil
	}
	return nil, errors.New("每日积分结算已触发，但余额与账单无法确认是否到账")
}

// ClaimOnboarding 领取一次性桌面端登录奖励（3000 积分，每号一次、幂等）。
func (p *Provider) ClaimOnboarding(ctx context.Context, acc store.ProviderAccount, rawCred core.Credential) (*core.OnboardingResult, error) {
	ctx = core.WithAccountProxy(ctx, acc.ProxyURL)
	cred, err := core.UnmarshalCredential[credential](rawCred)
	if err != nil {
		return nil, core.NewAuthExpiredError(providerID, acc.ID, "",
			"本地凭据无法解析，请在渠道中心重新登录该账号", err)
	}
	granted, err := p.claimLoginReward(ctx, cred)
	if err != nil {
		return nil, err
	}
	if granted {
		return &core.OnboardingResult{
			Claimed: true,
			Amount:  3000,
			Unit:    "积分",
			Message: "已领取桌面端登录奖励",
		}, nil
	}
	return &core.OnboardingResult{
		AlreadyClaimed: true,
		Unit:           "积分",
		Message:        "该账号已领取过桌面端登录奖励（每号一次）",
	}, nil
}

// 每日积分的发放常量。
const (
	// dailyGrantPoints 是每日积分单日发放额（账单 `daily_grant` 实测每条 +300）。
	dailyGrantPoints = 300
	// dailyValidDays 是每日积分的有效天数：N 日 00:00 发放，有效期至 N+6 日 24:00。
	dailyValidDays = 7
	// dayMs 是一天的毫秒数。
	dayMs = 86_400_000
	// utc8OffsetMs 是 UTC+8 时区偏移（每日额度按该时区的自然日结算）。
	utc8OffsetMs = 8 * 3_600_000
)

// quotaPackage 是资源包的展示形态（写入 QuotaInfo.Extra）。
type quotaPackage struct {
	Name      string  `json:"name"`
	Remaining float64 `json:"remaining"`
	Total     float64 `json:"total"`
	Used      float64 `json:"used"`
	Active    bool    `json:"active"`
	// ExpiringBatches 是每日池按到期时刻拆出的批次（仅每日积分包有）。
	ExpiringBatches []dailyBatch `json:"expiringBatches,omitempty"`
}

// dailyBatch 是每日池里按到期时刻划分的一批。
type dailyBatch struct {
	Amount  float64 `json:"amount"`
	EndTime int64   `json:"endTime"`
}

// probeQuota 查询积分余额，并附上调用预算读数。
func (p *Provider) probeQuota(
	ctx context.Context,
	acc store.ProviderAccount,
	cred core.Credential,
) (*core.QuotaInfo, error) {
	decoded, err := core.UnmarshalCredential[credential](cred)
	if err != nil {
		return nil, core.NewAuthExpiredError(providerID, acc.ID, "",
			"本地凭据无法解析，请在渠道中心重新登录该账号", err)
	}
	// IAM 令牌不先确认会话，余额接口会回 200901；确认失败时由下面的请求自己报错。
	p.ensureSessionConfirmed(ctx, decoded)

	status, raw, doErr := p.doJSON(ctx, http.MethodGet,
		buildEndpoint(pointsPrefix, balancePath), nil, headers(decoded, false))
	if doErr != nil {
		return nil, doErr
	}
	env := parseEnvelope(json.RawMessage(raw), status)
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return nil, core.NewAuthExpiredError(providerID, acc.ID, "",
			"额度查询被拒绝，请在渠道中心重新登录该账号",
			errors.New(env.errorText("HTTP "+itoa(status))))
	case env.Code == iamConfirmRequired:
		return nil, core.NewAuthExpiredError(providerID, acc.ID, "",
			"账号会话尚未确认，请在渠道中心重新登录该账号",
			errors.New(env.errorText("需要业务会话确认")))
	case status == http.StatusTooManyRequests:
		return nil, core.NewRateLimitError(providerID, "", 0, 0,
			"额度查询触发限流，请稍后重试", nil)
	case !isSuccessStatus(status):
		return nil, core.NewTransientNetworkError(providerID, status, false,
			"额度查询失败（HTTP "+itoa(status)+"）", errors.New(env.errorText("额度查询失败")))
	case !env.ok():
		return nil, core.NewTransientNetworkError(providerID, status, false,
			"额度查询返回业务错误", errors.New(env.errorText("额度查询失败")))
	}
	if env.Data == nil {
		return nil, core.NewTransientNetworkError(providerID, status, false,
			"额度响应缺少 data 字段", nil)
	}
	quota, parseErr := parseBalance(env.Data, p.now().UnixMilli())
	if parseErr != nil {
		return nil, parseErr
	}
	p.attachCallBudget(quota, acc.ID)
	return quota, nil
}

// attachCallBudget 把账号级调用预算读数写进额度的附加信息。
func (p *Provider) attachCallBudget(quota *core.QuotaInfo, accountID string) {
	if quota == nil || p.budget == nil || accountID == "" {
		return
	}
	remaining, used := p.budget.Remaining(accountID)
	budget := map[string]any{
		"limit":     p.budget.Size(),
		"used":      used,
		"remaining": remaining,
		// 窗口起点让界面能显示「近 3 小时内已用 N 次」而不必自己推算。
		"windowMs":     p.budget.Window().Milliseconds(),
		"windowFrom":   p.windowStart().UnixMilli(),
		"reachedLimit": remaining <= 0,
	}
	var extra map[string]json.RawMessage
	if len(quota.Extra) > 0 {
		_ = json.Unmarshal(quota.Extra, &extra)
	}
	if extra == nil {
		extra = map[string]json.RawMessage{}
	}
	if encoded, err := json.Marshal(budget); err == nil {
		extra["callBudget"] = encoded
	}
	if merged, err := json.Marshal(extra); err == nil {
		quota.Extra = merged
	}
}

// parseBalance 解析余额响应里的 data。
//
// `available_points` 缺失时返回错误而不是 0：那是「查不到」而非「余额为 0」，
// 后者会让用户以为积分被清空。
func parseBalance(data map[string]json.RawMessage, nowMs int64) (*core.QuotaInfo, error) {
	if data == nil {
		return nil, core.NewTransientNetworkError(providerID, 0, false,
			"额度响应缺少余额字段", nil)
	}
	if _, ok := data["available_points"]; !ok {
		return nil, core.NewTransientNetworkError(providerID, 0, false,
			"额度响应缺少 available_points（形状不符）", nil)
	}
	available := readFloat(data, "available_points")
	packages := make([]quotaPackage, 0, 4)
	reward := readFloat(data, "reward_points")
	daily := readFloat(data, "daily_points")
	topup := readFloat(data, "topup_points")
	monthly := readFloat(data, "monthly_points")
	if _, ok := data["reward_points"]; ok {
		packages = append(packages, makePackage("奖励积分", reward))
	}
	if _, ok := data["daily_points"]; ok {
		pkg := makePackage("每日积分", daily)
		if daily > 0 {
			pkg.ExpiringBatches = dailyBatches(daily, nowMs)
		}
		packages = append(packages, pkg)
	}
	if _, ok := data["monthly_points"]; ok && monthly > 0 {
		packages = append(packages, makePackage("会员积分", monthly))
	}
	if _, ok := data["topup_points"]; ok {
		packages = append(packages, makePackage("充值积分", topup))
	}
	// 极端情形（服务端只给 total 不给分项）也要有至少一个包，否则界面显示空列表。
	if len(packages) == 0 {
		packages = append(packages, makePackage("可用积分", available))
	}

	var (
		expiringSum float64
		earliestExp int64
	)
	for _, pkg := range packages {
		if pkg.Name != "每日积分" {
			continue
		}
		for _, batch := range pkg.ExpiringBatches {
			expiringSum += batch.Amount
			if earliestExp == 0 || batch.EndTime < earliestExp {
				earliestExp = batch.EndTime
			}
		}
	}

	extra, err := json.Marshal(map[string]any{
		"packages":     packages,
		"available":    roundCredits(available),
		"expiredTotal": 0,
	})
	if err != nil {
		extra = nil
	}
	quota := &core.QuotaInfo{
		Remaining: roundCredits(available),
		Total:     roundCredits(available),
		Unit:      "积分",
		UpdatedAt: nowMs,
		Extra:     extra,
	}
	if expiringSum > 0 {
		quota.ExpiringBalance = roundCredits(expiringSum)
		quota.ExpiringAt = earliestExp
	}
	// 长期积分（奖励 / 会员 / 充值）不随自然日作废。
	permanent := reward + topup + monthly
	if permanent > 0 {
		quota.PermanentBalance = roundCredits(permanent)
	}
	return quota, nil
}

// makePackage 构造一个资源包条目。
//
// 上游只给分项余额、不给总额与已用，故 `total == remaining`、`used == 0`：
// 不编造「已用」数字（那会让界面上的消耗条凭空出现一段假进度）。
func makePackage(name string, remaining float64) quotaPackage {
	value := roundCredits(remaining)
	if value < 0 {
		value = 0
	}
	return quotaPackage{Name: name, Remaining: value, Total: value, Active: true}
}

// dailyBatches 把每日池剩余额拆成按到期时刻分的批次（最早到期的在前）。
//
// 每天发 300、有效 7 天、先到期先扣，所以剩余额从新到旧依次落在今日、昨日…… 共
// `ceil(daily / 300)` 批：最旧一批只剩零头，其余每批满 300。
//
// ⚠️ 批数夹在 [1, 7]：超出 2100 的部分并入最早一批（今晚作废），不给出更晚的时刻
// （那是凭空许愿，会让用户以为积分还有更长的寿命）。
func dailyBatches(daily float64, nowMs int64) []dailyBatch {
	if daily <= 0 {
		return nil
	}
	count := int((daily + dailyGrantPoints - 1) / dailyGrantPoints)
	if count < 1 {
		count = 1
	}
	if count > dailyValidDays {
		count = dailyValidDays
	}
	// 最旧一批是 N 批中的第 count 批：从今晚 24:00 往后再推 (7 - count) 天作废。
	firstEnd := nextUtc8DayStartMs(nowMs) + int64(dailyValidDays-count)*dayMs
	out := make([]dailyBatch, 0, count)
	for index := 0; index < count; index++ {
		amount := float64(dailyGrantPoints)
		if index == 0 {
			amount = daily - float64(dailyGrantPoints*(count-1))
		}
		out = append(out, dailyBatch{
			Amount:  roundCredits(amount),
			EndTime: firstEnd + int64(index)*dayMs,
		})
	}
	return out
}

// nextUtc8DayStartMs 返回下一个 UTC+8 自然日 00:00 的 Unix 毫秒时刻。
func nextUtc8DayStartMs(nowMs int64) int64 {
	local := nowMs + utc8OffsetMs
	startOfDay := local - local%dayMs
	next := startOfDay + dayMs
	return next - utc8OffsetMs
}

// roundCredits 把额度规整为两位小数（上游给出浮点余额，直接展示会有长尾）。
func roundCredits(value float64) float64 {
	if value < 0 {
		return -float64(int64(-value*100+0.5)) / 100
	}
	return float64(int64(value*100+0.5)) / 100
}

// claimLoginReward 领取一次性桌面端登录奖励（3000 分）。
//
// 幂等：已领过返回 `granted:false`。失败**不抛错**（登录已经成功了，不能因为积分
// 接口抖动而报错），但返回值让调用方能记一笔日志。
func (p *Provider) claimLoginReward(ctx context.Context, cred credential) (bool, error) {
	status, raw, err := p.doJSON(ctx, http.MethodPost,
		buildEndpoint(desktopPrefix, loginRewardPath), []byte("{}"), headers(cred, true))
	if err != nil {
		return false, err
	}
	env := parseEnvelope(json.RawMessage(raw), status)
	if !isSuccessStatus(status) || !env.ok() {
		return false, errors.New(env.errorText("领取登录奖励失败"))
	}
	granted := readBool(env.Data, "granted")
	return granted != nil && *granted, nil
}

// officeDailyGrant 触发一次每日积分结算（办公端 setting_info 的副作用）。
//
// ⚠️ 这不是「签到接口」：`/points/v1` 下的签到类路径全是 404。每日积分的真正触发器
// 是办公端这条只读 GET —— 服务端在处理它时**顺带结算当日每日积分**（按天幂等，
// 重复调用不会多发）。故本函数只作为「帮助用户当天到账」的尽力而为调用。
func (p *Provider) officeDailyGrant(ctx context.Context, cred credential) bool {
	status, raw, err := p.doJSON(ctx, http.MethodGet,
		buildEndpoint(officePrefix, settingInfoPath), nil, headers(cred, true))
	if err != nil || !isSuccessStatus(status) {
		return false
	}
	return parseEnvelope(json.RawMessage(raw), status).ok()
}

// windowStart 返回调用预算窗口的起点（供展示「窗口从何时开始」）。
func (p *Provider) windowStart() time.Time {
	if p.budget == nil {
		return p.now()
	}
	return p.now().Add(-p.budget.Window())
}
