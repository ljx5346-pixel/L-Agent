// 翻译自 JetHub 的 reasoning-ladder.ts（MIT License, Copyright (c) 2026 Jet）。
package aggregate

// reasoningEffortRank 登记已知档位名的强度序。
var reasoningEffortRank = map[string]int{
	"off":        0,
	"none":       0,
	"minimal":    1,
	"light":      2,
	"low":        3,
	"medium":     4,
	"high":       5,
	"on":         5,
	"extra_high": 6,
	"xhigh":      7,
	"max":        8,
	"ultra":      9,
}

// ReasoningRankOf 返回档位强度；未登记返回 false。
func ReasoningRankOf(effort string) (int, bool) {
	rank, ok := reasoningEffortRank[effort]
	return rank, ok
}

// TranslateReasoningEffort 把请求档位翻译成模型声明过的 id。
func TranslateReasoningEffort(requested string, declared []string) (outcome string, applied string) {
	for _, id := range declared {
		if id == requested {
			return "exact", requested
		}
	}
	rank, ok := ReasoningRankOf(requested)
	if !ok {
		return "unknown", ""
	}
	wantOff := rank == 0
	best := ""
	bestDistance := 0
	bestRank := 0
	for _, candidate := range declared {
		candidateRank, ok := ReasoningRankOf(candidate)
		if !ok {
			continue
		}
		if (candidateRank == 0) != wantOff {
			continue
		}
		distance := candidateRank - rank
		if distance < 0 {
			distance = -distance
		}
		if best == "" || distance < bestDistance || (distance == bestDistance && candidateRank > bestRank) {
			best = candidate
			bestDistance = distance
			bestRank = candidateRank
		}
	}
	if best == "" {
		return "unexpressible", ""
	}
	return "mapped", best
}
