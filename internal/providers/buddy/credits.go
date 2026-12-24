// 本文件部分设计与实现翻译/借鉴自 JetHub（MIT License, Copyright (c) 2026 Jet）：
// src/credits.ts、src/buddy-balance-rank.ts。
package buddy

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/ljx5346-pixel/L-Agent/internal/providers/core"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

var alreadyCheckedIn = regexp.MustCompile(`(?i)^(?:(?:今天|今日)?已(?:经)?(?:签到|领取)(?:过|了|过了|过的)?[。.!！]?|already (?:checked in|claimed)(?: today)?[.!]?)$`)

func (p *provider) DailyCheckin(ctx context.Context, acc store.ProviderAccount, cred core.Credential) (*core.CheckinResult, error) {
	ctx = core.WithAccountProxy(ctx, acc.ProxyURL)
	c, err := decodeCredential(p.product.ID, cred)
	if err != nil {
		return nil, err
	}
	res, err := requestJSON(ctx, p.http, http.MethodPost, p.product.Endpoint+"/v2/billing/meter/daily-checkin", p.checkinHeaders(c), []byte("{}"), requestTimeout)
	if err != nil {
		return nil, transportFailure(p.product.ID, err)
	}
	// 「今天已签到」服务端以 HTTP 400 + 业务码 10001 回报，必须先于 HTTP 状态码判定，否则会被当成网络异常。
	if c, has := res.responseCode(); has && (c == 10001 || c == 1001) {
		return &core.CheckinResult{AlreadyClaimed: true, Unit: creditsUnit, Message: res.responseMessage()}, nil
	}
	if res.Status != http.StatusOK {
		return nil, classifyHTTPFailure(p.product, acc.ID, "", res)
	}
	code, ok := res.responseCode()
	if !ok {
		return nil, fmt.Errorf("签到响应缺少有效业务码")
	}
	message := res.responseMessage()
	if code == 10001 || code == 1001 || (code != 0 && alreadyCheckedIn.MatchString(strings.TrimSpace(message))) {
		return &core.CheckinResult{AlreadyClaimed: true, Unit: creditsUnit, Message: message}, nil
	}
	if code != 0 {
		return nil, fmt.Errorf("签到失败（code=%d）：%s", code, message)
	}
	data, ok := res.responseData()
	if !ok {
		return nil, fmt.Errorf("签到响应缺少 data 字段")
	}
	amount, _ := readNumber(data, "credit")
	return &core.CheckinResult{Claimed: true, Amount: amount, Unit: creditsUnit, Message: readString(data, "message")}, nil
}

// 余额分档的固定口径。
const (
	// packageStatusExpired 是服务端标记「该资源包已过期」的 Status 取值。
	//
	// 实测某账号 5 个包里两个带 ExpiredTime 的条目 Status 均为 3，三个有效条目为 0。
	// 其他未知取值一律当成有效：宁可多显示一个额度，也不要把能用的额度藏起来。
	packageStatusExpired = 3
	// creditsUnit 是额度的展示单位。
	creditsUnit = "credits"
)

// creditPackage 是 get-user-resource 返回的一个资源包（一个计费条目）。
type creditPackage struct {
	Name string
	// Remaining 是本计费周期剩余额度（CycleCapacityRemain 的精确形态）。
	Remaining float64
	// Capacity 是本计费周期的包总量（CycleCapacitySize）；缺失时为 0。
	Capacity float64
	// Active 为假表示该包已失效：服务端仍会返回余额，但并进可用额度会让数字虚高。
	Active bool
	// DeductionEndTime 是扣费截止时刻（毫秒）；0 表示服务端未下发（按未知处理）。
	DeductionEndTime int64
}

// creditBalance 是一次余额查询的结果。
type creditBalance struct {
	Packages []creditPackage
	// Total 是有效包的本周期余额合计。
	Total float64
	// Capacity 是有效包的本周期总量合计；用于额度进度条的分母。
	Capacity float64
	// ExpiredTotal 是失效包的余额合计，供界面提示「另有 N 已失效」。
	ExpiredTotal float64
}

// creditSplit 是一个账号的余额按「何时作废」拆成的两桶。
type creditSplit struct {
	// Expiring 是窗口内（默认 15 天）到期的积分合计。
	Expiring float64
	// LongTerm 是有明确到期日但不在窗口内（≥ 窗口天）的长期积分合计。
	LongTerm float64
	// Permanent 是到期时刻未知或永久哨兵的永久积分合计。
	Permanent float64
	// EarliestExpiry 是临时桶里最早到期时刻（毫秒），0 表示临时桶为空。
	EarliestExpiry int64
}

// probeQuota 查询账号额度并折算为 core.QuotaInfo。
//
// 返回的 QuotaInfo 同时携带分档所需的三个分量，前端卡片据此渲染额度进度，
// core.Pool 的选号编排据此决定「临时优先」与「锁定永久积分」。
func (p *provider) probeQuota(ctx context.Context, accountID string, cred core.Credential) (*core.QuotaInfo, error) {
	c, err := decodeCredential(p.product.ID, cred)
	if err != nil {
		return nil, err
	}
	balance, err := p.fetchBalance(ctx, accountID, c)
	if err != nil {
		return nil, err
	}
	return quotaInfoFromBalance(balance, p.now().UnixMilli()), nil
}

// fetchBalance 请求 get-user-resource 并解析资源包列表。
//
// 响应是**双层嵌套**：data.Response.Data.Accounts[]，任一层缺失即视为不可解析——
// 这是本接口最容易解析错的地方，与签到端点的单层 data 结构不同。
func (p *provider) fetchBalance(ctx context.Context, accountID string, c credential) (*creditBalance, error) {
	result, err := requestJSON(ctx, p.http, http.MethodPost, p.product.Endpoint+pathUserResource,
		p.checkinHeaders(c), []byte("{}"), requestTimeout)
	if err != nil {
		return nil, transportFailure(p.product.ID, err)
	}
	if result.Status != http.StatusOK {
		return nil, classifyHTTPFailure(p.product, accountID, "", result)
	}
	if code, ok := result.responseCode(); ok && code != 0 {
		return nil, classifyHTTPFailure(p.product, accountID, "", result)
	}

	outer, ok := result.responseData()
	if !ok {
		return nil, transientUnparsable(p.product, "余额响应缺少 data 字段")
	}
	response, ok := asObject(outer["Response"])
	if !ok {
		return nil, transientUnparsable(p.product, "余额响应缺少 data.Response 字段")
	}
	inner, ok := asObject(response["Data"])
	if !ok {
		return nil, transientUnparsable(p.product, "余额响应缺少 data.Response.Data 字段")
	}
	accounts, ok := asArray(inner["Accounts"])
	if !ok {
		return nil, transientUnparsable(p.product, "余额响应缺少 Accounts 数组")
	}

	balance := &creditBalance{Packages: make([]creditPackage, 0, len(accounts))}
	for _, item := range accounts {
		entry, ok := asObject(item)
		if !ok {
			continue
		}
		pkg := parseCreditPackage(entry, p.now().UnixMilli())
		balance.Packages = append(balance.Packages, pkg)
		if pkg.Active {
			balance.Total += pkg.Remaining
			balance.Capacity += pkg.Capacity
		} else {
			balance.ExpiredTotal += pkg.Remaining
		}
	}
	balance.Total = roundCredits(balance.Total)
	balance.Capacity = roundCredits(balance.Capacity)
	balance.ExpiredTotal = roundCredits(balance.ExpiredTotal)
	return balance, nil
}

// parseCreditPackage 解析单个资源包。
//
// 失效判定三条并列：Status 显式为已过期、ExpiredTime 已过去、扣费截止已过。
// 实测有效包的 ExpiredTime 一律是空串（它只在包真正失效后才回填），故这条只捞出真作废的包。
func parseCreditPackage(entry map[string]any, nowMs int64) creditPackage {
	name := firstNonEmpty(
		readString(entry, "PackageName"),
		readString(entry, "SubProductName"),
		readString(entry, "PackageCode"),
	)
	status, _ := readNumber(entry, "Status")
	deductionEnd, _ := readNumber(entry, "DeductionEndTime")
	expiredAt := parseTimeMs(readString(entry, "ExpiredTime"))

	active := int(status) != packageStatusExpired &&
		!(expiredAt > 0 && nowMs >= expiredAt) &&
		!(deductionEnd > 0 && float64(nowMs) >= deductionEnd)

	return creditPackage{
		Name:             name,
		Remaining:        readPreciseNumber(entry, "CycleCapacityRemain"),
		Capacity:         readPreciseNumber(entry, "CycleCapacitySize"),
		Active:           active,
		DeductionEndTime: int64(deductionEnd),
	}
}

// readPreciseNumber 优先读取带 Precise 后缀的精确值，缺失时回落到整数版。
//
// 实测 CapacityRemain = 247（整数、截断）、CapacityRemainPrecise = "247.87"（字符串）。
// IDE 顶部显示的是后者，故精确值优先。
func readPreciseNumber(source map[string]any, baseKey string) float64 {
	if precise, ok := source[baseKey+"Precise"]; ok {
		switch typed := precise.(type) {
		case string:
			var parsed float64
			if _, err := fmt.Sscanf(strings.TrimSpace(typed), "%f", &parsed); err == nil {
				return parsed
			}
		case float64:
			return typed
		}
	}
	value, _ := readNumber(source, baseKey)
	return value
}

// exclusivePoolNameMark 是独立池在池名里的标记（对照 JetHub credits.ts 的 EXCLUSIVE_POOL_NAME_MARK）。
//
// 独立池是服务端下发的**专属池**：不参与主池合计、也不能当通用积分消耗。
const exclusivePoolNameMark = "独立池"

// isExclusiveCreditPool 判断资源包是否为独立池（宿主侧唯一持有点）。
func isExclusiveCreditPool(name string) bool {
	return strings.Contains(name, exclusivePoolNameMark)
}

// splitCreditsByExpiry 把一个账号的余额拆成「临时」与「永久」两桶。
//
// 只有**有效包**参与拆分：失效包里的额度服务端仍会返回，但不能用于扣费。
// 到期时刻未知的包归入永久桶（保守方向：最坏是少用一个号，而不是误烧长期积分）。
//
// ⚠️⚠️ **独立池不进任何一桶**（对照 JetHub buddy-balance-rank.ts:186-202，阻断级缺陷）：
// 独立池不参与主池合计、也不能当通用积分消耗。若把它算进临期桶，锁定永久积分时
// 仅有专属池的账号仍会被判「可用」⇒ 选号把请求发给它 ⇒ 上游按主池计费 ⇒ 请求失败。
// 用户可见症状是「面板显示另有 N 专属（不计入）而三档不渲染，后端却把它算成临期」。
func splitCreditsByExpiry(balance *creditBalance, nowMs int64) creditSplit {
	var split creditSplit
	if balance == nil {
		return split
	}
	windowMs := core.ExpiringWindowMs()
	for _, pkg := range balance.Packages {
		if !pkg.Active || pkg.Remaining <= 0 {
			continue
		}
		// 独立池不参与主池合计，也不进任何一桶（见函数头注释）。
		if isExclusiveCreditPool(pkg.Name) {
			continue
		}
		if pkg.DeductionEndTime <= 0 || pkg.DeductionEndTime >= permanentSentinelMs {
			split.Permanent += pkg.Remaining
			continue
		}
		if pkg.DeductionEndTime <= nowMs {
			continue
		}
		if pkg.DeductionEndTime-nowMs < windowMs {
			split.Expiring += pkg.Remaining
			if split.EarliestExpiry == 0 || pkg.DeductionEndTime < split.EarliestExpiry {
				split.EarliestExpiry = pkg.DeductionEndTime
			}
			continue
		}
		split.LongTerm += pkg.Remaining
	}
	split.Expiring = roundCredits(split.Expiring)
	split.LongTerm = roundCredits(split.LongTerm)
	split.Permanent = roundCredits(split.Permanent)
	return split
}

// permanentSentinelMs 是 9999 年这类永久到期哨兵的毫秒下界。
const permanentSentinelMs = int64(9000-1970) * 365 * 24 * 60 * 60 * 1000

// quotaInfoFromBalance 把余额快照折算为 core.QuotaInfo。
//
// 三个分量（临时/永久/每日）都写进 QuotaInfo，让 core.Pool 的 balanceRank 与前端卡片
// 读同一份口径；Tier 由 core.QuotaInfo.Normalize 按分量推导，不在此处硬编码。
func quotaInfoFromBalance(balance *creditBalance, nowMs int64) *core.QuotaInfo {
	if balance == nil {
		return &core.QuotaInfo{Unknown: true, UpdatedAt: nowMs}
	}
	split := splitCreditsByExpiry(balance, nowMs)
	packages := make([]core.QuotaPackage, 0, len(balance.Packages))
	for _, pkg := range balance.Packages {
		expiresAt := pkg.DeductionEndTime
		if expiresAt >= permanentSentinelMs || expiresAt <= 0 {
			expiresAt = 0
		}
		packages = append(packages, core.QuotaPackage{
			Name:      pkg.Name,
			Remaining: pkg.Remaining,
			Total:     pkg.Capacity,
			Active:    pkg.Active,
			ExpiresAt: expiresAt,
		})
	}
	extraPackages := make([]map[string]any, 0, len(balance.Packages))
	for _, pkg := range balance.Packages {
		item := map[string]any{
			"name":      pkg.Name,
			"remaining": pkg.Remaining,
			"total":     pkg.Capacity,
			"active":    pkg.Active,
		}
		if pkg.DeductionEndTime > 0 {
			item["deductionEndTime"] = pkg.DeductionEndTime
			item["expiresAt"] = pkg.DeductionEndTime
		}
		extraPackages = append(extraPackages, item)
	}
	info := &core.QuotaInfo{
		Remaining:        balance.Total,
		Total:            balance.Capacity,
		Unit:             creditsUnit,
		ExpiringBalance:  split.Expiring,
		LongTermBalance:  split.LongTerm,
		PermanentBalance: split.Permanent,
		ExpiringAt:       split.EarliestExpiry,
		Packages:         packages,
		UpdatedAt:        nowMs,
		Extra:            mustMarshalExtra(map[string]any{"packages": extraPackages}),
	}
	// 分母缺失（服务端未下发 CycleCapacitySize）时不给百分比：编一个数会让进度条
	// 显示成满格或空格，用户据此判断额度是否够用会直接错。
	if info.Total > 0 {
		info.Percent = roundPercent(balance.Total / info.Total * 100)
	}
	if split.Expiring > 0 {
		info.Tier = core.BalanceTierExpiring
	} else if split.Permanent > 0 || split.LongTerm > 0 {
		info.Tier = core.BalanceTierPermanent
	} else {
		info.Tier = core.BalanceTierExhausted
	}
	return info
}

// mustMarshalExtra 编码额度附加信息；失败返回 nil，不阻断额度结果。
func mustMarshalExtra(v map[string]any) json.RawMessage {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return raw
}

// roundCredits 把额度规整到两位小数。
//
// 服务端精确值本身带浮点表示噪声（如 55.67000031），多包相加会把尾数显式化；
// 金额展示到分即可。
func roundCredits(value float64) float64 {
	return float64(int64(value*100+0.5)) / 100
}

// roundPercent 把百分比规整到一位小数并夹在 0~100。
func roundPercent(value float64) float64 {
	if value > 100 {
		value = 100
	}
	if value < 0 {
		value = 0
	}
	return float64(int64(value*10+0.5)) / 10
}

// checkinHeaders 构造额度/签到类请求头。
//
// X-Domain 以**产品配置**为准而不是凭据里的 domain：凭据的 domain 是登录时站点的快照，
// 跨区迁移过的账号上它是过期值，跟着它走会让身份标识与请求地址自相矛盾。
func (p *provider) checkinHeaders(c credential) map[string]string {
	headers := map[string]string{
		"Authorization":   "Bearer " + c.AccessToken,
		"Accept":          "application/json",
		headerDomain:      firstNonEmpty(p.product.APIDomain, c.Domain),
		headerProduct:     deploymentType,
		headerProductCode: p.product.ProductCode,
		"User-Agent":      p.product.UserAgent,
	}
	if c.UserID != "" {
		headers["X-User-Id"] = c.UserID
	}
	if c.EnterpriseID != "" {
		headers[headerEnterpriseID] = c.EnterpriseID
		headers[headerTenantID] = c.EnterpriseID
	}
	return headers
}

// transportFailure 把网络层错误映射为可退避重试的标准错误。
func transportFailure(providerID string, err error) error {
	if err == nil {
		return nil
	}
	return core.NewTransientNetworkError(providerID, 0, true, "", err)
}

// transientUnparsable 构造「响应形状不可识别」的临时错误。
//
// 归到临时故障而不是凭据失效：响应形状变化属上游或网关问题，重试可自愈；
// 标成凭据失效会让一个健康账号被要求重新登录。
func transientUnparsable(p product, message string) error {
	return core.NewTransientNetworkError(p.ID, http.StatusOK, false, message, fmt.Errorf("%s", message))
}
