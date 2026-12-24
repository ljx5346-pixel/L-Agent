package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// isDeepSeekModelName 判断解析后的模型名是否属于 DeepSeek 系列。
func isDeepSeekModelName(model string) bool {
	return strings.Contains(strings.ToLower(strings.TrimSpace(model)), "deepseek")
}

// setReasoningTool 仅对 DeepSeek 模型会话注册，供执行器（如 dev-ob）在单次任务内按步骤动态调节思考强度。
type setReasoningTool struct {
	run *sessionRun
}

func (*setReasoningTool) Name() string { return "set_reasoning" }

func (*setReasoningTool) Description() string {
	// 档位只保留 none/low/high 三档：DeepSeek 官方文档的 effort 映射表显示
	// medium 与 xhigh 实际都会被服务端归一化为 high，暴露 medium 选项只会
	// 让模型误以为存在一个比 high 更省的折中档，起不到真正的降档效果。
	return "动态调节当前 DeepSeek 会话后续轮次的思考强度(none / low / high)。DeepSeek 服务端会把中间档一律归一化为 high，因此本工具不提供 medium 这类虚档。读取文件、常规编辑、执行命令与汇总结果时保持 low 或 none；仅在复杂分析或排查疑难报错时临时升为 high，定位后立刻切回 low 或 none，避免整段任务都停留在高强度思考上。"
}

func (*setReasoningTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"level":{"type":"string","enum":["none","low","high"],"description":"目标思考强度：none（关闭思考）、low（低，覆盖 DeepSeek 的 minimal/low）、high（高，覆盖 DeepSeek 的 medium/high/xhigh）"}},"required":["level"],"additionalProperties":false}`)
}

func (t *setReasoningTool) Execute(_ context.Context, raw json.RawMessage) (string, error) {
	var args struct {
		Level string `json:"level"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return "", fmt.Errorf("解析参数失败: %w", err)
	}
	level := strings.ToLower(strings.TrimSpace(args.Level))
	switch level {
	case "none", "low", "high":
	default:
		return "", fmt.Errorf("level 只接受 none、low 或 high，实际为 %q", args.Level)
	}
	if t.run == nil {
		return "", fmt.Errorf("当前会话未处于运行状态")
	}
	t.run.mu.Lock()
	runner := t.run.runner
	t.run.mu.Unlock()
	if runner == nil {
		return "", fmt.Errorf("当前会话执行器尚未就绪")
	}
	prev := runner.ReasoningEffort()
	runner.SetReasoningEffort(level)
	if prev == "" {
		prev = "默认"
	}
	return fmt.Sprintf("思考强度已由 %s 切换为 %s，自下一轮模型调用起生效。", prev, level), nil
}
