// Trae 模型目录：多通道批量拉取、合并规则与兜底表。
//
// 翻译自 JetHub（MIT License, Copyright (c) 2026 Jet）的 src/trae.ts
// （`parseTraeBatchModelList` / `parseTraeConfigEntry` / `readReasoningEffortConfig`
// / `readConsumptionRate`）与 src/trae-product.ts 的兜底表。
//
// # 端点与形状
//
//	POST {agentHost}/api/ide/v1/batch_get_detail_param
//	body {"functions": [22 个通道], "show_custom_model": true, …}
//	响应 {"function_configs": [{"function": "solo_agent", "config_info_list": [...]}, …]}
//
// 每个通道**各自一套**模型目录，且「模型只在列出它的通道里可调用」。故合并同一
// `config_name` 在多通道出现时必须遵守三条规则（顺序不可变）：
//
//  1. **空档位不得覆盖有档位**：上游把空 `reasoning_effort_config` 的条目排在最后，
//     无脑「后覆盖前」会让信息更全的条目被覆盖成更空的条目（实测 13 个模型因此
//     丢掉思考档位，UI 全显示「未提供推理等级」）。
//  2. 两侧都有档位时按通道优先级取更靠前者（档位必须与 `function` **同源**：
//     发档位的通道必须正是声明支持它的通道，否则上游按 `support_thinking:false` 处理）。
//  3. 其余情形保持「后覆盖前」，避免造成与本次修复无关的通道迁移。
//
// # 四条硬性过滤（对 batch 端点全功能配置表而言缺一不可）
//
//   - `function` 不在可调用通道白名单内 → 整组丢弃（Issue IKJOZ7：22 个 function 里
//     有一半在本插件的推理端点下不可调用，用户选中必然失败，而报错文案指向**模型**）
//   - `usage != chat_completion` → 丢弃（summary / fast_apply / multimodal 等非对话用途）
//   - `config_switch == false` → 丢弃（上游已停用）
//   - `is_invisible_to_user == true` → 丢弃（官方 picker 不展示的内部条目）
package trae

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/ljx5346-pixel/L-Agent/internal/providers/core"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// fallbackModelSpec 是内置兜底目录的一条模型定义。
type fallbackModelSpec struct {
	ID            string
	Name          string
	ContextWindow int
}

// fallbackModels 是远端目录不可用时的兜底表（JetHub staticModels 快照，顺序照抄）。
//
// 数值是**估值**：主流模型窗口 200K、输出上限 32000 均已由远端实测确认，故本表
// 只在该数值上兜底；远端可用时完全采信远端。内部/隐藏条目（子代理、标题生成、
// 摘要）不列入：它们出现在对话目录里只会让用户选中一个注定失败的模型。
var fallbackModels = []fallbackModelSpec{
	{ID: "DeepSeek-V4-Flash-Official", Name: "DeepSeek V4 Flash Official", ContextWindow: 200_000},
	{ID: "Doubao-Seed-2.1-Pro", Name: "Doubao Seed 2.1 Pro", ContextWindow: 200_000},
	{ID: "seed-code-pro-0430", Name: "Seed Code Pro 0430", ContextWindow: 200_000},
	{ID: "Doubao-Seed-2.1-Turbo", Name: "Doubao Seed 2.1 Turbo", ContextWindow: 200_000},
	{ID: "Doubao-Seed-2.0-Code", Name: "Doubao Seed 2.0 Code", ContextWindow: 200_000},
	{ID: "glm-5.2", Name: "GLM-5.2", ContextWindow: 200_000},
	{ID: "glm-5", Name: "GLM-5", ContextWindow: 200_000},
	{ID: "glm-5.1", Name: "GLM-5.1", ContextWindow: 200_000},
	{ID: "glm-5.3", Name: "GLM-5.3", ContextWindow: 200_000},
	{ID: "glm-5-turbo", Name: "GLM-5 Turbo", ContextWindow: 200_000},
	{ID: "DeepSeek-V4-Pro", Name: "DeepSeek V4 Pro", ContextWindow: 200_000},
	{ID: "DeepSeek-V4-Flash", Name: "DeepSeek V4 Flash", ContextWindow: 200_000},
	{ID: "deepseek-v4.1-flash", Name: "DeepSeek V4.1 Flash", ContextWindow: 200_000},
	{ID: "kimi-k3", Name: "Kimi K3", ContextWindow: 200_000},
	{ID: "kimi-k2.7-code", Name: "Kimi K2.7 Code", ContextWindow: 200_000},
	{ID: "kimi-k2.6", Name: "Kimi K2.6", ContextWindow: 200_000},
	{ID: "minimax-m3", Name: "MiniMax M3", ContextWindow: 200_000},
	{ID: "qwen-3.7-plus", Name: "Qwen 3.7 Plus", ContextWindow: 200_000},
	{ID: "qwen-3.5", Name: "Qwen 3.5", ContextWindow: 200_000},
	{ID: "qwen3.8-max", Name: "Qwen3.8-Max", ContextWindow: 200_000},
	{ID: "sagitta", Name: "Sagitta", ContextWindow: 200_000},
	{ID: "aquila", Name: "Aquila", ContextWindow: 200_000},
}

// maxContextTokens 是 Max 模式（1M 窗口）的声明值，仅在远端未声明 `max` 档时兜底。
const maxContextTokens = 1_000_000

// traeEffortRank 与 aggregate/efforts.go 的 reasoningEffortRank 对齐（仅用于挑兜底默认档）。
var traeEffortRank = map[string]int{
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

// remoteModel 是解析后的远端模型条目（已合并通道与全部标志）。
type remoteModel struct {
	ID       string
	Name     string
	Channel  string
	MaxMode  bool
	Modal    bool
	Custom   bool
	Context  int
	MaxCtx   int
	MaxOut   int
	MaxOutMx int
	Options  []string
	Default  string
	Thinking bool
	Rate     float64
	HasRate  bool
}

// listModels 拉取多通道远端目录，失败时回落到内置表。
//
// 返回空目录会让整个渠道从模型选择器里消失，比展示一份可能陈旧的内置表糟糕得多，
// 故任何失败都回退。
func (p *Provider) listModels(
	ctx context.Context,
	acc store.ProviderAccount,
	cred core.Credential,
) ([]core.ModelInfo, error) {
	decoded, err := core.UnmarshalCredential[traeCredential](cred)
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

// fetchRemoteCatalog 拉取并解析远端目录。
//
// 成功时同时刷新「模型 → 通道 / Max 标记」映射：发送时要用它决定该模型走哪个通道，
// 以及是否注入 Max 三件套。失败不覆盖旧映射（宁可陈旧也不清空）。
func (p *Provider) fetchRemoteCatalog(
	ctx context.Context,
	cred traeCredential,
) ([]core.ModelInfo, error) {
	payload, err := json.Marshal(map[string]any{
		"functions":                 directoryFunctions,
		"agent_type":                "",
		"current_config_info":       map[string]any{"config_name": "", "is_custom_model": false},
		"mode_type":                 0,
		"access_type":               0,
		"ab_force_vids":             "",
		"ab_autotest_advanced_mode": 0,
		"show_custom_model":         true,
	})
	if err != nil {
		return nil, core.NewTransientNetworkError(providerID, 0, false, "编码模型目录请求失败", err)
	}
	status, raw, err := p.doJSON(ctx, http.MethodPost,
		joinURL(agentHost, batchModelsPath), payload, soloHeaders(cred, false))
	if err != nil {
		return nil, err
	}
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return nil, core.NewAuthExpiredError(providerID, "", "",
			"模型目录请求被拒绝，请在渠道中心重新登录该账号", nil)
	case status == http.StatusTooManyRequests:
		return nil, core.NewRateLimitError(providerID, "", 0, 0,
			"模型目录请求触发限流，请稍后重试", nil)
	case !isSuccessStatus(status):
		return nil, core.NewTransientNetworkError(providerID, status, false,
			"模型目录请求失败（HTTP "+strconv.Itoa(status)+"）",
			errors.New(truncateText(raw, 200)))
	}

	entries := parseBatchModelList(raw)
	if len(entries) == 0 {
		return nil, core.NewTransientNetworkError(providerID, status, false,
			"模型目录响应为空或形状不符，已回退内置目录", nil)
	}
	p.markModels(entries)

	out := make([]core.ModelInfo, 0, len(entries))
	for _, entry := range entries {
		efforts, defaultEffort := reasoningFor(entry)
		info := core.ModelInfo{
			ID:                     entry.ID,
			DisplayName:            p.displayNameFor(entry),
			Provider:               providerID,
			ContextWindow:          p.contextWindowFor(entry),
			MaxOutputTokens:        p.maxOutputTokensFor(entry),
			SupportsTools:          true,
			SupportsReasoning:      len(efforts) > 0,
			ReasoningEfforts:       efforts,
			DefaultReasoningEffort: defaultEffort,
			Free:                   entry.HasRate && entry.Rate == 0,
		}
		// 图片能力逐模型判定：`multimodal` 是上游权威准入判据（实测
		// `multimodal:false` 的模型收到图后答「无法确定」，与不带图一致）。
		if entry.Modal {
			info.InputModalities = []string{"text", "image"}
		} else {
			info.InputModalities = []string{"text"}
		}
		out = append(out, info)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// displayNameFor 返回带消耗倍率后缀的展示名（与仓内其它渠道口径一致）。
//
// `rate: 0` 是合法值（免费），必须显示「免费」而不是省略 —— 省略会让用户无法区分
// 「它本来就免费」与「我们没取到倍率」。
func (p *Provider) displayNameFor(entry remoteModel) string {
	name := entry.Name
	if name == "" {
		name = entry.ID
	}
	if !entry.HasRate {
		return name
	}
	if entry.Rate == 0 {
		return name + " · 免费"
	}
	return name + " · x" + trimFloat(entry.Rate)
}

// trimFloat 把浮点倍率格式化成最短可读形式（`0.08`、`1`）。
func trimFloat(value float64) string {
	return strconv.FormatFloat(value, 'f', -1, 64)
}

// contextWindowFor 返回模型声明的上下文窗口：Max 生效时用 1M 档，否则用 dev 档。
//
// 两者**绝不能混用**：未开 Max 却声明 1M 会让宿主把超长上下文直接发出去，而上游
// 按 200K 校验后拒绝。
func (p *Provider) contextWindowFor(entry remoteModel) int {
	if p.maxModeFor(entry.ID) {
		if entry.MaxCtx > 0 {
			return entry.MaxCtx
		}
		return maxContextTokens
	}
	if entry.Context > 0 {
		return entry.Context
	}
	return fallbackContextWindow
}

// maxOutputTokensFor 返回模型的输出上限：远端优先 → 产品级兜底。
func (p *Provider) maxOutputTokensFor(entry remoteModel) int {
	if p.maxModeFor(entry.ID) && entry.MaxOutMx > 0 {
		return clampMaxTokens(entry.MaxOutMx)
	}
	if entry.MaxOut > 0 {
		return clampMaxTokens(entry.MaxOut)
	}
	return fallbackMaxOutputTokens
}

// clampMaxTokens 把调用方或远端声明的输出上限收敛到本家安全线。
//
// 必须**钳制**而不只兜底：请求里的 `MaxTokens` 可能来自其它渠道（宿主只校验是正数、
// 无上限校验），原样透传会被上游以 4xx 拒绝。
func clampMaxTokens(requested int) int {
	if requested <= 0 || requested > maxOutputTokens {
		return maxOutputTokens
	}
	return requested
}

// parseBatchModelList 解析 batch_get_detail_param 响应并按三条规则合并多通道目录。
func parseBatchModelList(raw json.RawMessage) []remoteModel {
	root := parseRawObject(raw)
	groups := readRawArray(root, "function_configs")
	if groups == nil {
		groups = readRawArray(root, "FunctionConfigs")
	}
	if groups == nil {
		return nil
	}

	rankOf := func(channel string) int {
		for index, name := range channels {
			if name == channel {
				return index
			}
		}
		return -1
	}

	byID := make(map[string]remoteModel, len(groups))
	chosenRank := make(map[string]int, len(groups))
	for _, group := range groups {
		groupObj := asObject(group)
		if groupObj == nil {
			continue
		}
		channel := firstNonEmpty(readString(groupObj, "function"), readString(groupObj, "Function"))
		// 白名单准入：未声明通道、以及不在白名单内的通道**整组跳过**。后者的
		// 模型发出去必然被上游拒（报错文案指向模型，极易误判成「模型坏了」）。
		rank := rankOf(channel)
		if channel == "" || rank < 0 {
			continue
		}
		items := readRawArray(groupObj, "config_info_list")
		if items == nil {
			items = readRawArray(groupObj, "ConfigInfoList")
		}
		for _, item := range items {
			entryObj := asObject(item)
			if entryObj == nil {
				continue
			}
			entry, ok := parseConfigEntry(entryObj, channel)
			if !ok {
				continue
			}
			incumbent, exists := byID[entry.ID]
			if !exists {
				byID[entry.ID] = entry
				chosenRank[entry.ID] = rank
				continue
			}
			incumbentHasEffort := declaresReasoning(incumbent)
			candidateHasEffort := declaresReasoning(entry)
			// 规则 1：空档位不得覆盖有档位。
			if incumbentHasEffort && !candidateHasEffort {
				continue
			}
			// 规则 2：两侧都有档位时取通道优先级更靠前者（档位与通道必须同源）。
			if incumbentHasEffort && candidateHasEffort && rank >= chosenRank[entry.ID] {
				continue
			}
			// 规则 3：其余情形保持「后覆盖前」。
			byID[entry.ID] = entry
			chosenRank[entry.ID] = rank
		}
	}

	out := make([]remoteModel, 0, len(byID))
	for _, entry := range byID {
		out = append(out, entry)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// declaresReasoning 判断该条目**能否真正声明出思考档位**。
//
// 判据必须与目录播报的 `SupportsReasoning` 一致（配置存在 + 未显式
// `support_thinking:false` + 档位非空）：只判「配置存在」会把
// `{support_thinking:false, options:[]}` 也算成「有档位」，于是合并时选中一个
// 实际上不声明档位的条目，等于没修。
func declaresReasoning(entry remoteModel) bool {
	return entry.Thinking && len(entry.Options) > 0
}

// reasoningFor 把远端 `reasoning_effort_config` 映射为目录声明的档位集合与默认档。
//
// 与 JetHub `trae-adapter.ts` 的 `reasoningFor` / `defaultTraeEffort` /
// `strongestTraeEffort` 同源：
//   - `!declaresReasoning(entry)`（`support_thinking == false` 或 `options` 为空）时
//     不声明任何档位（返回 nil, ""）；
//   - `defaultEffort` 优先采信上游 `default_level`（且必须落在 `efforts` 内），
//     否则取最强档（含 `max` 优先，其次按已知强度序，最后取末尾项）。
func reasoningFor(entry remoteModel) ([]string, string) {
	if !declaresReasoning(entry) {
		return nil, ""
	}
	efforts := make([]string, 0, len(entry.Options))
	for _, opt := range entry.Options {
		trimmed := strings.TrimSpace(opt)
		if trimmed == "" || slices.Contains(efforts, trimmed) {
			continue
		}
		efforts = append(efforts, trimmed)
	}
	if len(efforts) == 0 {
		return nil, ""
	}
	return efforts, defaultEffortFor(efforts, strings.TrimSpace(entry.Default))
}

// defaultEffortFor 在已声明的档位集合内挑选默认档，保证返回值恒在 options 内。
func defaultEffortFor(options []string, declaredDefault string) string {
	if len(options) == 0 {
		return ""
	}
	if declaredDefault != "" && slices.Contains(options, declaredDefault) {
		return declaredDefault
	}
	if slices.Contains(options, "max") {
		return "max"
	}
	best := ""
	bestRank := -1
	for _, opt := range options {
		if rank, ok := traeEffortRank[opt]; ok && rank > bestRank {
			best = opt
			bestRank = rank
		}
	}
	if best != "" {
		return best
	}
	return options[len(options)-1]
}

// parseConfigEntry 解析单条 `config_info_list` 条目。
//
// 形状不符（缺 `config_name`）返回 false；四条硬性过滤在此执行，不设外部开关。
func parseConfigEntry(entry map[string]json.RawMessage, channel string) (remoteModel, bool) {
	id := firstNonEmpty(readString(entry, "config_name"), readString(entry, "ConfigName"))
	if id == "" {
		return remoteModel{}, false
	}
	model := remoteModel{ID: id, Channel: channel, Name: id, Thinking: true}

	display := asObject(readRaw(entry, "display_config"))
	if display == nil {
		display = asObject(readRaw(entry, "DisplayConfig"))
	}
	if display != nil {
		model.Name = firstNonEmpty(readString(display, "display_name"), readString(display, "Name"), id)
		// 所有标志「上游没说」都保持零值语义：过滤方只挡明确命中的条目。
		if flag := readBool(display, "is_custom_model"); flag != nil {
			model.Custom = *flag
		}
		if flag := readBool(display, "max_mode"); flag != nil {
			model.MaxMode = *flag
		}
		if flag := readBool(display, "multimodal"); flag != nil {
			model.Modal = *flag
		}
	}
	usage := firstNonEmpty(readString(entry, "usage"), readString(entry, "Usage"))
	// 硬性过滤（对 batch 端点的全功能配置表）：非对话用途、已停用、官方隐藏。
	if usage != "" && usage != "chat_completion" {
		return remoteModel{}, false
	}
	if flag := readBool(entry, "config_switch"); flag != nil && !*flag {
		return remoteModel{}, false
	}
	if flag := readBool(entry, "is_invisible_to_user"); flag != nil && *flag {
		return remoteModel{}, false
	}
	if model.Custom {
		// 需用户在 IDE 内自行绑定供应商，本实现必然 4001，故不进目录。
		return remoteModel{}, false
	}

	model.Context = readContextWindow(entry, []string{"dev", "Dev"})
	model.MaxCtx = readContextWindow(entry, []string{"max", "Max"})
	model.MaxOut = readDetailMaxTokens(entry, "__dev")
	model.MaxOutMx = readDetailMaxTokens(entry, "__max")
	model.Rate, model.HasRate = readConsumptionRate(entry)

	reasoning := asObject(readRaw(entry, "reasoning_effort_config"))
	if reasoning == nil {
		reasoning = asObject(readRaw(entry, "ReasoningEffortConfig"))
	}
	if reasoning != nil {
		options := readStringArray(reasoning, "options")
		if options == nil {
			options = readStringArray(reasoning, "Options")
		}
		model.Options = options
		model.Default = firstNonEmpty(readString(reasoning, "default_level"), readString(reasoning, "DefaultLevel"))
		flag := readBool(reasoning, "support_thinking")
		if flag == nil {
			flag = readBool(reasoning, "SupportThinking")
		}
		if flag != nil {
			model.Thinking = *flag
		}
	}
	return model, true
}

// readContextWindow 读 `context_window_tokens` 的某一档（依次尝试多个键名）。
//
// 常规会话用 `dev`（条目形如 `{dev:200000, max:1000000}`）；`max` 只在开启 Max
// 模式时才声明。无脑采信 `max` 会让宿主以为有 1M 窗口而实际请求被拒。
func readContextWindow(entry map[string]json.RawMessage, keys []string) int {
	tokens := asObject(readRaw(entry, "context_window_tokens"))
	if tokens == nil {
		tokens = asObject(readRaw(entry, "ContextWindowTokens"))
	}
	if tokens == nil {
		return 0
	}
	for _, key := range keys {
		if value := readInt(tokens, key); value > 0 {
			return int(value)
		}
	}
	return 0
}

// readDetailMaxTokens 读 `model_detail_list[].max_tokens`。
//
// 多条明细时优先取 `model_name` 以 `preferredSuffix` 结尾的那条（上游的
// `config_name__dev` / `config_name__max` 约定），否则取第一条。
func readDetailMaxTokens(entry map[string]json.RawMessage, preferredSuffix string) int {
	details := readRawArray(entry, "model_detail_list")
	if details == nil {
		details = readRawArray(entry, "ModelDetailList")
	}
	if len(details) == 0 {
		return 0
	}
	chosen := details[0]
	for _, candidate := range details {
		obj := asObject(candidate)
		if obj == nil {
			continue
		}
		if strings.HasSuffix(readString(obj, "model_name"), preferredSuffix) {
			chosen = candidate
			break
		}
	}
	obj := asObject(chosen)
	if obj == nil {
		return 0
	}
	value := firstNonZero(readInt(obj, "max_tokens"), readInt(obj, "MaxTokens"))
	if value <= 0 {
		return 0
	}
	return int(value)
}

// readConsumptionRate 解析 `display_contact_config` 里的消耗倍率。
//
// ⚠️ `display_contact_config` 是一个 **JSON 字符串**（不是对象），必须二次解析；
// 直接读 `.consumption_rate` 永远得到空。
// 三条判据：`consumption_rate.enable != false`、`data.rate` 是有限非负数、
// 且 **`rate: 0` 是合法值**（免费）—— 用 `> 0` 过滤会恰好漏掉用户最关心的免费模型。
func readConsumptionRate(entry map[string]json.RawMessage) (float64, bool) {
	config := parseEmbeddedObject(readString(entry, "display_contact_config"))
	if config == nil {
		return 0, false
	}
	rate := asObject(readRaw(config, "consumption_rate"))
	if rate == nil {
		return 0, false
	}
	if flag := readBool(rate, "enable"); flag != nil && !*flag {
		return 0, false
	}
	data := asObject(readRaw(rate, "data"))
	if data == nil {
		return 0, false
	}
	raw := readRaw(data, "rate")
	if len(raw) == 0 {
		return 0, false
	}
	var value float64
	if err := json.Unmarshal(raw, &value); err != nil {
		return 0, false
	}
	if value < 0 {
		return 0, false
	}
	return value, true
}

// parseEmbeddedObject 解析「JSON 字符串里再套 JSON」的字段。
func parseEmbeddedObject(raw string) map[string]json.RawMessage {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "{") {
		return nil
	}
	return asObject(json.RawMessage(trimmed))
}

// fallbackCatalog 用内置兜底表构造模型列表。
func fallbackCatalog() []core.ModelInfo {
	out := make([]core.ModelInfo, 0, len(fallbackModels))
	for _, spec := range fallbackModels {
		out = append(out, core.ModelInfo{
			ID:                spec.ID,
			DisplayName:       spec.Name,
			Provider:          providerID,
			InputModalities:   []string{"text", "image"},
			ContextWindow:     spec.ContextWindow,
			MaxOutputTokens:   fallbackMaxOutputTokens,
			SupportsTools:     true,
			SupportsReasoning: false,
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// readRawArray 取数组字段；字段缺失或不是数组时返回 nil。
func readRawArray(source map[string]json.RawMessage, key string) []json.RawMessage {
	raw := readRaw(source, key)
	if len(raw) == 0 {
		return nil
	}
	var out []json.RawMessage
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil
	}
	return out
}

// readStringArray 取字符串数组；对象数组时回退 `level` / `openclawLevel` 字段。
//
// 对象数组形态是防御性兼容：上游若改成双字段形态，解析不会退化成空数组。
func readStringArray(source map[string]json.RawMessage, key string) []string {
	items := readRawArray(source, key)
	if items == nil {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		var plain string
		if err := json.Unmarshal(item, &plain); err == nil {
			if trimmed := strings.TrimSpace(plain); trimmed != "" {
				out = append(out, trimmed)
			}
			continue
		}
		obj := asObject(item)
		if obj == nil {
			continue
		}
		value := firstNonEmpty(readString(obj, "openclawLevel"), readString(obj, "level"), readString(obj, "Level"))
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}
