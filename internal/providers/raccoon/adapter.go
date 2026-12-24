// Raccoon 流式对话适配器（OpenAI 兼容 SSE）。
//
// 翻译自 JetHub（MIT License, Copyright (c) 2026 Jet）的 src/raccoon-adapter.ts。
//
// # 协议
//
//	POST /api/web/llm/v2/chat/completions
//	标准 OpenAI SSE：`data: {choices:[{delta:{content,reasoning_content,tool_calls}}]}`，
//	流末 `data: [DONE]`；用量在 `usage` 字段。
//
// # 三处必须做对的地方
//
//   - **思考开关只有一条有效通道**：`extra_body.thinking.type`（`enabled` / `disabled`）。
//     `reasoning_effort` 被服务端接受但实测无任何效果；`extra_body.enable_thinking`、
//     双层 `extra_body`、顶层 `thinking` 全部无效。故档位映射只走这一条。
//   - **`tools` 必须真的下发到请求体顶层**：Qoder / TRAE 都因漏发而让模型在正文里
//     用 XML 文本臆造工具调用，harness 认不出 → 任务终止。判据是「响应里有结构化
//     `tool_calls`」，不是「模型说它想调用工具」。
//   - **`max_tokens` 必须夹两处**：声明值（宿主每轮回传）与请求体（调用方可塞大值），
//     上游硬校验 1..65536 且该 model group 没有 fallback。
//
// # 失败处置（与参考实现逐格同构）
//
//	401/403  → auth：只换号，**绝不写冷却**（写冷却会让网关故障放大成全渠道被封）
//	14018 等 → quota：换号 + 24 小时
//	429      → rate：换号 + 至少 3 小时（Retry-After 更长时按它）
//	其余 4xx → other：不换号，按原错误抛出（请求本身有问题，换谁都会失败）
package raccoon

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
	"strings"
	"sync"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/llm"
	"github.com/ljx5346-pixel/L-Agent/internal/providers/core"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// failureClass 是失败类别（「要不要换号」与「要不要写冷却」是两件事，故分两个判据）。
type failureClass string

const (
	// classQuota 表示额度耗尽：换号 + 24 小时冷却。
	classQuota failureClass = "quota"
	// classRate 表示限流：换号 + 至少 3 小时冷却。
	classRate failureClass = "rate"
	// classAuth 表示认证失败：只换号，**绝不写冷却**。
	classAuth failureClass = "auth"
	// classOther 表示其余 4xx：不换号，按原错误抛出。
	classOther failureClass = "other"
)

// raccoonChatRequest 是发往 chat/completions 的请求体。
type raccoonChatRequest struct {
	Model       string            `json:"model"`
	Messages    []raccoonMessage  `json:"messages"`
	Tools       []raccoonTool     `json:"tools,omitempty"`
	Stream      bool              `json:"stream"`
	MaxTokens   int               `json:"max_tokens,omitempty"`
	Temperature *float64          `json:"temperature,omitempty"`
	Stop        []string          `json:"stop,omitempty"`
	ExtraBody   *raccoonExtraBody `json:"extra_body,omitempty"`
}

// raccoonExtraBody 是思考开关的载体（**必须**嵌在这一层，放顶层会被忽略）。
type raccoonExtraBody struct {
	Thinking *raccoonThinking `json:"thinking,omitempty"`
}

// raccoonThinking 是思考开关（`enabled` / `disabled` / `adaptive`）。
type raccoonThinking struct {
	Type string `json:"type"`
}

// raccoonMessage 是请求体里的单条消息。
type raccoonMessage struct {
	Role       string            `json:"role"`
	Content    *string           `json:"content,omitempty"`
	ToolCalls  []raccoonToolCall `json:"tool_calls,omitempty"`
	ToolCallID string            `json:"tool_call_id,omitempty"`
	Name       string            `json:"name,omitempty"`
}

// raccoonTool 是工具声明。
type raccoonTool struct {
	Type     string          `json:"type"`
	Function raccoonToolFunc `json:"function"`
}

// raccoonToolFunc 是工具声明的函数体。
type raccoonToolFunc struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

// raccoonToolCall 表示请求消息里的工具调用或流内增量。
type raccoonToolCall struct {
	Index    int           `json:"index,omitempty"`
	ID       string        `json:"id,omitempty"`
	Type     string        `json:"type,omitempty"`
	Function raccoonCallFn `json:"function"`
}

// raccoonCallFn 是工具调用的名称与参数增量。
type raccoonCallFn struct {
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
}

// thinkingExtraBody 把档位映射成 `extra_body` 内容。
//
// 未传档位时返回 nil（不发该字段），保持服务端默认行为 —— 实测默认就是开启，
// 故与 `on` 等价，但少发一个字段更稳。
//
// 只有明确的「关闭」才关；未知档位一律按开启处理（宁可多思考，也不静默关掉 ——
// 用户看不到思考内容会以为模型坏了）。
func thinkingExtraBody(effort string) *raccoonExtraBody {
	trimmed := strings.TrimSpace(effort)
	if trimmed == "" {
		return nil
	}
	kind := "enabled"
	if trimmed == effortOff {
		kind = "disabled"
	}
	return &raccoonExtraBody{Thinking: &raccoonThinking{Type: kind}}
}

// stream 发起一次流式对话。
//
// 调用预算记账点必须在**真正发请求**的那一处（`openChat`）：续期重发、换号重发的
// 每一次都是真调用；而记在这里之外会把被本地冷却挡掉、根本没发出去的请求也算进去。
func (p *Provider) stream(
	ctx context.Context,
	acc store.ProviderAccount,
	cred core.Credential,
	req llm.ChatRequest,
) (llm.Stream, error) {
	decoded, err := core.UnmarshalCredential[credential](cred)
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
			FriendlyHint: "请先在模型选择器里选择小浣熊的可用模型",
		}
	}
	// 上游已下架旧版无后缀 ID，旧会话继续沿用时会报 100004 param model unsupport，
	// 在发请求前自动映射到当前同族版本。
	if req.Model == "sn-deepseek-v4-1-flash" {
		req.Model = "sn-deepseek-v4-1-flash-1017"
	}
	if decoded.isExpired(p.now().UnixMilli()) {
		return nil, core.NewAuthExpiredError(providerID, acc.ID, "",
			"账号登录态已过期，请等待静默续期完成或重新登录", nil)
	}
	// IAM 令牌须先完成业务会话确认，否则对话回 400 iam_confirm_required。
	// 忽略返回值：确认失败时由下面的对话请求给出更准确的 200901 错误。
	p.ensureSessionConfirmed(ctx, decoded)

	// 调用预算记账点必须在**真正发请求**的那一处：续期重发、换号重发的每一次都是
	// 真调用；而在这里之外记会把被本地冷却挡掉、根本没发出去的请求也算进去。
	p.budget.Record(acc.ID)

	body, err := p.buildChatBody(req)
	if err != nil {
		return nil, err
	}

	resp, err := p.openChat(ctx, decoded, body)
	if err != nil {
		return nil, err
	}
	// 401/403 时续期一次并重发（该产品有 refresh_token 轮换）。
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		detail := readAndClose(resp.Body)
		refreshed, refreshErr := p.refreshCredential(ctx, acc, decoded)
		if refreshErr != nil {
			return nil, p.failures(acc.ID, resp.StatusCode, detail, req.Model, retryAfterOf(resp.Header))
		}
		resp, err = p.openChat(ctx, refreshed, body)
		if err != nil {
			return nil, err
		}
		if !isSuccessStatus(resp.StatusCode) {
			return nil, p.failures(acc.ID, resp.StatusCode, readAndClose(resp.Body), req.Model, retryAfterOf(resp.Header))
		}
		return newOpenAIStream(resp.Body, req.Model), nil
	}
	if !isSuccessStatus(resp.StatusCode) {
		return nil, p.failures(acc.ID, resp.StatusCode, readAndClose(resp.Body), req.Model, retryAfterOf(resp.Header))
	}
	return newOpenAIStream(resp.Body, req.Model), nil
}

// failures 把非 2xx 响应归成标准错误，并同步调用预算的清理。
//
// ⚠️ 上游**真的**回了 429 ⇒ 该账号已被判「异常调用」并封禁，窗口计数已无意义
// （封禁期内的旧时间戳只会让解封后立刻再次触顶），故清零后按解封后的新窗口重新计。
func (p *Provider) failures(
	accountID string,
	status int,
	detail, modelID string,
	retryAfter time.Duration,
) error {
	if classifyFailure(detail, status) == classRate {
		p.budget.Reset(accountID)
	}
	return describeChatFailure(status, detail, modelID, retryAfter, p.now())
}

// refreshCredential 走既有 Refresh 路径换取新凭据，返回解码后的新凭据。
func (p *Provider) refreshCredential(
	ctx context.Context,
	acc store.ProviderAccount,
	cred credential,
) (credential, error) {
	raw, err := core.MarshalCredential(cred)
	if err != nil {
		return credential{}, err
	}
	res, err := p.Refresh(ctx, acc, raw)
	if err != nil {
		return credential{}, err
	}
	if len(res.Credential) == 0 {
		return cred, nil
	}
	return core.UnmarshalCredential[credential](res.Credential)
}

// openChat 打对话端点。
func (p *Provider) openChat(
	ctx context.Context,
	cred credential,
	body []byte,
) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		buildEndpoint(llmPrefix, chatPath), bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("构造对话请求失败: %w", err)
	}
	for key, value := range headers(cred, true) {
		req.Header.Set(key, value)
	}
	req.Header.Set("Accept", "text/event-stream")
	resp, err := p.httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, core.NewTransientNetworkError(providerID, 0, true,
			"连接小浣熊推理端点失败，请检查网络或代理后重试", err)
	}
	return resp, nil
}

// buildChatBody 组装请求体。
func (p *Provider) buildChatBody(req llm.ChatRequest) ([]byte, error) {
	payload := raccoonChatRequest{
		Model:    req.Model,
		Messages: toRaccoonMessages(req.Messages),
		Tools:    toRaccoonTools(req.Tools),
		Stream:   true,
		// 请求体这一腿也必须夹：调用方可塞 999999，上游会把整轮打成 400。
		MaxTokens:   clampMaxTokens(req.MaxTokens),
		Temperature: req.Temperature,
		Stop:        req.Stop,
		ExtraBody:   thinkingExtraBody(req.ReasoningEffort),
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("编码请求体失败: %w", err)
	}
	return raw, nil
}

// toRaccoonMessages 把统一消息转成 wire 形态。
func toRaccoonMessages(msgs []llm.Message) []raccoonMessage {
	out := make([]raccoonMessage, 0, len(msgs))
	for _, item := range msgs {
		msg := raccoonMessage{
			Role:       item.Role,
			ToolCallID: item.ToolCallID,
			Name:       item.Name,
		}
		// assistant 仅发起工具调用且正文为空时省略 content。
		if !(item.Role == llm.RoleAssistant && item.Content == "" && len(item.ToolCalls) > 0) {
			content := item.Content
			msg.Content = &content
		}
		for _, call := range item.ToolCalls {
			if strings.TrimSpace(call.Name) == "" {
				continue
			}
			msg.ToolCalls = append(msg.ToolCalls, raccoonToolCall{
				ID:       call.ID,
				Type:     "function",
				Function: raccoonCallFn{Name: call.Name, Arguments: call.Arguments},
			})
		}
		out = append(out, msg)
	}
	return out
}

// toRaccoonTools 把工具声明转成 wire 形态；空 schema 一律补成 object 形状。
//
// 上游对 `parameters` 的形状校验很严（空 schema 会被拒），补齐比事后排查便宜得多；
// 而 `tools` 必须在请求体**顶层**真的下发，否则模型只能在正文里臆造 XML 调用。
func toRaccoonTools(tools []llm.ToolDef) []raccoonTool {
	if len(tools) == 0 {
		return nil
	}
	out := make([]raccoonTool, 0, len(tools))
	for _, tool := range tools {
		params := bytes.TrimSpace(tool.Parameters)
		if len(params) == 0 {
			params = []byte(`{"type":"object","properties":{}}`)
		}
		out = append(out, raccoonTool{
			Type: "function",
			Function: raccoonToolFunc{
				Name:        tool.Name,
				Description: tool.Description,
				Parameters:  params,
			},
		})
	}
	return out
}

// describeChatFailure 把非 2xx 对话响应归成渠道标准错误。
//
// 冷却时长按类别取（`quotaCooldown` 24 小时 / 至少 3 小时的限流冷却），并通过
// `RetryAfter` / `ResetAt` 交给账号池，由它在选号时跳过该模型上的这个账号。
// ⚠️ `auth` 类别**不带冷却**：认证失败是账号态而不是模型冷却，写标记会把一次网关
// 侧授权故障放大成「整个渠道被封一天」。
func describeChatFailure(status int, detail, modelID string, retryAfter time.Duration, now time.Time) error {
	class := classifyFailure(detail, status)
	hint := redactSecrets(truncateRunes(strings.TrimSpace(detail), 200))
	switch class {
	case classAuth:
		return core.NewAuthExpiredError(providerID, "", "",
			"小浣熊拒绝了本次请求（"+hint+"），请在渠道中心重新登录该账号", nil)
	case classQuota:
		return core.NewQuotaExhaustedError(providerID, "", modelID, now.Add(quotaCooldown).UnixMilli(),
			"该账号的小浣熊积分已耗尽（"+hint+"），请等待重置或切换其它账号", nil)
	case classRate:
		return core.NewRateLimitError(providerID, modelID, resolveRateLimitCooldown(retryAfter), 0,
			"请求触发小浣熊频率限流（"+hint+"），系统将退避或切换账号重试", nil)
	}
	if status >= 500 {
		return core.NewTransientNetworkError(providerID, status, false,
			"小浣熊服务暂时不可用（"+hint+"），系统将自动退避重试", nil)
	}
	// 其余 4xx：换号无益（请求本身有问题），按原错误抛出并给出可操作提示。
	return &core.ProviderError{
		Provider:     providerID,
		ModelID:      modelID,
		StatusCode:   status,
		Message:      "请求被小浣熊拒绝：" + hint,
		FriendlyHint: "请求参数被上游拒绝（" + hint + "），请检查模型与工具定义后重试",
	}
}

// classifyFailure 判定失败类别（文案 + 状态码双通道）。
//
// ⚠️ **401/403 必须先判**（这是用真实事故换来的顺序）：早期把文案判定放在状态码
// 之前，于是 `403 + insufficient permissions` 被判成额度类 ⇒ 给一个只是没权限的账号
// 写 24 小时冷却；而网关侧授权故障回 401 时，一次请求内的换号循环会给池内**每个**
// 账号都写 24 小时 ⇒ 症状是整个渠道被封一天。
//
// ⚠️ `insufficient` **单独出现过宽**（实测误伤上下文窗口超长等 5 类），必须与邻近的
// 「钱」义词共现才算额度。方向是「宁可漏判不可误伤」：漏判只是不换号，误判会封可用账号。
func classifyFailure(errorText string, status int) failureClass {
	// 认证类先判：403 可能只是权限问题，绝不能落到额度类而被写 24 小时冷却。
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return classAuth
	}
	lower := strings.ToLower(errorText)
	quotaText := strings.Contains(lower, "14018") ||
		strings.Contains(lower, "credits exhausted") ||
		(strings.Contains(lower, "insufficient") && anyContains(lower, "point", "credit", "balance", "quota", "token")) ||
		(strings.Contains(lower, "积分") && anyContains(lower, "不足", "耗尽")) ||
		(strings.Contains(lower, "额度") && anyContains(lower, "不足", "耗尽")) ||
		(strings.Contains(lower, "余额") && anyContains(lower, "不足", "耗尽")) ||
		(strings.Contains(lower, "quota") && anyContains(lower, "exceeded", "exhausted"))
	if quotaText || status == http.StatusPaymentRequired {
		return classQuota
	}
	if status == http.StatusTooManyRequests {
		return classRate
	}
	return classOther
}

// anyContains 判断 text 是否包含任一子串（已小写的文本）。
func anyContains(text string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(text, sub) {
			return true
		}
	}
	return false
}

// 换号由 core.Pool 的租约调度负责（本包只把失败归成标准错误并带上冷却时刻）。
//
// `classOther` 的失败**不带冷却**：池选号时不会因它排除账号，下一次仍可能选中同一个
// 账号 —— 这正是想要的语义（请求本身有问题，换号无益）；而 quota / rate 带上冷却，
// 池会在冷却期内跳过该账号。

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

// openAIStream 把 OpenAI 兼容 SSE 转成 llm.StreamEvent 序列。
type openAIStream struct {
	body    io.ReadCloser
	reader  *openAILineReader
	modelID string

	pending  []llm.StreamEvent
	tools    map[int]*openAIToolState
	finish   string
	done     bool
	sawEvent bool
	closed   sync.Once
}

// openAIToolState 记录单个工具调用索引的聚合状态。
type openAIToolState struct {
	index   int
	id      string
	name    string
	started bool
	argsBuf string
}

// newOpenAIStream 用上游响应体创建流式读取器。
func newOpenAIStream(body io.ReadCloser, modelID string) *openAIStream {
	return &openAIStream{
		body:    body,
		reader:  newOpenAILineReader(body),
		modelID: modelID,
		tools:   make(map[int]*openAIToolState),
	}
}

// Next 返回下一条流式事件；流正常结束时返回 io.EOF。
func (s *openAIStream) Next() (llm.StreamEvent, error) {
	for {
		if len(s.pending) > 0 {
			event := s.pending[0]
			s.pending = s.pending[1:]
			return event, nil
		}
		if s.done {
			return llm.StreamEvent{}, io.EOF
		}
		data, err := s.reader.next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				// 一个事件都没收到是上游故障，不能当成「回答为空」。
				if !s.sawEvent {
					return llm.StreamEvent{}, core.NewTransientNetworkError(providerID, 0, false,
						"上游未返回任何流式事件（空响应，可重试），请稍后重试", nil)
				}
				s.finishStream()
				continue
			}
			return llm.StreamEvent{}, err
		}
		if data == "" {
			continue
		}
		if data == "[DONE]" {
			s.sawEvent = true
			s.finishStream()
			continue
		}
		s.sawEvent = true
		if consumeErr := s.consumeChunk(data); consumeErr != nil {
			return llm.StreamEvent{}, consumeErr
		}
	}
}

// sseChunk 是单条 SSE 数据的解析结果。
type sseChunk struct {
	Choices []struct {
		Delta struct {
			Content          string            `json:"content"`
			ReasoningContent string            `json:"reasoning_content"`
			Reasoning        string            `json:"reasoning"`
			ToolCalls        []raccoonToolCall `json:"tool_calls"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens             int `json:"prompt_tokens"`
		CompletionTokens         int `json:"completion_tokens"`
		PromptCacheHitTokens     int `json:"prompt_cache_hit_tokens"`
		CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
		PromptTokensDetails      struct {
			CachedTokens        int `json:"cached_tokens"`
			CacheCreationTokens int `json:"cache_creation_tokens"`
		} `json:"prompt_tokens_details"`
	} `json:"usage"`
	Error *struct {
		Message string `json:"message"`
		Code    string `json:"code"`
		Type    string `json:"type"`
	} `json:"error"`
}

// consumeChunk 处理单条数据帧。
func (s *openAIStream) consumeChunk(data string) error {
	var chunk sseChunk
	if err := json.Unmarshal([]byte(data), &chunk); err != nil {
		return fmt.Errorf("raccoon: 解析流式数据失败: %w", err)
	}
	if chunk.Error != nil {
		return s.streamFailure(chunk.Error.Code, chunk.Error.Message)
	}
	if len(chunk.Choices) > 0 {
		choice := chunk.Choices[0]
		if choice.Delta.ReasoningContent != "" {
			s.pending = append(s.pending, llm.StreamEvent{
				Type: llm.EventReasoningDelta,
				Text: choice.Delta.ReasoningContent,
			})
		} else if choice.Delta.Reasoning != "" {
			s.pending = append(s.pending, llm.StreamEvent{
				Type: llm.EventReasoningDelta,
				Text: choice.Delta.Reasoning,
			})
		}
		if choice.Delta.Content != "" {
			s.pending = append(s.pending, llm.StreamEvent{
				Type: llm.EventTextDelta,
				Text: choice.Delta.Content,
			})
		}
		for _, call := range choice.Delta.ToolCalls {
			s.consumeToolDelta(call)
		}
		if choice.FinishReason != "" {
			s.finish = choice.FinishReason
		}
	}
	if chunk.Usage != nil {
		cached := chunk.Usage.PromptTokensDetails.CachedTokens
		if cached == 0 {
			cached = chunk.Usage.PromptCacheHitTokens
		}
		cacheWrite := chunk.Usage.PromptTokensDetails.CacheCreationTokens
		if cacheWrite == 0 {
			cacheWrite = chunk.Usage.CacheCreationInputTokens
		}
		s.pending = append(s.pending, llm.StreamEvent{
			Type: llm.EventUsage,
			Usage: &llm.Usage{
				InputTokens:      chunk.Usage.PromptTokens,
				OutputTokens:     chunk.Usage.CompletionTokens,
				CacheReadTokens:  cached,
				CacheWriteTokens: cacheWrite,
			},
		})
	}
	return nil
}

// streamFailure 把流内 error 帧归成标准错误。
//
// 业务失败也可能以 **HTTP 200 + SSE 内嵌错误帧**返回，故这条路径必须自己分类，
// 不能指望 HTTP 层（否则额度耗尽会被读成「成功但没内容」）。
func (s *openAIStream) streamFailure(code, message string) error {
	detail := redactSecrets(strings.TrimSpace(message))
	status := statusFromCode(code)
	switch classifyFailure(code+" "+detail, status) {
	case classAuth:
		return core.NewAuthExpiredError(providerID, "", code,
			"小浣熊会话已失效，请在渠道中心重新登录该账号", errors.New(detail))
	case classQuota:
		return core.NewQuotaExhaustedError(providerID, "", s.modelID, 0,
			"该账号的小浣熊积分已耗尽，请等待重置或切换其它账号", errors.New(detail))
	case classRate:
		return core.NewRateLimitError(providerID, s.modelID, rateLimitCooldown, 0,
			"请求触发小浣熊频率限流，系统将退避或切换账号重试", errors.New(detail))
	}
	return core.NewTransientNetworkError(providerID, http.StatusBadGateway, false,
		"上游流式响应返回错误："+detail, errors.New(detail))
}

// statusFromCode 把流内错误码映射成等价的 HTTP 状态码（无法映射时返回 0）。
func statusFromCode(code string) int {
	switch strings.TrimSpace(code) {
	case "200003":
		return http.StatusUnauthorized
	case "200108", "200109":
		return http.StatusTooManyRequests
	case "14018":
		return http.StatusPaymentRequired
	default:
		return 0
	}
}

// consumeToolDelta 聚合工具调用增量并产出开始/参数事件。
func (s *openAIStream) consumeToolDelta(call raccoonToolCall) {
	state, ok := s.tools[call.Index]
	if !ok {
		state = &openAIToolState{index: call.Index}
		s.tools[call.Index] = state
	}
	if call.ID != "" {
		state.id = call.ID
	}
	if call.Function.Name != "" {
		state.name = call.Function.Name
	}
	if !state.started {
		state.argsBuf += call.Function.Arguments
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
	if call.Function.Arguments != "" {
		s.pending = append(s.pending, llm.StreamEvent{
			Type:       llm.EventToolCallDelta,
			ToolIndex:  state.index,
			ToolCallID: state.id,
			ToolName:   state.name,
			ArgsDelta:  call.Function.Arguments,
		})
	}
}

// finishStream 补齐未开始的工具调用与结束事件。
func (s *openAIStream) finishStream() {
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
func (s *openAIStream) Close() error {
	var err error
	s.closed.Do(func() {
		if s.body != nil {
			err = s.body.Close()
		}
	})
	return err
}

// openAILineReader 把 SSE 行流聚合成 data 载荷。
type openAILineReader struct {
	scanner *bufio.Scanner
}

// newOpenAILineReader 创建 SSE 行读取器。
func newOpenAILineReader(body io.Reader) *openAILineReader {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 64*1024), sseMaxLineBytes)
	return &openAILineReader{scanner: scanner}
}

// next 读取下一条完整的 SSE 数据；流结束时返回 io.EOF。
func (r *openAILineReader) next() (string, error) {
	var dataLines []string
	hasField := false
	for r.scanner.Scan() {
		line := strings.TrimSuffix(r.scanner.Text(), "\r")
		if line == "" {
			if hasField || len(dataLines) > 0 {
				return strings.Join(dataLines, "\n"), nil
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
		if field == "data" {
			dataLines = append(dataLines, value)
		}
	}
	if err := r.scanner.Err(); err != nil {
		return "", fmt.Errorf("raccoon: 读取流失败: %w", err)
	}
	if hasField || len(dataLines) > 0 {
		return strings.Join(dataLines, "\n"), nil
	}
	return "", io.EOF
}
