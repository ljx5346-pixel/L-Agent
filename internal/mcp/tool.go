package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

// ToolNamePrefix 是 MCP 工具注册名的统一前缀，与 internal/approval 的判定前缀保持一致。
const ToolNamePrefix = "mcp__"

// ToolName 拼出注册名 mcp__<服务名>__<工具名>。
func ToolName(serverName, toolName string) string {
	return ToolNamePrefix + serverName + "__" + toolName
}

// emptyObjectSchema 是远端未给出参数 schema 时的兜底声明。
var emptyObjectSchema = json.RawMessage(`{"type":"object"}`)

// tool 把一个远端 MCP 工具适配为 core.Tool：注册名带服务名前缀，说明与参数 schema 原样透传，
// 调用结果按内容块顺序拼成文本返回。
// 会话句柄不随适配器缓存，每次调用都向 Manager 取最新值，Stop 之后工具即失效。
type tool struct {
	mgr    *Manager
	srv    *server
	name   string
	remote string
	desc   string
	schema json.RawMessage
}

// newTool 适配单个远端工具；远端参数 schema 无法序列化为合法 JSON 时返回错误。
func newTool(m *Manager, s *server, remote *sdkmcp.Tool) (*tool, error) {
	schema := emptyObjectSchema
	if remote.InputSchema != nil {
		raw, err := json.Marshal(remote.InputSchema)
		if err != nil {
			return nil, fmt.Errorf("mcp: 序列化工具 %q 的参数 schema 失败: %w", remote.Name, err)
		}
		if len(bytes.TrimSpace(raw)) > 0 && string(raw) != "null" {
			schema = raw
		}
	}
	return &tool{
		mgr:    m,
		srv:    s,
		name:   ToolName(s.name, remote.Name),
		remote: remote.Name,
		desc:   remote.Description,
		schema: schema,
	}, nil
}

// Name 返回注册名 mcp__<服务名>__<工具名>。
func (t *tool) Name() string { return t.name }

// Description 返回远端工具说明。
func (t *tool) Description() string { return t.desc }

// Parameters 返回远端工具的参数 JSON Schema。
func (t *tool) Parameters() json.RawMessage { return t.schema }

// Execute 调用远端工具并把结果内容拼成文本。
// 远端以 isError 标记的工具错误同样以 error 返回，让核心循环把本次调用记为失败结果。
func (t *tool) Execute(ctx context.Context, args json.RawMessage) (string, error) {
	session := t.mgr.sessionOf(t.srv)
	if session == nil {
		return "", fmt.Errorf("mcp: 服务器 %q 的会话已关闭", t.srv.name)
	}

	params := &sdkmcp.CallToolParams{Name: t.remote}
	trimmed := bytes.TrimSpace(args)
	if len(trimmed) > 0 && string(trimmed) != "null" {
		if !json.Valid(trimmed) {
			return "", fmt.Errorf("mcp: 工具 %s 的参数不是合法 JSON", t.name)
		}
		params.Arguments = json.RawMessage(trimmed)
	}

	res, err := session.CallTool(ctx, params)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", ctxErr
		}
		return "", fmt.Errorf("mcp: 调用工具 %s 失败: %w", t.name, err)
	}

	text := renderResult(res)
	if res.IsError {
		if text == "" {
			text = fmt.Sprintf("远端工具 %s 返回错误（无内容）", t.remote)
		}
		return text, errors.New(text)
	}
	if text == "" {
		return "（无输出）", nil
	}
	return text, nil
}

// renderResult 把内容块按顺序拼成文本：文本块取原文，其余块输出其 JSON 表示，结构化结果附在末尾。
func renderResult(res *sdkmcp.CallToolResult) string {
	if res == nil {
		return ""
	}
	var parts []string
	for _, c := range res.Content {
		if c == nil {
			continue
		}
		if tc, ok := c.(*sdkmcp.TextContent); ok {
			parts = append(parts, tc.Text)
			continue
		}
		raw, err := json.Marshal(c)
		if err != nil {
			parts = append(parts, fmt.Sprintf("[无法序列化的内容块: %v]", err))
			continue
		}
		parts = append(parts, string(raw))
	}
	if res.StructuredContent != nil {
		raw, err := json.Marshal(res.StructuredContent)
		if err == nil {
			parts = append(parts, string(raw))
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n"))
}
