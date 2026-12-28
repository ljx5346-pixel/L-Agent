// 任务运行的真实积分对账：逐次采样余额，按资源包逐包比对，拆分「真实消耗」与「到期作废」。
//
// 翻译/借鉴自 JetHub（MIT License, Copyright (c) 2026 Jet）的 task-credits.ts。
// 本包只依赖 internal/llm 与 internal/store，余额取数由上层经 Options 注入。
//
// ## 为什么以余额为准
//
// 任务日志与账本只记 token，不记积分；上游多数也不在响应里回传本次扣费。余额是唯一
// 各家都能查到的量，所以只能在余额上算。但首尾两次求差必然失真（到账把消耗抵成负数、
// 包作废被算成消耗），故改为多次采样逐包比较。
//
// ## 这是估算，不是账单
//
//   - 同一供应商的积分被别的会话并发消耗时，消耗会偏大；
//   - 余额接口可能有延迟，刚扣的未必立刻反映，消耗可能偏小；
//   - 前后任一次没取到的账号记为「未知」（Known=false），绝不当成 0 余额，
//     也不静默丢掉——界面据此标「未取到」。
//
// ## 逐包对账规则
//
// 以首个快照为基线，每喂一次就与上一次逐包比较，累计每个账号的消耗与作废：
//   - 同一个包两次都在：remaining 下降计消耗；上升视为同包补发，不计消耗也不抵扣；
//   - 新出现的包：视为到账，不计消耗；首次出现时已有 used（total − remaining > 0）的部分计入消耗；
//   - 包消失、由 active 变为非 active、或已过到期时刻：其上一次的 remaining 计入作废，不计消耗；
//   - 包标识：上游没有 id，用「包名 + 到期时刻」拼接；
//   - 包标识不稳定时（包列表为空）退回总额逐段累计：只累加总额下降，上升视为到账、作废记 0；
//   - 账号在某次快照缺席：沿用上一次的状态，不计任何变化；从未取到过的账号输出 Known=false。
//
// RecordCreditClaim 登记的到账会在对应采样区间内直接认定为到账，避免同一区间既有消耗
// 又有到账时净变化把消耗吃掉。因此消耗不会出现负数。
package ledger

import (
	"context"
	"maps"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// expiryGraceMs 是到期判定的容差：采样间隔约 2 分钟，再留余量；到期前更早消失的包不当作作废。
const expiryGraceMs = 3 * 60_000

// CreditPackage 是一个资源包在一次采样里的读数。
type CreditPackage struct {
	// Name 是资源包名称，与 ExpiresAt 共同构成包标识。
	Name string
	// Remaining 是本次采样时该包的剩余额度。
	Remaining float64
	// Total 是该包总额度；首次出现时 Total − Remaining 计入消耗。
	Total float64
	// Active 表示该包当前是否仍可扣减。
	Active bool
	// ExpiresAt 是该包的到期时刻，Unix 毫秒；0 表示未知。
	ExpiresAt int64
}

// CreditAccountSample 是一个账号在一次采样里的余额与逐包读数。
type CreditAccountSample struct {
	AccountID string
	// Total 是该账号的余额总额。
	Total float64
	// Packages 为空表示上游没给逐包明细，该账号退回总额口径。
	Packages []CreditPackage
}

// CreditSnapshot 是一次采样：渠道 → 该渠道全部账号的读数。
// 查不到的账号不要出现在快照里——缺席表示沿用上一次状态。
type CreditSnapshot map[string][]CreditAccountSample

// CreditUse 是一个账号自基线以来的累计对账结果。
type CreditUse struct {
	Provider  string
	AccountID string
	// Used 是真实消耗；Expired 是到期作废。Known 为假时两者都是 0，消耗未知。
	Used      float64
	Expired   float64
	Known     bool
	Sampled   bool
	SampledAt int64
}

// CreditSnapshotFunc 取一批渠道全部账号的当前余额；查不到的账号不要返回。
type CreditSnapshotFunc func(ctx context.Context, providers []string) (CreditSnapshot, error)

// creditClaims 登记领取到账：provider\x00accountID → 领取记录。
// 记录随时间推移被裁剪，只保留最近 claimRetentionMs 的条目，避免长期运行无界增长。
var creditClaims struct {
	mu   sync.Mutex
	rows map[string][]creditClaimRecord
}

// claimRetentionMs 是到账记录的保留窗口；采样间隔远小于它，过期记录不可能再被用到。
const claimRetentionMs = 30 * 60_000

type creditClaimRecord struct {
	amount float64
	at     int64
}

// RecordCreditClaim 登记一次领取到账；对账器把它所在采样区间内的余额上升直接认定为到账。
// 金额或时刻非法时静默忽略——它只是估算的修正项，不该让调用方失败。
func RecordCreditClaim(provider, accountID string, amount float64, at int64) {
	if amount <= 0 || at <= 0 || provider == "" || accountID == "" {
		return
	}
	key := creditClaimKey(provider, accountID)
	creditClaims.mu.Lock()
	defer creditClaims.mu.Unlock()
	if creditClaims.rows == nil {
		creditClaims.rows = make(map[string][]creditClaimRecord)
	}
	rows := append(creditClaims.rows[key], creditClaimRecord{amount: amount, at: at})
	creditClaims.rows[key] = pruneClaims(rows, at)
}

// pruneClaims 丢掉早于保留窗口的记录；nowMs 取最新一条的时刻作为基准。
func pruneClaims(rows []creditClaimRecord, nowMs int64) []creditClaimRecord {
	cutoff := nowMs - claimRetentionMs
	kept := rows[:0]
	for _, row := range rows {
		if row.at >= cutoff {
			kept = append(kept, row)
		}
	}
	return kept
}

// claimAmountBetween 返回 (from, to] 区间内登记的到账总额。
func claimAmountBetween(provider, accountID string, from, to int64) float64 {
	creditClaims.mu.Lock()
	defer creditClaims.mu.Unlock()
	rows := creditClaims.rows[creditClaimKey(provider, accountID)]
	sum := 0.0
	for _, row := range rows {
		if row.at > from && row.at <= to {
			sum += row.amount
		}
	}
	return sum
}

func creditClaimKey(provider, accountID string) string {
	return provider + "\x00" + accountID
}

// accountState 是一个账号的对账状态；包标识不稳定时固定走总额口径，不因后续出现包而切换。
type accountState struct {
	used    float64
	expired float64
	total   float64
	// packages 是上一次采样的逐包读数，键为包标识。
	packages      map[string]CreditPackage
	packageStable bool
	sampledAt     int64
}

// Reconciler 是逐次采样的对账器：首个快照只建基线，此后每次与上一次逐包比较，
// 输出自基线以来的累计值。实例持有上次采样状态，同一批渠道必须按采样时间先后喂入；
// 不能跨任务复用。
type Reconciler struct {
	now func() time.Time

	mu       sync.Mutex
	accounts map[string]*accountState
	order    []string
}

// NewReconciler 创建对账器；now 为空时取 time.Now。
func NewReconciler(now func() time.Time) *Reconciler {
	if now == nil {
		now = time.Now
	}
	return &Reconciler{now: now, accounts: make(map[string]*accountState)}
}

// Sample 喂入一次采样，返回截至本次的累计消耗与作废；账号缺席不重置既有状态。
func (r *Reconciler) Sample(snapshot CreditSnapshot) []CreditUse {
	at := r.now().UnixMilli()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, provider := range sortedKeys(snapshot) {
		for _, row := range snapshot[provider] {
			if strings.TrimSpace(row.AccountID) == "" {
				continue
			}
			r.reconcile(provider, row, at)
		}
	}
	return r.resultLocked()
}

// Result 返回当前累计值；基线尚未覆盖到的账号不会出现。
func (r *Reconciler) Result() []CreditUse {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.resultLocked()
}

func (r *Reconciler) resultLocked() []CreditUse {
	out := make([]CreditUse, 0, len(r.order))
	for _, key := range r.order {
		state := r.accounts[key]
		provider, accountID := splitCreditKey(key)
		out = append(out, CreditUse{
			Provider:  provider,
			AccountID: accountID,
			Used:      roundCredit(state.used),
			Expired:   roundCredit(state.expired),
			Known:     true,
			Sampled:   true,
			SampledAt: state.sampledAt,
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Used > out[j].Used })
	return out
}

// Totals 返回自基线以来全部账号的累计真实消耗与到期作废。
func (r *Reconciler) Totals() (used, expired float64) {
	used, expired, _ = r.TotalsFor(nil)
	return used, expired
}

// TotalsFor 返回指定渠道集合的累计真实消耗、到期作废与命中的已采样账号数。
// providers 为空时统计全部已采样账号；非空时只统计该集合内的渠道（对照 JetHub
// session-credits.ts 的 keep = new Set(used)，避免把未用到的聚合候选渠道消耗混入本任务）。
func (r *Reconciler) TotalsFor(providers []string) (used, expired float64, matched int) {
	var keep map[string]struct{}
	if len(providers) > 0 {
		keep = make(map[string]struct{}, len(providers))
		for _, p := range providers {
			if p = strings.TrimSpace(p); p != "" {
				keep[p] = struct{}{}
			}
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for key, state := range r.accounts {
		if len(keep) > 0 {
			provider, _ := splitCreditKey(key)
			if _, ok := keep[provider]; !ok {
				continue
			}
		}
		used += state.used
		expired += state.expired
		matched++
	}
	return roundCredit(used), roundCredit(expired), matched
}

// NextExpiryAt 返回已知的下一个包到期时刻（Unix 毫秒）：只取仍 active 且尚未到期的包，
// 没有则第二个返回值为 false。采样流程据此在到期前后各补采一次，把「到期前最后一笔」
// 与「到期后余额」分到两次采样上。
func (r *Reconciler) NextExpiryAt(providers []string) (int64, bool) {
	keep := make(map[string]struct{}, len(providers))
	for _, p := range providers {
		keep[p] = struct{}{}
	}
	nowMs := r.now().UnixMilli()
	r.mu.Lock()
	defer r.mu.Unlock()
	var next int64
	found := false
	for key, state := range r.accounts {
		provider, _ := splitCreditKey(key)
		if len(keep) > 0 {
			if _, ok := keep[provider]; !ok {
				continue
			}
		}
		for _, pkg := range state.packages {
			if !pkg.Active || pkg.ExpiresAt <= 0 || pkg.ExpiresAt <= nowMs {
				continue
			}
			if !found || pkg.ExpiresAt < next {
				next = pkg.ExpiresAt
				found = true
			}
		}
	}
	return next, found
}

// reconcile 把一次账号读数并入对账状态。
func (r *Reconciler) reconcile(provider string, row CreditAccountSample, at int64) {
	key := creditClaimKey(provider, row.AccountID)
	previous := r.accounts[key]
	packages := readPackages(row.Packages, at)
	if previous == nil {
		r.accounts[key] = &accountState{
			total:         row.Total,
			packages:      packages,
			packageStable: packages != nil,
			sampledAt:     at,
		}
		r.order = append(r.order, key)
		return
	}
	claimed := claimAmountBetween(provider, row.AccountID, previous.sampledAt, at)
	switch {
	case packages == nil || !previous.packageStable:
		// 包标识不稳定（含上游回了空包列表）：固定走总额逐段累计，不猜测包去了哪里。
		reconcileTotal(previous, row.Total, claimed)
	default:
		// reconcilePackages 会就地 delete 已匹配的包，必须传入副本（对照 JetHub task-credits.ts 的 new Map(packages)），
		// 否则下面的 previous.packages = packages 会把刚清空的空 map 存回去，导致下一次采样把所有历史已用额当成新包消耗整包叠加。
		reconcilePackages(previous, maps.Clone(packages), at)
	}
	previous.total = row.Total
	if packages != nil {
		previous.packages = packages
	}
	previous.packageStable = previous.packageStable && packages != nil
	previous.sampledAt = at
}

// reconcileTotal 是总额逐段累计：登记到账先从净变化里剔除，总额仍下降的部分全部是消耗；
// 净升超过登记额时不反推消耗，故消耗恒不为负。
//
// claimed 从未在逐包口径里参与：逐包比较本来就分得清「同一包余额下降」与「包内补发」，
// 把它再扣一遍会把到账重复计入消耗。
func reconcileTotal(state *accountState, total, claimed float64) {
	delta := total - state.total
	if up := max(0, delta); claimed > up {
		state.used += claimed - up
	}
	if delta < 0 {
		state.used += -delta
	}
}

// reconcilePackages 逐包比较上一次与本次读数，current 会被就地消耗。
func reconcilePackages(state *accountState, current map[string]CreditPackage, at int64) {
	for id, before := range state.packages {
		after, ok := current[id]
		if !ok {
			if before.Active {
				settleGoneCredit(state, before, at)
			}
			continue
		}
		switch {
		case before.Active && !after.Active:
			settleGoneCredit(state, before, at)
		case before.Active && after.Active:
			if drop := positiveCredit(before.Remaining) - positiveCredit(after.Remaining); drop > 0 {
				state.used += drop
			}
		}
		delete(current, id)
	}
	// 剩下的都是新出现的包：视为到账不计消耗，首次出现时已用掉的部分计入消耗。
	for _, pkg := range current {
		if !pkg.Active {
			continue
		}
		state.used += max(0, pkg.Total-pkg.Remaining)
	}
}

// settleGoneCredit 结算一个在两次采样之间消失或失效的包：
// 只有已知到期时刻且已到（或临近）才算作废，否则是被用完，计消耗。
func settleGoneCredit(state *accountState, before CreditPackage, at int64) {
	remaining := positiveCredit(before.Remaining)
	if before.ExpiresAt > 0 && at >= before.ExpiresAt-expiryGraceMs {
		state.expired += remaining
		return
	}
	state.used += remaining
}

// creditPackageID 是包标识：包名 + 到期时刻。上游没有包 id，到期时刻缺省时用 0 占位。
func creditPackageID(pkg CreditPackage) string {
	return pkg.Name + "\x00" + strconv.FormatInt(pkg.ExpiresAt, 10)
}

// readPackages 把包列表规整成「标识 → 读数」；包列表为空、标识重复时返回 nil 表示退回总额口径。
func readPackages(packages []CreditPackage, at int64) map[string]CreditPackage {
	if len(packages) == 0 {
		return nil
	}
	out := make(map[string]CreditPackage, len(packages))
	for _, pkg := range packages {
		if strings.TrimSpace(pkg.Name) == "" {
			return nil
		}
		id := creditPackageID(pkg)
		// 同一个标识重复出现时无法逐包归属，退回总额口径而不是任意挑一条。
		if _, dup := out[id]; dup {
			return nil
		}
		pkg.Active = pkg.Active && !(pkg.ExpiresAt > 0 && at >= pkg.ExpiresAt)
		out[id] = pkg
	}
	return out
}

func positiveCredit(v float64) float64 {
	if v > 0 {
		return v
	}
	return 0
}

func roundCredit(v float64) float64 {
	if v <= 0 {
		return 0
	}
	return float64(int64(v*100+0.5)) / 100
}

func sortedKeys(snapshot CreditSnapshot) []string {
	out := make([]string, 0, len(snapshot))
	for provider := range snapshot {
		out = append(out, provider)
	}
	sort.Strings(out)
	return out
}

func splitCreditKey(key string) (provider, accountID string) {
	provider, accountID, _ = strings.Cut(key, "\x00")
	return provider, accountID
}
