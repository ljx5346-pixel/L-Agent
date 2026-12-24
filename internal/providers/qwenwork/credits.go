// 千问办公积分查询（wallets 分支）。
//
// 翻译自 JetHub（MIT License, Copyright (c) 2026 Jet）的 src/qoder-credits.ts
// 的 `parseQwenworkWallets` 与 wallets 请求分支。
//
// 协议：`GET /api/v1/adapter/user/wallets`，鉴权是 `Bearer` + `X-QwenWork-*`，
// **不需要** WASM 签名与 machine 头（Qoder 的 `/sash/api/v2/me/usage` 对本产品真机 404）。
//
// 真机响应（2026-11，免费个人版，HTTP 200）：
//
//	{"code":"ok","data":{
//	  "active_wallets":{"wallets":[{"balance":1999.9919,"valid_to":"2026-11-28T13:03:58.592+08:00"},
//	                              {"balance":100,"valid_to":"2026-12-01T00:00:00+08:00"}],
//	                    "total":2,"page_size":20,"page_number":1},
//	  "daily_credits":{"total_balance":0},
//	  "expiring_soon":{"count":0,"total_balance":0,"wallets":[]},
//	  "longterm_credits":{"total_balance":1999.9919},
//	  "monthly_credits":{"total_balance":100}}}
//
// 映射规则：
//   - **一个钱包 = 一个包**：`remaining = total = balance`（上游只给余额，不给总额 /
//     已用，故 used = 0；绝不编造「总额」）；
//   - 到期取 `valid_to`（ISO 带时区）。缺失 / 无法解析 / 9999 永久哨兵 ⇒ 不写到期，
//     归永久桶（保守方向）；
//   - `valid_to` 已过 ⇒ 该钱包计入已过期余额而不进总额；
//   - 类别（daily / monthly / longterm）只给汇总、钱包条目上没有类别字段，故不参与分档：
//     连 longterm 都带 17 天后的 valid_to，把「长期」当永久会让锁定永久积分时误烧；
//   - 分页只读第一页（page_size 20），其余页未验证。
package qwenwork

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/providers/core"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// perwalletRoundDigits 是额度展示精度（两位小数）。
const perwalletRoundDigits = 100.0

// probeQuota 查询 wallets 积分余额。
func (p *Provider) probeQuota(
	ctx context.Context,
	acc store.ProviderAccount,
	cred core.Credential,
) (*core.QuotaInfo, error) {
	decoded, err := core.UnmarshalCredential[qwenworkCredential](cred)
	if err != nil {
		return nil, core.NewAuthExpiredError(providerID, acc.ID, "",
			"本地凭据无法解析，请在渠道中心重新登录该账号", err)
	}
	token := decoded.bearerToken()
	if token == "" {
		return nil, core.NewAuthExpiredError(providerID, acc.ID, "",
			"凭据缺少访问令牌，请在渠道中心重新登录该账号", nil)
	}

	resp, err := p.getJSON(ctx, gatewayBase+walletsPath, map[string]string{
		"Authorization": "Bearer " + token,
	})
	if err != nil {
		return nil, err
	}
	switch {
	case resp.Status == 401 || resp.Status == 403:
		return nil, core.NewAuthExpiredError(providerID, acc.ID, "",
			"积分查询被拒绝，请在渠道中心重新登录该账号",
			fmt.Errorf("HTTP %d %s", resp.Status, truncateText(resp.Body, 200)))
	case resp.Status == 429:
		return nil, core.NewRateLimitError(providerID, "", 0, 0,
			"积分查询触发限流，请稍后重试", nil)
	case resp.Status < 200 || resp.Status >= 300:
		return nil, core.NewTransientNetworkError(providerID, resp.Status, false,
			fmt.Sprintf("积分查询失败（HTTP %d）", resp.Status), nil)
	}

	var envelope struct {
		Code any             `json:"code"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(resp.Body, &envelope); err != nil {
		return nil, core.NewTransientNetworkError(providerID, 0, false,
			"积分响应无法解析（不是预期 JSON）", err)
	}
	if code, ok := envelope.Code.(string); ok && code != "" && code != "ok" {
		// code 非 ok 时如实带上，别当成空余额（那会让用户以为积分被清空）。
		return nil, core.NewTransientNetworkError(providerID, resp.Status, false,
			"积分查询失败（code="+code+"）", nil)
	}
	quota, parseErr := parseWallets(envelope.Data, p.now().UnixMilli())
	if parseErr != nil {
		return nil, parseErr
	}
	return quota, nil
}

// parseWallets 解析 wallets 响应里的 data。
func parseWallets(raw json.RawMessage, nowMs int64) (*core.QuotaInfo, error) {
	if len(raw) == 0 {
		return nil, core.NewTransientNetworkError(providerID, 0, false,
			"积分查询失败（响应缺少 data 字段）", nil)
	}
	var data struct {
		ActiveWallets *struct {
			Wallets []struct {
				Balance float64 `json:"balance"`
				ValidTo string  `json:"valid_to"`
			} `json:"wallets"`
			Total int `json:"total"`
		} `json:"active_wallets"`
		DailyCredits *struct {
			TotalBalance float64 `json:"total_balance"`
		} `json:"daily_credits"`
		MonthlyCredits *struct {
			TotalBalance float64 `json:"total_balance"`
		} `json:"monthly_credits"`
		LongtermCredits *struct {
			TotalBalance float64 `json:"total_balance"`
		} `json:"longterm_credits"`
		ExpiringSoon *struct {
			TotalBalance float64 `json:"total_balance"`
		} `json:"expiring_soon"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, core.NewTransientNetworkError(providerID, 0, false,
			"积分查询失败（响应不是对象）", err)
	}
	if data.ActiveWallets == nil {
		return nil, core.NewTransientNetworkError(providerID, 0, false,
			"积分查询失败（响应缺少 active_wallets 钱包列表）", nil)
	}

	type wallet struct {
		balance float64
		validTo string
	}
	wallets := make([]wallet, 0, len(data.ActiveWallets.Wallets))
	for _, item := range data.ActiveWallets.Wallets {
		balance := item.Balance
		if balance < 0 {
			balance = 0
		}
		wallets = append(wallets, wallet{balance: balance, validTo: strings.TrimSpace(item.ValidTo)})
	}

	// 类别汇总只用于给包命名：仅当某类汇总恰好等于**唯一一个**钱包余额时才采用，
	// 对不上或有歧义一律叫「积分包」，不猜。
	names := make(map[int]string, len(wallets))
	assignCategory := func(index int, label string) {
		if _, taken := names[index]; taken {
			// 同一钱包被两个类别同时认领 ⇒ 有歧义，撤销命名。
			delete(names, index)
			return
		}
		names[index] = label
	}
	categories := []struct {
		label string
		total float64
	}{
		{"每日积分", totalOf(data.DailyCredits)},
		{"月度积分", totalOf(data.MonthlyCredits)},
		{"长期积分", totalOf(data.LongtermCredits)},
	}
	for _, category := range categories {
		if category.total <= 0 {
			continue
		}
		hits := make([]int, 0, 1)
		for i, item := range wallets {
			if absFloat(item.balance-category.total) < 1e-4 {
				hits = append(hits, i)
			}
		}
		if len(hits) != 1 {
			continue
		}
		assignCategory(hits[0], category.label)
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
	packages := make([]map[string]any, 0, len(wallets))
	quotaPackages := make([]core.QuotaPackage, 0, len(wallets))
	for i, item := range wallets {
		expiry, hasExpiry := parseWalletExpiry(item.validTo)
		active := !hasExpiry || expiry > nowMs
		name := names[i]
		if name == "" {
			name = "积分包"
		}
		pkg := map[string]any{
			"name":      name,
			"remaining": roundCredits(item.balance),
			// 上游只给余额、不给总额，故 total 与 remaining 同值、used 恒 0：
			// 不编造「已用」数字（那会让界面上的消耗条凭空出现一段假进度）。
			"total":  roundCredits(item.balance),
			"used":   0.0,
			"active": active,
		}
		if hasExpiry {
			pkg["expiresAt"] = expiry
		}
		packages = append(packages, pkg)
		quotaPkg := core.QuotaPackage{
			Name:      name,
			Remaining: roundCredits(item.balance),
			Total:     roundCredits(item.balance),
			Active:    active,
		}
		if hasExpiry {
			quotaPkg.ExpiresAt = expiry
		}
		quotaPackages = append(quotaPackages, quotaPkg)

		if !active {
			expiredTotal += item.balance
			continue
		}
		total += item.balance
		switch {
		case !hasExpiry || expiry >= permanentSentinelMs:
			permanentSum += item.balance
		case expiry-nowMs < windowMs:
			expiringSum += item.balance
			if earliestExp == 0 || expiry < earliestExp {
				earliestExp = expiry
			}
		default:
			longTermSum += item.balance
		}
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
		Extra: mustMarshalMap(map[string]any{
			"packages":     packages,
			"expiredTotal": roundCredits(expiredTotal),
			"walletCount":  len(wallets),
			"pageTotal":    data.ActiveWallets.Total,
			"expiringSoon": totalOf(data.ExpiringSoon),
		}),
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

// permanentSentinelMs 是 9999 年这类永久到期哨兵的毫秒下界（与 parseWalletExpiry 同口径）。
const permanentSentinelMs = int64(9000-1970) * 365 * 24 * 60 * 60 * 1000

// totalOf 读取一个类别汇总的余额；缺失时返回 0。
func totalOf(group *struct {
	TotalBalance float64 `json:"total_balance"`
}) float64 {
	if group == nil {
		return 0
	}
	return group.TotalBalance
}

// parseWalletExpiry 解析钱包的 valid_to。
//
// 缺失、无法解析或 9999 永久哨兵 ⇒ 返回 (0, false)，由调用方归永久桶。
// 返回 false 与「已过期」是两件事：前者是到期未知（保守不烧），后者是确实作废。
func parseWalletExpiry(value string) (int64, bool) {
	if value == "" {
		return 0, false
	}
	ts, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return 0, false
	}
	ms := ts.UnixMilli()
	// 9999 年这类永久哨兵不能当成真实到期时刻：那会让分档把它算成「临期」。
	if ts.Year() >= 9000 {
		return 0, false
	}
	return ms, true
}

// absFloat 返回浮点绝对值（避免为了两处相减引入 math 依赖）。
func absFloat(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

// roundCredits 把额度规整为两位小数。
func roundCredits(value float64) float64 {
	if value < 0 {
		return -float64(int64(-value*perwalletRoundDigits+0.5)) / perwalletRoundDigits
	}
	return float64(int64(value*perwalletRoundDigits+0.5)) / perwalletRoundDigits
}

// mustMarshalMap 编码附加信息；失败返回 nil（附加信息只用于展示，不阻断额度结果）。
func mustMarshalMap(v map[string]any) json.RawMessage {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return raw
}
