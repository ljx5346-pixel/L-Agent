package executor

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/ljx5346-pixel/L-Agent/internal/core"
	"github.com/ljx5346-pixel/L-Agent/internal/session"
)

// DefaultMaxFixRounds 是校验失败后允许的自动修正轮数上限，与 M1 技术方案第 9 节一致。
const DefaultMaxFixRounds = 2

// ErrNoRunner 表示未提供核心执行器实例。
var ErrNoRunner = errors.New("executor: Runner 不能为空")

// SelfExecutor 封装 executor 模式的结构化输出闭环：
// 追加系统提示约束 → 跑一轮 → 提取并校验结果 JSON → 失败时追加纠错提示重跑。
// 一个实例绑定一个会话的 Runner；Run 应由单个 goroutine 串行调用，Runner 自身拒绝并发 Turn。
// 构造实例不会改动 Runner 的系统提示，调用方须先用 AppendSystemPrompt 拼好提示再 SetSystemPrompt。
type SelfExecutor struct {
	runner       *core.Runner
	maxFixRounds int
}

// New 创建 self 执行器；maxFixRounds 非正数时取 DefaultMaxFixRounds。
func New(runner *core.Runner, maxFixRounds int) (*SelfExecutor, error) {
	if runner == nil {
		return nil, ErrNoRunner
	}
	if maxFixRounds <= 0 {
		maxFixRounds = DefaultMaxFixRounds
	}
	return &SelfExecutor{runner: runner, maxFixRounds: maxFixRounds}, nil
}

// Runner 返回绑定的核心执行器。
func (e *SelfExecutor) Runner() *core.Runner { return e.runner }

// SystemPromptSuffix 返回 executor 模式下追加到系统提示末尾的结构化输出约束段落。
func SystemPromptSuffix() string {
	return strings.TrimSpace(`
## 结构化输出约束

结束回复时必须在正文末尾给出一个符合下列 schema 的 JSON 对象，允许包裹在 JSON 代码块中，
也允许在代码块之外附加说明文字，但不得省略该对象，也不得增删字段或自拟字段名：

` + DescribeSchema() + `

约束细则：
- status 只能取 done、partial、blocked；
- acceptance 每项必须同时给出 criterion、passed、evidence，criterion 不超过 100 字，evidence 不超过 200 字；
- verify_commands 只列实际执行过的命令及其退出码，未执行任何命令时给空数组；
- self_fix_rounds 为整数；notes 不超过 200 字；
- 顶层与嵌套对象均不接受 schema 之外的字段。
`)
}

// AppendSystemPrompt 把结构化输出约束段落追加到基础系统提示之后。
func AppendSystemPrompt(base string) string {
	suffix := SystemPromptSuffix()
	if strings.TrimSpace(base) == "" {
		return suffix
	}
	return strings.TrimRight(base, "\n") + "\n\n" + suffix
}

// AppendContractSystemPrompt 按结果契约把输出约束段落追加到基础系统提示之后。
// 文本模式不追加任何内容，结构化模式只追加一次。
func AppendContractSystemPrompt(base string, contract *ResultContract) string {
	suffix := contract.SystemPromptSuffix()
	if strings.TrimSpace(suffix) == "" {
		return base
	}
	if strings.TrimSpace(base) == "" {
		return suffix
	}
	return strings.TrimRight(base, "\n") + "\n\n" + suffix
}

// CorrectionPrompt 生成校验失败后的纠错提示：说明失败原因并要求重新给出完整结果对象。
func CorrectionPrompt(cause error) string {
	reason := "回复中未找到完整的 JSON 对象"
	if cause != nil && !errors.Is(cause, ErrNoJSONObject) {
		reason = cause.Error()
	}
	return fmt.Sprintf(`上一轮回复的结构化结果未通过校验：%s

请不要重述已完成的分析，直接在回复末尾重新给出一个符合下列 schema 的完整 JSON 对象，
只修正被指出的问题，其余字段按上一轮的实际结果如实填写：

%s`, reason, DescribeSchema())
}

// Run 执行一轮任务并返回校验通过的结构化结果。
// 校验失败时自动追加纠错提示再跑一轮，最多自动修正 e.maxFixRounds 轮；
// 轮数用尽仍不通过时返回包装最后一次校验错误的错误。
func (e *SelfExecutor) Run(ctx context.Context, userInput string) (*Result, error) {
	outcome, err := e.RunContract(ctx, userInput, DevProContract())
	if err != nil {
		return nil, err
	}
	return outcome.Result, nil
}

// RunContract 按结果契约执行一轮任务：文本模式直接返回最终正文；结构化模式在格式校验失败时
// 沿用现有纠错上限追加纠错提示，只补正结果对象而不重跑任务。
func (e *SelfExecutor) RunContract(ctx context.Context, userInput string, contract *ResultContract) (*Outcome, error) {
	if e == nil || e.runner == nil {
		return nil, ErrNoRunner
	}
	if contract == nil {
		contract = DevProContract()
	}

	res, err := e.runner.RunTurn(ctx, userInput)
	if err != nil {
		return nil, fmt.Errorf("executor: 执行任务失败: %w", err)
	}
	if res.Reason != session.TurnReasonCompleted {
		return nil, fmt.Errorf("executor: 任务轮次未正常结束（原因 %s）", res.Reason)
	}

	if !contract.Structured() {
		return &Outcome{Mode: contract.Mode(), Text: res.FinalText}, nil
	}

	outcome, verr := contract.Validate(res.FinalText)
	if verr == nil {
		return outcome, nil
	}

	for round := 1; round <= e.maxFixRounds; round++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		fix, fixErr := e.runner.RunTurn(ctx, contract.CorrectionPrompt(verr))
		if fixErr != nil {
			return nil, fmt.Errorf("executor: 第 %d 轮自动修正执行失败: %w", round, fixErr)
		}
		if fix.Reason != session.TurnReasonCompleted {
			return nil, fmt.Errorf("executor: 第 %d 轮自动修正未正常结束（原因 %s）", round, fix.Reason)
		}
		outcome, verr = contract.Validate(fix.FinalText)
		if verr == nil {
			return outcome, nil
		}
	}
	return nil, fmt.Errorf("executor: 自动修正 %d 轮后仍未通过校验: %w", e.maxFixRounds, verr)
}
