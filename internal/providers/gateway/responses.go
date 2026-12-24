// POST /v1/responses：OpenAI Responses API 兼容出口。
//
// 翻译/借鉴自 JetHub（MIT License, Copyright (c) 2026 Jet）的 openai-gateway/responses.ts。
// 与 /v1/chat/completions 共用同一套模型路由、聚合引擎与 Token 账本，差别仅在协议外壳。
package gateway

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/llm"
	"github.com/ljx5346-pixel/L-Agent/internal/providers/aggregate"
)

// responsesRequest 是 POST /v1/responses 的请求体，只声明本网关支持的字段。
type responsesRequest struct {
	Model           string              `json:"model"`
	Input           json.RawMessage     `json:"input"`
	Instructions    string              `json:"instructions"`
	Stream          bool                `json:"stream"`
	Tools           []responsesTool     `json:"tools"`
	Reasoning       *responsesReasoning `json:"reasoning"`
	MaxOutputTokens *int                `json:"max_output_tokens"`
	Temperature     *float64            `json:"temperature"`
}

// responsesReasoning 承载 reasoning.effort。
type responsesReasoning struct {
	Effort string `json:"effort"`
}

// responsesTool 是 Responses 的工具声明，兼容扁平 function 与对象嵌套形态。
type responsesTool struct {
	Type        string             `json:"type"`
	Name        string             `json:"name"`
	Description string             `json:"description"`
	Parameters  json.RawMessage    `json:"parameters"`
	Function    *responsesFunction `json:"function"`
	NodeNS      string             `json:"namespace"`
	Tools       []responsesTool    `json:"tools"`
}

// responsesFunction 是 Chat 形状的嵌套 function 工具声明。
type responsesFunction struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

// responsesInputItem 是 input 数组中的一项。
type responsesInputItem struct {
	Type      string          `json:"type"`
	Role      string          `json:"role"`
	Content   json.RawMessage `json:"content"`
	CallID    string          `json:"call_id"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments string          `json:"arguments"`
	Output    json.RawMessage `json:"output"`
}

// handleResponses 处理一次 Responses API 请求：解析输入 → 路由发起流 → SSE 或 JSON 响应 → 记账。
func (s *Server) handleResponses(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	raw, err := readRawBody(r)
	if err != nil {
		s.writeGatewayError(w, err)
		return
	}
	var body responsesRequest
	if err := json.Unmarshal(raw, &body); err != nil {
		s.writeGatewayError(w, newGatewayError(400, "request body must be valid JSON", "invalid_request_error", "invalid_request"))
		return
	}
	if strings.TrimSpace(body.Model) == "" {
		s.writeGatewayError(w, newGatewayError(400, "model must be a non-empty string", "invalid_request_error", "invalid_request"))
		return
	}
	req, err := toResponsesChatRequest(&body)
	if err != nil {
		s.writeGatewayError(w, err)
		return
	}
	route, err := parseModelRoute(body.Model)
	if err != nil {
		s.writeGatewayError(w, err)
		return
	}
	req.Model = body.Model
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
		s.writeResponsesStream(w, ctx, stream, body.Model, routed, taskID, taskTitle, modelID, timing)
		return
	}
	s.writeResponsesResult(w, ctx, stream, body.Model, routed, taskID, taskTitle, modelID, timing)
}

// toResponsesChatRequest 把 Responses 请求转换为内部 ChatRequest。
func toResponsesChatRequest(body *responsesRequest) (llm.ChatRequest, error) {
	messages, err := responsesInputMessages(body.Input, body.Instructions)
	if err != nil {
		return llm.ChatRequest{}, err
	}
	if len(messages) == 0 {
		return llm.ChatRequest{}, newGatewayError(400, "input must be a non-empty string or array of items", "invalid_request_error", "invalid_request")
	}
	tools, err := toResponsesToolDefs(body.Tools)
	if err != nil {
		return llm.ChatRequest{}, err
	}
	req := llm.ChatRequest{
		Messages: messages,
		Tools:    tools,
	}
	if body.MaxOutputTokens != nil {
		if *body.MaxOutputTokens <= 0 {
			return llm.ChatRequest{}, newGatewayError(400, "max_output_tokens must be a positive integer", "invalid_request_error", "invalid_request")
		}
		req.MaxTokens = *body.MaxOutputTokens
	}
	if body.Temperature != nil {
		req.Temperature = body.Temperature
	}
	if body.Reasoning != nil {
		req.ReasoningEffort = strings.TrimSpace(body.Reasoning.Effort)
	}
	return req, nil
}

// responsesInputMessages 把 input（字符串或消息/工具项数组）转为内部消息列表。
func responsesInputMessages(input json.RawMessage, instructions string) ([]llm.Message, error) {
	if len(input) == 0 || string(input) == "null" {
		return nil, nil
	}
	var asString string
	if err := json.Unmarshal(input, &asString); err == nil {
		messages := make([]llm.Message, 0, 2)
		if strings.TrimSpace(instructions) != "" {
			messages = append(messages, llm.Message{Role: llm.RoleSystem, Content: instructions})
		}
		messages = append(messages, llm.Message{Role: llm.RoleUser, Content: asString})
		return messages, nil
	}
	var items []responsesInputItem
	if err := json.Unmarshal(input, &items); err != nil {
		return nil, newGatewayError(400, "input must be a string or an array of items", "invalid_request_error", "invalid_request")
	}
	messages := make([]llm.Message, 0, len(items)+1)
	if strings.TrimSpace(instructions) != "" {
		messages = append(messages, llm.Message{Role: llm.RoleSystem, Content: instructions})
	}
	// 预扫坏调用：名字不可用的 function_call 及其配对输出一并剔除。
	dropped := make(map[string]bool)
	kept := make(map[string]bool)
	for _, item := range items {
		if item.Type != "function_call" {
			continue
		}
		callID := firstNonEmpty(item.CallID, item.ID)
		if callID == "" {
			continue
		}
		if strings.TrimSpace(item.Name) == "" {
			dropped[callID] = true
		} else {
			kept[callID] = true
		}
	}
	for _, item := range items {
		typ := strings.TrimSpace(item.Type)
		if typ == "" || typ == "message" {
			converted, err := responsesMessageToLLM(item)
			if err != nil {
				return nil, err
			}
			messages = append(messages, converted)
			continue
		}
		switch typ {
		case "function_call":
			callID := firstNonEmpty(item.CallID, item.ID)
			if strings.TrimSpace(item.Name) == "" {
				continue
			}
			if callID == "" {
				return nil, newGatewayError(400, "function_call requires call_id, name and string arguments", "invalid_request_error", "invalid_request")
			}
			messages = appendAssistantToolCall(messages, llm.ToolCall{
				ID:        callID,
				Name:      strings.TrimSpace(item.Name),
				Arguments: item.Arguments,
			})
		case "function_call_output":
			if item.CallID == "" {
				return nil, newGatewayError(400, "function_call_output requires call_id", "invalid_request_error", "invalid_request")
			}
			if dropped[item.CallID] && !kept[item.CallID] {
				continue
			}
			text, images, err := responsesContentParts(item.Output)
			if err != nil {
				return nil, err
			}
			messages = append(messages, llm.Message{
				Role:       llm.RoleTool,
				Content:    text,
				Images:     images,
				ToolCallID: item.CallID,
			})
		case "reasoning":
			// 历史推理项无解密通道，刻意丢弃。
			continue
		default:
			return nil, newGatewayError(400, "input item type "+typ+" is not supported", "invalid_request_error", "unsupported_parameter")
		}
	}
	return messages, nil
}

// appendAssistantToolCall 把工具调用并入末尾的 assistant 消息，否则新建一条。
func appendAssistantToolCall(messages []llm.Message, call llm.ToolCall) []llm.Message {
	if len(messages) > 0 && messages[len(messages)-1].Role == llm.RoleAssistant {
		messages[len(messages)-1].ToolCalls = append(messages[len(messages)-1].ToolCalls, call)
		return messages
	}
	return append(messages, llm.Message{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{call}})
}

// responsesMessageToLLM 把 Responses 的 message 项转为统一消息。
func responsesMessageToLLM(item responsesInputItem) (llm.Message, error) {
	text, images, err := responsesContentParts(item.Content)
	if err != nil {
		return llm.Message{}, err
	}
	switch strings.TrimSpace(item.Role) {
	case "user":
		return llm.Message{Role: llm.RoleUser, Content: text, Images: images}, nil
	case "assistant":
		return llm.Message{Role: llm.RoleAssistant, Content: text}, nil
	case "system", "developer":
		return llm.Message{Role: llm.RoleSystem, Content: text}, nil
	default:
		return llm.Message{}, newGatewayError(400, "unsupported message role: "+item.Role, "invalid_request_error", "invalid_request")
	}
}

// responsesContentParts 解析 Responses 内容块（input_text/output_text/text/refusal/input_image/output)。
func responsesContentParts(raw json.RawMessage) (string, []llm.ImagePart, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil, nil
	}
	var asString string
	if err := json.Unmarshal(raw, &asString); err == nil {
		return asString, nil, nil
	}
	var parts []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &parts); err != nil {
		return "", nil, newGatewayError(400, "content must be a string or an array of content parts", "invalid_request_error", "invalid_request")
	}
	var b strings.Builder
	var images []llm.ImagePart
	for _, part := range parts {
		typ := jsonStringField(part, "type")
		switch typ {
		case "input_text", "output_text", "text":
			text := jsonStringField(part, "text")
			b.WriteString(text)
		case "refusal":
			text := jsonStringField(part, "refusal")
			b.WriteString(text)
		case "input_image":
			imageURL := part["image_url"]
			if len(imageURL) == 0 {
				return "", nil, newGatewayError(400, "input_image 只支持内联的 image_url（base64 data URL）；file_id 形态拿不到图片字节", "invalid_request_error", "unsupported_parameter")
			}
			image, err := parseImagePart(imageURL)
			if err != nil {
				return "", nil, err
			}
			images = append(images, image)
		default:
			return "", nil, newGatewayError(400, "content part type "+typ+" is not supported", "invalid_request_error", "unsupported_content")
		}
	}
	return b.String(), images, nil
}

// jsonStringField 取出对象里的字符串字段，缺失或类型不符返回空串。
func jsonStringField(obj map[string]json.RawMessage, key string) string {
	raw, ok := obj[key]
	if !ok {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return ""
	}
	return s
}

// firstNonEmpty 返回第一个非空字符串。
func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// toResponsesToolDefs 把 Responses 工具声明转为内部 ToolDef；无法表达的类型丢弃并记日志。
func toResponsesToolDefs(tools []responsesTool) ([]llm.ToolDef, error) {
	if len(tools) == 0 {
		return nil, nil
	}
	out := make([]llm.ToolDef, 0, len(tools))
	used := make(map[string]bool)
	for _, t := range tools {
		if t.Type == "namespace" {
			namespace := strings.TrimSpace(t.Name)
			if namespace == "" {
				return nil, newGatewayError(400, "namespace tool requires a non-empty name", "invalid_request_error", "invalid_request")
			}
			for _, child := range t.Tools {
				if child.Type != "function" {
					continue
				}
				name := strings.TrimSpace(child.Name)
				if name == "" {
					continue
				}
				flat := namespace + "__" + name
				if len(flat) > 64 {
					flat = flat[:55] + "_" + shortHash(flat)
				}
				if used[flat] {
					continue
				}
				used[flat] = true
				params := child.Parameters
				if len(params) == 0 {
					params = json.RawMessage("{}")
				}
				out = append(out, llm.ToolDef{Name: flat, Description: child.Description, Parameters: params})
			}
			continue
		}
		if t.Type != "function" {
			// custom / tool_search 等无法用统一工具声明表达的类型丢弃，不让整轮请求失败。
			continue
		}
		name := strings.TrimSpace(t.Name)
		desc := t.Description
		params := t.Parameters
		if t.Function != nil {
			if name == "" {
				name = strings.TrimSpace(t.Function.Name)
			}
			if desc == "" {
				desc = t.Function.Description
			}
			if len(t.Function.Parameters) > 0 {
				params = t.Function.Parameters
			}
		}
		if name == "" {
			return nil, newGatewayError(400, "function tool requires a non-empty name", "invalid_request_error", "invalid_request")
		}
		if used[name] {
			continue
		}
		used[name] = true
		if len(params) == 0 {
			params = json.RawMessage("{}")
		}
		out = append(out, llm.ToolDef{Name: name, Description: desc, Parameters: params})
	}
	return out, nil
}

// shortHash 生成 8 位摘要后缀，避免过长工具名截断后碰撞。
func shortHash(value string) string {
	var sum [4]byte
	for i := 0; i < len(value); i++ {
		sum[i%4] ^= value[i]
		sum[(i+1)%4] += value[i]
	}
	return hex.EncodeToString(sum[:])
}

// writeResponsesStream 以 Responses SSE 事件写出流式响应。
func (s *Server) writeResponsesStream(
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

	responseID := newResponseID()
	createdAt := s.now().Unix()
	sequence := 0
	emit := func(eventType string, payload map[string]any) bool {
		payload["type"] = eventType
		payload["sequence_number"] = sequence
		sequence++
		return writeResponsesSSE(w, flusher, eventType, payload)
	}
	responseObject := func(status string, output []any, usage map[string]any, errObj map[string]any) map[string]any {
		obj := map[string]any{
			"id":         responseID,
			"object":     "response",
			"created_at": createdAt,
			"model":      model,
			"status":     status,
			"output":     output,
		}
		if usage != nil {
			obj["usage"] = usage
		}
		if errObj != nil {
			obj["error"] = errObj
		}
		return obj
	}
	emit("response.created", map[string]any{"response": responseObject("in_progress", []any{}, nil, nil)})
	emit("response.in_progress", map[string]any{"response": responseObject("in_progress", []any{}, nil, nil)})

	var text strings.Builder
	var reasoning strings.Builder
	toolStates := map[int]*toolState{}
	var usage *llm.Usage
	finishReason := ""
	errMsg := ""

	// 文本与思考项在首次出现增量时开启。
	textItemID := newResponseItemID("msg")
	reasoningItemID := newResponseItemID("rs")
	textOpened := false
	reasoningOpened := false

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
			errMsg = errMessage(err)
			emit("response.failed", map[string]any{
				"response": responseObject("failed", []any{}, nil, map[string]any{
					"code":    "upstream_error",
					"message": errMsg,
				}),
			})
			s.recordComm(routed, modelID, taskID, taskTitle, usage, timing, errMsg)
			return
		}
		timing.observe(ev.Type)
		switch ev.Type {
		case llm.EventReasoningDelta:
			if !reasoningOpened {
				reasoningOpened = true
				emit("response.output_item.added", map[string]any{
					"output_index": 0,
					"item":         map[string]any{"id": reasoningItemID, "type": "reasoning", "summary": []any{}},
				})
				emit("response.reasoning_summary_part.added", map[string]any{
					"item_id": reasoningItemID, "output_index": 0, "summary_index": 0,
					"part": map[string]any{"type": "summary_text", "text": ""},
				})
			}
			reasoning.WriteString(ev.Text)
			if !emit("response.reasoning_summary_text.delta", map[string]any{
				"item_id": reasoningItemID, "output_index": 0, "summary_index": 0, "delta": ev.Text,
			}) {
				s.recordComm(routed, modelID, taskID, taskTitle, usage, timing, errWriteBroken)
				return
			}
		case llm.EventTextDelta:
			if !textOpened {
				textOpened = true
				emit("response.output_item.added", map[string]any{
					"output_index": 0,
					"item":         map[string]any{"id": textItemID, "type": "message", "status": "in_progress", "role": "assistant", "content": []any{}},
				})
				emit("response.content_part.added", map[string]any{
					"item_id": textItemID, "output_index": 0, "content_index": 0,
					"part": map[string]any{"type": "output_text", "text": "", "annotations": []any{}},
				})
			}
			text.WriteString(ev.Text)
			if !emit("response.output_text.delta", map[string]any{
				"item_id": textItemID, "output_index": 0, "content_index": 0, "delta": ev.Text,
			}) {
				s.recordComm(routed, modelID, taskID, taskTitle, usage, timing, errWriteBroken)
				return
			}
		case llm.EventToolCallStart:
			st := ensureToolState(toolStates, ev.ToolIndex)
			if ev.ToolCallID != "" {
				st.id = ev.ToolCallID
			}
			if ev.ToolName != "" {
				st.name = ev.ToolName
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
		case llm.EventUsage:
			if ev.Usage != nil {
				usage = ev.Usage
			}
		case llm.EventDone:
			finishReason = ev.FinishReason
		}
	}

	output := make([]any, 0, 2+len(toolStates))
	outputIndex := 0
	if reasoning.Len() > 0 {
		summary := reasoning.String()
		if reasoningOpened {
			emit("response.reasoning_summary_text.done", map[string]any{
				"item_id": reasoningItemID, "output_index": outputIndex, "summary_index": 0, "text": summary,
			})
			emit("response.reasoning_summary_part.done", map[string]any{
				"item_id": reasoningItemID, "output_index": outputIndex, "summary_index": 0,
				"part": map[string]any{"type": "summary_text", "text": summary},
			})
		}
		item := map[string]any{"id": reasoningItemID, "type": "reasoning", "summary": []any{map[string]any{"type": "summary_text", "text": summary}}}
		emit("response.output_item.done", map[string]any{"output_index": outputIndex, "item": item})
		output = append(output, item)
		outputIndex++
	}
	if text.Len() > 0 {
		fullText := text.String()
		if textOpened {
			emit("response.output_text.done", map[string]any{
				"item_id": textItemID, "output_index": outputIndex, "content_index": 0, "text": fullText, "logprobs": []any{},
			})
			emit("response.content_part.done", map[string]any{
				"item_id": textItemID, "output_index": outputIndex, "content_index": 0,
				"part": map[string]any{"type": "output_text", "text": fullText, "annotations": []any{}},
			})
		}
		item := map[string]any{
			"id": textItemID, "type": "message", "status": "completed", "role": "assistant",
			"content": []any{map[string]any{"type": "output_text", "text": fullText, "annotations": []any{}, "logprobs": []any{}}},
		}
		emit("response.output_item.done", map[string]any{"output_index": outputIndex, "item": item})
		output = append(output, item)
		outputIndex++
	}
	for _, idx := range sortedToolIndexes(toolStates) {
		st := toolStates[idx]
		if strings.TrimSpace(st.name) == "" {
			continue
		}
		itemID := newResponseItemID("fc")
		added := map[string]any{
			"id": itemID, "type": "function_call", "status": "in_progress",
			"call_id": st.id, "name": st.name, "arguments": "",
		}
		emit("response.output_item.added", map[string]any{"output_index": outputIndex, "item": added})
		emit("response.function_call_arguments.delta", map[string]any{
			"item_id": itemID, "output_index": outputIndex, "delta": st.args,
		})
		emit("response.function_call_arguments.done", map[string]any{
			"item_id": itemID, "output_index": outputIndex, "name": st.name, "arguments": st.args,
		})
		item := map[string]any{
			"id": itemID, "type": "function_call", "status": "completed",
			"call_id": st.id, "name": st.name, "arguments": st.args,
		}
		emit("response.output_item.done", map[string]any{"output_index": outputIndex, "item": item})
		output = append(output, item)
		outputIndex++
	}

	var usageJSON map[string]any
	if usage != nil {
		usageJSON = toResponsesUsage(*usage)
	}
	status := "completed"
	if finishReason == "length" || finishReason == "max_tokens" || finishReason == "max-tokens" {
		status = "incomplete"
	}
	emit("response."+status, map[string]any{
		"response": responseObject(status, output, usageJSON, nil),
	})
	s.recordComm(routed, modelID, taskID, taskTitle, usage, timing, errMsg)
}

// writeResponsesResult 聚合整轮流后以非流式 JSON 返回。
func (s *Server) writeResponsesResult(
	w http.ResponseWriter,
	ctx context.Context,
	stream llm.Stream,
	model string,
	routed *aggregate.Route,
	taskID, taskTitle, modelID string,
	timing commTiming,
) {
	var text strings.Builder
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
			text.WriteString(ev.Text)
		case llm.EventReasoningDelta:
			reasoning.WriteString(ev.Text)
		case llm.EventToolCallStart:
			st := ensureToolState(toolStates, ev.ToolIndex)
			if ev.ToolCallID != "" {
				st.id = ev.ToolCallID
			}
			if ev.ToolName != "" {
				st.name = ev.ToolName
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
		case llm.EventUsage:
			if ev.Usage != nil {
				usage = ev.Usage
			}
		case llm.EventDone:
			finishReason = ev.FinishReason
		}
	}

	output := make([]any, 0, len(toolStates)+2)
	if reasoning.Len() > 0 {
		output = append(output, map[string]any{
			"id": newResponseItemID("rs"), "type": "reasoning",
			"summary": []any{map[string]any{"type": "summary_text", "text": reasoning.String()}},
		})
	}
	if text.Len() > 0 {
		output = append(output, map[string]any{
			"id": newResponseItemID("msg"), "type": "message", "status": "completed", "role": "assistant",
			"content": []any{map[string]any{
				"type": "output_text", "text": text.String(), "annotations": []any{}, "logprobs": []any{},
			}},
		})
	}
	for _, idx := range sortedToolIndexes(toolStates) {
		st := toolStates[idx]
		if strings.TrimSpace(st.name) == "" {
			continue
		}
		output = append(output, map[string]any{
			"id": newResponseItemID("fc"), "type": "function_call", "status": "completed",
			"call_id": st.id, "name": st.name, "arguments": st.args,
		})
	}

	status := "completed"
	if finishReason == "length" || finishReason == "max_tokens" || finishReason == "max-tokens" {
		status = "incomplete"
	}
	response := map[string]any{
		"id":         newResponseID(),
		"object":     "response",
		"created_at": s.now().Unix(),
		"model":      model,
		"status":     status,
		"output":     output,
	}
	if usage != nil {
		response["usage"] = toResponsesUsage(*usage)
	}
	writeJSON(w, http.StatusOK, response)
	s.recordComm(routed, modelID, taskID, taskTitle, usage, timing, errMsg)
}

// toResponsesUsage 把内部用量转成 OpenAI Responses 口径（input_tokens 含缓存命中）。
func toResponsesUsage(u llm.Usage) map[string]any {
	openAI := toOpenAIUsage(u)
	return map[string]any{
		"input_tokens": openAI.PromptTokens,
		"input_tokens_details": map[string]any{
			"cached_tokens": openAI.PromptTokensDetails.CachedTokens,
		},
		"output_tokens": openAI.CompletionTokens,
		"total_tokens":  openAI.TotalTokens,
	}
}

// writeResponsesSSE 写出一条带 event 名的 Responses SSE 事件。
func writeResponsesSSE(w http.ResponseWriter, flusher http.Flusher, eventType string, payload map[string]any) bool {
	raw, err := json.Marshal(payload)
	if err != nil {
		return false
	}
	if _, err := w.Write([]byte("event: " + eventType + "\ndata: " + string(raw) + "\n\n")); err != nil {
		return false
	}
	flusher.Flush()
	return true
}

// newResponseID 生成 response 对象的唯一标识。
func newResponseID() string {
	var buf [16]byte
	_, _ = rand.Read(buf[:])
	return "resp_" + hex.EncodeToString(buf[:])
}

// newResponseItemID 生成输出项的唯一标识。
func newResponseItemID(prefix string) string {
	var buf [12]byte
	_, _ = rand.Read(buf[:])
	return prefix + "_" + hex.EncodeToString(buf[:])
}
