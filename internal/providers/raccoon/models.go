// Raccoon 模型目录与图片能力判定。
//
// 翻译自 JetHub（MIT License, Copyright (c) 2026 Jet）的 src/raccoon-auth.ts
// （`normalizeRemoteModel` / `parseRaccoonModelCatalog`）与 src/raccoon-product.ts
// （`raccoonDisplayName` / `raccoonSupportsImage` / `RACCOON_TEXT_ONLY_MODELS`）。
//
// # 倍率必须拼进展示名
//
//	GET /api/web/llm/v2/model_catalog
//	→ [{"name":"sn-glm-5-3","description":"GLM-5-3","visible":true,
//	    "billing_multiplier":0.75,"billing_effective_multiplier":0.75,
//	    "params":{"context_window":1000000,"max_tokens":100000}}]
//
// ⚠️ **1 倍也要显示**（真实缺陷，用户报障「为什么 Kimi-K3 没有倍率，ide 是 1 倍，
// 1 倍也要显示」）：早期按「1 倍是默认、显示属噪声」省略后缀，后果是用户**无法区分**
// 「它本来就是 1 倍」与「我们没取到倍率」。两者在列表里看起来一模一样。
// 而 `NaN` / 负数仍然不加后缀 —— 那才是真正「取不到」的情形，两条不能合并成一条。
//
// ⚠️ **不含 `Raccoon-Auto`**：它是客户端 i18n 条目渲染的「自动选模」入口，
// 不在 `model_catalog` 里 —— 直接发给 `chat/completions` 会 404。
//
// # 图片能力：默认支持，只禁实测确认的纯文本模型
//
// 远端**从未下发**任何模态字段（穷举 9 个条目的键并集：顶层 14 个键、`params` 只有
// `context_window` 与 `max_tokens`；用模态类正则扫描**命中 0 个**）。唯一的信号
// `tags.vision` 是客户端「自动选模」的偏好标签，不是服务端能力契约 —— 用它判定已
// 两次漏判（`sn-deepseek-v4-1-flash` 的 tags 不含 vision，但实测 5/5 读对随机数字）。
//
// 故判据翻转为「**默认 image**」：真正的纯文本模型登记到黑名单里显式禁掉。
// ⚠️ 代价：若远端上线一个真正的纯文本模型而没及时登记，宿主会放行图片、上游则可能
// **静默忽略**（不是报错）⇒ 模型凭文字幻觉作答。黑名单是唯一刹车，新增条目必须先
// 实测「带图被明确拒绝」，而不是「200 但答非所问」。
package raccoon

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"sort"
	"strings"

	"github.com/ljx5346-pixel/L-Agent/internal/providers/core"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// modelMeta 是解析后的远端模型元数据。
type modelMeta struct {
	ID            string
	Name          string
	ContextWindow int
	MaxTokens     int
	SupportsImage bool
}

// fallbackModelSpec 是内置兜底目录的一条模型定义。
//
// `Name` 是**已规范化**的展示名（含倍率，` · ` 分隔；免费显示「免费」），与远端路径
// 的输出形态必须一致 —— 否则远端/回退两条路径会显示不同名字。
type fallbackModelSpec struct {
	ID            string
	Name          string
	ContextWindow int
	MaxTokens     int
	SupportsImage bool
}

// fallbackModels 是远端目录不可用时的兜底表（实测快照，顺序照抄远端返回顺序）。
//
// ⚠️ `MaxTokens` 不是远端原值：远端目录对部分模型发的是 100000，而上游网关对
// `max_tokens` **硬校验 1..65536**（命中即整轮 400，且该 model group 没有 fallback），
// 故这里统一写上游能接受的上限。
//
// ⚠️ **只写基线倍率、不写折后价**：活动价是时间窗口内的事实，固化进编译期兜底表
// 会在活动结束后继续显示一个不存在的折扣（静态兜底表必然腐坏的经典形态）。
var fallbackModels = []fallbackModelSpec{
	{
		ID:            "sn-sensenova-6-8-flash",
		Name:          "SenseNova-6.8-Flash · 免费",
		ContextWindow: 256_000,
		MaxTokens:     63_999,
		SupportsImage: true,
	},
	{
		ID:            "sn-sensenova-6-8-flash-lite",
		Name:          "SenseNova-6.8-Flash-Lite · 免费",
		ContextWindow: 256_000,
		MaxTokens:     63_999,
		SupportsImage: true,
	},
	{
		ID:            "sn-qwen4-max",
		Name:          "Qwen4-Max · x0.75",
		ContextWindow: 1_000_000,
		MaxTokens:     65_536,
		SupportsImage: true,
	},
	{
		ID:            "sn-glm-5-3",
		Name:          "GLM-5-3 · x0.75",
		ContextWindow: 1_000_000,
		MaxTokens:     65_536,
		SupportsImage: true,
	},
	{
		ID:            "sn-kimi-k3-1-pro",
		Name:          "Kimi-K3.1-Pro · x1",
		ContextWindow: 1_000_000,
		MaxTokens:     65_536,
		SupportsImage: true,
	},
	{
		ID:            "sn-glm-5-3-flash",
		Name:          "GLM-5-3-Flash · x0.2",
		ContextWindow: 1_000_000,
		MaxTokens:     65_536,
		SupportsImage: true,
	},
	{
		ID:            "sn-deepseek-v4-1-flash-1017",
		Name:          "DeepSeek-V4.1-Flash-1017 · x0.25",
		ContextWindow: 1_000_000,
		MaxTokens:     65_536,
		SupportsImage: true,
	},
}

// textOnlyModels 是**实测确认不能读图**的模型（基础 id）—— 图片能力「默认支持」
// 策略的唯一刹车。当前目录里没有实测确认的纯文本模型，故为空集。
//
// 新增条目必须先有带图实测证据：判据是「带图请求被**明确拒绝**（4xx / 明确错误码）」，
// 而不是「200 但答非所问」。
var textOnlyModels = map[string]struct{}{}

// modelVersionSuffix 匹配同族模型的版本后缀（如 `sn-deepseek-v4-1-flash-1017` 的 `-1017`）。
//
// ⚠️ 只在查纯文本集合时剥离，**不用于展示名/请求 id**：请求必须用远端下发的完整 id
// （剥了会 404），展示名也要保留版本号让用户能区分。
var modelVersionSuffix = regexp.MustCompile(`-\d{4}$`)

// supportsImageWith 是图片能力判定的**纯函数内核**（入参化，便于构造「纯文本被禁」的用例）。
//
// 内核对集合入参化而不是闭包读常量：生产路径里集合是空集，直接闭包会让「纯文本模型
// 被禁」那条分支永远测不到（只能测到恒 true）。
func supportsImageWith(textOnly map[string]struct{}, modelID string) bool {
	if _, banned := textOnly[modelID]; banned {
		return false
	}
	// 同族滚版本：纯文本模型同样会滚版本，必须按基础 id 命中，否则新版会漏禁。
	baseID := modelVersionSuffix.ReplaceAllString(modelID, "")
	if baseID != modelID {
		if _, banned := textOnly[baseID]; banned {
			return false
		}
	}
	return true
}

// supportsImage 判断远端模型 id 是否支持图片输入（默认支持）。
func supportsImage(modelID string) bool {
	return supportsImageWith(textOnlyModels, modelID)
}

// models.go 里的展示名生成器用 displayModelName 命名，避免与渠道展示名常量
// `displayName`（在 raccoon.go 里声明）重名。

// displayModelName 生成最终展示名。
//
// 三条展示规则：
//   - 生效价为 **0** → 显示「免费」（不是 `x0`）；
//   - 生效价**严格小于**原价 → 显示 `x原价→x折后价`（箭头比「（促销 …）」短，适合窄菜单）；
//   - 其余（**含 1 倍**） → 显示 `x生效价`。
//
// `effective` 为非有限数 / 负数时不追加后缀（那才是真正的「取不到倍率」）。
func displayModelName(id, description string, effective, base float64, hasEffective bool) string {
	name := strings.TrimSpace(description)
	if name == "" {
		name = id
	}
	if !hasEffective {
		return name
	}
	if effective < 0 {
		return name
	}
	if effective == 0 {
		return name + " · 免费"
	}
	if base > 0 && base > effective {
		return name + " · x" + formatFloat(base) + "→x" + formatFloat(effective)
	}
	return name + " · x" + formatFloat(effective)
}

// listModels 拉取远端目录，失败时回落到内置表。
//
// 返回空目录会让整个渠道从模型选择器里消失，比展示一份可能陈旧的内置表糟糕得多，
// 故任何失败都回退。
func (p *Provider) listModels(
	ctx context.Context,
	acc store.ProviderAccount,
	cred core.Credential,
) ([]core.ModelInfo, error) {
	decoded, err := core.UnmarshalCredential[credential](cred)
	if err != nil {
		return nil, core.NewAuthExpiredError(providerID, acc.ID, "",
			"本地凭据无法解析，请在渠道中心重新登录该账号", err)
	}
	cached, cacheErr := p.catalog.Get(ctx, providerID, acc.ID, false,
		func(loadCtx context.Context) ([]core.ModelInfo, error) {
			return p.fetchRemoteCatalog(loadCtx, decoded)
		})
	if cacheErr == nil && len(cached) > 0 {
		return cached, nil
	}
	return fallbackCatalog(), nil
}

// fetchRemoteCatalog 拉取并解析远端模型目录。
func (p *Provider) fetchRemoteCatalog(
	ctx context.Context,
	cred credential,
) ([]core.ModelInfo, error) {
	p.ensureSessionConfirmed(ctx, cred)
	status, raw, err := p.doJSON(ctx, http.MethodGet,
		buildEndpoint(llmPrefix, modelCatalogPath), nil, headers(cred, false))
	if err != nil {
		return nil, err
	}
	if status == 401 || status == 403 {
		return nil, core.NewAuthExpiredError(providerID, "", "",
			"模型目录请求被拒绝，请在渠道中心重新登录该账号", nil)
	}
	if !isSuccessStatus(status) {
		env := parseEnvelope(json.RawMessage(raw), status)
		return nil, core.NewTransientNetworkError(providerID, status, false,
			"模型目录请求失败（HTTP "+itoa(status)+"）", nilOrError(env.errorText("")))
	}

	entries := parseCatalog(json.RawMessage(raw))
	if len(entries) == 0 {
		return nil, core.NewTransientNetworkError(providerID, status, false,
			"模型目录为空或形状不符，已回退内置目录", nil)
	}
	p.markModels(entries)

	out := make([]core.ModelInfo, 0, len(entries))
	for _, entry := range entries {
		efforts, defEffort := reasoningInfo()
		out = append(out, core.ModelInfo{
			ID:                     entry.ID,
			DisplayName:            entry.Name,
			Provider:               providerID,
			InputModalities:        modalitiesFor(entry.SupportsImage),
			ContextWindow:          entry.ContextWindow,
			MaxOutputTokens:        clampMaxTokens(entry.MaxTokens),
			SupportsTools:          true,
			SupportsReasoning:      true,
			ReasoningEfforts:       efforts,
			DefaultReasoningEffort: defEffort,
			Free:                   strings.Contains(entry.Name, "免费"),
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// parseCatalog 解析模型目录响应。
//
// 远端真实结构（对齐 JetHub `parseRaccoonModelCatalog`）：
//
//	{"code": 0, "data": {"categories": [{"type": "chat", "models": [...]}]}}
//
// 同时向后兼容裸数组或 `{data: [...]}` 形态。
// `visible: false` 的条目（客户端内部模型）一律过滤：它们不是给用户选的。
func parseCatalog(raw json.RawMessage) []modelMeta {
	items := readRawArray(json.RawMessage(raw))
	if items == nil {
		root := asObject(raw)
		if root != nil {
			if _, hasCode := root["code"]; hasCode && readInt(root, "code") != 0 {
				return nil
			}
			if dataObj := asObject(readRaw(root, "data")); dataObj != nil {
				if categories, ok := readArray(dataObj, "categories"); ok {
					for _, catRaw := range categories {
						catObj := asObject(catRaw)
						if catObj != nil && readString(catObj, "type") == "chat" {
							if models, ok := readArray(catObj, "models"); ok {
								items = models
								break
							}
						}
					}
				}
			}
			if items == nil {
				items, _ = readArray(root, "data")
			}
		}
	}
	if items == nil {
		return nil
	}

	out := make([]modelMeta, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	for _, item := range items {
		entry := asObject(item)
		if entry == nil {
			continue
		}
		id := strings.TrimSpace(readString(entry, "name"))
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		// `visible` 缺省视为可见（保守：不因字段缺失而隐藏模型）。
		if flag := readBool(entry, "visible"); flag != nil && !*flag {
			continue
		}
		seen[id] = struct{}{}

		params := asObject(readRaw(entry, "params"))
		effective, hasEffective := readOptionalFloat(entry, "billing_effective_multiplier")
		base, _ := readOptionalFloat(entry, "billing_multiplier")
		contextWindow := 0
		if params != nil {
			contextWindow = int(readInt(params, "context_window"))
		}
		if contextWindow <= 0 {
			contextWindow = int(readInt(entry, "context_window"))
		}
		if contextWindow <= 0 {
			contextWindow = fallbackContextWindow
		}
		maxTokens := 0
		if params != nil {
			maxTokens = int(readInt(params, "max_tokens"))
		}
		out = append(out, modelMeta{
			ID:            id,
			Name:          displayModelName(id, readString(entry, "description"), effective, base, hasEffective),
			ContextWindow: contextWindow,
			MaxTokens:     maxTokens,
			// ⚠️ **不看 tags**：它是客户端「自动选模」的偏好标签，不是服务端能力契约。
			SupportsImage: supportsImage(id),
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// fallbackCatalog 用内置兜底表构造模型列表。
func fallbackCatalog() []core.ModelInfo {
	out := make([]core.ModelInfo, 0, len(fallbackModels))
	for _, spec := range fallbackModels {
		efforts, defEffort := reasoningInfo()
		out = append(out, core.ModelInfo{
			ID:                     spec.ID,
			DisplayName:            spec.Name,
			Provider:               providerID,
			InputModalities:        modalitiesFor(spec.SupportsImage),
			ContextWindow:          spec.ContextWindow,
			MaxOutputTokens:        clampMaxTokens(spec.MaxTokens),
			SupportsTools:          true,
			SupportsReasoning:      true,
			ReasoningEfforts:       efforts,
			DefaultReasoningEffort: defEffort,
			Free:                   strings.Contains(spec.Name, "免费"),
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// modalitiesFor 把图片能力布尔值转成宿主认识的模态列表。
//
// 宿主按适配器播报的 `InputModalities` 决定要不要把图片投影成文本占位符，声明支持
// 就必须真支持（否则是静默丢图）。
func modalitiesFor(supportsImage bool) []string {
	if supportsImage {
		return []string{"text", "image"}
	}
	return []string{"text"}
}

// clampMaxTokens 把声明或请求里的输出上限收敛到上游硬校验范围（1..65536）。
//
// ⚠️ 必须**钳制**而不只兜底：远端目录对部分模型声明 100000，而宿主每轮都会把这个
// 声明值**回传**进请求，所以只夹请求体的话第二轮及以后照样会带上 100000。
func clampMaxTokens(requested int) int {
	if requested <= 0 || requested > maxOutputTokens {
		return maxOutputTokens
	}
	return requested
}

// readRawArray 取顶层数组；不是数组时返回 nil。
func readRawArray(raw json.RawMessage) []json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	var out []json.RawMessage
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil
	}
	return out
}

// readOptionalFloat 读浮点字段并返回「是否真的读到了」。
//
// 与 `readFloat` 分开：这里要区分「倍率是 0」与「字段缺失」（前者是免费、后者是
// 取不到），合并成一个返回 0 的函数会让免费模型被误判成「没取到倍率」。
func readOptionalFloat(source map[string]json.RawMessage, key string) (float64, bool) {
	if source == nil {
		return 0, false
	}
	if _, ok := source[key]; !ok {
		return 0, false
	}
	return readFloat(source, key), true
}

// nilOrError 把空文本转成 nil error（避免构造出「错误信息为空」的错误）。
func nilOrError(text string) error {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	return &textError{text: text}
}

// textError 是一个只携带文本的错误。
type textError struct{ text string }

// Error 实现 error 接口。
func (e *textError) Error() string { return e.text }
