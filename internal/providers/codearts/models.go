// CodeArts 模型目录与上下文窗口校准。
//
// 翻译自 JetHub（MIT License, Copyright (c) 2026 Jet）的 src/models.ts、
// src/codearts-vision.ts 与 src/llm-adapter.ts。
//
// 目录来自两个端点，**都不下发上下文窗口**（实测键全集：`channel_source, credit,
// display_enabled, enable, intervals, model_category, model_desc, model_id,
// model_name, model_sku, provider, supports_images, time_slots`，没有任何
// context/window/length/token 类字段）：
//
//	opengw  GET https://opengw.developer.huaweicloud.com/api/v1/gateway/config    → result.models（benefit 模型）
//	snap    GET https://snap-access.cn-north-4.myhuaweicloud.com/v1/model/builtin → builtinModels（常规模型）
//
// 窗口的权威来源是 CodeArts IDE 自己下发的 provider 配置（内核日志
// `provider["inferhub-provider"].models[*].limit.context`），故本包用静态表 + 具名兜底。
//
// 两条踩过的坑（来自 JetHub 记录，别重犯）：
//   - 目录 id 一律用**原始 `model_id`**，不存在「剥日期后缀」的裁剪：`deepseek-v4.1-flash`
//     与 `-1017` 是后端两个独立注册的模型，不能互相替代；
//   - 查不到窗口时**不能省略**：省略会让上下文占用条整条不显示，且自动压缩没有输入。
package codearts

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/providers/core"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// fallbackContextWindow 是静态表查不到时必须给的窗口（省略在本家不可接受）。
//
// 取当前目录里最小的真实窗口（`openpangu-*` 实测值），方向是**偏小**：
// 偏小只是偏早触发自动压缩（多压一次，不报错），偏大则会让未知模型直接上游溢出，
// 一轮对话报废。本值不是「实测的该模型窗口」，只是安全边界。
const fallbackContextWindow = 524_288

// maxOutputTokens 是单次请求的输出上限。
//
// 后端默认上限会把长工具参数（如上千行的文档写入）截断成非法 JSON，故必须显式下发；
// 实测 65536 可用，131072 反而会触发空流被后端拒绝。
const maxOutputTokens = 65_536

// contextWindows 是逐模型校准的上下文窗口表（来源：CodeArts IDE 内核日志的
// `limit.context`，2026-10 取证）。表会随上游调整而变，改之前先重新取证。
var contextWindows = map[string]int{
	"GLM-5.2":                  1_048_576,
	"glm-5.3":                  1_048_576,
	"glm-5.3-flash":            1_048_576,
	"glm-5.2-sft-harmony":      202_752,
	"openpangu-2.0-flash":      524_288,
	"openpangu-2.0-pro":        524_288,
	"openpangu-2.1-pro":        524_288,
	"deepseek-v4-flash":        1_048_576,
	"deepseek-v4-pro":          1_048_576,
	"deepseek-v4.1-flash":      1_048_576,
	"deepseek-v4.1-flash-1017": 1_048_576,
	"kimi-k3":                  1_048_576,
	"kimi-k3.1-pro":            1_048_576,
}

// imageCapableModels 是**真机实测**能收图的模型（键为小写）。
//
// 目录的 `supports_images` **不是准入判据**：`deepseek-v4.1-flash` 写 false 却真能收图，
// 而 `glm-5.3` 写 false 也确实收不了。故本表以实测为准，大小写不敏感。
var imageCapableModels = map[string]struct{}{
	"kimi-k2.6-vl":        {},
	"qwen3-vl-235b":       {},
	"deepseek-v4.1-flash": {},
	"glm-5.3-flash":       {},
	"kimi-k3":             {},
	"kimi-k3.1-pro":       {},
	"speed":               {},
}

// builtinModelCatalog 是远端两个端点都取不到时的兜底目录（真机逐条实测过的可用模型）。
//
// 判据是「真机能不能调通」，不是「在不在 builtin 目录里」：`GLM-5.1` 与
// `deepseek-v4-flash` 不在目录里但实测 200，删掉就会让用户少两个可用模型。
var builtinModelCatalog = []string{
	"GLM-5.2", "GLM-5.1",
	"glm-5.3", "glm-5.2-sft-harmony",
	"openpangu-2.0-flash", "openpangu-2.0-pro",
	"deepseek-v4-flash", "deepseek-v4.1-flash", "deepseek-v4.1-flash-1017",
	"kimi-k3",
}

// listModels 拉取远端模型目录；任何来源都失败时回落到内置静态表。
//
// 绝不返回空目录：空目录会让整个渠道从模型选择器里消失，比展示一份可能陈旧的内置表
// 糟糕得多。
func (p *Provider) listModels(
	ctx context.Context,
	acc store.ProviderAccount,
	cred core.Credential,
) ([]core.ModelInfo, error) {
	decoded, err := core.UnmarshalCredential[codeartsCredential](cred)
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

// fetchRemoteCatalog 并行拉取两个目录端点并合并去重。
//
// 成功判据是「请求成功且形状可识别」，不是「解析出非空列表」：上游把 benefit 模型
// 全部下架时 `result.models: []` 是**合法**状态，把它当失败会让陈旧集合永不清理。
func (p *Provider) fetchRemoteCatalog(
	ctx context.Context,
	cred codeartsCredential,
) ([]core.ModelInfo, error) {
	var (
		gatewayModels []core.ModelInfo
		benefitIDs    []string
		gatewayOK     bool
		builtinModels []core.ModelInfo
		builtinOK     bool
	)

	if body, status, err := p.signedGet(ctx, gatewayConfigURL, cred); err == nil && status >= 200 && status < 300 {
		var envelope struct {
			Result *struct {
				Models []json.RawMessage `json:"models"`
			} `json:"result"`
		}
		if json.Unmarshal(body, &envelope) == nil && envelope.Result != nil && envelope.Result.Models != nil {
			gatewayOK = true
			seen := map[string]struct{}{}
			for _, raw := range envelope.Result.Models {
				info, id, ok := parseCatalogEntry(raw, seen)
				if !ok {
					continue
				}
				gatewayModels = append(gatewayModels, info)
				benefitIDs = append(benefitIDs, id)
			}
		}
	}

	if body, status, err := p.signedGet(ctx, snapModelBuiltinURL, cred); err == nil && status >= 200 && status < 300 {
		var envelope struct {
			BuiltinModels []json.RawMessage `json:"builtinModels"`
		}
		if json.Unmarshal(body, &envelope) == nil && envelope.BuiltinModels != nil {
			builtinOK = true
			seen := map[string]struct{}{}
			for _, raw := range envelope.BuiltinModels {
				info, _, ok := parseCatalogEntry(raw, seen)
				if !ok {
					continue
				}
				builtinModels = append(builtinModels, info)
			}
		}
	}

	// benefit 集合只由「gateway 形状可识别」写：请求失败或形状认不出时保留旧值
	// （宁可陈旧也不清空），成功且形状可识别（含空数组）时覆盖（空 = 确认无）。
	if gatewayOK {
		p.markBenefitModels(benefitIDs)
	}

	merged := make([]core.ModelInfo, 0, len(gatewayModels)+len(builtinModels))
	seenIDs := make(map[string]struct{}, len(gatewayModels)+len(builtinModels))
	for _, list := range [][]core.ModelInfo{gatewayModels, builtinModels} {
		for _, info := range list {
			if _, dup := seenIDs[info.ID]; dup {
				continue
			}
			seenIDs[info.ID] = struct{}{}
			merged = append(merged, info)
		}
	}
	if len(merged) == 0 {
		if !gatewayOK && !builtinOK {
			return nil, core.NewTransientNetworkError(providerID, 0, false,
				"模型目录两个端点均不可达，已回退内置目录", nil)
		}
		return nil, core.NewTransientNetworkError(providerID, 0, false,
			"上游模型目录为空，已回退内置目录", nil)
	}
	return merged, nil
}

// parseCatalogEntry 把一个目录条目转成统一的模型信息；形状不符或已停用时返回 false。
//
// seen 是跨条目的去重表：重复 id 会让上层把整个渠道判为非法目录（模型选择器里
// 直接不显示该渠道）。
func parseCatalogEntry(raw json.RawMessage, seen map[string]struct{}) (core.ModelInfo, string, bool) {
	var entry struct {
		ModelID        string `json:"model_id"`
		ModelName      string `json:"model_name"`
		Enable         *bool  `json:"enable"`
		DisplayEnabled *bool  `json:"display_enabled"`
	}
	if err := json.Unmarshal(raw, &entry); err != nil {
		return core.ModelInfo{}, "", false
	}
	id := strings.TrimSpace(entry.ModelID)
	if id == "" {
		return core.ModelInfo{}, "", false
	}
	if entry.Enable != nil && !*entry.Enable {
		return core.ModelInfo{}, "", false
	}
	if entry.DisplayEnabled != nil && !*entry.DisplayEnabled {
		return core.ModelInfo{}, "", false
	}
	if _, dup := seen[id]; dup {
		return core.ModelInfo{}, "", false
	}
	seen[id] = struct{}{}

	name := strings.TrimSpace(entry.ModelName)
	if name == "" {
		name = id
	}
	efforts := reasoningEffortsFor(id)
	return core.ModelInfo{
		ID:                id,
		DisplayName:       name,
		Provider:          providerID,
		InputModalities:   inputModalitiesFor(id),
		ContextWindow:     contextWindowFor(id),
		MaxOutputTokens:   maxOutputTokens,
		SupportsTools:     true,
		SupportsReasoning: len(efforts) > 0,
		ReasoningEfforts:  efforts,
	}, id, true
}

// inputModalitiesFor 返回该模型可接受的输入模态。
//
// 只有实测能收图的模型才声明 image：声明里没有 image 的模型，宿主会先把图换成一行
// 占位文字再发给适配器，等于静默丢图。
func inputModalitiesFor(modelID string) []string {
	if _, ok := imageCapableModels[strings.ToLower(modelID)]; ok {
		return []string{"text", "image"}
	}
	return []string{"text"}
}

// contextWindowFor 返回模型窗口：静态表优先，查不到用具名兜底（恒返回正数）。
func contextWindowFor(modelID string) int {
	if known, ok := contextWindows[modelID]; ok && known > 0 {
		return known
	}
	return fallbackContextWindow
}

// supportsThinking 判断该模型是否支持思考。
//
// 推理请求用顶层 `thinking: {type: "disabled"}` 关闭思考，服务端默认开启，
// 故除 Harmony 这类明确不支持思考的模型外都按支持处理。
func supportsThinking(modelID string) bool {
	return !strings.Contains(strings.ToLower(modelID), "sft-harmony")
}

// reasoningEffortOff 是本家下发通道唯一支持的思考档位 id
// （adapter.go 仅把 "off" 翻成顶层 `thinking: {type: "disabled"}`）。
const reasoningEffortOff = "off"

// reasoningEffortsFor 返回模型声明的思考档位集合。
//
// 上游目录不下发任何档位信息，且本家下发通道只支持关闭思考（"off"），故：
//   - supportsThinking(modelID) 为真时只声明 ["off"]，不得臆造 "on" 或强度档位；
//   - 默认档位留空（交给上游默认，实测默认开启思考）；
//   - 不支持思考的模型（如 sft-harmony）如实返回 nil。
func reasoningEffortsFor(modelID string) []string {
	if !supportsThinking(modelID) {
		return nil
	}
	return []string{reasoningEffortOff}
}

// fallbackCatalog 用内置静态表构造模型列表（远端目录不可用时的回退）。
func fallbackCatalog() []core.ModelInfo {
	out := make([]core.ModelInfo, 0, len(builtinModelCatalog))
	for _, id := range builtinModelCatalog {
		efforts := reasoningEffortsFor(id)
		out = append(out, core.ModelInfo{
			ID:                id,
			DisplayName:       id,
			Provider:          providerID,
			InputModalities:   inputModalitiesFor(id),
			ContextWindow:     contextWindowFor(id),
			MaxOutputTokens:   maxOutputTokens,
			SupportsTools:     true,
			SupportsReasoning: len(efforts) > 0,
			ReasoningEfforts:  efforts,
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// clampMaxTokens 把调用方给的输出上限钳到本家上限。
//
// 必须**钳制**而不只兜底：`ChatRequest.MaxTokens` 可能来自其它渠道（宿主只校验是正数，
// 无上限校验），原样透传会被上游以 4xx 拒绝。
func clampMaxTokens(requested int) int {
	if requested <= 0 || requested > maxOutputTokens {
		return maxOutputTokens
	}
	return requested
}

// newStreamingHTTPClient 创建适用于长连接 SSE 的 HTTP 客户端。
//
// 不设全局 Client.Timeout：长输出过程被总超时强行截断会表现为「回答写到一半停住」；
// 生命周期一律由请求 Context 控制，这里的超时只覆盖建连与响应头阶段。
func newStreamingHTTPClient() *http.Client {
	return &http.Client{
		Transport: core.NewAccountProxyTransport(&http.Transport{
			Proxy: http.ProxyFromEnvironment,
			DialContext: (&net.Dialer{
				Timeout:   30 * time.Second,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			TLSHandshakeTimeout:   15 * time.Second,
			ResponseHeaderTimeout: 60 * time.Second,
			IdleConnTimeout:       90 * time.Second,
		}),
	}
}
