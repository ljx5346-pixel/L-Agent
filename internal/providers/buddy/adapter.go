// 本文件部分设计与实现翻译/借鉴自 JetHub（MIT License, Copyright (c) 2026 Jet）：
// src/buddy-adapter.ts、src/buddy.ts 的 parseModelsFromConfig。
package buddy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/llm"
	"github.com/ljx5346-pixel/L-Agent/internal/providers/core"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// 统一消息角色常量（与 llm.Role* 取值一致，此处保留短别名以便序列化代码可读）。
const (
	roleSystem    = llm.RoleSystem
	roleAssistant = llm.RoleAssistant
)

// 上游 SSE 相关上限。
const (
	// maxSSELineBytes 限制单行 SSE 数据长度（16 MiB），避免超长参数块把扫描器撑爆。
	maxSSELineBytes = 16 << 20
	// defaultModel 是远端目录不可用且模型不在内置目录时的兜底模型。
	defaultModel = "deepseek-v4-flash"
	// defaultMaxOutputTokens 是远端与内置目录都未声明输出上限时的缺省值。
	//
	// 该值不是猜的：不下发 max_tokens 时上游按网关默认 32000 截断，大文件写入会在中途
	// 变成 finish_reason=length；内置目录里最小的对话模型也有 24000，故取 32000 与之对齐。
	defaultMaxOutputTokens = 32_000
)

// chatMessage 是出站 wire 的一条消息。
type chatMessage struct {
	Role       string         `json:"role"`
	Content    *string        `json:"content,omitempty"`
	ToolCalls  []chatToolCall `json:"tool_calls,omitempty"`
	ToolCallID string         `json:"tool_call_id,omitempty"`
	Name       string         `json:"name,omitempty"`
}

// chatToolCall 是 wire 形态的一次工具调用。
type chatToolCall struct {
	ID       string           `json:"id,omitempty"`
	Type     string           `json:"type,omitempty"`
	Index    int              `json:"index,omitempty"`
	Function chatToolFunction `json:"function"`
}

// chatToolFunction 是工具调用的名称与参数。
type chatToolFunction struct {
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments"`
}

// chatTool 是请求体的 tools 项。
type chatTool struct {
	Type     string       `json:"type"`
	Function chatToolSpec `json:"function"`
}

// chatToolSpec 是工具声明的函数部分：参数用原始 JSON 直出，避免二次转义把 schema
// 变成字符串（上游会按字符串解析失败并报参数错误）。
type chatToolSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

// chatRequest 是发往 /v2/chat/completions 的请求体。
type chatRequest struct {
	Model           string        `json:"model"`
	Messages        []chatMessage `json:"messages"`
	Tools           []chatTool    `json:"tools,omitempty"`
	Stream          bool          `json:"stream"`
	StreamOptions   *streamOpts   `json:"stream_options,omitempty"`
	Temperature     *float64      `json:"temperature,omitempty"`
	Stop            []string      `json:"stop,omitempty"`
	MaxTokens       int           `json:"max_tokens,omitempty"`
	ReasoningEffort string        `json:"reasoning_effort,omitempty"`
	// Thinking 是 DeepSeek 系的思考开关；与 ReasoningEffort 缺任一上游都按不思考应答。
	Thinking map[string]string `json:"thinking,omitempty"`
	// PromptCacheKey 是前缀缓存的分桶键；缺它是缓存命中恒为 0，同一段前缀的
	// 费用实测差约 17 倍。
	PromptCacheKey string `json:"prompt_cache_key,omitempty"`
}

// streamOpts 让上游在流末尾下发 usage。
type streamOpts struct {
	IncludeUsage bool `json:"include_usage"`
}

// remoteModel 是远端模型目录解析出的一个模型。
type remoteModel struct {
	ID               string
	Name             string
	ContextWindow    int
	MaxOutputTokens  int
	SupportsImages   bool
	ReasoningEfforts []string
	DefaultEffort    string
	// CreditsRate 是归一化后的计费倍率（如 x0.29）；远端未下发时为空。
	CreditsRate string
	// AgentReferenced 表示服务端声明该模型可被对话 agent 选择。
	AgentReferenced bool
}

// streamState 是一次 SSE 流读取的状态机。
type streamState struct {
	ctx       context.Context
	body      io.ReadCloser
	sse       *sseReader
	tools     map[int]*toolState
	toolOrder []int
	pending   []llm.StreamEvent
	finish    string
	done      bool
	// emittedEnd 保证 done 事件只发一次（上游可能既下发 [DONE] 又下发 finish_reason）。
	emittedEnd bool
}

// toolState 是流式工具调用的分片累积状态。
type toolState struct {
	index     int
	id        string
	name      string
	args      string
	announced bool
}

// listModels 返回该账号可访问的模型目录。
//
// 远端双端点（企业模型端点 + /v3/config）的模型 id 集合**不同且必须取并集**：
// 实测 scoped 端点下发 hy4-preview/hy4-preview-x，而限时免费变体 hy4-preview-f 只在
// /v3/config 里 —— 只取 scoped 会让那个免费变体永远对不上，界面显示付费倍率。
// 两个端点都不可用时回落到内置规范目录。
func (p *provider) listModels(ctx context.Context, cred core.Credential) ([]core.ModelInfo, error) {
	c, err := decodeCredential(p.product.ID, cred)
	if err != nil {
		return nil, err
	}

	scoped := p.fetchScopedModels(ctx, c)
	config := p.fetchConfig(ctx, c)
	if len(scoped) == 0 && len(config.Models) == 0 {
		return p.fallbackModelInfos(), nil
	}
	merged := mergeRemoteModels(scoped, config.Models)
	p.storeRemoteMeta(merged)
	return p.toModelInfos(merged, config.Promotions), nil
}

// storeRemoteMeta 记录本次拉取到的逐模型元数据。
//
// 请求构造要读它：远端声明的思考档位才允许下发，否则服务端按非法参数 400
// （实测拼错的档位会回 HTTP 400 + model_param_invalid）。
func (p *provider) storeRemoteMeta(models []remoteModel) {
	meta := make(map[string]remoteModel, len(models))
	for _, model := range models {
		meta[model.ID] = model
	}
	p.modelsMu.Lock()
	p.remoteMeta = meta
	p.modelsMu.Unlock()
}

// remoteMetaOf 返回指定模型最近一次远端声明的元数据。
func (p *provider) remoteMetaOf(modelID string) (remoteModel, bool) {
	p.modelsMu.Lock()
	meta, ok := p.remoteMeta[modelID]
	p.modelsMu.Unlock()
	return meta, ok
}

// fetchScopedModels 请求企业模型端点；失败或无模型时返回 nil，由上层回退。
func (p *provider) fetchScopedModels(ctx context.Context, c credential) []remoteModel {
	result, err := requestJSON(ctx, p.http, http.MethodGet,
		p.product.Endpoint+pathScopedModels, p.authHeaders(c), nil, requestTimeout)
	if err != nil || result.Status != http.StatusOK {
		return nil
	}
	models := parseModelsFromConfig(result.JSON)
	if len(models) == 0 {
		return nil
	}
	return models
}

// configSnapshot 是 /v3/config 一次请求的解析结果。
type configSnapshot struct {
	// Models 是该端点独有的补充模型（企业端点没有这些 id）。
	Models []remoteModel
	// Promotions 是「模型 id → 此刻生效的倍率」；上游真的没有促销时为空表。
	Promotions map[string]promotionRate
}

// fetchConfig 请求 /v3/config，一次取回补充模型与活动表。
//
// 该端点是**促销信息的唯一来源**：企业模型端点的响应里没有任何折扣字段，故只取 scoped
// 会让促销永远不显示（用户报障「倍率显示也是没折扣的」）。两者都是增强，失败不影响主目录，
// 故请求失败时返回空快照而不是错误。
func (p *provider) fetchConfig(ctx context.Context, c credential) configSnapshot {
	headers := p.authHeaders(c)
	headers[headerProduct] = deploymentType
	headers[headerProductCode] = p.product.ProductCode
	// 该端点对 UA 做校验，UA 不对会回 HTTP 200 + {"code":12403,"msg":"check ua, …"}，
	// 极易被误判成「该端点没有促销」，故 UA 必须由产品配置显式给出。
	headers["User-Agent"] = p.product.UserAgent

	result, err := requestJSON(ctx, p.http, http.MethodGet,
		p.product.Endpoint+pathConfig, headers, nil, requestTimeout)
	if err != nil || result.Status != http.StatusOK {
		return configSnapshot{}
	}
	snapshot := configSnapshot{Models: parseModelsFromConfig(result.JSON)}
	if data, ok := result.responseData(); ok {
		snapshot.Promotions = parsePromotions(data, p.now())
	}
	return snapshot
}

// authHeaders 构造带 Bearer 令牌与控制面身份头的基础请求头。
func (p *provider) authHeaders(c credential) map[string]string {
	headers := p.checkinHeaders(c)
	delete(headers, headerProductCode)
	delete(headers, headerProduct)
	return headers
}

// parseModelsFromConfig 从 /v3/config 或企业模型端点的响应解析可对话模型。
//
// 解析优先级：主对话 agent 引用的模型 → data.models 里其余可对话模型 → 试用横幅下发的
// 试用模型。国际版的 craft agent 只引用 default-model/fast-model 等抽象别名，其余可用模型
// 只出现在 data.models 里，只取 agent 列表会让它们在选择器中消失。
func parseModelsFromConfig(body map[string]any) []remoteModel {
	data, ok := asObject(body["data"])
	if !ok {
		return nil
	}
	metas := make(map[string]map[string]any)
	if models, ok := asArray(data["models"]); ok {
		for _, item := range models {
			entry, ok := asObject(item)
			if !ok {
				continue
			}
			if id := readString(entry, "id"); id != "" {
				metas[id] = entry
			}
		}
	}

	referenced := make(map[string]bool)
	if agents, ok := asArray(data["agents"]); ok {
		for _, item := range agents {
			agent, ok := asObject(item)
			if !ok {
				continue
			}
			models, ok := asArray(agent["models"])
			if !ok {
				continue
			}
			for _, model := range models {
				if id, ok := model.(string); ok {
					referenced[id] = true
				}
			}
		}
	}

	out := make([]remoteModel, 0, len(metas))
	seen := make(map[string]bool)
	push := func(id string, viaTrial bool) {
		if id == "" || seen[id] || isAutoSelectAlias(id) {
			return
		}
		meta := metas[id]
		if !isChatModel(id, meta) {
			return
		}
		seen[id] = true
		model := parseModelMeta(id, meta)
		model.AgentReferenced = viaTrial || referenced[id]
		out = append(out, model)
	}

	for _, agentName := range preferredAgentNames {
		if pushAgentModels(data, agentName, func(id string) { push(id, false) }) {
			break
		}
	}
	ids := make([]string, 0, len(metas))
	for id := range metas {
		ids = append(ids, id)
	}
	// 按 id 排序保证同一次远端响应解析出的顺序稳定（map 遍历顺序随机）。
	sort.Strings(ids)
	for _, id := range ids {
		push(id, false)
	}
	for _, id := range trialModelIDs(data) {
		push(id, true)
	}
	return out
}

// preferredAgentNames 是承载「可选对话模型」清单的 agent 名，按优先级排列。
//
// 企业模型端点用 cli，/v3/config 用 craft；两者不会同时存在，取先命中的那个。
var preferredAgentNames = []string{"cli", "craft"}

// pushAgentModels 把指定 agent 引用的模型逐个交给 push；该 agent 存在时返回 true。
func pushAgentModels(data map[string]any, agentName string, push func(string)) bool {
	agents, ok := asArray(data["agents"])
	if !ok {
		return false
	}
	for _, item := range agents {
		agent, ok := asObject(item)
		if !ok || readString(agent, "name") != agentName {
			continue
		}
		models, ok := asArray(agent["models"])
		if ok {
			for _, model := range models {
				if id, ok := model.(string); ok {
					push(id)
				}
			}
		}
		return true
	}
	return false
}

// trialModelIDs 从 productFeaturesConfig.ModelTrialBanner 提取试用模型 id。
//
// 试用横幅本身就是「服务端推荐可用」的信号，比如国际版 hy4-preview 既不在 craft 列表
// 也不在 data.models，只由试用横幅下发，但实测可正常调用。
func trialModelIDs(data map[string]any) []string {
	features, ok := asObject(data["productFeaturesConfig"])
	if !ok {
		return nil
	}
	banner, ok := asObject(features["ModelTrialBanner"])
	if !ok {
		return nil
	}
	banners, ok := asArray(banner["banners"])
	if !ok {
		return nil
	}
	ids := make([]string, 0, len(banners))
	for _, item := range banners {
		entry, ok := asObject(item)
		if !ok {
			continue
		}
		if id := readString(entry, "targetModelId"); id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

// isAutoSelectAlias 判断是否为「自动选择」类的内部别名。
//
// auto 与 default 都不是真实模型（服务端自行挑一个后端）。国际版还有 default-model /
// fast-model 等抽象别名，但那些被 craft agent 引用，故只按这两个字面量过滤，
// 不做前缀匹配——前缀匹配会误伤 default-model。
func isAutoSelectAlias(id string) bool {
	return id == "auto" || id == "default"
}

// isChatModel 判断条目是否为可供用户选择的对话模型。
//
// 排除三类非对话/不可用模型：补全与 NES 专用模型（nes- / completion- / codewise- 前缀或
// supportsExtra 标记）、输出上限过小的补全模型（≤256 tokens）、文生图模型。
// 这些列进选择器只会让用户选中后报错。
func isChatModel(id string, meta map[string]any) bool {
	lowered := strings.ToLower(id)
	if strings.HasPrefix(lowered, "nes-") || strings.HasPrefix(lowered, "completion-") ||
		strings.HasPrefix(lowered, "codewise-") {
		return false
	}
	if readBool(meta, "supportsExtra") {
		return false
	}
	if maxOutput, ok := readNumber(meta, "maxOutputTokens"); ok && maxOutput > 0 && maxOutput <= 256 {
		return false
	}
	if tags, ok := asArray(meta["tags"]); ok {
		for _, tag := range tags {
			if text, ok := tag.(string); ok && text == "text-to-image" {
				return false
			}
		}
	}
	return true
}

// parseModelMeta 提取单个模型的元数据。
//
// 能力字段只在远端**显式**下发时保留：缺失即零值，交由内置目录补位，而不是猜成 false。
// 猜错会要么截断用户输出、要么被服务端按非法参数拒绝。
func parseModelMeta(id string, meta map[string]any) remoteModel {
	model := remoteModel{ID: id, Name: id}
	if remoteName := readString(meta, "name"); remoteName != "" {
		model.Name = remoteName
	}
	// 倍率真实形态是字符串且格式不固定（"x0.29" / "x0.03 credits" / 空串），
	// 故只归一化不转数字：转数字会引入无谓的解析失败分支。
	model.CreditsRate = normalizeCreditsRate(readString(meta, "credits"))
	if limit, ok := readNumber(meta, "maxInputTokens"); ok && limit > 0 {
		model.ContextWindow = int(limit)
	}
	if limit, ok := readNumber(meta, "maxOutputTokens"); ok && limit > 0 {
		model.MaxOutputTokens = int(limit)
	}
	if value, ok := meta["supportsImages"]; ok {
		if enabled, ok := value.(bool); ok {
			model.SupportsImages = enabled
		}
	}
	if reasoning, ok := asObject(meta["reasoning"]); ok {
		if efforts, ok := asArray(reasoning["supportedEfforts"]); ok {
			for _, effort := range efforts {
				if text, ok := effort.(string); ok && text != "" {
					model.ReasoningEfforts = append(model.ReasoningEfforts, text)
				}
			}
		}
		model.DefaultEffort = readString(reasoning, "defaultEffort")
	}
	return model
}

// mergeRemoteModels 按 id 合并两个端点的模型。
//
// 同 id 以 primary（企业模型端点）为准——它带更完整的元数据；extra 里 primary 没有的 id
// 追加在后，既保留主目录的权威顺序，又不丢掉只在另一个端点下发的变体。
func mergeRemoteModels(primary, extra []remoteModel) []remoteModel {
	known := make(map[string]bool, len(primary))
	for _, model := range primary {
		known[model.ID] = true
	}
	out := make([]remoteModel, 0, len(primary)+len(extra))
	out = append(out, primary...)
	for _, model := range extra {
		if known[model.ID] {
			continue
		}
		known[model.ID] = true
		out = append(out, model)
	}
	return out
}

// toModelInfos 把远端目录折算为 core.ModelInfo，并用内置目录补齐缺失字段。
//
// 远端优先、内置兜底：远端声明的 maxOutputTokens 可能在不同端点间不一致
// （实测 deepseek-v4.1-flash 在 scoped 端点 128000、/v3/config 131072），故采信实际命中的
// 那个端点，不做跨端点取大。
//
// Free 标记来自促销表：此刻折扣后倍率为 0 的模型标成免费，让 core.Pool 的选号在
// 「额度耗尽的账号」上也能短路到免费模型（免费模型不消耗积分）。
func (p *provider) toModelInfos(models []remoteModel, promotions map[string]promotionRate) []core.ModelInfo {
	out := make([]core.ModelInfo, 0, len(models))
	for _, model := range models {
		promotion := promotions[model.ID]
		name := firstNonEmpty(model.Name, p.product.fallbackDisplayName(model.ID))
		info := core.ModelInfo{
			ID:                     model.ID,
			DisplayName:            displayNameWithRate(name, model.CreditsRate, promotion),
			Provider:               p.product.ID,
			ContextWindow:          model.ContextWindow,
			MaxOutputTokens:        model.MaxOutputTokens,
			SupportsTools:          true,
			SupportsReasoning:      len(model.ReasoningEfforts) > 0,
			ReasoningEfforts:       model.ReasoningEfforts,
			DefaultReasoningEffort: model.DefaultEffort,
		}
		if info.ContextWindow == 0 {
			if meta, ok := p.product.fallbackModelOf(model.ID); ok {
				info.ContextWindow = meta.ContextWindow
			}
		}
		if info.MaxOutputTokens == 0 {
			if meta, ok := p.product.fallbackModelOf(model.ID); ok {
				info.MaxOutputTokens = meta.MaxOutputTokens
			}
		}
		if model.SupportsImages {
			info.InputModalities = []string{"text", "image"}
		} else {
			info.InputModalities = []string{"text"}
		}
		if promotion.Free {
			info.Free = true
		}
		out = append(out, info)
	}
	return out
}

// fallbackModelInfos 用内置规范目录构造模型清单（远端不可用时的兜底）。
func (p *provider) fallbackModelInfos() []core.ModelInfo {
	out := make([]core.ModelInfo, 0, len(p.product.FallbackModels))
	for _, meta := range p.product.FallbackModels {
		modalities := []string{"text"}
		if meta.SupportsImages {
			modalities = []string{"text", "image"}
		}
		out = append(out, core.ModelInfo{
			ID:                     meta.ID,
			DisplayName:            firstNonEmpty(meta.Name, meta.ID),
			Provider:               p.product.ID,
			InputModalities:        modalities,
			ContextWindow:          meta.ContextWindow,
			MaxOutputTokens:        meta.MaxOutputTokens,
			SupportsTools:          true,
			SupportsReasoning:      len(meta.ReasoningEfforts) > 0,
			ReasoningEfforts:       meta.ReasoningEfforts,
			DefaultReasoningEffort: meta.DefaultEffort,
		})
	}
	return out
}

// stream 发起一次流式对话请求。
//
// 出站形态的三个要点（每条都对应一条实测约束）：
//   - wire 首条必须是 system，否则腾讯网关回 400 + 11128（报文伪装成「安全策略拦截」）；
//   - system 与 assistant 正文必须先过风控指纹改写，否则带模板句的会话会被整轮拦死；
//   - 三枚 X-Conversation-* 必须同时存在且非空（部分账号硬性要求，缺任一即 400/11128）。
func (p *provider) stream(ctx context.Context, acc store.ProviderAccount, cred core.Credential,
	req llm.ChatRequest) (llm.Stream, error) {
	c, err := decodeCredential(p.product.ID, cred)
	if err != nil {
		return nil, err
	}

	messages := toChatMessages(req.Messages)
	messages = ensureLeadingSystem(messages)

	payload := chatRequest{
		Model:         firstNonEmpty(req.Model, defaultModel),
		Messages:      messages,
		Tools:         toChatTools(req.Tools),
		Stream:        true,
		StreamOptions: &streamOpts{IncludeUsage: true},
		Temperature:   req.Temperature,
		Stop:          req.Stop,
		MaxTokens:     p.resolveMaxTokens(req),
		// 前缀缓存分桶键：同一渠道的所有请求复用同一个 key，服务端才能命中前缀缓存。
		PromptCacheKey: p.sessionKey,
	}
	if effort := p.resolveEffort(req); effort != "" {
		payload.ReasoningEffort = effort
		if isDeepSeekModel(payload.Model) {
			payload.Thinking = map[string]string{"type": "enabled"}
		}
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("编码请求失败: %w", err)
	}

	status, respBody, err := requestStream(ctx, p.http, http.MethodPost,
		p.product.Endpoint+pathChatComplete, p.chatHeaders(c, payload.Model), body)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, transportFailure(p.product.ID, err)
	}
	if status != http.StatusOK {
		return nil, p.classifyChatFailure(acc.ID, payload.Model, readErrorBody(status, respBody))
	}
	return newChatStream(ctx, respBody), nil
}

// chatHeaders 构造对话请求头。
//
// 身份头必须齐全：X-Domain 与请求地址一致、X-Product 是**归属名**（不是部署类型，
// 发成 SaaS 会让后台按用量归因不到产品）、UA 按模型族分档。
func (p *provider) chatHeaders(c credential, modelID string) map[string]string {
	conversationID := randomUUID()
	headers := map[string]string{
		"Authorization":    "Bearer " + c.AccessToken,
		"Accept":           "text/event-stream",
		headerDomain:       firstNonEmpty(p.product.APIDomain, c.Domain),
		headerProductCode:  p.product.ProductCode,
		headerAgentPurpose: "conversation",
		// 三枚 Conversation 头逐请求新值：上游只校验「同时存在且非空」，
		// 不校验值语义、也不要求三者一致（实测同值/异值/任意串都 200，空串 400）。
		headerConversationID:      conversationID,
		headerConversationRequest: conversationID,
		headerConversationMessage: conversationID,
		headerIDEName:             p.product.AttributionName,
		headerIDEType:             p.product.AttributionName,
		headerIDEVersion:          p.product.ClientVersion,
		headerProduct:             p.product.AttributionName,
		"User-Agent":              p.product.userAgentFor(modelID),
	}
	if c.EnterpriseID != "" {
		headers[headerEnterpriseID] = c.EnterpriseID
		headers[headerTenantID] = c.EnterpriseID
	}
	return headers
}

// classifyChatFailure 把对话请求的非 2xx 响应映射为渠道标准错误。
//
// 四档处置各不相同，判据不可混用：
//   - 渠道校验（11128 + request illegal / conversation id missing）：换号但**不写冷却**。
//     该拒绝按账号生效，补齐三枚 Conversation 头即立刻可用，写 30 分钟冷却会凭空封掉
//     一个健康账号。
//   - 内容指纹（11128/11140 + unapproved channel 等）：**不换号**——各账号被拦在同一句上，
//     白烧整池。真实出路是改写 system/assistant 正文（见 fingerprint.go）。
//   - 账号级内容拦截（11140 + 安全审核）：换号并写账号冷却，实测同一请求体 7 个账号
//     2 通 / 4 拦。
//   - 其余落到通用分类（额度 / 凭据 / 限流 / 临时故障）。
func (p *provider) classifyChatFailure(accountID, modelID string, result *httpResult) error {
	body := ""
	digest := ""
	if result != nil {
		body = strings.ToLower(string(result.Body))
		digest = result.bodyDigest()
	}
	status := 0
	if result != nil {
		status = result.Status
	}

	if isChannelVerificationBody(body) {
		// 归为临时故障而不是凭据失效：标成凭据失效会把一个健康账号要求重新登录；
		// 标成锁定会把账号冷却 30 分钟，同样凭空封掉它。两者都只该走「换号」。
		return &core.ProviderError{
			Kind:         core.ErrTransientNetwork,
			Provider:     p.product.ID,
			AccountID:    accountID,
			ModelID:      modelID,
			StatusCode:   status,
			Message:      "未通过渠道校验",
			FriendlyHint: "当前账号未通过上游渠道校验，请切换其他账号后重试（重发同一请求无效）",
			Cause:        fmt.Errorf("%s", digest),
		}
	}
	if isContentFingerprintBody(body) {
		return &core.ProviderError{
			Kind:       core.ErrTransientNetwork,
			Provider:   p.product.ID,
			AccountID:  accountID,
			ModelID:    modelID,
			StatusCode: status,
			Message:    "请求内容触发上游渠道校验",
			FriendlyHint: "本次请求的提示词触发了上游渠道校验，换账号无效；" +
				"请检查 system 提示或历史消息中是否含客户端模板句后重试",
			Cause: fmt.Errorf("%s", digest),
		}
	}
	if isContentRejectionBody(body) {
		return core.NewAccountLockedError(p.product.ID, accountID,
			"当前账号被上游安全策略拦截，请在渠道中心停用或更换该账号", fmt.Errorf("%s", digest))
	}
	return classifyHTTPFailure(p.product, accountID, modelID, result)
}

// 渠道校验与内容级拦截的报文判据。
const (
	codeChannelVerification = 11128
	codeContentRejection    = 11140
)

// channelVerificationPhrases 是渠道校验档的 msg 措辞。
//
// 这两个措辞与 11140 共用（11140 的真报文也是 request illegal），故本档必须**同时**锚
// 业务码精确等于 11128：只看措辞会把 11140 的内容级拦截剥掉冷却，导致每轮重撞坏账号。
var channelVerificationPhrases = []string{
	"request illegal",
	"conversation id missing",
}

// contentFingerprintPhrases 是「内容指纹被拦」这一族的措辞（渠道级，换号无效）。
//
// 实测该族按**请求内容**判定：同一句模板出现在 system 里就整轮 400，换任何账号都一样，
// 故处置方向是改写内容（fingerprint.go 的窄改写链路），不是换号也不是封账号。
var contentFingerprintPhrases = []string{
	"illegal api invocation",
	"unapproved channel",
}

// contentRejectionPhrases 是账号级内容拦截的文案判据（11140 族）。
//
// 实测该族按**账号**生效：同一请求体在 7 个账号上是 2 通 / 4 拦 / 1 限流，
// 故处置是换号并写账号冷却。
var contentRejectionPhrases = []string{
	"安全审核",
	"safety review",
}

// isChannelVerificationBody 判断是否为 11128 渠道校验拒绝（换号但不写冷却）。
func isChannelVerificationBody(body string) bool {
	if !hasCode(body, codeChannelVerification) {
		return false
	}
	return containsAny(body, channelVerificationPhrases)
}

// isContentFingerprintBody 判断是否为 11128 内容指纹拒绝（换号无效，需改写内容）。
func isContentFingerprintBody(body string) bool {
	if isChannelVerificationBody(body) {
		return false
	}
	if !hasCode(body, codeChannelVerification) && !hasCode(body, codeContentRejection) {
		return false
	}
	return containsAny(body, contentFingerprintPhrases)
}

// isContentRejectionBody 判断是否为账号级内容拦截（11140 族，换号并写冷却）。
//
// 11128 **不得**整体并入本档：它至少四族子原因，只有「账号级内容拦截」那一族需要冷却；
// 把 11128 并进来会把账号池里的健康账号按 30 分钟批量封掉。
func isContentRejectionBody(body string) bool {
	if isChannelVerificationBody(body) || isContentFingerprintBody(body) {
		return false
	}
	if hasCode(body, codeContentRejection) {
		return true
	}
	return containsAny(body, contentRejectionPhrases)
}

// codePatterns 是业务码出现判据的预编译表（只读，不并发写）。
//
// 右边界不能只挡数字：JSON 允许非整数码（11128.5 会写成 "11128.5"），只挡数字的写法会把
// 小数放行并误命中。Go 的 RE2 不支持负向前瞻，故先连「码 + 紧随字符」一起匹配，
// 再对紧随字符逐个判定。
var codePatterns = map[int]*regexp.Regexp{
	codeChannelVerification: regexp.MustCompile(`"code"\s*:\s*"?11128(.)?`),
	codeContentRejection:    regexp.MustCompile(`"code"\s*:\s*"?11140(.)?`),
	codeQuotaExhausted:      regexp.MustCompile(`"code"\s*:\s*"?14018(.)?`),
	codeRateLimited:         regexp.MustCompile(`"code"\s*:\s*"?6004(.)?`),
	codeRefreshInvalid:      regexp.MustCompile(`"code"\s*:\s*"?12153(.)?`),
}

// hasCode 判断报文里是否出现指定业务码（数字或字符串形态，任意嵌套层）。
func hasCode(body string, code int) bool {
	pattern, ok := codePatterns[code]
	if !ok {
		return false
	}
	for _, match := range pattern.FindAllStringSubmatch(body, -1) {
		if len(match) < 2 {
			return true
		}
		next := match[1]
		if next == "" {
			return true
		}
		// 后接数字或小数点说明这是更长的码（如 11128.5），不算命中。
		if (next >= "0" && next <= "9") || next == "." {
			continue
		}
		return true
	}
	return false
}

// resolveMaxTokens 决定本次请求的 max_tokens。
//
// 优先级：调用方显式值 → 远端声明 → 内置目录 → 缺省 32000。
// 三处都没有时也不省略该字段：省略会让上限退化成网关默认值（实测 32000），
// 大文件写入会在中途被截断成 finish_reason=length 且本地无从调整。
func (p *provider) resolveMaxTokens(req llm.ChatRequest) int {
	if req.MaxTokens > 0 {
		return req.MaxTokens
	}
	model := firstNonEmpty(req.Model, defaultModel)
	if meta, ok := p.remoteMetaOf(model); ok && meta.MaxOutputTokens > 0 {
		return meta.MaxOutputTokens
	}
	if meta, ok := p.product.fallbackModelOf(model); ok && meta.MaxOutputTokens > 0 {
		return meta.MaxOutputTokens
	}
	return defaultMaxOutputTokens
}

// resolveEffort 决定本次请求的 reasoning_effort。
//
// 只在该模型**确实支持**该档位时才发：服务端会校验档位枚举，拼错的档位直接 400
// （实测回 model_param_invalid）。档位优先取远端声明，远端未下发时回落到内置目录。
//
// 对 DeepSeek 系来说该字段是思考的**存在性开关**而不是强度微调：不发它等于关掉思考
// （实测不发时 reasoning_tokens 恒为 0），故调用方未指定时要补默认档而不是省略。
func (p *provider) resolveEffort(req llm.ChatRequest) string {
	model := firstNonEmpty(req.Model, defaultModel)
	efforts, defaultEffort := p.effortsFor(model)
	requested := strings.TrimSpace(req.ReasoningEffort)
	if requested != "" {
		// 显式要求关闭思考时直接省略 reasoning_effort（实测 DeepSeek 系不发该字段即 reasoning_tokens=0），
		// 不回退到默认 high 档。
		if strings.EqualFold(requested, "none") || strings.EqualFold(requested, "off") {
			return ""
		}
		for _, effort := range efforts {
			if effort == requested {
				return requested
			}
		}
		// 模型没声明该档位：不发该字段，避免服务端按非法参数拒绝。
		return ""
	}
	if len(efforts) == 0 {
		return ""
	}
	if defaultEffort != "" {
		return defaultEffort
	}
	for _, effort := range efforts {
		if effort == "high" {
			return effort
		}
	}
	return efforts[0]
}

// effortsFor 返回模型的可选思考档位与默认档位，远端声明优先、内置目录兜底。
func (p *provider) effortsFor(modelID string) ([]string, string) {
	if meta, ok := p.remoteMetaOf(modelID); ok && len(meta.ReasoningEfforts) > 0 {
		return meta.ReasoningEfforts, meta.DefaultEffort
	}
	return p.product.effortsFor(modelID), p.product.defaultEffort(modelID)
}

// toChatMessages 把统一消息转换为 wire 消息。
//
// system 与 assistant 正文要过风控指纹改写；user 与 tool 结果**一字不改**——
// 实测不拦，改了会篡改用户原话与要回读给模型看的证据，并白吃上游前缀缓存。
func toChatMessages(messages []llm.Message) []chatMessage {
	out := make([]chatMessage, 0, len(messages))
	for _, m := range messages {
		msg := chatMessage{Role: m.Role, ToolCallID: m.ToolCallID, Name: m.Name}
		content := m.Content
		if m.Role == roleSystem || m.Role == roleAssistant {
			content = rewriteFingerprints(content)
		}
		if !(m.Role == roleAssistant && content == "" && len(m.ToolCalls) > 0) {
			msg.Content = &content
		}
		if len(m.ToolCalls) > 0 {
			msg.ToolCalls = make([]chatToolCall, 0, len(m.ToolCalls))
			for _, tc := range m.ToolCalls {
				msg.ToolCalls = append(msg.ToolCalls, chatToolCall{
					ID:   tc.ID,
					Type: "function",
					Function: chatToolFunction{
						Name:      tc.Name,
						Arguments: tc.Arguments,
					},
				})
			}
		}
		out = append(out, msg)
	}
	return out
}

// toChatTools 把统一工具声明转换为 wire 工具。
func toChatTools(tools []llm.ToolDef) []chatTool {
	if len(tools) == 0 {
		return nil
	}
	out := make([]chatTool, 0, len(tools))
	for _, t := range tools {
		params := t.Parameters
		if len(strings.TrimSpace(string(params))) == 0 {
			params = json.RawMessage("{}")
		}
		out = append(out, chatTool{
			Type: "function",
			Function: chatToolSpec{
				Name:        t.Name,
				Description: t.Description,
				Parameters:  params,
			},
		})
	}
	return out
}

// newChatStream 用上游 SSE 响应体构造流式读取器。
func newChatStream(ctx context.Context, body io.ReadCloser) *chatStream {
	return &chatStream{state: &streamState{
		ctx:   ctx,
		body:  body,
		sse:   newSSEReader(body),
		tools: make(map[int]*toolState),
	}}
}

// chatStream 是 llm.Stream 的实现。
type chatStream struct {
	state *streamState
}

// Next 返回下一条流式事件；流正常结束时返回 io.EOF。
func (s *chatStream) Next() (llm.StreamEvent, error) {
	state := s.state
	for {
		if len(state.pending) > 0 {
			event := state.pending[0]
			state.pending = state.pending[1:]
			return event, nil
		}
		if state.done {
			return llm.StreamEvent{}, io.EOF
		}
		if err := state.ctx.Err(); err != nil {
			return llm.StreamEvent{}, err
		}

		frame, err := state.sse.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				state.finishStream()
				continue
			}
			if state.ctx.Err() != nil {
				return llm.StreamEvent{}, state.ctx.Err()
			}
			return llm.StreamEvent{}, fmt.Errorf("读取流失败: %w", err)
		}
		data := strings.TrimSpace(frame.Data)
		if data == "" {
			continue
		}
		if data == "[DONE]" {
			state.finishStream()
			continue
		}
		if err := state.consume(data); err != nil {
			return llm.StreamEvent{}, err
		}
	}
}

// Close 关闭底层响应体；重复调用安全。
func (s *chatStream) Close() error {
	if s == nil || s.state == nil {
		return nil
	}
	s.state.done = true
	if s.state.body != nil {
		return s.state.body.Close()
	}
	return nil
}

// consume 解析一条 SSE 数据帧并累积待发事件。
func (s *streamState) consume(data string) error {
	var chunk struct {
		Choices []struct {
			Delta struct {
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
				Reasoning        string `json:"reasoning"`
				ToolCalls        []struct {
					Index    int    `json:"index"`
					ID       string `json:"id"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"delta"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage *struct {
			PromptTokens         int `json:"prompt_tokens"`
			CompletionTokens     int `json:"completion_tokens"`
			PromptCacheHitTokens int `json:"prompt_cache_hit_tokens"`
		} `json:"usage"`
		Error *struct {
			Message string `json:"message"`
			Code    any    `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(data), &chunk); err != nil {
		// 上游偶尔下发心跳或非事件行，静默跳过而不是中断整条流。
		return nil
	}

	if chunk.Error != nil && chunk.Error.Message != "" {
		return &core.ProviderError{
			Kind:    core.ErrTransientNetwork,
			Message: "上游流内错误",
			Cause:   fmt.Errorf("%s", chunk.Error.Message),
		}
	}

	for _, choice := range chunk.Choices {
		// 同时兼容 delta.reasoning_content（DeepSeek 系）与 delta.reasoning（部分兼容网关）。
		if reasoning := firstNonEmpty(choice.Delta.ReasoningContent, choice.Delta.Reasoning); reasoning != "" {
			s.pending = append(s.pending, llm.StreamEvent{
				Type: llm.EventReasoningDelta,
				Text: reasoning,
			})
		}
		if choice.Delta.Content != "" {
			s.pending = append(s.pending, llm.StreamEvent{
				Type: llm.EventTextDelta,
				Text: choice.Delta.Content,
			})
		}
		for _, tc := range choice.Delta.ToolCalls {
			s.consumeToolDelta(tc.Index, tc.ID, tc.Function.Name, tc.Function.Arguments)
		}
		if choice.FinishReason != "" {
			s.finish = choice.FinishReason
		}
	}

	if chunk.Usage != nil {
		s.pending = append(s.pending, llm.StreamEvent{
			Type: llm.EventUsage,
			Usage: &llm.Usage{
				InputTokens:     chunk.Usage.PromptTokens,
				OutputTokens:    chunk.Usage.CompletionTokens,
				CacheReadTokens: chunk.Usage.PromptCacheHitTokens,
			},
		})
	}
	return nil
}

// consumeToolDelta 累积一个工具调用分片。
//
// 流式工具调用只有首个分片携带真实 id，后续参数分片只有 index —— 必须按 index 缓存 id，
// 否则同一工具的所有分片会拿到不同的 id，下游按 id 配对工具结果时失败。
func (s *streamState) consumeToolDelta(index int, id, name, args string) {
	state, ok := s.tools[index]
	if !ok {
		state = &toolState{index: index}
		s.tools[index] = state
		s.toolOrder = append(s.toolOrder, index)
	}
	if id != "" {
		state.id = id
	}
	if name != "" {
		state.name = name
	}
	if !state.announced {
		state.args += args
		if state.name != "" {
			state.announced = true
			s.pending = append(s.pending, llm.StreamEvent{
				Type:       llm.EventToolCallStart,
				ToolIndex:  state.index,
				ToolCallID: state.id,
				ToolName:   state.name,
			})
			if state.args != "" {
				s.pending = append(s.pending, llm.StreamEvent{
					Type:       llm.EventToolCallDelta,
					ToolIndex:  state.index,
					ToolCallID: state.id,
					ToolName:   state.name,
					ArgsDelta:  state.args,
				})
				state.args = ""
			}
		}
		return
	}
	if args != "" {
		s.pending = append(s.pending, llm.StreamEvent{
			Type:       llm.EventToolCallDelta,
			ToolIndex:  state.index,
			ToolCallID: state.id,
			ToolName:   state.name,
			ArgsDelta:  args,
		})
	}
}

// finishStream 收尾：补齐未宣告的工具调用并发出唯一的 done 事件。
func (s *streamState) finishStream() {
	for _, index := range s.toolOrder {
		state := s.tools[index]
		if state == nil || state.announced {
			continue
		}
		state.announced = true
		s.pending = append(s.pending, llm.StreamEvent{
			Type:       llm.EventToolCallStart,
			ToolIndex:  state.index,
			ToolCallID: state.id,
			ToolName:   state.name,
		})
		if state.args != "" {
			s.pending = append(s.pending, llm.StreamEvent{
				Type:       llm.EventToolCallDelta,
				ToolIndex:  state.index,
				ToolCallID: state.id,
				ToolName:   state.name,
				ArgsDelta:  state.args,
			})
			state.args = ""
		}
	}
	s.done = true
	if !s.emittedEnd {
		s.emittedEnd = true
		s.pending = append(s.pending, llm.StreamEvent{
			Type:         llm.EventDone,
			FinishReason: s.finish,
		})
	}
}

// explicitResetAtMs 从限流报文里取服务端显式给出的重置时刻；解析不出返回 0。
//
// 两句句式都要认：中国版「将在 2026-09-11 18:08:17 UTC+8 重置」、国际版
// 「reset at 2026-09-17 09:09:36 UTC+8」。时区从报文里捕获而不是硬编码 +8。
func explicitResetAtMs(result *httpResult) int64 {
	if result == nil || result.JSON == nil {
		return 0
	}
	candidates := []string{readString(result.JSON, "msg"), readString(result.JSON, "message")}
	if inner, ok := asObject(result.JSON["error"]); ok {
		candidates = append(candidates, readString(inner, "msg"), readString(inner, "message"))
		if nested, ok := asObject(inner["data"]); ok {
			candidates = append(candidates, readString(nested, "msg"), readString(nested, "message"))
		}
	}
	for _, candidate := range candidates {
		if candidate == "" {
			continue
		}
		if match := resetTimePattern.FindStringSubmatch(candidate); match != nil {
			if parsed := parseZoneTime(match[1], match[2]); parsed > 0 {
				return parsed
			}
		}
	}
	return 0
}

// resetTimePattern 匹配两种重置句式并捕获时刻与时区。
var resetTimePattern = regexp.MustCompile(`(?:将在|reset at)\s+([\d-]+\s+[\d:]+)\s+(UTC[+-]\d+(?::\d+)?)`)

// parseZoneTime 把「2026-09-11 18:08:17」与「UTC+8」组合成毫秒时间戳。
func parseZoneTime(stamp, zone string) int64 {
	offsetHours := 0
	if _, err := fmt.Sscanf(zone, "UTC%d", &offsetHours); err != nil {
		return 0
	}
	zoneMinutes := 0
	if index := strings.Index(zone, ":"); index >= 0 {
		if _, err := fmt.Sscanf(zone[index+1:], "%d", &zoneMinutes); err == nil {
			if offsetHours < 0 {
				zoneMinutes = -zoneMinutes
			}
		}
	}
	location := time.FixedZone(zone, offsetHours*3600+zoneMinutes*60)
	parsed, err := time.ParseInLocation("2006-01-02 15:04:05", strings.Join(strings.Fields(stamp), " "), location)
	if err != nil {
		return 0
	}
	return parsed.UnixMilli()
}
