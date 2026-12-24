package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/ljx5346-pixel/L-Agent/internal/session"
)

// todoStatuses 是待办项允许的状态取值。
var todoStatuses = map[string]struct{}{
	"pending": {}, "in_progress": {}, "completed": {},
}

type todoTool struct{ ts *toolset }

func (t *todoTool) Name() string { return ToolTodo }

func (t *todoTool) Description() string {
	return "更新本会话待办清单并写入 todo.updated 事件；items 为完整清单快照，每项含 content 与 status（pending / in_progress / completed）。"
}

func (t *todoTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "items": {
      "type": "array",
      "description": "完整待办清单快照，替换此前清单",
      "items": {
        "type": "object",
        "properties": {
          "id": { "type": "string" },
          "content": { "type": "string", "description": "待办内容" },
          "status": { "type": "string", "enum": ["pending", "in_progress", "completed"] }
        },
        "required": ["content", "status"]
      }
    }
  },
  "required": ["items"]
}`)
}

func (t *todoTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	var args struct {
		Items []session.TodoItem `json:"items"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}

	items := make([]session.TodoItem, 0, len(args.Items))
	for i, it := range args.Items {
		content := strings.TrimSpace(it.Content)
		if content == "" {
			return "", fmt.Errorf("第 %d 项待办的 content 不能为空", i+1)
		}
		status := strings.ToLower(strings.TrimSpace(it.Status))
		if _, ok := todoStatuses[status]; !ok {
			return "", fmt.Errorf("第 %d 项待办的 status %q 非法，只接受 pending、in_progress 或 completed", i+1, it.Status)
		}
		items = append(items, session.TodoItem{ID: it.ID, Content: content, Status: status})
	}

	if t.ts.opts.Todo == nil {
		return "", fmt.Errorf("当前会话未接入待办写入回调")
	}
	if err := t.ts.opts.Todo(ctx, items); err != nil {
		return "", fmt.Errorf("写入 todo.updated 失败: %w", err)
	}
	return fmt.Sprintf("已更新待办清单，共 %d 项。", len(items)), nil
}

type askUserTool struct{ ts *toolset }

func (t *askUserTool) Name() string { return ToolAskUser }

func (t *askUserTool) Description() string {
	return "向用户提问并挂起等待回答；options 非空时提供候选答案。仅交互会话可用。"
}

func (t *askUserTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "question": { "type": "string", "description": "要问用户的问题" },
    "options": { "type": "array", "items": { "type": "string" }, "description": "候选答案，可省略" }
  },
  "required": ["question"]
}`)
}

func (t *askUserTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	var args struct {
		Question string   `json:"question"`
		Options  []string `json:"options"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	if err := requireText("question", args.Question); err != nil {
		return "", err
	}

	if t.ts.opts.Asker == nil {
		return "", fmt.Errorf("当前会话未接入提问回调")
	}
	answer, err := t.ts.opts.Asker(ctx, args.Question, args.Options)
	if err != nil {
		return "", fmt.Errorf("等待用户回答失败: %w", err)
	}
	return answer, nil
}

type skillTool struct{ ts *toolset }

func (t *skillTool) Name() string { return ToolSkill }

func (t *skillTool) Description() string {
	return "按名称加载技能 SKILL.md 正文；加载后按正文指示执行。"
}

func (t *skillTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "name": { "type": "string", "description": "技能名称，见系统提示中的技能目录索引" }
  },
  "required": ["name"]
}`)
}

func (t *skillTool) Execute(_ context.Context, raw json.RawMessage) (string, error) {
	var args struct {
		Name string `json:"name"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	if err := requireText("name", args.Name); err != nil {
		return "", err
	}
	return t.ts.opts.Skills.LoadContent(args.Name)
}

type subagentTool struct{ ts *toolset }

func (t *subagentTool) Name() string { return ToolSubagent }

func (t *subagentTool) Description() string {
	return "启动一个 subagent 模式子会话执行独立子任务，返回其最终文本结论。"
}

func (t *subagentTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "tier": { "type": "string", "description": "子会话模型档位，省略时沿用父会话档位" },
    "role": { "type": "string", "description": "子会话角色约束" },
    "prompt": { "type": "string", "description": "交给子会话的任务描述" }
  },
  "required": ["prompt"]
}`)
}

func (t *subagentTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	var args struct {
		Tier   string `json:"tier"`
		Role   string `json:"role"`
		Prompt string `json:"prompt"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	if err := requireText("prompt", args.Prompt); err != nil {
		return "", err
	}

	if t.ts.opts.Subagent == nil {
		return "", fmt.Errorf("当前会话未接入子会话启动回调")
	}
	return t.ts.opts.Subagent(ctx, SubagentRequest{
		Tier:   strings.TrimSpace(args.Tier),
		Role:   strings.TrimSpace(args.Role),
		Prompt: args.Prompt,
	})
}
