// GET /v1/models 与 POST /v1/chat/completions 的处理函数。
//
// 借鉴自 JetHub（MIT License, Copyright (c) 2026 Jet）的 openai-gateway/server.ts、
// stream.ts 与 models.ts。
package gateway

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/llm"
	"github.com/ljx5346-pixel/L-Agent/internal/providers/aggregate"
	"github.com/ljx5346-pixel/L-Agent/internal/providers/ledger"
)

// openAIModel 是 /v1/models 响应里的一个模型条目。
type openAIModel struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	Created int64  `json:"created"`
	OwnedBy string `json:"owned_by"`
	Name    string `json:"name"`
	// Candidates 是聚合模型下的候选渠道；直连渠道条目不带该字段。
	Candidates []string `json:"candidates,omitempty"`
	// SupportsVision 表示该模型是否声明支持图片输入。
	SupportsVision bool `json:"supports_vision"`
}

// handleModels 汇总 aggregate/<model> 与各启用渠道的 <provider>/<model>。
// 单个渠道读取失败只跳过该渠道：整份目录失败会让用户以为网关坏了，而真实原因只是某家没登录。
func (s *Server) handleModels(w http.ResponseWriter, r *http.Request) {
	snap, err := s.engine.Snapshot(r.Context())
	if err != nil {
		s.logWarn("网关汇总模型目录失败：" + err.Error())
		s.writeGatewayError(w, err)
		return
	}

	models := make([]openAIModel, 0, len(snap.Models))
	for _, m := range snap.Models {
		owners := make([]string, 0, len(m.Candidates))
		supportsVision := false
		for _, c := range m.Candidates {
			if c.State == aggregate.StateAllowed {
				owners = append(owners, c.Provider+"/"+c.RealID)
				if info := s.modelInfoOf(snap, c.Provider, c.RealID); info != nil && modelSupportsVision(info.InputModalities) {
					supportsVision = true
				}
			}
		}
		models = append(models, openAIModel{
			ID:             aggregate.RoutePrefix + "/" + m.ID,
			Object:         "model",
			Created:        0,
			OwnedBy:        aggregate.RoutePrefix,
			Name:           m.Name,
			Candidates:     owners,
			SupportsVision: supportsVision,
		})
	}
	for _, cat := range snap.Providers {
		if !cat.Enabled || !cat.Available {
			continue
		}
		for _, m := range cat.Models {
			name := m.DisplayName
			if name == "" {
				name = m.ID
			}
			models = append(models, openAIModel{
				ID:             cat.Provider + "/" + m.ID,
				Object:         "model",
				Created:        0,
				OwnedBy:        cat.Provider,
				Name:           name,
				SupportsVision: modelSupportsVision(m.InputModalities),
			})
		}
	}
	sort.SliceStable(models, func(i, j int) bool { return models[i].ID < models[j].ID })

	writeJSON(w, http.StatusOK, map[string]any{
		"object": "list",
		"data":   models,
	})
}

// handleChat 处理一次对话补全：解析模型名 → 发起流 → 按 stream 字段选 SSE 或 JSON → 记账。
func (s *Server) handleChat(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	body, err := readBody(r)
	if err != nil {
		s.writeGatewayError(w, err)
		return
	}

	req, err := toChatRequest(body)
	if err != nil {
		s.writeGatewayError(w, err)
		return
	}
	route, err := parseModelRoute(body.Model)
	if err != nil {
		s.writeGatewayError(w, err)
		return
	}
	taskID := strings.TrimSpace(r.Header.Get(HeaderTaskID))
	taskTitle := strings.TrimSpace(r.Header.Get(HeaderTaskTitle))
	modelID := body.Model

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	var stream llm.Stream
	var routed *aggregate.Route
	if route.Aggregate {
		stream, routed, err = s.engine.Stream(aggregate.WithTaskOwner(ctx, taskID), route.Model, req)
	} else {
		stream, routed, err = s.engine.StreamDirect(ctx, route.Provider, route.Model, req)
	}
	if err != nil {
		provider := route.Provider
		if provider == "" {
			provider = aggregate.RoutePrefix
		}
		s.recordComm(&aggregate.Route{Provider: provider, Model: route.Model}, modelID, taskID, taskTitle, nil,
			commTiming{started: started}, errMessage(err))
		s.writeGatewayError(w, err)
		return
	}
	defer stream.Close()

	if routed != nil {
		modelID = routed.Model
	}
	timing := commTiming{started: started}

	if body.Stream {
		s.writeStream(w, ctx, stream, body.Model, routed, taskID, taskTitle, modelID, timing)
		return
	}
	s.writeCompletion(w, ctx, stream, body.Model, routed, taskID, taskTitle, modelID, timing)
}

// readRawBody 读取原始 JSON 请求体；超限返回 413 而不是断开连接。
func readRawBody(r *http.Request) ([]byte, error) {
	limited := io.LimitReader(r.Body, maxBodyBytes+1)
	raw, err := io.ReadAll(limited)
	if err != nil {
		return nil, newGatewayError(400, "failed to read request body", "invalid_request_error", "invalid_request")
	}
	if len(raw) > maxBodyBytes {
		return nil, newGatewayError(413, "request body is too large", "invalid_request_error", "request_too_large")
	}
	return raw, nil
}

// readBody 读取并校验 Chat Completions JSON 请求体。
func readBody(r *http.Request) (*chatCompletionRequest, error) {
	raw, err := readRawBody(r)
	if err != nil {
		return nil, err
	}
	var body chatCompletionRequest
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, newGatewayError(400, "request body must be valid JSON", "invalid_request_error", "invalid_request")
	}
	return &body, nil
}

// writeStream 以 SSE 写出流式响应。
func (s *Server) writeStream(
	w http.ResponseWriter,
	ctx context.Context,
	stream llm.Stream,
	model string,
	routed *aggregate.Route,
	taskID, taskTitle, modelID string,
	timing commTiming,
) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		s.writeGatewayError(w, newGatewayError(500, "streaming is not supported by this connection", "server_error", "stream_unsupported"))
		return
	}

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.WriteHeader(http.StatusOK)

	id := newCompletionID()
	created := s.now().Unix()
	var usage *llm.Usage
	toolStates := map[int]*toolState{}
	finishReason := ""
	sentRole := false
	errMsg := ""

	writeChunk := func(delta map[string]any, finish *string) bool {
		chunk := map[string]any{
			"id":      id,
			"object":  "chat.completion.chunk",
			"created": created,
			"model":   model,
			"choices": []any{map[string]any{
				"index":         0,
				"delta":         delta,
				"finish_reason": finish,
			}},
		}
		return writeSSE(w, flusher, chunk)
	}

	for {
		if ctx.Err() != nil {
			break
		}
		ev, err := stream.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			errMsg = errMessage(err)
			// 头部已发出后状态码改不了，只能用流内错误帧收尾，客户端据此识别本轮失败。
			writeSSE(w, flusher, map[string]any{
				"id": id, "object": "chat.completion.chunk", "created": created, "model": model,
				"choices": []any{},
				"error": map[string]any{
					"message": errMessage(err),
					"type":    "server_error",
					"code":    "upstream_error",
				},
			})
			writeSSEDone(w, flusher)
			s.recordComm(routed, modelID, taskID, taskTitle, usage, timing, errMsg)
			return
		}
		timing.observe(ev.Type)

		switch ev.Type {
		case llm.EventTextDelta:
			delta := map[string]any{"content": ev.Text}
			if !sentRole {
				delta["role"] = "assistant"
				sentRole = true
			}
			if !writeChunk(delta, nil) {
				s.recordComm(routed, modelID, taskID, taskTitle, usage, timing, errWriteBroken)
				return
			}
		case llm.EventReasoningDelta:
			delta := map[string]any{"reasoning_content": ev.Text}
			if !sentRole {
				delta["role"] = "assistant"
				sentRole = true
			}
			if !writeChunk(delta, nil) {
				s.recordComm(routed, modelID, taskID, taskTitle, usage, timing, errWriteBroken)
				return
			}
		case llm.EventToolCallStart:
			st := ensureToolState(toolStates, ev.ToolIndex)
			st.id = ev.ToolCallID
			st.name = ev.ToolName
			// 起始帧先带出 id 与名字：只有增量帧而没有起始帧的客户端会拿不到工具调用。
			delta := map[string]any{"tool_calls": []any{map[string]any{
				"index":    ev.ToolIndex,
				"id":       st.id,
				"type":     "function",
				"function": map[string]any{"name": st.name, "arguments": ""},
			}}}
			if !sentRole {
				delta["role"] = "assistant"
				sentRole = true
			}
			if !writeChunk(delta, nil) {
				s.recordComm(routed, modelID, taskID, taskTitle, usage, timing, errWriteBroken)
				return
			}
		case llm.EventToolCallDelta:
			st := ensureToolState(toolStates, ev.ToolIndex)
			if ev.ToolCallID != "" {
				st.id = ev.ToolCallID
			}
			if ev.ToolName != "" {
				st.name = ev.ToolName
			}
			st.args += ev.ArgsDelta
			call := map[string]any{
				"index":    ev.ToolIndex,
				"id":       st.id,
				"type":     "function",
				"function": map[string]any{"name": st.name, "arguments": ev.ArgsDelta},
			}
			delta := map[string]any{"tool_calls": []any{call}}
			if !sentRole {
				delta["role"] = "assistant"
				sentRole = true
			}
			if !writeChunk(delta, nil) {
				s.recordComm(routed, modelID, taskID, taskTitle, usage, timing, errWriteBroken)
				return
			}
		case llm.EventUsage:
			if ev.Usage != nil {
				usage = ev.Usage
			}
		case llm.EventDone:
			finishReason = mapFinishReason(ev.FinishReason, toolStates)
			if !writeChunk(map[string]any{}, &finishReason) {
				s.recordComm(routed, modelID, taskID, taskTitle, usage, timing, errWriteBroken)
				return
			}
		}
	}
	if errMsg == "" && ctx.Err() != nil {
		errMsg = errMessage(ctx.Err())
	}

	if finishReason == "" {
		finishReason = mapFinishReason("", toolStates)
		writeChunk(map[string]any{}, &finishReason)
	}
	if usage != nil {
		writeSSE(w, flusher, map[string]any{
			"id": id, "object": "chat.completion.chunk", "created": created, "model": model,
			"choices": []any{},
			"usage":   toOpenAIUsage(*usage),
		})
	}
	writeSSEDone(w, flusher)

	s.recordComm(routed, modelID, taskID, taskTitle, usage, timing, errMsg)
}

// writeCompletion 聚合整轮流后以非流式 JSON 返回。
func (s *Server) writeCompletion(
	w http.ResponseWriter,
	ctx context.Context,
	stream llm.Stream,
	model string,
	routed *aggregate.Route,
	taskID, taskTitle, modelID string,
	timing commTiming,
) {
	var content strings.Builder
	var reasoning strings.Builder
	toolStates := map[int]*toolState{}
	var usage *llm.Usage
	finishReason := ""
	errMsg := ""

	for {
		if ctx.Err() != nil {
			errMsg = errMessage(ctx.Err())
			break
		}
		ev, err := stream.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			s.recordComm(routed, modelID, taskID, taskTitle, usage, timing, errMessage(err))
			s.writeGatewayError(w, err)
			return
		}
		timing.observe(ev.Type)
		switch ev.Type {
		case llm.EventTextDelta:
			content.WriteString(ev.Text)
		case llm.EventReasoningDelta:
			reasoning.WriteString(ev.Text)
		case llm.EventToolCallStart:
			st := ensureToolState(toolStates, ev.ToolIndex)
			st.id = ev.ToolCallID
			st.name = ev.ToolName
		case llm.EventToolCallDelta:
			st := ensureToolState(toolStates, ev.ToolIndex)
			if ev.ToolCallID != "" {
				st.id = ev.ToolCallID
			}
			if ev.ToolName != "" {
				st.name = ev.ToolName
			}
			st.args += ev.ArgsDelta
		case llm.EventUsage:
			if ev.Usage != nil {
				usage = ev.Usage
			}
		case llm.EventDone:
			finishReason = ev.FinishReason
		}
	}

	message := map[string]any{"role": "assistant"}
	if content.Len() > 0 {
		message["content"] = content.String()
	} else {
		message["content"] = nil
	}
	if reasoning.Len() > 0 {
		message["reasoning_content"] = reasoning.String()
	}
	if len(toolStates) > 0 {
		calls := make([]any, 0, len(toolStates))
		for _, idx := range sortedToolIndexes(toolStates) {
			st := toolStates[idx]
			calls = append(calls, map[string]any{
				"id":       st.id,
				"type":     "function",
				"function": map[string]any{"name": st.name, "arguments": st.args},
			})
		}
		message["tool_calls"] = calls
	}

	reason := mapFinishReason(finishReason, toolStates)
	response := map[string]any{
		"id":      newCompletionID(),
		"object":  "chat.completion",
		"created": s.now().Unix(),
		"model":   model,
		"choices": []any{map[string]any{
			"index":         0,
			"message":       message,
			"finish_reason": reason,
		}},
	}
	if usage != nil {
		response["usage"] = toOpenAIUsage(*usage)
	}
	writeJSON(w, http.StatusOK, response)

	s.recordComm(routed, modelID, taskID, taskTitle, usage, timing, errMsg)
}

// commTiming 采集一次网关请求的首字延迟与总耗时。
type commTiming struct {
	started time.Time
	firstAt time.Time
}

func (t *commTiming) observe(eventType string) {
	if t.firstAt.IsZero() && isContentEvent(eventType) {
		t.firstAt = time.Now()
	}
}

func (t commTiming) ttftMs() int64 {
	if t.firstAt.IsZero() {
		return 0
	}
	return t.firstAt.Sub(t.started).Milliseconds()
}

func (t commTiming) durationMs() int64 {
	return time.Since(t.started).Milliseconds()
}

// recordComm 把本轮通信写入账本（日汇总 + 任务追踪 + 实时流水）；记账失败只记日志，绝不反噬已完成的响应。
func (s *Server) recordComm(routed *aggregate.Route, modelID, taskID, taskTitle string, usage *llm.Usage, timing commTiming, errMsg string) {
	// 占用只在中断终态释放：errMsg 非空即本轮以出错或被取消收尾，正常完成不释放
	//（对照 JetHub 的 turn/end 处理）。网关请求没有会话收尾，释放入口只能落在本函数。
	if errMsg != "" && taskID != "" && s.engine != nil {
		s.engine.ReleaseTask(taskID)
	}
	if s.ledger == nil || routed == nil {
		return
	}
	rec := ledger.CommRecord{
		Source:     ledger.CommSourceGateway,
		Provider:   routed.Provider,
		Model:      modelID,
		AccountID:  routed.AccountID,
		TaskID:     taskID,
		TaskTitle:  taskTitle,
		TaskSource: ledger.TaskSourceGateway,
		ErrorMsg:   errMsg,
		TTFTMs:     timing.ttftMs(),
		DurationMs: timing.durationMs(),
		Ts:         s.now().UnixMilli(),
	}
	if usage != nil {
		rec.Usage = *usage
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.ledger.RecordComm(ctx, rec); err != nil {
		s.logWarn("网关记账失败：" + err.Error())
	}
}

// errWriteBroken 是流式响应写出失败时的通信流水错误文案。
const errWriteBroken = "客户端连接中断，响应写出失败"

type toolState struct {
	id   string
	name string
	args string
}

func ensureToolState(states map[int]*toolState, index int) *toolState {
	if st, ok := states[index]; ok {
		return st
	}
	st := &toolState{}
	states[index] = st
	return st
}

func sortedToolIndexes(states map[int]*toolState) []int {
	out := make([]int, 0, len(states))
	for idx := range states {
		out = append(out, idx)
	}
	sort.Ints(out)
	return out
}

// mapFinishReason 把内部结束原因映射为 OpenAI 结束原因；
// 有工具调用而上游没给原因时按 tool_calls 收尾。
func mapFinishReason(reason string, tools map[int]*toolState) string {
	switch reason {
	case "tool_calls", "tool-calls", "tool_use":
		return "tool_calls"
	case "length", "max_tokens", "max-tokens":
		return "length"
	case "stop", "":
		if len(tools) > 0 {
			return "tool_calls"
		}
		return "stop"
	default:
		return reason
	}
}

func writeSSE(w http.ResponseWriter, flusher http.Flusher, payload any) bool {
	raw, err := json.Marshal(payload)
	if err != nil {
		return false
	}
	if _, err := w.Write([]byte("data: " + string(raw) + "\n\n")); err != nil {
		return false
	}
	flusher.Flush()
	return true
}

func writeSSEDone(w http.ResponseWriter, flusher http.Flusher) {
	if _, err := w.Write([]byte("data: [DONE]\n\n")); err == nil {
		flusher.Flush()
	}
}

func newCompletionID() string {
	var buf [12]byte
	_, _ = rand.Read(buf[:])
	return "chatcmpl-" + hex.EncodeToString(buf[:])
}

// handleReasoningEfforts 返回各模型思考档位映射对照表。
func (s *Server) handleReasoningEfforts(w http.ResponseWriter, r *http.Request) {
	data, canonical, err := s.Efforts(r.Context())
	if err != nil {
		s.logWarn("网关汇总思考档位失败：" + err.Error())
		s.writeGatewayError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"object":    "list",
		"canonical": canonical,
		"data":      data,
	})
}
