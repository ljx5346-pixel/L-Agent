// 聚合通道的 auto 虚拟模型：在所有已启用聚合模型的候选并集里，
// 按当前临期额度与倍率自动选出最佳路由。
//
// 翻译/借鉴自 JetHub（MIT License, Copyright (c) 2026 Jet）的 aggregate-adapter.ts
// 与 aggregate-core.ts 的 auto 候选池语义。
package aggregate

// AutoModelID 是跨渠道自动选路的虚拟模型键，对外暴露为 aggregate/auto。
const AutoModelID = "auto"

// AutoModelName 是 auto 虚拟模型的展示名。
const AutoModelName = "Auto（聚合 · 跨渠道）"

// IsAutoModel 判断模型键是否为 auto 虚拟模型。
func IsAutoModel(key string) bool {
	return key == AutoModelID
}

// buildAutoModel 由全部逻辑模型的候选并集构造 auto 虚拟模型。
// 对照 JetHub aggregate-adapter.ts:2426-2438、2499-2527：
// 只纳入三态门控为 allowed 且当前可用的候选，按 NUL 候选键（provider\x00realId）去重；
// 同一渠道的多个模型共用该渠道的折算值（按 provider 去重取一次），不再各自沿用
// 每 (渠道, 模型) 的 expiryAt；随后交由 sortCandidates 剔除不可用候选并按临期序稳定排序
// （auto 不参与手工顺序表）。
func buildAutoModel(models []LogicalModel, expiryOf func(provider string) int64) LogicalModel {
	seen := make(map[string]struct{}, 16)
	seenExpiry := make(map[string]int64, 8)
	candidates := make([]Candidate, 0, 16)
	for _, m := range models {
		if IsAutoModel(m.ID) {
			continue
		}
		for _, c := range m.Candidates {
			if c.State != StateAllowed || !c.Available {
				continue
			}
			key := candidateKey(c.Provider, c.RealID)
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			exp, ok := seenExpiry[c.Provider]
			if !ok {
				if expiryOf != nil {
					exp = expiryOf(c.Provider)
				} else {
					exp = c.expiryAt
				}
				seenExpiry[c.Provider] = exp
			}
			c.expiryAt = exp
			candidates = append(candidates, c)
		}
	}
	candidates = sortCandidates(AutoModelID, candidates, settingsTables{orderMode: OrderModeExpiry})
	return LogicalModel{
		ID:         AutoModelID,
		Name:       AutoModelName,
		Blocker:    blockerOf(candidates),
		Candidates: candidates,
	}
}
