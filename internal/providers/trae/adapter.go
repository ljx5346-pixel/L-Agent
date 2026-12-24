// Trae SOLO 流式对话适配器。
//
// 翻译自 JetHub（MIT License, Copyright (c) 2026 Jet）的 src/trae-adapter.ts 与
// src/trae.ts（`transformToSOLOBody` / `parseTraeSSELine` / `traeMaxModeFields`）。
//
// # 请求体必须转换，不能透传
//
//   - `stream` 强制 true；注入 `function`（该模型所属通道，见 Provider.channelFor）
//   - `model` 同时写入 `config_name` 与 `model`；内部名后缀 `__dev` 需去除
//   - `messages[].content` 字符串 → `[{type:"text",text:…}]`（数组原样透传，兼容图片）
//   - assistant 的 `tool_calls[].function` → **`function_call`**；无 `name` 的条目剔除
//     （上游 `FunctionCall.Name` 必填）
//   - `tools[].function.parameters` 必须序列化成 **JSON 字符串**（上游要求 string，
//     OpenAI 标准是 object）。空 schema 要补成 `{"type":"object","properties":{}}`：
//     上游对 `type: object` 有硬校验，空对象会被拒（错误码 4027）。
//
// # 响应是 SOLO 自定义 SSE
//
// 事件为 `metadata` / `timing_cost` / `output` / `extra_info` / `token_usage` /
// `done` / `error`；正文在 `output.response`、思考在 `output.reasoning_content`。
// 解析须兼容 `data: {…}` 与 `data:{…}`（实测无空格）两种写法。
//
// # 失败处置
//
//	HTTP 401/403      → 提示重新登录（终态，且不会无限重试）
//	HTTP 429 / 4011   → 限流（短冷却 60 秒）
//	HTTP 4008 / 1005  → 额度 / 套餐权益（24h / 12h 冷却）
//	流内 4006         → 请求体过大：确定性失败，不重试，提示压缩或减图
//	流内 error 帧      → 按结构化码分类抛出，不会被读成「成功但没内容」
//	空流（零个事件）   → 归临时故障（可重试），不能当成空回答
package trae

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/llm"
	"github.com/ljx5346-pixel/L-Agent/internal/providers/core"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// maxPromptTokens 是 Max 模式的提示词预算（936K）：1M 总窗口里给输出留位。
//
// 936K < 1M 是刻意的 —— 给输出留出空间，否则长上下文 + 长输出必然溢出。
const maxPromptTokens = 936_000

// maxChatOutputTokens 是 Max 模式下的输出上限兜底（远端 `__max` 明细可能更高）。
const maxChatOutputTokens = 64_000

// rateLimitRetryAfter 是流内 4011 频率限流的建议退避时长。
const rateLimitRetryAfter = 60 * time.Second

// traeChatRequest 是发往 `/api/agent/v3/llm_utils_chat` 的请求体（SOLO 形状）。
type traeChatRequest struct {
	Model           string          `json:"model"`
	ConfigName      string          `json:"config_name"`
	Function        string          `json:"function"`
	Messages        []traeMessage   `json:"messages"`
	Tools           []traeTool      `json:"tools,omitempty"`
	ToolChoice      any             `json:"tool_choice,omitempty"`
	Stream          bool            `json:"stream"`
	MaxTokens       int             `json:"max_tokens,omitempty"`
	Temperature     *float64        `json:"temperature,omitempty"`
	Stop            []string        `json:"stop,omitempty"`
	ReasoningEffort string          `json:"reasoning_effort,omitempty"`
	AutoSelection   *traeAutoSelect `json:"model_auto_selection,omitempty"`
	SelectionStrat  string          `json:"model_selection_strategy,omitempty"`
	ModeType        int             `json:"mode_type,omitempty"`
	ContextSize     int             `json:"context_window_size,omitempty"`
	PromptMaxTokens int             `json:"prompt_max_tokens,omitempty"`
}

// traeAutoSelect 是 Max 模式的自动选模策略。
//
// 上游按 `strategy=max` + `model_auto_selection.strategy=max` 判定「这是 Max 会话」，
// 缺了它们只会被当成常规会话、按 200K 校验，然后拒绝 1M 的输入。
type traeAutoSelect struct {
	Strategy               string  `json:"strategy"`
	FallbackToAdvanceModel *string `json:"fallback_to_advance_model"`
	EntitlementID          *string `json:"entitlement_id"`
}

// traeMessage 是 SOLO 请求体里的单条消息。
//
// `Content` 用 `any`：字符串会转成 `[{type:"text",…}]`，数组（多模态）原样透传。
type traeMessage struct {
	Role       string         `json:"role"`
	Content    any            `json:"content,omitempty"`
	ToolCalls  []traeToolCall `json:"tool_calls,omitempty"`
	ToolCallID string         `json:"tool_call_id,omitempty"`
	Name       string         `json:"name,omitempty"`
}

// traeTool 是工具声明。
type traeTool struct {
	Type     string       `json:"type"`
	Function traeToolFunc `json:"function"`
}

// traeToolFunc 是工具声明的函数体；`Parameters` 必须是**字符串**（上游要求）。
type traeToolFunc struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Parameters  string `json:"parameters,omitempty"`
}

// traeToolCall 表示 assistant 历史里的工具调用（SOLO 字段名是 `function_call`）。
type traeToolCall struct {
	ID           string        `json:"id,omitempty"`
	Type         string        `json:"type,omitempty"`
	FunctionCall *traeCallFunc `json:"function_call,omitempty"`
}

// traeCallFunc 是工具调用的名称与参数。
type traeCallFunc struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments,omitempty"`
}

// stream 发起一次 SOLO 流式对话。
func (p *Provider) stream(
	ctx context.Context,
	acc store.ProviderAccount,
	cred core.Credential,
	req llm.ChatRequest,
) (llm.Stream, error) {
	decoded, err := core.UnmarshalCredential[traeCredential](cred)
	if err != nil {
		return nil, core.NewAuthExpiredError(providerID, acc.ID, "",
			"本地凭据无法解析，请在渠道中心重新登录该账号", err)
	}
	if strings.TrimSpace(req.Model) == "" {
		return nil, &core.ProviderError{
			Kind:         core.ErrProviderNotFound,
			Provider:     providerID,
			AccountID:    acc.ID,
			Message:      "请求缺少模型标识",
			FriendlyHint: "请先在模型选择器里选择 Trae 的可用模型",
		}
	}
	if decoded.isExpired(p.now().UnixMilli()) {
		return nil, core.NewAuthExpiredError(providerID, acc.ID, "",
			"账号登录态已过期，请等待静默续期完成或重新登录", nil)
	}

	body, err := p.buildChatBody(req)
	if err != nil {
		return nil, err
	}

	resp, err := p.openChat(ctx, decoded, body)
	if err != nil {
		return nil, err
	}
	if isSuccessStatus(resp.StatusCode) {
		return newSoloStream(resp.Body, req.Model, p.now), nil
	}

	detail := readAndClose(resp.Body)
	failure := describeChatFailure(resp.StatusCode, detail, req.Model, p.now())
	if !core.IsAuthExpired(failure) {
		return nil, failure
	}
	// 令牌可能刚过期而 refresh 仍有效：续期一次再重发，仍失败才如实抛出。
	refreshed, refreshErr := p.refreshCredential(ctx, acc, decoded)
	if refreshErr != nil {
		return nil, failure
	}
	resp, err = p.openChat(ctx, refreshed, body)
	if err != nil {
		return nil, err
	}
	if !isSuccessStatus(resp.StatusCode) {
		return nil, describeChatFailure(resp.StatusCode, readAndClose(resp.Body), req.Model, p.now())
	}
	return newSoloStream(resp.Body, req.Model, p.now), nil
}

// refreshCredential 走既有 Refresh 路径换取新凭据，返回解码后的新凭据。
func (p *Provider) refreshCredential(
	ctx context.Context,
	acc store.ProviderAccount,
	cred traeCredential,
) (traeCredential, error) {
	raw, err := core.MarshalCredential(cred)
	if err != nil {
		return traeCredential{}, err
	}
	res, err := p.Refresh(ctx, acc, raw)
	if err != nil {
		return traeCredential{}, err
	}
	if len(res.Credential) == 0 {
		return cred, nil
	}
	return core.UnmarshalCredential[traeCredential](res.Credential)
}

// openChat 打 SOLO 对话端点。
func (p *Provider) openChat(
	ctx context.Context,
	cred traeCredential,
	body []byte,
) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		joinURL(agentHost, chatPath), bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("构造对话请求失败: %w", err)
	}
	for key, value := range soloHeaders(cred, true) {
		req.Header.Set(key, value)
	}
	resp, err := p.httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, core.NewTransientNetworkError(providerID, 0, true,
			"连接 Trae 推理端点失败，请检查网络或代理后重试", err)
	}
	return resp, nil
}

// buildChatBody 组装并转换请求体（OpenAI 形状 → SOLO 形状）。
func (p *Provider) buildChatBody(req llm.ChatRequest) ([]byte, error) {
	model := stripInternalSuffix(req.Model)
	payload := traeChatRequest{
		Model:       model,
		ConfigName:  model,
		Function:    p.channelFor(req.Model),
		Messages:    toTraeMessages(req.Messages),
		Tools:       toTraeTools(req.Tools),
		ToolChoice:  normalizeToolChoice(req.Tools),
		Stream:      true,
		MaxTokens:   clampMaxTokens(req.MaxTokens),
		Temperature: req.Temperature,
		Stop:        req.Stop,
	}
	// 推理强度原样透传：取值来自远端 `reasoning_effort_config.options` 的字符串，
	// 不做白名单校验 —— 校验只会把「远端新增档位」变成静默丢弃。
	if effort := strings.TrimSpace(req.ReasoningEffort); effort != "" {
		payload.ReasoningEffort = effort
	}
	// Max 模式：只有远端标记了 `max_mode` 的模型才注入，且必须在 clamp **之后**
	// 覆盖 max_tokens（Max 会话的输出上限由远端 `__max` 明细声明）。
	if p.maxModeFor(req.Model) {
		payload.AutoSelection = &traeAutoSelect{Strategy: "max"}
		payload.SelectionStrat = "max"
		payload.ModeType = 1
		payload.ContextSize = maxContextTokens
		payload.PromptMaxTokens = maxPromptTokens
		payload.MaxTokens = maxChatOutputTokens
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("编码请求体失败: %w", err)
	}
	return raw, nil
}

// stripInternalSuffix 去掉上游内部模型名的 `__dev` / `__max` 后缀。
func stripInternalSuffix(model string) string {
	if index := strings.Index(model, "__"); index > 0 {
		return model[:index]
	}
	return model
}

// toTraeMessages 把统一消息转成 SOLO 形状。
//
// 消息序列化必须**先**做（把 tool_calls / role:tool 转成 SOLO 认识的字段），
// 再交给 content 规范化：原样透传原生块会让模型看不到自己调用过什么、也永远
// 看不到工具返回值（于是反复请求同一个工具或凭空编造结果，且**全程无报错**）。
func toTraeMessages(msgs []llm.Message) []traeMessage {
	out := make([]traeMessage, 0, len(msgs))
	for _, item := range msgs {
		msg := traeMessage{
			Role:       item.Role,
			ToolCallID: item.ToolCallID,
			Name:       item.Name,
		}
		// assistant 仅发起工具调用且正文为空时省略 content。
		if !(item.Role == llm.RoleAssistant && item.Content == "" && len(item.ToolCalls) > 0) {
			msg.Content = textParts(item.Content)
		}
		calls := make([]traeToolCall, 0, len(item.ToolCalls))
		for _, call := range item.ToolCalls {
			// 无 name 的条目必须剔除：上游 `FunctionCall.Name` 必填。
			if strings.TrimSpace(call.Name) == "" {
				continue
			}
			calls = append(calls, traeToolCall{
				ID:           call.ID,
				Type:         "function",
				FunctionCall: &traeCallFunc{Name: call.Name, Arguments: call.Arguments},
			})
		}
		if len(calls) > 0 {
			msg.ToolCalls = calls
		}
		out = append(out, msg)
	}
	return out
}

// textParts 把字符串正文转成 SOLO 的 `[{type:"text",text:…}]` 数组。
func textParts(content string) []map[string]string {
	return []map[string]string{{"type": "text", "text": content}}
}

// toTraeTools 把工具声明转成 SOLO 形状：`parameters` 必须序列化成 JSON 字符串。
//
// 空 schema 一律补成 `{"type":"object","properties":{}}`：上游硬校验
// `type: object`，空对象 `{}` 会被拒（错误码 4027，且 HTTP 仍是 200）。
func toTraeTools(tools []llm.ToolDef) []traeTool {
	if len(tools) == 0 {
		return nil
	}
	out := make([]traeTool, 0, len(tools))
	for _, tool := range tools {
		params := bytes.TrimSpace(tool.Parameters)
		if len(params) == 0 {
			params = []byte(`{"type":"object","properties":{}}`)
		}
		out = append(out, traeTool{
			Type: "function",
			Function: traeToolFunc{
				Name:        tool.Name,
				Description: tool.Description,
				Parameters:  string(params),
			},
		})
	}
	return out
}

// normalizeToolChoice 归一化 `tool_choice`（SOLO 认字符串形态）。
//
// 无工具时不发该字段；有工具时发 `auto`（缺省语义相同，显式下发更接近客户端行为）。
func normalizeToolChoice(tools []llm.ToolDef) any {
	if len(tools) == 0 {
		return nil
	}
	return "auto"
}

// describeChatFailure 把非 2xx 对话响应归成渠道标准错误。
//
// 冷却时长一律走 `cooldownFor` 那张表（而不是就地写死）：额度类与限流类的自然恢复
// 周期差好几个量级，写死一个值必然有一边是错的。冷却时刻通过 core 标准错误的
// `RetryAfter` / `ResetAt` 交给账号池，由它在选号时跳过该模型上的这个账号。
func describeChatFailure(status int, detail, modelID string, now time.Time) error {
	kind := classifyHTTPError(status, detail)
	hint := redactSecrets(truncateRunes(strings.TrimSpace(detail), 200))
	cooldown := cooldownFor(kind)
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return core.NewAuthExpiredError(providerID, "", "",
			"Trae 拒绝了本次请求（"+hint+"），请在渠道中心重新登录该账号", nil)
	case kind == errorQuotaExceeded:
		return core.NewQuotaExhaustedError(providerID, "", modelID,
			resetAt(now, cooldown),
			"该账号的 Trae 额度已耗尽（"+hint+"），请等待额度重置或切换其它账号", nil)
	case kind == errorHardPlan:
		return core.NewQuotaExhaustedError(providerID, "", modelID,
			resetAt(now, cooldown),
			"当前套餐不包含模型 "+modelID+"（"+hint+"），请换一个模型或切换账号", nil)
	case kind == errorSoftRate:
		return core.NewRateLimitError(providerID, modelID, cooldown, 0,
			"请求触发 Trae 频率限流（"+hint+"），系统将退避重试或切换账号", nil)
	case status >= 500:
		return core.NewTransientNetworkError(providerID, status, false,
			"Trae 服务暂时不可用（"+hint+"），系统将自动退避重试", nil)
	default:
		return &core.ProviderError{
			Provider:     providerID,
			ModelID:      modelID,
			StatusCode:   status,
			Message:      "请求被 Trae 拒绝：" + hint,
			FriendlyHint: "请求参数被上游拒绝（" + hint + "），请检查模型与工具定义",
		}
	}
}

// resetAt 由「现在 + 冷却时长」算出解禁时刻（Unix 毫秒）；冷却为 0 时返回 0。
//
// 返回 0 的语义是「本次失败不应该写冷却」（会话死亡只能重登，冷却无意义），
// 而不是「立即解禁」。
func resetAt(now time.Time, cooldown time.Duration) int64 {
	if cooldown <= 0 {
		return 0
	}
	return now.Add(cooldown).UnixMilli()
}

// readAndClose 读取并关闭响应体，返回抹掉令牌后的截断文本。
func readAndClose(body io.ReadCloser) string {
	if body == nil {
		return ""
	}
	defer func() { _ = body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(body, maxResponseBytes))
	if err != nil {
		return ""
	}
	return redactSecrets(truncateRunes(strings.TrimSpace(string(raw)), 400))
}

// soloStream 把 SOLO 自定义 SSE 转成 llm.StreamEvent 序列。
type soloStream struct {
	body    io.ReadCloser
	reader  *soloLineReader
	modelID string
	now     func() time.Time

	pending  []llm.StreamEvent
	tools    map[int]*soloToolState
	finish   string
	done     bool
	sawEvent bool
	closed   sync.Once
}

// soloToolState 记录单个工具调用索引的聚合状态。
type soloToolState struct {
	index   int
	id      string
	name    string
	started bool
	argsBuf string
}

// newSoloStream 用上游响应体创建流式读取器。
func newSoloStream(body io.ReadCloser, modelID string, now func() time.Time) *soloStream {
	if now == nil {
		now = time.Now
	}
	return &soloStream{
		body:    body,
		reader:  newSoloLineReader(body),
		modelID: modelID,
		now:     now,
		tools:   make(map[int]*soloToolState),
	}
}

// Next 返回下一条流式事件；流正常结束时返回 io.EOF。
func (s *soloStream) Next() (llm.StreamEvent, error) {
	for {
		if len(s.pending) > 0 {
			event := s.pending[0]
			s.pending = s.pending[1:]
			return event, nil
		}
		if s.done {
			return llm.StreamEvent{}, io.EOF
		}

		eventName, data, err := s.reader.next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				// 空流（一个事件都没有）是上游故障，不能当成「回答为空」：那会让用户
				// 看到毫无线索的空回复，且不触发任何重试。
				if !s.sawEvent {
					return llm.StreamEvent{}, core.NewTransientNetworkError(providerID, 0, false,
						"上游未返回任何流式事件（空响应，可重试），请稍后重试", nil)
				}
				s.finishStream()
				continue
			}
			return llm.StreamEvent{}, err
		}
		if eventName == "" && data == "" {
			continue
		}
		s.sawEvent = true

		if consumeErr := s.consumeEvent(eventName, data); consumeErr != nil {
			return llm.StreamEvent{}, consumeErr
		}
	}
}

// consumeEvent 处理单条 SOLO 事件。
func (s *soloStream) consumeEvent(eventName, data string) error {
	if data == "[DONE]" {
		s.finishStream()
		return nil
	}
	switch eventName {
	case "error":
		code, message := parseStreamError(data)
		return s.streamFailure(code, message)
	case "output":
		return s.consumeOutput(data)
	case "token_usage":
		s.consumeUsage(data)
	case "done":
		var payload struct {
			FinishReason string `json:"finish_reason"`
		}
		if err := json.Unmarshal([]byte(data), &payload); err == nil && payload.FinishReason != "" {
			s.finish = payload.FinishReason
		}
	case "metadata", "timing_cost", "extra_info":
		// 元信息事件：不产出内容，但已计入「收到过事件」（避免空流误判）。
	}
	return nil
}

// consumeOutput 处理正文/思考/工具调用增量。
func (s *soloStream) consumeOutput(data string) error {
	var payload struct {
		Response         string            `json:"response"`
		ReasoningContent string            `json:"reasoning_content"`
		ToolCalls        []json.RawMessage `json:"tool_calls"`
	}
	if err := json.Unmarshal([]byte(data), &payload); err != nil {
		return fmt.Errorf("trae: 解析流式数据失败: %w", err)
	}
	if payload.ReasoningContent != "" {
		s.pending = append(s.pending, llm.StreamEvent{
			Type: llm.EventReasoningDelta,
			Text: payload.ReasoningContent,
		})
	}
	if payload.Response != "" {
		s.pending = append(s.pending, llm.StreamEvent{
			Type: llm.EventTextDelta,
			Text: payload.Response,
		})
	}
	for index, raw := range payload.ToolCalls {
		s.consumeToolCall(index, raw)
	}
	return nil
}

// consumeToolCall 解析单条 SOLO tool_call 增量。
//
// 内层字段名是 `function_call`（不是 `function`），并带 SOLO 专属的 `namespace` /
// `partial_arguments` —— 后者必须清理掉，只留标准 `{name, arguments}`。
func (s *soloStream) consumeToolCall(fallbackIndex int, raw json.RawMessage) {
	obj := asObject(raw)
	if obj == nil {
		return
	}
	index := fallbackIndex
	if parsed := readInt(obj, "index"); parsed > 0 {
		index = int(parsed)
	}
	id := firstNonEmpty(readString(obj, "id"), readString(obj, "tool_call_id"))
	functionCall := asObject(readRaw(obj, "function_call"))
	if functionCall == nil {
		functionCall = asObject(readRaw(obj, "function"))
	}
	name := readString(functionCall, "name")
	arguments := firstNonEmpty(
		readString(functionCall, "arguments"),
		readString(obj, "partial_arguments"),
		readString(functionCall, "partial_arguments"))

	state, ok := s.tools[index]
	if !ok {
		state = &soloToolState{index: index}
		s.tools[index] = state
	}
	if id != "" {
		state.id = id
	}
	if name != "" {
		state.name = name
	}
	if !state.started {
		state.argsBuf += arguments
		if state.name == "" {
			return
		}
		state.started = true
		s.pending = append(s.pending, llm.StreamEvent{
			Type:       llm.EventToolCallStart,
			ToolIndex:  state.index,
			ToolCallID: state.id,
			ToolName:   state.name,
		})
		if state.argsBuf != "" {
			s.pending = append(s.pending, llm.StreamEvent{
				Type:       llm.EventToolCallDelta,
				ToolIndex:  state.index,
				ToolCallID: state.id,
				ToolName:   state.name,
				ArgsDelta:  state.argsBuf,
			})
			state.argsBuf = ""
		}
		return
	}
	if arguments != "" {
		s.pending = append(s.pending, llm.StreamEvent{
			Type:       llm.EventToolCallDelta,
			ToolIndex:  state.index,
			ToolCallID: state.id,
			ToolName:   state.name,
			ArgsDelta:  arguments,
		})
	}
}

// consumeUsage 处理 token_usage 事件。
//
// ⚠️ 缓存命中必须从 `cache_read_input_tokens` / `cache_creation_input_tokens` 读取：
// 只读 prompt/completion 会把这两个字段整对丢弃，界面上缓存命中率于是恒为 0
// （不是「少一个数字」，而是稳定错误）。
func (s *soloStream) consumeUsage(data string) {
	var payload struct {
		PromptTokens             int `json:"prompt_tokens"`
		CompletionTokens         int `json:"completion_tokens"`
		CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
		CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	}
	if err := json.Unmarshal([]byte(data), &payload); err != nil {
		return
	}
	s.pending = append(s.pending, llm.StreamEvent{
		Type: llm.EventUsage,
		Usage: &llm.Usage{
			InputTokens:      payload.PromptTokens,
			OutputTokens:     payload.CompletionTokens,
			CacheReadTokens:  payload.CacheReadInputTokens,
			CacheWriteTokens: payload.CacheCreationInputTokens,
		},
	})
}

// streamFailure 把流内 error 帧归成标准错误。
//
// 顺序不可颠倒：先按**结构化码**判类别（码就是证据），表外码才退回文案兜底。
// 归错方向的代价不对称 —— 把额度耗尽判成临时故障会让已耗尽的账号被反复重试；
// 把体积超限判成可重试会把同一个巨型请求体原样重发多次。
func (s *soloStream) streamFailure(code int, message string) error {
	detail := redactSecrets(strings.TrimSpace(message))
	if code == streamPayloadTooLargeCode {
		// 体积超限是**确定性**失败：不重试（重试只会重发同一个巨型请求体），
		// 且提示要可操作（压缩上下文 / 减少图片），而不是含糊的「运行失败」。
		return &core.ProviderError{
			Provider:     providerID,
			ModelID:      s.modelID,
			StatusCode:   http.StatusRequestEntityTooLarge,
			Message:      "本次请求体积超出上游限制",
			FriendlyHint: "本次请求内容过大（图片或历史过多），请压缩上下文或减少图片后重试",
			Cause:        errors.New(detail),
		}
	}
	// 流内码优先查表（码是上游枚举值，本身就是证据，不要求文案里的 plan 关键词）。
	kind, inTable := classifyStreamCode(code)
	if !inTable {
		// 表外码：退回文案表兜底（与 HTTP 层同源，不另写一张表）。
		kind = classifyHTTPError(0, codeLabel(code)+" "+detail)
	}
	cooldown := cooldownFor(kind)
	switch kind {
	case errorQuotaExceeded:
		return core.NewQuotaExhaustedError(providerID, "", s.modelID,
			resetAt(s.now(), cooldown),
			"该账号今日 Trae 额度已用尽，请等待重置或切换其它账号", errors.New(detail))
	case errorHardPlan:
		return core.NewQuotaExhaustedError(providerID, "", s.modelID,
			resetAt(s.now(), cooldown),
			"当前套餐不包含模型 "+s.modelID+"，请换一个模型或切换账号", errors.New(detail))
	case errorSoftRate:
		return core.NewRateLimitError(providerID, s.modelID, cooldown, 0,
			"请求触发 Trae 频率限流，系统将退避重试", errors.New(detail))
	case errorSessionDead:
		return core.NewAuthExpiredError(providerID, "", codeLabel(code),
			"Trae 会话已失效，请在渠道中心重新登录该账号", errors.New(detail))
	}
	return core.NewTransientNetworkError(providerID, http.StatusBadGateway, false,
		"上游流式响应返回错误："+detail, errors.New(detail))
}

// parseStreamError 解析流内 error 帧的码与文案。
//
// `code` 可能是数字也可能是字符串；`message` 常常是空串（此时码是唯一线索，
// 故分类必须走结构化码入口，不能靠文案）。
func parseStreamError(data string) (int, string) {
	obj := asObject(json.RawMessage(data))
	if obj == nil {
		return 0, strings.TrimSpace(data)
	}
	return int(readInt(obj, "code")), firstNonEmpty(readString(obj, "message"), readString(obj, "msg"))
}

// codeLabel 把错误码格式化成可读文本（0 表示没有码）。
func codeLabel(code int) string {
	if code == 0 {
		return ""
	}
	return "code=" + strconv.Itoa(code)
}

// finishStream 补齐未开始的工具调用与结束事件。
func (s *soloStream) finishStream() {
	indices := make([]int, 0, len(s.tools))
	for index, state := range s.tools {
		if !state.started {
			indices = append(indices, index)
		}
	}
	sort.Ints(indices)
	for _, index := range indices {
		state := s.tools[index]
		state.started = true
		s.pending = append(s.pending, llm.StreamEvent{
			Type:       llm.EventToolCallStart,
			ToolIndex:  state.index,
			ToolCallID: state.id,
			ToolName:   state.name,
		})
		if state.argsBuf != "" {
			s.pending = append(s.pending, llm.StreamEvent{
				Type:       llm.EventToolCallDelta,
				ToolIndex:  state.index,
				ToolCallID: state.id,
				ToolName:   state.name,
				ArgsDelta:  state.argsBuf,
			})
			state.argsBuf = ""
		}
	}
	s.done = true
	s.pending = append(s.pending, llm.StreamEvent{
		Type:         llm.EventDone,
		FinishReason: s.finish,
	})
}

// Close 关闭上游响应体，重复调用安全。
func (s *soloStream) Close() error {
	var err error
	s.closed.Do(func() {
		if s.body != nil {
			err = s.body.Close()
		}
	})
	return err
}

// soloLineReader 把 SSE 行流聚合成 (event, data) 对。
type soloLineReader struct {
	scanner *bufio.Scanner
}

// newSoloLineReader 创建 SSE 行读取器。
func newSoloLineReader(body io.Reader) *soloLineReader {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 64*1024), sseMaxLineBytes)
	return &soloLineReader{scanner: scanner}
}

// next 读取下一条完整的 SSE 事件；流结束时返回 io.EOF。
//
// 兼容 `data: {…}` 与 `data:{…}`（实测无空格）：切分后只去掉一个前导空格。
func (r *soloLineReader) next() (string, string, error) {
	var (
		eventName string
		dataLines []string
		hasField  bool
	)
	for r.scanner.Scan() {
		line := strings.TrimSuffix(r.scanner.Text(), "\r")
		if line == "" {
			if hasField || len(dataLines) > 0 {
				return eventName, strings.Join(dataLines, "\n"), nil
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, value, found := strings.Cut(line, ":")
		if !found {
			field = line
			value = ""
		} else {
			value = strings.TrimPrefix(value, " ")
		}
		hasField = true
		switch field {
		case "event":
			eventName = value
		case "data":
			dataLines = append(dataLines, value)
		}
	}
	if err := r.scanner.Err(); err != nil {
		return "", "", fmt.Errorf("trae: 读取流失败: %w", err)
	}
	if hasField || len(dataLines) > 0 {
		return eventName, strings.Join(dataLines, "\n"), nil
	}
	return "", "", io.EOF
}
