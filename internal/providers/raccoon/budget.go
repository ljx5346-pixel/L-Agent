// 调用预算（账号级）与业务会话确认。
//
// 部分设计与实现翻译/借鉴自 JetHub（MIT License, Copyright (c) 2026 Jet）。
//
// # 调用预算（翻译自 JetHub 的 src/raccoon-call-budget.ts）
//
// 上游规则（用户确认，实测）：同一账号 **3 小时内只能调用 50 次**，超出即被判
// 「异常调用」并封禁 3 小时（HTTP 429，`code=200108` / `200109`）。额度是**账号
// 共享**的 —— 实测同一账号先后被两个任务调用、累计触顶即被封，故按任务计数挡不住，
// 计数必须落在账号上。
//
// 本实现的取舍：预算只做**进程内**内存计数（不落盘）。落盘版本能跨重启生效，但也
// 把「计数文件损坏 / 目录不可写」变成新的失败面；本仓的调用都在同一进程内，进程内
// 计数已足够达成「提前避让上游封禁」这一唯一目的。计数只用于提前避让，绝不阻断推理。
//
// # 业务会话确认（翻译自 JetHub 的 src/raccoon-iam-confirm.ts）
//
// IAM 令牌不能直接调用业务 API：必须先 `POST /api/web/auth/v1/iam/confirm`（空 body）
// 建立会话，否则五个业务端点全回 `400 200901 iam_confirm_required` —— 症状是登录
// 成功、token 已落库，但账号完全不可用。
//
// 四条约束：
//   - **幂等 + 按令牌去重**：并发/重复调用只发一次请求；续期后 token 变化自然触发
//     对新令牌的再确认（故去重键必须是 token 本身，不是账号 id）。
//   - **失败不抛错**：返回 false 让调用方按原路径继续 —— 确认失败时业务 API 自己
//     会返回 `200901`，那个错误比我们编的更准确。
//   - **失败不记入去重集**：否则一次瞬时失败会让该令牌永久跳过确认。
//   - 只有 IAM 形态令牌才需要确认（旧令牌本来就能直接调）。
package raccoon

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"
)

// CallBudgetOptions 配置调用预算。
type CallBudgetOptions struct {
	// Now 是「现在」的注入点，缺省 time.Now（测试推进窗口用）。
	Now func() time.Time
	// Window 是滑动窗口长度，非正数取 3 小时。
	Window time.Duration
	// Limit 是窗口内调用上限，非正数取 50。
	Limit int
}

// CallRecord 是一次记账的结果。
type CallRecord struct {
	// Calls 是计入本次后的窗口内调用次数。
	Calls int
	// ReachedLimit 表示已达上限（`Calls >= Limit`）。
	ReachedLimit bool
	// Remaining 是窗口内还可调用次数（不小于 0）。
	Remaining int
}

// CallBudget 按账号记录窗口内的调用时刻。
//
// 实例持有进程内缓存，同一实例应被复用；多实例并存时各自计数会互相低估。
type CallBudget struct {
	now    func() time.Time
	window time.Duration
	limit  int

	mu      sync.Mutex
	records map[string][]time.Time
}

// NewCallBudget 创建调用预算；零值字段取生产默认值。
func NewCallBudget(opts CallBudgetOptions) *CallBudget {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	window := opts.Window
	if window <= 0 {
		window = callWindow
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = callLimit
	}
	return &CallBudget{
		now:     nowFn,
		window:  window,
		limit:   limit,
		records: make(map[string][]time.Time),
	}
}

// Record 记一次调用并返回窗口内累计次数。
//
// 账号 id 为空时直接返回「未触顶」：没有账号身份就没有可记账的键，此时让调用继续
// （宁可少一次保护，也不要凭空拒绝一次合法请求）。
func (b *CallBudget) Record(accountID string) CallRecord {
	if accountID == "" {
		return CallRecord{Remaining: b.limit}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	kept := b.pruneLocked(accountID)
	kept = append(kept, b.now())
	b.records[accountID] = kept
	remaining := b.limit - len(kept)
	if remaining < 0 {
		remaining = 0
	}
	return CallRecord{Calls: len(kept), ReachedLimit: len(kept) >= b.limit, Remaining: remaining}
}

// Remaining 返回窗口内还可调用次数与已用次数（不记账）。
func (b *CallBudget) Remaining(accountID string) (remaining, used int) {
	if accountID == "" {
		return b.limit, 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	kept := b.pruneLocked(accountID)
	remaining = b.limit - len(kept)
	if remaining < 0 {
		remaining = 0
	}
	return remaining, len(kept)
}

// Reset 清零某账号的计数（上游已封禁或冷却已写入时调用）。
func (b *CallBudget) Reset(accountID string) {
	if accountID == "" {
		return
	}
	b.mu.Lock()
	delete(b.records, accountID)
	b.mu.Unlock()
}

// Window 返回窗口长度。
func (b *CallBudget) Window() time.Duration { return b.window }

// Size 返回窗口内调用上限。
func (b *CallBudget) Size() int { return b.limit }

// pruneLocked 只保留窗口内的时间戳（调用方必须已持锁）。
func (b *CallBudget) pruneLocked(accountID string) []time.Time {
	stamps := b.records[accountID]
	if len(stamps) == 0 {
		return nil
	}
	cutoff := b.now().Add(-b.window)
	kept := make([]time.Time, 0, len(stamps))
	for _, stamp := range stamps {
		if stamp.After(cutoff) {
			kept = append(kept, stamp)
		}
	}
	if len(kept) == 0 {
		delete(b.records, accountID)
		return nil
	}
	b.records[accountID] = kept
	return kept
}

// ensureSessionConfirmed 确保该凭据的业务会话已确认。
//
// **永不抛错**：返回是否「已确认」。调用点应当忽略返回值直接继续 —— 确认失败时
// 业务 API 自己会给出更准确的 200901 错误。
func (p *Provider) ensureSessionConfirmed(ctx context.Context, cred credential) bool {
	token := strings.TrimSpace(cred.AccessToken)
	if token == "" {
		return false
	}
	// 只有 IAM 形态令牌才需要确认；非 IAM 返回 true 的语义是「**不需要**确认」。
	if !isIAMToken(token) {
		return true
	}
	if p.isConfirmed(token) {
		return true
	}

	status, raw, err := p.doJSON(ctx, http.MethodPost,
		buildEndpoint(authPrefix, iamConfirmPath), []byte("{}"), headers(cred, false))
	if err != nil {
		// 传输层失败 / 用户取消都按「未确认」处理：不记入去重集，下次再试。
		// 上层不会因为这里返回 false 而中断 —— 它会继续发出业务请求，由业务侧给出
		// 更准确的 200901；而用户主动取消时上层自己的 ctx 已结束，会自行返回。
		return false
	}
	if !isSuccessStatus(status) {
		return false
	}
	// 判据与官方一致：HTTP 2xx **且** `code === 0`。任何「看不出是 0」的响应都不得
	// 当成已确认（fail-closed：宁可下次再确认一次，也不要让没确认成功的令牌永久跳过）。
	if !parseEnvelope(raw, status).ok() {
		return false
	}
	p.markConfirmed(token)
	return true
}
