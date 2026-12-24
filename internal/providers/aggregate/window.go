package aggregate

import (
	"context"
	"strings"
	"time"
)

// 上下文窗口口径常量（对照 JetHub aggregate-adapter.ts:243、264、300）。
//
// 窗口是宿主压缩阈值与占用指示器的依据：声明偏小只会让压缩提前（多花一点 token），
// 声明偏大则会让超长上下文直接发出去被上游拒（整轮失败）。下面两个「兜底」常量的方向
// 刻意相反，对应两种必须区分的状态，不得混用。
const (
	// FallbackContextWindow 是「候选都在、但一个窗口都取不到」时的语义兜底
	// （JetHub AGGREGATE_FALLBACK_CONTEXT_WINDOW）：渠道目录读回来了，却没有一个候选声明窗口。
	// 方向可能偏大 ⇒ 压缩阈值推后 ⇒ 上游报上下文超长，并不保守，故不能当成安全值到处用。
	FallbackContextWindow = 200_000

	// ColdContextWindow 是「目录还没读回来」（冷帧）时的保守声明
	// （JetHub AGGREGATE_COLD_CONTEXT_WINDOW）：取各渠道已声明窗口的下界量级，未知时宁可偏小。
	// 它与 FallbackContextWindow 是两种不同状态——那个是「候选在、但没声明窗口」，
	// 这个是「候选表还没读到」——混用会让排障者无法区分冷帧与渠道不声明窗口。
	ColdContextWindow = 131_072

	// degradedWindowTTL 是退化判决（有候选未声明窗口）的缓存时长，取目录 TTL（默认 60s）的一半：
	// 既不再每轮重算坏候选，又能在上游恢复后最迟 30 秒自动纠正
	// （JetHub AGGREGATE_CONTEXT_WINDOW_DEGRADED_TTL_MS）。
	degradedWindowTTL = 30 * time.Second
)

func (c Candidate) canRoute() bool {
	return c.State == StateAllowed && c.Available && c.expiryAt != ExpiryUnusable
}

// ContextWindow 返回该逻辑模型的上下文窗口声明值：可路由候选里的最大声明窗口。
//
// 口径与 JetHub aggregate-adapter.ts:2876-2890 一致：取最大值，JetHub 明文以取小为错。
// 声明值是给宿主看的（压缩阈值 + 占用指示器），而一次请求实际发往哪个候选在声明时还没定：
// 取最小值意味着「池里有一条 262144 的候选，就把整池按 262144 声明」——用户明明在用 1M 的
// 渠道，压缩却按最小的那条算；取最大值后若某次真的切到了窗口更小的候选，由既有的失败切换
// 兜住（上游报超长 → 换下一个候选重试）。代价是可能白跑一轮，而取小口径的代价是每一次请求
// 都被过早压缩，后者持续存在、前者只在恰好选中小窗口候选时发生。
//
// 续跑时优先沿用仍属于该逻辑模型的上一次落点：落点仍在候选集里才生效（含当前不可路由的
// 候选），且它只抬不降——返回值绝不小于可路由候选的最大值，因此它只在该落点已不参与轮换时
// 才补上它的窗口。
//
// 一个可路由候选的窗口都取不到时返回零，由 Engine 层区分冷帧与兜底。
func (m LogicalModel) ContextWindow(provider, realID string) int {
	widest, previous := 0, 0
	for i := range m.Candidates {
		c := &m.Candidates[i]
		window := c.contextWindow
		if window < 0 {
			window = 0
		}
		if c.Provider == provider && c.RealID == realID {
			previous = window
		}
		if c.canRoute() && window > widest {
			widest = window
		}
	}
	return max(widest, previous)
}

// windowVerdict 按候选集算出窗口判决与退化标记：
//   - 有候选未声明窗口（等价 JetHub capabilityOf 的 resolved=false）即判退化，只记短 TTL；
//   - 一个窗口都取不到时回落 FallbackContextWindow，且这一判决同样算退化：
//     「取不到」多半是渠道瞬时故障造成的，30 秒后必须重算，不能固化成整个目录 TTL 的单向门。
func (m LogicalModel) windowVerdict(previousProvider, previousID string) (window int, degraded bool) {
	for i := range m.Candidates {
		if m.Candidates[i].contextWindow <= 0 {
			degraded = true
			break
		}
	}
	if window = m.ContextWindow(previousProvider, previousID); window > 0 {
		return window, degraded
	}
	return FallbackContextWindow, true
}

// windowCacheEntry 是一个（逻辑模型 + 上一次落点）的窗口判决记忆项；
// degraded 标记退化判决，它的有效期只有 degradedWindowTTL。
type windowCacheEntry struct {
	window   int
	at       time.Time
	degraded bool
}

// catalogEmpty 判断汇总目录是否为空：没有任何渠道贡献出候选（含 auto 在内全是空候选表）。
// 这是冷帧判据，对照 JetHub 的 this.catalog.length === 0（aggregate-adapter.ts:2119-2122）。
//
// 本项目的目录读取在 Snapshot 内同步完成，且读取失败的结果不入缓存，所以冷帧不必再启动
// 一次后台刷新：下一次调用会自行重取目录，等价于 JetHub 的「立刻回保守元数据 + 后台刷新」，
// 又不会在渠道整体不可用时制造无谓的在飞请求。
func catalogEmpty(models []LogicalModel) bool {
	for i := range models {
		if len(models[i].Candidates) > 0 {
			return false
		}
	}
	return true
}

// ContextWindow 只读取路由所用的模型目录，不发起推理，也不为预测路由占用任务配额。
func (e *Engine) ContextWindow(ctx context.Context, model, previousProvider, previousID string) int {
	prefix, id, hasPrefix := strings.Cut(model, "/")
	if hasPrefix && !strings.EqualFold(prefix, RoutePrefix) {
		prov, ok := e.registry.Get(prefix)
		if !ok {
			return 0
		}
		for _, m := range e.providerCatalog(ctx, prov, false).Models {
			if m.ID == id {
				return m.ContextWindow
			}
		}
		return 0
	}
	key := ResolveModelName(model)
	if key == "" {
		return 0
	}
	// 上一次落点参与声明（见 LogicalModel.ContextWindow），故一并入缓存键，
	// 否则续跑与非续跑会共用同一份判决而丢掉落点优先的语义。
	cacheKey := key + "\x00" + previousProvider + "\x00" + previousID
	if window, hit := e.cachedWindow(cacheKey); hit {
		return window
	}
	models, err := e.ListModels(ctx)
	if err != nil {
		return 0
	}
	if catalogEmpty(models) {
		// 冷帧：一个候选都没读回来，立刻回保守声明，不进缓存（目录一旦落地即转热路径）。
		return ColdContextWindow
	}
	for i := range models {
		if models[i].ID != key {
			continue
		}
		window, degraded := models[i].windowVerdict(previousProvider, previousID)
		e.rememberWindow(cacheKey, window, degraded)
		return window
	}
	return 0
}

// cachedWindow 只读窗口判决缓存，未命中或已过期返回 false（过期项顺势清掉）。
//
// 两种判决的有效期不同（对照 JetHub cachedContextWindowOf 与 contextWindowFor 的 TTL 分支）：
//   - 完整判决（全部候选都声明了窗口）跟目录 TTL 走，它由目录落地清缓存兜住；
//   - 退化判决只活 degradedWindowTTL。JetHub 原实现是「只有每个候选都解析成功才记忆化」，
//     那条判据的动机是对的（不能把瞬时故障固化成 60 秒的单向门），但手段过强：候选池里只要
//     有一个持续故障的渠道，判决就永不进缓存，每一轮请求、每一次目录构建都要把全部候选重算
//     一遍。改成「退化判决也记忆化，但只记 30 秒」两头都占住。
func (e *Engine) cachedWindow(key string) (int, bool) {
	now := e.now()
	e.mu.Lock()
	defer e.mu.Unlock()
	entry, ok := e.windowCache[key]
	if !ok {
		return 0, false
	}
	ttl := e.catalogTTL
	if entry.degraded {
		ttl = degradedWindowTTL
	}
	if now.Sub(entry.at) >= ttl {
		delete(e.windowCache, key)
		return 0, false
	}
	return entry.window, true
}

// rememberWindow 记下一次窗口判决。
func (e *Engine) rememberWindow(key string, window int, degraded bool) {
	now := e.now()
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.windowCache == nil {
		e.windowCache = make(map[string]windowCacheEntry)
	}
	e.windowCache[key] = windowCacheEntry{window: window, at: now, degraded: degraded}
}
