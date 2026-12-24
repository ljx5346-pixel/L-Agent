// 跨渠道模型归一化：把同一个真实模型在各渠道下的不同 modelId 与展示名收敛成同一个规范键，
// 供聚合通道把多家渠道的目录归并成统一的逻辑模型。
//
// 翻译自 JetHub（MIT License, Copyright (c) 2026 Jet）的 src/canonical-models.ts，
// 只保留本轮 6 家渠道涉及的补丁条目；归并方向是宁可漏合并，不可错合并：
// 漏合并只是同一个模型出现两条，错合并会让请求打到用户没选的那个模型且无任何提示。
package aggregate

import (
	"regexp"
	"strconv"
	"strings"
)

// 归并主通道取值：id 表示按 modelId 归一，name 表示按展示名归一。
const (
	channelID   = "id"
	channelName = "name"
)

// 候选归属来源取值，标明一个候选是按哪条判据归入某个逻辑模型的。
const (
	viaID    = "id"
	viaName  = "name"
	viaPatch = "patch"
	viaUser  = "user"
)

// excludedAliases 是不参与归并的抽象路由别名：它们由上游服务端决定实际模型，
// 归并后只会产出语义为空的单渠道逻辑模型。
var excludedAliases = map[string]struct{}{
	"default-model":  {},
	"fast-model":     {},
	"balanced-model": {},
	"primary-model":  {},
	"deep-model":     {},
	"auto":           {},
}

// primaryChannels 声明各渠道的归并主通道，未列出的渠道一律按 id。
// qwenwork 的 id 是 flash / pro 这类过于通用的短名，走 id 通道可能与别家同名 id 误合并，
// 故按展示名归一。
var primaryChannels = map[string]string{
	"qwenwork": channelName,
}

// canonicalOverrides 是两条通道都算不出正确归属时的显式补丁：provider → realId → 规范键。
// 每条都必须有实测依据，不得凭名字相似猜测。
var canonicalOverrides = map[string]map[string]string{
	// codearts 上无后缀与带日期后缀的 id 并存且都在服务；不登记后缀那条会让它退化成
	// 只有一个候选的孤立逻辑模型，轮换永远选不到它。
	"codearts": {
		"deepseek-v4.1-flash-1017": "deepseek-v4-1-flash",
	},
}

// canonicalNames 是规范键到展示名的登记表（对照 JetHub canonical-models.ts:618-694，
// 仅保留本仓 6 家渠道涉及的已确认键）；未登记的键回退为键本身，不编造名字。
var canonicalNames = map[string]string{
	"deepseek-v4-1-flash":                 "DeepSeek V4.1 Flash",
	"deepseek-v4-flash":                   "DeepSeek V4 Flash",
	"deepseek-v4-flash-0731":              "DeepSeek V4 Flash 0731",
	"deepseek-v4-pro":                     "DeepSeek V4 Pro",
	"deepseek-flash":                      "DeepSeek Flash",
	"deepseek-v4-flash-official":          "DeepSeek V4 Flash Official",
	"glm-5-4":                             "GLM-5.4",
	"glm-5-3":                             "GLM-5.3",
	"glm-5-3-flash":                       "GLM-5.3-Flash",
	"glm-5-2":                             "GLM-5.2",
	"glm-5-1":                             "GLM-5.1",
	"glm-5":                               "GLM-5",
	"glm-5v-turbo":                        "GLM-5V-Turbo",
	"kimi-k3":                             "Kimi-K3",
	"kimi-k3-1":                           "Kimi-K3-1",
	"kimi-k3-1-pro":                       "Kimi-K3.1-Pro",
	"kimi-k3-1-pro-highspeed":             "Kimi-K3.1-Pro-Highspeed",
	"kimi-k2-8-preview":                   "Kimi-K2.8-Preview",
	"kimi-k2-7":                           "Kimi-K2.7",
	"kimi-k2-7-code":                      "Kimi-K2.7-Code",
	"kimi-k2-7-code-highspeed":            "Kimi-K2.7-Code-Highspeed",
	"kimi-k2-6":                           "Kimi-K2.6",
	"kimi-k2-5":                           "Kimi-K2.5",
	"minimax-m3":                          "MiniMax-M3",
	"minimax-m3-1-flash":                  "MiniMax-M3.1-Flash",
	"minimax-m3-1-flash-preview":          "MiniMax-M3.1-Flash-Preview",
	"minimax-m2-7":                        "MiniMax-M2.7",
	"minimax-m2-7-highspeed":              "MiniMax-M2.7-highspeed",
	"qwen4-max":                           "Qwen4-Max",
	"qwen3-8-max":                         "Qwen3.8-Max",
	"qwen3-8-flash":                       "Qwen3.8-Flash",
	"qwen3-7-max":                         "Qwen3.7-Max",
	"qwen3-7-plus":                        "Qwen3.7-Plus",
	"qwen3-7-flash":                       "Qwen3.7-Flash",
	"qwen3-6-plus":                        "Qwen3.6-Plus",
	"qwen-3-8-max":                        "Qwen 3.8 Max",
	"qwen-3-7-plus":                       "Qwen 3.7 Plus",
	"qwen3-5-plus-2026-04-20":             "Qwen3.5-Plus-2026-04-20",
	"gemini-3-8-flash":                    "Gemini 3.8 Flash",
	"gemini-3-5-flash":                    "Gemini 3.5 Flash",
	"hy4-preview":                         "Hy4 Preview",
	"hy3":                                 "Hy3",
	"hy3-x":                               "Hy3 X",
	"sensenova-6-8-flash":                 "SenseNova-6.8-Flash",
	"sensenova-6-8-flash-lite":            "SenseNova-6.8-Flash-Lite",
	"doubao-seed-2-1-pro-260628":          "Doubao Seed 2.1 Pro",
	"doubao-seed-2-1-turbo-260628":        "Doubao Seed 2.1 Turbo",
	"doubao-seed-2-0-code-preview-260215": "Doubao Seed 2.0 Code Preview",
	"mimo-v2-6-pro":                       "MiMo-V2.6-Pro",
	"mimo-v2-6-flash":                     "MiMo-V2.6-Flash",
}

var (
	whitespacePattern = regexp.MustCompile(`\s+`)
	// pricePattern 要求倍率前有间隔号或乘号分隔，否则模型名里的 x 会被当成倍率。
	pricePattern = regexp.MustCompile(`(?i)·\s*[×x]?\s*(\d+(?:\.\d+)?)(?:\s*[→>]\s*[×x]?\s*(\d+(?:\.\d+)?))?\s*$`)
)

// channelOf 返回该渠道的归并主通道；未声明者按 id。
func channelOf(provider string) string {
	if ch, ok := primaryChannels[provider]; ok {
		return ch
	}
	return channelID
}

func isExcludedAlias(value string) bool {
	_, ok := excludedAliases[value]
	return ok
}

// normalizeModelKey 把 modelId 归一成规范键：剥命名空间前缀、剥 :free 后缀、剥 sn- 前缀、
// 点号与空白转连字符、全小写。日期快照与 -official 后缀刻意不剥，保留为不同的键。
func normalizeModelKey(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if i := strings.LastIndex(s, "/"); i >= 0 {
		s = s[i+1:]
	}
	s = strings.TrimSuffix(s, ":free")
	s = strings.TrimPrefix(s, "sn-")
	s = strings.ReplaceAll(s, ".", "-")
	return whitespacePattern.ReplaceAllString(s, "-")
}

// normalizeNameKey 把展示名归一成规范键：先剥掉第一个间隔号之后的倍率与免费标注，再走
// normalizeModelKey。
func normalizeNameKey(name string) string {
	stripped := name
	if i := strings.Index(stripped, "·"); i >= 0 {
		stripped = stripped[:i]
	}
	stripped = strings.ReplaceAll(stripped, "免费", "")
	return normalizeModelKey(stripped)
}

// canonicalKeyFor 计算一个候选条目归属的规范键与归属来源；第二个返回值为 false 表示
// 该条目不归入任何逻辑模型。判定顺序不可调换：排除集 → 用户手工合并 → 显式补丁 → 主通道。
func canonicalKeyFor(provider, realID, realName string, merges map[string]map[string]string) (string, string, bool) {
	idKey := normalizeModelKey(realID)
	if isExcludedAlias(realID) || isExcludedAlias(idKey) {
		return "", "", false
	}

	if byRealID, ok := merges[provider]; ok {
		if target, ok := byRealID[realID]; ok {
			targetKey := normalizeModelKey(target)
			if targetKey != "" && !isExcludedAlias(target) && !isExcludedAlias(targetKey) {
				return targetKey, viaUser, true
			}
		}
	}

	if patch, ok := canonicalOverrides[provider]; ok {
		if key, ok := patch[realID]; ok {
			if isExcludedAlias(key) {
				return "", "", false
			}
			return key, viaPatch, true
		}
		// 上游换个书写形态（大小写、尾空格、:free 后缀）时按归一化后的键兜底命中，
		// 否则会静默退回孤立键。
		for patchID, key := range patch {
			if normalizeModelKey(patchID) == idKey {
				if isExcludedAlias(key) {
					return "", "", false
				}
				return key, viaPatch, true
			}
		}
	}

	nameKey := normalizeNameKey(realName)
	key, via := idKey, viaID
	if channelOf(provider) == channelName && nameKey != "" && nameKey != idKey {
		key, via = nameKey, viaName
	}
	if isExcludedAlias(key) {
		return "", "", false
	}
	return key, via, true
}

// canonicalDisplayName 返回规范键的展示名；未登记的回退为键本身。
func canonicalDisplayName(key string) string {
	if name, ok := canonicalNames[key]; ok {
		return name
	}
	return key
}

// priceFactorFromName 从展示名解析计费倍率；第二个返回值为 false 表示没有倍率标注。
// 带「免费」按 0 计；促销箭头形态取箭头右侧的值，那才是实际计费倍率。
func priceFactorFromName(name string) (float64, bool) {
	if strings.Contains(name, "免费") {
		return 0, true
	}
	m := pricePattern.FindStringSubmatch(strings.TrimSpace(name))
	if m == nil {
		return 0, false
	}
	raw := m[2]
	if raw == "" {
		raw = m[1]
	}
	value, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return 0, false
	}
	return value, true
}
