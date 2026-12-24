// 委派任务分流：一个「占用单元」= 渠道 + 账号，同一时刻只归一个持有者（owner，即下发会话的身份）。
// 并行下发的任务各自占用不同单元，候选重排（arrangeTasks）与选号校正（pick）才有可分流的余地。
//
// 移植自 JetHub aggregate-lease.ts（MIT License, Copyright (c) 2026 Jet）。与 JetHub 的差异均为有意取舍：
//   - JetHub 把占用落盘到 <home>/jet-hub/leases/*.json，用排他创建、rename 覆盖与 pidAlive 探活支持
//     跨进程共享；本项目是单守护进程，占用只在内存，进程退出即全部失效，
//     因此 JetHub 的第三个失效条件（持有进程已不存在）在这里恒定不成立，不予实现。
//   - 占用只驱动分流，不落盘也不对外展示，故没有「保留疑似中断条目供观测」的需要。
//   - 所有方法都不返回错误：占用是「观测 + 记账」，登记失败必须静默吞掉，绝不能影响推理路径。
//
// 未移植 partitionAccountsByLease（账号级 own/free/held 三段分区）：本项目账号排序与选号全在
// core.Pool.ResolveAccount 内完成，分流只经 PickAccount 钩子校正（见 route.go 的 attemptProvider），
// 没有消费三段分区的点，移植过来只会是无人调用的代码。
package aggregate

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/providers/core"
)

// leaseIdleTimeout 是一个占用多久未刷新即失效（对照 JetHub 的 LEASE_IDLE_MS）。
// 取值须覆盖一次最长流式请求的静默时长，否则长流式请求会被其它任务误判超时。
const leaseIdleTimeout = 5 * time.Minute

// 占用条目的最近请求状态（对照 JetHub 的 LeaseRequestState）。
const (
	leaseRequestStreaming = "streaming"
	leaseRequestEnded     = "ended"
	leaseRequestFailed    = "failed"
	leaseRequestAborted   = "aborted"
)

type taskOwnerKey struct{}

// WithTaskOwner 只给有任务身份的请求分流，普通会话沿用模型顺序。
func WithTaskOwner(ctx context.Context, owner string) context.Context {
	if owner == "" {
		return ctx
	}
	return context.WithValue(ctx, taskOwnerKey{}, owner)
}

// ownerFrom 取出 ctx 上的任务身份；普通会话（非下发任务）返回空串。
func ownerFrom(ctx context.Context) string {
	owner, _ := ctx.Value(taskOwnerKey{}).(string)
	return owner
}

// requestStateOf 把一次失败归类为占用状态：调用方已取消或客户端已断开记 aborted，其余记 failed。
// 两者同属「疑似中断」，在他人看该单元时不计入占用（见 expire）。
func requestStateOf(ctx context.Context, err error) string {
	if requestAborted(ctx, err) {
		return leaseRequestAborted
	}
	return leaseRequestFailed
}

// suspectInterrupted 判断占用是否疑似中断：持有者上次请求以失败或中止收尾。
func suspectInterrupted(state string) bool {
	return state == leaseRequestFailed || state == leaseRequestAborted
}

type accountUnit struct{ provider, id string }

// taskClaim 是一条占用登记。
type taskClaim struct {
	// owner 是持有者；空串只出现在 map 查不到时的零值里，表示该单元无人占用。
	owner string
	// startedAt 是这条登记首次落到该单元的刻，同一持有者续占同一单元时沿用。
	startedAt time.Time
	// touched 是最近一次登记或刷新的时刻，超时判据以它为准。
	touched time.Time
	// lastRequest 是持有者最近一次请求的状态，取 leaseRequest* 常量。
	lastRequest string
}

// taskOwners 是单守护进程内的占用表，零值可用；进程退出时占用随之失效。
type taskOwners struct {
	mu   sync.Mutex
	held map[accountUnit]taskClaim
}

// expire 清理失效占用，判据对照 JetHub 的三条件（调用方需持有 o.mu）：
//  1. 超时：now - touched 超过 5 分钟无刷新；
//  2. 持有者上次请求为 failed/aborted：该单元在他人看来不计入占用，这里直接删掉等同；
//     持有者自己（viewer）的疑似中断条目保留，与 JetHub 的 heldByOthers 口径一致——
//     自己的占用于自己仍是「已占用」，下一次 touch(streaming) 会把它改回正常状态。
//
// 第三条件（持有进程已不存在）不适用，见文件头注释。
func (o *taskOwners) expire(now time.Time, viewer string) {
	if o.held == nil {
		o.held = make(map[accountUnit]taskClaim)
	}
	for key, claim := range o.held {
		if now.Sub(claim.touched) > leaseIdleTimeout {
			delete(o.held, key)
			continue
		}
		if claim.owner != viewer && suspectInterrupted(claim.lastRequest) {
			delete(o.held, key)
		}
	}
}

// release 释放该持有者的占用；provider 非空时只释放该渠道的。
func (o *taskOwners) release(owner, provider string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for key, claim := range o.held {
		if claim.owner == owner && (provider == "" || provider == key.provider) {
			delete(o.held, key)
		}
	}
}

// ReleaseTask 释放该持有者占用过的全部单元。
// 只在中断终态（轮次出错或被取消）调用：对照 JetHub 的 turn/end 处理，「轮次正常完成不释放」，
// 否则多轮会话每轮收尾都把任务的候选重排一次。会话收尾与网关请求收尾共用这一个入口，
// 任务身份即占用持有者；占用登记失败不得影响收尾，故本方法不返回错误。
func (e *Engine) ReleaseTask(owner string) {
	if e == nil || owner == "" {
		return
	}
	e.owners.release(owner, "")
}

// releaseOtherProviders 放掉该持有者在 keepProvider 之外所有渠道的占用。
// 候选切换成功后调用：命中的渠道留下，先前失败候选与预占未用上的占用立刻放掉，不必等 5 分钟超时。
func (o *taskOwners) releaseOtherProviders(owner, keepProvider string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for key, claim := range o.held {
		if claim.owner == owner && key.provider != keepProvider {
			delete(o.held, key)
		}
	}
}

// releaseUnit 按单元释放占用（额度耗尽时用）：不看持有者，谁占的都放。
func (o *taskOwners) releaseUnit(provider, id string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	delete(o.held, accountUnit{provider: provider, id: id})
}

// touch 刷新该持有者全部占用的 touched 与 lastRequest。
// 请求开始与状态翻转（首字、正常结束、失败、中止）都要刷：长流式请求期间不刷新，
// 占用会被其它任务按 5 分钟超时误判失效。调用方需保证 owner 非空。
func (o *taskOwners) touch(owner, state string, now time.Time) {
	if owner == "" {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	for key, claim := range o.held {
		if claim.owner != owner {
			continue
		}
		claim.touched = now
		claim.lastRequest = state
		o.held[key] = claim
	}
}

// dropProvider 删掉该持有者在该渠道的全部登记；调用方需持有 o.mu。
func (o *taskOwners) dropProvider(owner, provider string) {
	for key, claim := range o.held {
		if claim.owner == owner && key.provider == provider {
			delete(o.held, key)
		}
	}
}

// move 把该持有者在该渠道的占用迁到 id 上，替代「先 release 再 pick」的两步组合。
// 目标已被他人有效占用时只放掉自己的旧占用、不抢登记；否则在新单元登记并放掉同渠道其它旧占用。
// 调用方需持有 o.mu。
func (o *taskOwners) move(owner, provider, id string, now time.Time) {
	dest := accountUnit{provider: provider, id: id}
	cur, occupied := o.held[dest]
	if occupied && cur.owner != owner {
		o.dropProvider(owner, provider)
		return
	}
	startedAt := now
	if occupied {
		startedAt = cur.startedAt
	}
	o.held[dest] = taskClaim{owner: owner, startedAt: startedAt, touched: now, lastRequest: leaseRequestStreaming}
	for key, claim := range o.held {
		if key != dest && claim.owner == owner && key.provider == provider {
			delete(o.held, key)
		}
	}
}

// claim 登记占用：该单元无人有效占用或由自己持有时落到 move，同渠道旧占用随之释放。
// 已被他人有效占用时只能共用，既不改登记也不动自己在该渠道的旧占用。
func (o *taskOwners) claim(owner, provider, id string, now time.Time) {
	if owner == "" || provider == "" || id == "" {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.expire(now, owner)
	if cur, ok := o.held[accountUnit{provider: provider, id: id}]; ok && cur.owner != owner {
		return
	}
	o.move(owner, provider, id, now)
}

// ReportLeaseAccount 是「实际用了哪个账号」的统一回报登记点，供不走标准
// ResolveAccount/PickAccount 的选号路径（例如按余额优先选号器）在真实选到账号后回调登记占用。
// ctx 上没有任务身份（普通会话）时直接返回，不读写任何占用记录；
// 位于推理关键路径，绝不报错（占用只是优化，登记失败不得影响推理）。
func (e *Engine) ReportLeaseAccount(ctx context.Context, provider, accountID string) {
	if e == nil {
		return
	}
	owner := ownerFrom(ctx)
	if owner == "" || provider == "" || accountID == "" {
		return
	}
	e.owners.claim(owner, provider, accountID, e.now())
}

// pick 在实际选号时校正预占：自己的占用优先，其次无人占用的账号，全部繁忙时仍允许沿用原排序。
func (o *taskOwners) pick(owner, provider string, ids []string, now time.Time) int {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.expire(now, owner)
	chosen := -1
	for i, id := range ids {
		claim := o.held[accountUnit{provider: provider, id: id}]
		if claim.owner == owner {
			chosen = i
			break
		}
		if chosen < 0 && claim.owner == "" {
			chosen = i
		}
	}
	if chosen < 0 {
		// 该渠道一个可用账号都没有：放掉自己的旧登记，免得占着别人也用不上的单元。
		o.dropProvider(owner, provider)
		return 0
	}
	o.move(owner, provider, ids[chosen], now)
	return chosen
}

// 排序与预占在同一临界区，避免两个同时启动的任务都把唯一空闲账号当成首选。
func (e *Engine) arrangeTasks(ctx context.Context, owner string, candidates []Candidate) {
	accounts, err := e.pool.ListAccounts(ctx, "")
	if err != nil || len(candidates) == 0 {
		return
	}
	o := &e.owners
	o.mu.Lock()
	defer o.mu.Unlock()
	now := e.now()
	o.expire(now, owner)
	own := map[string]bool{}
	for unit, claim := range o.held {
		if claim.owner == owner {
			own[unit.provider] = true
		}
	}
	free := map[string]string{}
	for _, c := range candidates {
		for _, acc := range accounts {
			if acc.Provider != c.Provider || !eligibleAccount(acc) || core.IsModelRateLimited(acc, c.RealID, now.UnixMilli()) {
				continue
			}
			if o.held[accountUnit{acc.Provider, acc.ID}].owner == "" {
				free[candidateKey(c.Provider, c.RealID)] = acc.ID
				break
			}
		}
	}
	// 既没有自己已占的渠道、也没有任一候选有空闲账号时原样返回：
	// 此时排序只是在繁忙段之间重排，没有分流收益。
	if len(free) == 0 && len(own) == 0 {
		return
	}
	rank := func(c Candidate) int {
		if own[c.Provider] {
			return 0
		}
		if free[candidateKey(c.Provider, c.RealID)] != "" {
			return 1
		}
		return 2
	}
	sort.SliceStable(candidates, func(i, j int) bool { return rank(candidates[i]) < rank(candidates[j]) })
	first := candidates[0]
	if rank(first) == 1 {
		id := free[candidateKey(first.Provider, first.RealID)]
		o.held[accountUnit{first.Provider, id}] = taskClaim{
			owner:       owner,
			startedAt:   now,
			touched:     now,
			lastRequest: leaseRequestStreaming,
		}
	}
}
