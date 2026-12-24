package api

import (
	"bytes"
	"encoding/json"
	"fmt"
)

var TaskMessage = Method[TaskMessageParams, TaskMessageResult]{"task.message"}

type TaskMessageParams struct {
	WorkspacePath string `json:"workspacePath"`
	RunID         string `json:"runId"`
	// SessionID 由桌面传入，用于核对当前打开的目标会话，不能指定发起会话。
	SessionID string `json:"sessionId,omitempty"`
	Content   string `json:"content"`
}

type TaskMessageResult struct {
	RunID     string `json:"runId"`
	SessionID string `json:"sessionId"`
	// InputID 在 message.user 出现才表示已消费，未消费的回执随 turn.end 返回。
	InputID string `json:"inputId"`
	Queued  bool   `json:"queued"`
}

func (p *TaskMessageParams) UnmarshalJSON(raw []byte) error {
	return decodeMessageFields(raw, map[string]*string{
		"workspacePath": &p.WorkspacePath, "runId": &p.RunID, "sessionId": &p.SessionID, "content": &p.Content,
	})
}

// DecodeTaskMessageTool 只接受模型可提供的字段，工作区和来源由工具后端绑定。
func DecodeTaskMessageTool(raw json.RawMessage) (TaskMessageParams, error) {
	var p TaskMessageParams
	err := decodeMessageFields(raw, map[string]*string{"run_id": &p.RunID, "content": &p.Content})
	return p, err
}

// encoding/json 默认允许重名覆盖和大小写别名，投递时须拒绝有歧义的目标。
func decodeMessageFields(raw []byte, fields map[string]*string) error {
	if !json.Valid(raw) {
		return fmt.Errorf("补充指令参数格式错误")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return fmt.Errorf("补充指令参数必须为对象")
	}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return err
		}
		name, ok := key.(string)
		dst := fields[name]
		if !ok || dst == nil {
			return fmt.Errorf("未知或重复参数 %q", name)
		}
		delete(fields, name)
		value, err := dec.Token()
		text, ok := value.(string)
		if err != nil || !ok || text == "" {
			return fmt.Errorf("%s 必须为非空字符串", name)
		}
		*dst = text
	}
	return nil
}
