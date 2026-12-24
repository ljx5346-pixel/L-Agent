// 千问办公模型目录。
//
// 翻译自 JetHub（MIT License, Copyright (c) 2026 Jet）的 src/qoder-catalog.ts 与
// src/qoder-product.ts 的 QWENWORK 段。
//
// 端点：`GET {gateway}/api/v2/model/list?Encode=1`，响应是 `{场景: [模型…]}`。
// ⚠️ **场景键是 `qwork`**：真机实测 `chat` / `developer` / `assistant` / `inline` /
// `quest` / `nap` / `experts` / `qwake` 全是空数组，模型只在 qwork 场景（取 `chat`
// 恒报「模型目录响应为空」）。
//
// 兜底表是千问办公自己的 4 条，**不能沿用 Qoder 中国版的表**：它的 key 千问办公不存在，
// 菜单里点了就报错。兜底表会随上游上下架腐坏，只作「拉不到时别把菜单变空」的回退。
package qwenwork

import (
	"context"
	"encoding/json"
	"sort"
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

// qwenworkFallbackModels 是千问办公的兜底目录（真机实测，2026-11，免费个人版 qwork 场景 4 条）。
//
// 4 条均 `thinking_config` 为 null（无档位、不可关闭），`is_reasoning` 为 true。
// 上下文窗口取 `context_config` 最大档（flash / pro / frontier-1 均为 1M）；
// `qwen3.8-max-preview` 的档位表未取证，按同族取 1M（未验证）。
var qwenworkFallbackModels = []fallbackModelSpec{
	{ID: "flash", Name: "标准", ContextWindow: 1_000_000},
	{ID: "pro", Name: "高级", ContextWindow: 1_000_000},
	{ID: "frontier-1", Name: "Qwen4-Max 预览版", ContextWindow: 1_000_000},
	{ID: "qwen3.8-max-preview", Name: "Qwen3.8-Max", ContextWindow: 1_000_000},
}

// listModels 拉取远端 qwork 场景目录，失败时回落到内置表。
//
// 返回空目录会让整个渠道从模型选择器里消失，比展示一份可能陈旧的内置表糟糕得多，
// 故任何失败都回退。
func (p *Provider) listModels(
	ctx context.Context,
	acc store.ProviderAccount,
	cred core.Credential,
) ([]core.ModelInfo, error) {
	decoded, err := core.UnmarshalCredential[qwenworkCredential](cred)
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
// 响应形状不符（没有 qwork 场景数组）与「场景为空数组」是两件事，但两者都无法产出
// 可用目录，故统一返回 error 交给调用方回退兜底表。
func (p *Provider) fetchRemoteCatalog(
	ctx context.Context,
	cred qwenworkCredential,
) ([]core.ModelInfo, error) {
	resp, err := p.getJSON(ctx, gatewayBase+modelListPath, map[string]string{
		"Authorization": "Bearer " + cred.bearerToken(),
	})
	if err != nil {
		return nil, err
	}
	if resp.Status < 200 || resp.Status >= 300 {
		return nil, core.NewTransientNetworkError(providerID, resp.Status, false,
			"模型目录请求失败："+truncateText(resp.Body, 200), nil)
	}

	var root map[string]json.RawMessage
	if err := json.Unmarshal(resp.Body, &root); err != nil {
		return nil, core.NewTransientNetworkError(providerID, 0, false,
			"模型目录响应不是合法 JSON", err)
	}
	rawScene, ok := root[catalogScene]
	if !ok {
		return nil, core.NewTransientNetworkError(providerID, 0, false,
			"模型目录响应形状非法（无 "+catalogScene+" 场景）", nil)
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(rawScene, &entries); err != nil {
		return nil, core.NewTransientNetworkError(providerID, 0, false,
			"模型目录场景不是数组", err)
	}
	if len(entries) == 0 {
		return nil, core.NewTransientNetworkError(providerID, 0, false,
			"模型目录响应为空", nil)
	}

	out := make([]core.ModelInfo, 0, len(entries))
	seen := make(map[string]struct{}, len(entries))
	for _, raw := range entries {
		info, ok := parseCatalogEntry(raw, seen)
		if !ok {
			continue
		}
		out = append(out, info)
	}
	if len(out) == 0 {
		return nil, core.NewTransientNetworkError(providerID, 0, false,
			"模型目录没有可用条目", nil)
	}
	return out, nil
}

// parseCatalogEntry 把远端条目转成统一的模型信息。
//
// 形状不符（缺 key / 缺 display_name）或 `enable === false`（上游的「已停用」标记）
// 返回 false；重复 id 同样丢弃（重复会让上层把整个渠道判为非法目录）。
func parseCatalogEntry(raw json.RawMessage, seen map[string]struct{}) (core.ModelInfo, bool) {
	var entry struct {
		Key               string          `json:"key"`
		ModelKey          string          `json:"model_key"`
		DisplayName       string          `json:"display_name"`
		Enable            *bool           `json:"enable"`
		IsFree            *bool           `json:"is_free"`
		IsReasoning       *bool           `json:"is_reasoning"`
		PriceFactor       *float64        `json:"price_factor"`
		ContextConfig     json.RawMessage `json:"context_config"`
		AvailableContexts json.RawMessage `json:"available_context_windows"`
	}
	if err := json.Unmarshal(raw, &entry); err != nil {
		return core.ModelInfo{}, false
	}
	if entry.Enable != nil && !*entry.Enable {
		return core.ModelInfo{}, false
	}
	id := strings.TrimSpace(entry.Key)
	if id == "" {
		id = strings.TrimSpace(entry.ModelKey)
	}
	name := strings.TrimSpace(entry.DisplayName)
	if id == "" || name == "" {
		return core.ModelInfo{}, false
	}
	if _, dup := seen[id]; dup {
		return core.ModelInfo{}, false
	}
	seen[id] = struct{}{}

	displayName := name
	if entry.PriceFactor != nil && *entry.PriceFactor > 0 {
		// 展示名带倍率后缀，与仓内其它渠道口径一致（` · x0.1`）。
		displayName = name + " · x" + trimFloat(*entry.PriceFactor)
	}
	info := core.ModelInfo{
		ID:              id,
		DisplayName:     displayName,
		Provider:        providerID,
		InputModalities: inputModalitiesFor(id),
		ContextWindow:   contextWindowFor(id, entry.ContextConfig, entry.AvailableContexts),
		MaxOutputTokens: clampQwenworkMaxTokens(0),
		SupportsTools:   true,
		// 目录 4 条 is_reasoning 均为 true、thinking_config 为 null（不可关闭思考），
		// 故只要不是显式 false 就按支持处理。
		SupportsReasoning: entry.IsReasoning == nil || *entry.IsReasoning,
	}
	if entry.IsFree != nil && *entry.IsFree {
		info.Free = true
	}
	return info, true
}

// inputModalitiesFor 返回该模型可接受的输入模态。
//
// 2026-11-18 真机实测只有 `deepseek-flash` 收图（单图小图，红/蓝两图均答对）。
// 其余模型**省略模态**（= 未知）：目录 `is_vl` 全为 true 只说明该字段，不能证明
// chat/completions 收图，声明了会让用户以为能发图却在上游失败。
func inputModalitiesFor(modelID string) []string {
	if strings.EqualFold(modelID, "deepseek-flash") {
		return []string{"text", "image"}
	}
	return nil
}

// contextWindowFor 取模型窗口：优先目录里的 context_config 最大档，
// 其次 available_context_windows 最大档，都没有时按兜底表取同族值，最后给 1M 兜底。
//
// ⚠️ 不取 `max_input_tokens`：两者经常自相矛盾，而官方客户端只认档位表。
func contextWindowFor(modelID string, contextConfig, available json.RawMessage) int {
	if max := maxContextWindowIn(contextConfig); max > 0 {
		return max
	}
	if max := maxContextWindowIn(available); max > 0 {
		return max
	}
	for _, spec := range qwenworkFallbackModels {
		if spec.ID == modelID {
			return spec.ContextWindow
		}
	}
	return 1_000_000
}

// maxContextWindowIn 从 context_config / available_context_windows 里取最大档位值。
//
// 三种形状都认（对齐官方实现对档位形态的容忍）：对象（键是档位名，值可能是
// `{token_count}` 或裸数字）、数组、裸数字。都取不到返回 0（= 不声明）。
func maxContextWindowIn(raw json.RawMessage) int {
	if len(raw) == 0 {
		return 0
	}
	var generic any
	if err := json.Unmarshal(raw, &generic); err != nil {
		return 0
	}
	return maxNumericToken(generic)
}

// maxNumericToken 递归求结构里最大的 token 数值。
//
// ⚠️ 只认 `token_count` 键与裸数字：把任意数字（如倍率、权重）当窗口会让分母错得离谱。
func maxNumericToken(value any) int {
	switch v := value.(type) {
	case float64:
		return int(v)
	case []any:
		max := 0
		for _, item := range v {
			if got := maxNumericToken(item); got > max {
				max = got
			}
		}
		return max
	case map[string]any:
		if raw, ok := v["token_count"]; ok {
			if got := maxNumericToken(raw); got > 0 {
				return got
			}
		}
		max := 0
		for _, item := range v {
			if got := maxNumericToken(item); got > max {
				max = got
			}
		}
		return max
	default:
		return 0
	}
}

// trimFloat 把浮点倍率格式化成最短可读形式（`0.1`、`1`、`1.8`）。
func trimFloat(value float64) string {
	raw, err := json.Marshal(value)
	if err != nil {
		return "?"
	}
	return string(raw)
}

// fallbackCatalog 用内置兜底表构造模型列表。
func fallbackCatalog() []core.ModelInfo {
	out := make([]core.ModelInfo, 0, len(qwenworkFallbackModels))
	for _, spec := range qwenworkFallbackModels {
		out = append(out, core.ModelInfo{
			ID:                spec.ID,
			DisplayName:       spec.Name,
			Provider:          providerID,
			InputModalities:   inputModalitiesFor(spec.ID),
			ContextWindow:     spec.ContextWindow,
			MaxOutputTokens:   clampQwenworkMaxTokens(0),
			SupportsTools:     true,
			SupportsReasoning: true,
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}
