// 千问办公流式对话适配器。
//
// 翻译自 JetHub（MIT License, Copyright (c) 2026 Jet）的 src/qwenwork-adapter.ts 与
// src/qwenwork-mint.ts。
//
// 与上游的差别（都有实测依据）：
//   - 推理**不走** Qoder 的加密 `agent_chat_generation`（该端点对千问办公恒回 200 +
//     流内 `503 Model catalog unavailable`，换过十几种组合都一样），而是「先 mint 会话
//     密钥，再打标准 OpenAI SSE」；
//   - **无思考档位**：4 个模型 `thinking_config` 均为 null（不可关闭），故从不下发
//     `reasoning_effort`；
//   - **流内换号必须判「已产出」**：一旦向调用方吐过任何事件就只如实抛错，不再换号重放，
//     否则重复的块起始事件会触发宿主 invariant 硬失败。
//
// 失败处置：
//
//	mint 401/403      → 先作废会话密钥重 mint 一次，仍失败则续期一次，最后如实抛 AUTH
//	chat 401/403      → 同上（先重 mint，再续期）
//	429 / 限流        → 同账号退避重试（1s→2s→4s→8s，实测约 33 秒恢复），用尽才换号
//	402 / 额度文案     → 额度耗尽错误，交由上层换号
//	流内 error 帧      → 按码分类抛出，不会被读成「成功但没内容」
package qwenwork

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

// sseMaxLineBytes 限制单行 SSE 数据长度（16 MiB），避免超长工具参数导致扫描失败。
const sseMaxLineBytes = 16 << 20

// rateLimitDelays 是 429 在同账号上的退避阶梯（合计约 15 秒，覆盖实测 33 秒背压的
// 前半段；剩下的靠上层换号或下一次请求）。
var rateLimitDelays = []time.Duration{
	1 * time.Second,
	2 * time.Second,
	4 * time.Second,
	8 * time.Second,
}

// stream 发起一次流式对话。
func (p *Provider) stream(
	ctx context.Context,
	acc store.ProviderAccount,
	cred core.Credential,
	req llm.ChatRequest,
) (llm.Stream, error) {
	decoded, err := core.UnmarshalCredential[qwenworkCredential](cred)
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
			FriendlyHint: "请先在模型选择器里选择千问办公的可用模型",
		}
	}
	if decoded.isExpired(p.now().UnixMilli()) {
		return nil, core.NewAuthExpiredError(providerID, acc.ID, "",
			"账号登录态已过期，请等待静默续期完成或重新登录", nil)
	}

	body, err := buildChatBody(req)
	if err != nil {
		return nil, err
	}

	var (
		authRefreshed bool
		keyReminted   bool
		rateRetries   int
	)
	for {
		key := sessionKeyOf(decoded)
		session, sessionErr := p.sessions.get(ctx, p, key, decoded)
		if sessionErr != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if core.IsAuthExpired(sessionErr) && !authRefreshed {
				authRefreshed = true
				refreshed, refreshErr := p.refreshCredential(ctx, acc, decoded)
				if refreshErr != nil {
					return nil, sessionErr
				}
				decoded = refreshed
				p.sessions.invalidate(key, session.Token)
				continue
			}
			return nil, sessionErr
		}

		resp, doErr := p.openChat(ctx, session, body)
		if doErr != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, doErr
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			detail := decodeStreamErrorBody(resp.Body)
			_ = resp.Body.Close()
			failure := describeSessionFailure(resp.StatusCode, []byte(detail), req.Model)

			if core.IsAuthExpired(failure) {
				if !keyReminted {
					keyReminted = true
					p.sessions.invalidate(key, session.Token)
					continue
				}
				if !authRefreshed {
					authRefreshed = true
					refreshed, refreshErr := p.refreshCredential(ctx, acc, decoded)
					if refreshErr != nil {
						return nil, failure
					}
					decoded = refreshed
					p.sessions.invalidate(key, session.Token)
					continue
				}
				return nil, failure
			}
			if core.IsRateLimited(failure) && rateRetries < len(rateLimitDelays) {
				if waitErr := sleepCtx(ctx, rateLimitDelays[rateRetries]); waitErr != nil {
					return nil, waitErr
				}
				rateRetries++
				continue
			}
			return nil, failure
		}

		stream := newSSEStream(resp.Body, req.Model)
		return stream, nil
	}
}

// refreshCredential 走既有 Refresh 路径换取新凭据，返回解码后的新凭据。
func (p *Provider) refreshCredential(
	ctx context.Context,
	acc store.ProviderAccount,
	cred qwenworkCredential,
) (qwenworkCredential, error) {
	raw, err := core.MarshalCredential(cred)
	if err != nil {
		return qwenworkCredential{}, err
	}
	res, err := p.Refresh(ctx, acc, raw)
	if err != nil {
		return qwenworkCredential{}, err
	}
	if len(res.Credential) == 0 {
		return cred, nil
	}
	return core.UnmarshalCredential[qwenworkCredential](res.Credential)
}

// openChat 用会话密钥打推理端点。
func (p *Provider) openChat(
	ctx context.Context,
	session qwenworkSession,
	body []byte,
) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		session.BaseURL+chatPath, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("构造对话请求失败: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+session.Token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")

	resp, err := p.httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, core.NewTransientNetworkError(providerID, 0, true,
			"连接千问办公推理端点失败，请检查网络或代理后重试", err)
	}
	return resp, nil
}

// qwenworkChatRequest 是发往 {base_url}/v1/chat/completions 的请求体。
//
// 刻意不含 `reasoning_effort`：千问办公 4 个模型的思考档位均为 null（不可关闭），
// 下发该字段只会被忽略或报错。
type qwenworkChatRequest struct {
	Model         string              `json:"model"`
	Messages      []qwenworkMessage   `json:"messages"`
	Tools         []qwenworkTool      `json:"tools,omitempty"`
	Stream        bool                `json:"stream"`
	StreamOptions *qwenworkStreamOpts `json:"stream_options,omitempty"`
	MaxTokens     int                 `json:"max_tokens,omitempty"`
	Temperature   *float64            `json:"temperature,omitempty"`
	Stop          []string            `json:"stop,omitempty"`
}

// qwenworkStreamOpts 让上游在流末附带 usage。
type qwenworkStreamOpts struct {
	IncludeUsage bool `json:"include_usage"`
}

// qwenworkMessage 是请求体里的单条消息。
type qwenworkMessage struct {
	Role       string             `json:"role"`
	Content    *string            `json:"content,omitempty"`
	ToolCalls  []qwenworkToolCall `json:"tool_calls,omitempty"`
	ToolCallID string             `json:"tool_call_id,omitempty"`
	Name       string             `json:"name,omitempty"`
}

// qwenworkTool 是工具声明。
type qwenworkTool struct {
	Type     string           `json:"type"`
	Function qwenworkToolFunc `json:"function"`
}

// qwenworkToolFunc 是工具声明的函数体。
type qwenworkToolFunc struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

// qwenworkToolCall 表示请求消息里的工具调用或流内增量。
type qwenworkToolCall struct {
	Index    int            `json:"index,omitempty"`
	ID       string         `json:"id,omitempty"`
	Type     string         `json:"type,omitempty"`
	Function qwenworkCallFn `json:"function"`
}

// qwenworkCallFn 是工具调用的名称与参数增量。
type qwenworkCallFn struct {
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
}

// buildChatBody 组装请求体。
func buildChatBody(req llm.ChatRequest) ([]byte, error) {
	payload := qwenworkChatRequest{
		Model:         req.Model,
		Messages:      toQwenworkMessages(req.Messages),
		Tools:         toQwenworkTools(req.Tools),
		Stream:        true,
		StreamOptions: &qwenworkStreamOpts{IncludeUsage: true},
		MaxTokens:     clampQwenworkMaxTokens(req.MaxTokens),
		Temperature:   req.Temperature,
		Stop:          req.Stop,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("编码请求体失败: %w", err)
	}
	return raw, nil
}

// toQwenworkMessages 把统一消息转成 wire 形态。
func toQwenworkMessages(msgs []llm.Message) []qwenworkMessage {
	out := make([]qwenworkMessage, 0, len(msgs))
	for _, m := range msgs {
		msg := qwenworkMessage{
			Role:       m.Role,
			ToolCallID: m.ToolCallID,
			Name:       m.Name,
		}
		if !(m.Role == llm.RoleAssistant && m.Content == "" && len(m.ToolCalls) > 0) {
			content := m.Content
			msg.Content = &content
		}
		for _, tc := range m.ToolCalls {
			msg.ToolCalls = append(msg.ToolCalls, qwenworkToolCall{
				ID:       tc.ID,
				Type:     "function",
				Function: qwenworkCallFn{Name: tc.Name, Arguments: tc.Arguments},
			})
		}
		out = append(out, msg)
	}
	return out
}

// toQwenworkTools 把工具声明转成 wire 形态；空 schema 一律补成 object 形状。
//
// 上游对 `parameters` 的形状校验很严（空 schema 会被拒），补齐比事后排查便宜。
func toQwenworkTools(tools []llm.ToolDef) []qwenworkTool {
	if len(tools) == 0 {
		return nil
	}
	out := make([]qwenworkTool, 0, len(tools))
	for _, t := range tools {
		params := t.Parameters
		if len(bytes.TrimSpace(params)) == 0 {
			params = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		out = append(out, qwenworkTool{
			Type: "function",
			Function: qwenworkToolFunc{
				Name:        t.Name,
				Description: t.Description,
				Parameters:  params,
			},
		})
	}
	return out
}

// clampQwenworkMaxTokens 把调用方给的输出上限收敛到合理区间。
//
// 必须钳制而不只兜底：`ChatRequest.MaxTokens` 可能来自其它渠道（宿主只校验是正数），
// 原样透传会被上游拒绝。
func clampQwenworkMaxTokens(requested int) int {
	if requested <= 0 || requested > maxOutputTokens {
		return maxOutputTokens
	}
	return requested
}

// decodeStreamErrorBody 读取非 2xx 响应体并截断。
func decodeStreamErrorBody(body io.Reader) string {
	raw, err := io.ReadAll(io.LimitReader(body, maxResponseBytes))
	if err != nil {
		return ""
	}
	return redactSecrets(truncateRunes(strings.TrimSpace(string(raw)), 400))
}

// sseStream 把上游 SSE 转成 llm.StreamEvent 序列。
type sseStream struct {
	body    io.ReadCloser
	scanner *bufio.Scanner
	modelID string

	pending []llm.StreamEvent
	tools   map[int]*qwenworkToolState
	finish  string
	done    bool
	closed  sync.Once
}

// qwenworkToolState 记录单个工具调用索引的聚合状态。
type qwenworkToolState struct {
	index   int
	id      string
	name    string
	started bool
	argsBuf string
}

// newSSEStream 用上游响应体创建流式读取器。
func newSSEStream(body io.ReadCloser, modelID string) *sseStream {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 64*1024), sseMaxLineBytes)
	return &sseStream{
		body:    body,
		scanner: scanner,
		modelID: modelID,
		tools:   make(map[int]*qwenworkToolState),
	}
}

// sseChunk 是单条 SSE 数据的解析结果。
type sseChunk struct {
	Choices []struct {
		Delta struct {
			Content          string             `json:"content"`
			ReasoningContent string             `json:"reasoning_content"`
			Reasoning        string             `json:"reasoning"`
			ToolCalls        []qwenworkToolCall `json:"tool_calls"`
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

// Next 返回下一条流式事件；流正常结束时返回 io.EOF。
func (s *sseStream) Next() (llm.StreamEvent, error) {
	for {
		if len(s.pending) > 0 {
			ev := s.pending[0]
			s.pending = s.pending[1:]
			return ev, nil
		}
		if s.done {
			return llm.StreamEvent{}, io.EOF
		}

		data, err := s.nextData()
		if err != nil {
			if errors.Is(err, io.EOF) {
				s.finishStream()
				continue
			}
			return llm.StreamEvent{}, err
		}
		if data == "" {
			continue
		}
		if data == "[DONE]" {
			s.finishStream()
			continue
		}

		var chunk sseChunk
		if jsonErr := json.Unmarshal([]byte(data), &chunk); jsonErr != nil {
			return llm.StreamEvent{}, fmt.Errorf("qwenwork: 解析流式数据失败: %w", jsonErr)
		}
		if chunk.Error != nil {
			return llm.StreamEvent{}, s.streamFailure(chunk.Error.Code, chunk.Error.Message)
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
			for _, tc := range choice.Delta.ToolCalls {
				s.consumeToolDelta(tc)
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
	}
}

// streamFailure 把流内 error 帧归成标准错误。
//
// 空流另有判据：一条正文都没产出就结束会表现为「成功但没内容」，那是上游故障，
// 必须如实抛错而不是让调用方拿到空回答。
func (s *sseStream) streamFailure(code, message string) error {
	detail := redactSecrets(strings.TrimSpace(message))
	lower := strings.ToLower(code + " " + detail)
	switch {
	case strings.Contains(lower, "rate_limit") || strings.Contains(lower, "429"):
		return core.NewRateLimitError(providerID, s.modelID, 0, 0,
			"请求触发短时限流（实测约 33 秒恢复），正在同账号退避重试", errors.New(detail))
	case strings.Contains(lower, "quota") || strings.Contains(lower, "insufficient"):
		return core.NewQuotaExhaustedError(providerID, "", s.modelID, 0,
			"千问办公额度已耗尽，请等待重置或切换其它账号", errors.New(detail))
	case strings.Contains(lower, "auth") || strings.Contains(lower, "token") ||
		strings.Contains(lower, "401") || strings.Contains(lower, "403"):
		return core.NewAuthExpiredError(providerID, "", code,
			"千问办公拒绝了本次会话，正在尝试刷新会话密钥", errors.New(detail))
	default:
		return core.NewTransientNetworkError(providerID, http.StatusBadGateway, false,
			"上游流式响应返回错误："+detail, errors.New(detail))
	}
}

// nextData 读取下一条完整的 SSE 事件数据；流结束时返回 io.EOF。
func (s *sseStream) nextData() (string, error) {
	var dataLines []string
	hasField := false
	for s.scanner.Scan() {
		line := strings.TrimSuffix(s.scanner.Text(), "\r")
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
	if err := s.scanner.Err(); err != nil {
		return "", fmt.Errorf("qwenwork: 读取流失败: %w", err)
	}
	if hasField || len(dataLines) > 0 {
		return strings.Join(dataLines, "\n"), nil
	}
	return "", io.EOF
}

// consumeToolDelta 聚合工具调用增量并产出开始/参数事件。
func (s *sseStream) consumeToolDelta(tc qwenworkToolCall) {
	st, ok := s.tools[tc.Index]
	if !ok {
		st = &qwenworkToolState{index: tc.Index}
		s.tools[tc.Index] = st
	}
	if tc.ID != "" {
		st.id = tc.ID
	}
	if tc.Function.Name != "" {
		st.name = tc.Function.Name
	}

	if !st.started {
		if tc.Function.Arguments != "" {
			st.argsBuf += tc.Function.Arguments
		}
		if st.name == "" {
			return
		}
		st.started = true
		s.pending = append(s.pending, llm.StreamEvent{
			Type:       llm.EventToolCallStart,
			ToolIndex:  st.index,
			ToolCallID: st.id,
			ToolName:   st.name,
		})
		if st.argsBuf != "" {
			s.pending = append(s.pending, llm.StreamEvent{
				Type:       llm.EventToolCallDelta,
				ToolIndex:  st.index,
				ToolCallID: st.id,
				ToolName:   st.name,
				ArgsDelta:  st.argsBuf,
			})
			st.argsBuf = ""
		}
		return
	}
	if tc.Function.Arguments != "" {
		s.pending = append(s.pending, llm.StreamEvent{
			Type:       llm.EventToolCallDelta,
			ToolIndex:  st.index,
			ToolCallID: st.id,
			ToolName:   st.name,
			ArgsDelta:  tc.Function.Arguments,
		})
	}
}

// finishStream 补齐未开始的工具调用与结束事件。
func (s *sseStream) finishStream() {
	indices := make([]int, 0, len(s.tools))
	for idx, st := range s.tools {
		if !st.started {
			indices = append(indices, idx)
		}
	}
	sort.Ints(indices)
	for _, idx := range indices {
		st := s.tools[idx]
		st.started = true
		s.pending = append(s.pending, llm.StreamEvent{
			Type:       llm.EventToolCallStart,
			ToolIndex:  st.index,
			ToolCallID: st.id,
			ToolName:   st.name,
		})
		if st.argsBuf != "" {
			s.pending = append(s.pending, llm.StreamEvent{
				Type:       llm.EventToolCallDelta,
				ToolIndex:  st.index,
				ToolCallID: st.id,
				ToolName:   st.name,
				ArgsDelta:  st.argsBuf,
			})
			st.argsBuf = ""
		}
	}

	s.done = true
	s.pending = append(s.pending, llm.StreamEvent{
		Type:         llm.EventDone,
		FinishReason: s.finish,
	})
}

// Close 关闭上游响应体，重复调用安全。
func (s *sseStream) Close() error {
	var err error
	s.closed.Do(func() {
		if s.body != nil {
			err = s.body.Close()
		}
	})
	return err
}
