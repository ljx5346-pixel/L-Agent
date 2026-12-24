// Package logwatch 提供执行器日志的格式解析与实时跟随能力。
// 本包不依赖任何 internal/ 内部包，可独立于服务进程使用。
package logwatch

import "time"

// Level 是日志行的显示级别。
type Level string

// 日志行级别取值。
const (
	LevelInfo  Level = "info"
	LevelWarn  Level = "warn"
	LevelError Level = "error"
	LevelDebug Level = "debug"
	LevelDim   Level = "dim"
)

// Kind 是日志行的内容类别，决定窗口侧的呈现方式。
type Kind string

// 日志行内容类别取值。
const (
	KindText     Kind = "text"
	KindTool     Kind = "tool"
	KindThinking Kind = "thinking"
	KindStatus   Kind = "status"
	KindError    Kind = "error"
	KindRaw      Kind = "raw"
)

// Format 是日志来源格式。
type Format string

// 日志来源格式取值。
const (
	// FormatAuto 按每行的 JSON 字段特征逐行判定来源格式，非 JSON 行回退 raw。
	FormatAuto Format = "auto"
	// FormatCodex 对应 codex exec --json 的 JSONL 事件流。
	FormatCodex Format = "codex"
	// FormatClaude 对应 Claude Code 的 stream-json 输出。
	FormatClaude Format = "claude"
	// FormatAgy 对应 agy 的 stream-json 输出。
	FormatAgy Format = "agy"
	// FormatAgyWSL 对应 WSL 侧 agy 的 stream-json 输出，解析规则与 FormatAgy 相同。
	// wsl.exe 只透传子进程的 stdout，输出与 Windows 侧 agy 同构。
	FormatAgyWSL Format = "agy-wsl"
	// FormatKimi 对应 Kimi Code CLI 的 stream-json 输出。
	FormatKimi Format = "kimi"
	// FormatMyAgent 对应 MyAgent 会话 JSONL 与执行器事件。
	FormatMyAgent Format = "myagent"
	// FormatRaw 按纯文本原样展示。
	FormatRaw Format = "raw"
	// FormatPlain 对应自定义执行器的纯文本输出：逐行展示，按关键词识别错误行，不做 JSON 解析。
	FormatPlain Format = "plain"
)

// Status 是跟随器的运行状态。
type Status string

// 跟随器状态取值。
const (
	// StatusWaiting 表示目标文件尚未出现，正在轮询等待。
	StatusWaiting Status = "waiting"
	// StatusFollowing 表示正在增量读取文件或接收内存直推行。
	StatusFollowing Status = "following"
	// StatusClosed 表示跟随器已关闭，后台协程已退出。
	StatusClosed Status = "closed"
	// StatusError 表示最近一次读取发生不可恢复错误，下一轮轮询会重试。
	StatusError Status = "error"
)

// Line 是与来源格式无关的统一日志行。
type Line struct {
	// Seq 由跟随器分配的全局单调递增序号，快照读取与增量推送都以它为游标。
	Seq int64 `json:"seq"`
	// Timestamp 为来源事件自带时间；来源未提供时为零值，不伪造当前时间。
	Timestamp time.Time `json:"timestamp"`
	// ReceivedAt 为跟随器接收到该行的本地时间，与来源时间分开记录。
	ReceivedAt time.Time `json:"received_at"`
	Level      Level     `json:"level"`
	Kind       Kind      `json:"kind"`
	// Summary 是可直接展示的可读文本，一条原始行可能展开为多条。
	Summary string `json:"summary"`
	// Raw 是该行对应的原始日志文本，供窗口侧展开查看。
	Raw     string `json:"raw"`
	IsError bool   `json:"is_error"`
	// Detail 是原始事件确有依据的结构化信息，来源未提供时为空。
	Detail *Detail `json:"detail,omitempty"`
}

// Detail 是日志行附带的结构化信息，只记录原始事件真实提供的字段，缺失即留空。
type Detail struct {
	// Command 是工具调用的原始命令。
	Command string `json:"command,omitempty"`
	// Output 是工具输出的原始文本。
	Output string `json:"output,omitempty"`
	// ExitCode 是命令退出码；来源未提供时为 nil。
	ExitCode *int `json:"exit_code,omitempty"`
	// Files 是确有依据的目标或变更文件路径，不补充来源未提及的路径。
	Files []string `json:"files,omitempty"`
	// Patch 是来源事件自带的补丁文本；只有路径的事件不生成补丁。
	Patch string `json:"patch,omitempty"`
	// DurationMs 是来源事件报告的耗时毫秒；缺失时为 nil，不填零。
	DurationMs *int64 `json:"duration_ms,omitempty"`
	// Usage 是来源事件报告的 Token 用量。
	Usage *Usage `json:"usage,omitempty"`
}

// Usage 是来源事件报告的 Token 用量，未提供的字段保持零值并由 omitempty 省略。
type Usage struct {
	InputTokens      int64 `json:"input_tokens,omitempty"`
	OutputTokens     int64 `json:"output_tokens,omitempty"`
	CacheReadTokens  int64 `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens int64 `json:"cache_write_tokens,omitempty"`
	ReasoningTokens  int64 `json:"reasoning_tokens,omitempty"`
	TotalTokens      int64 `json:"total_tokens,omitempty"`
}
