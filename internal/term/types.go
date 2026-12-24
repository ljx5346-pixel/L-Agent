// Package term 提供基于 Windows ConPTY 与 Job Object 的多实例交互式伪终端托管引擎。
// 本包零 CGO，仅依赖 golang.org/x/sys/windows 与 Go 标准库。
package term

import (
	"errors"
	"math"
)

const (
	// DefaultCols 与 DefaultRows 是未指定终端尺寸时的默认行列数。
	DefaultCols = 120
	DefaultRows = 30
	// DefaultScrollbackBytes 是每个终端实例环形输出缓冲的默认容量上限（256 KiB），
	// 与 store.DefaultTerminalScrollbackBytes 保持一致。
	DefaultScrollbackBytes = 262144
	// maxTerminalDim 是 Win32 COORD (int16) 允许的最大行列数。
	maxTerminalDim = math.MaxInt16
	// readChunkBytes 是每次从 ConPTY 输出管道读取的缓冲区大小。
	readChunkBytes = 16 * 1024
)

// 终端实例的运行状态，与 api.TerminalStatus* 取值一致。
const (
	StatusRunning = "running"
	StatusExited  = "exited"
	StatusFailed  = "failed"
	StatusClosed  = "closed"
)

var (
	// ErrNotFound 表示目标终端实例不存在。
	ErrNotFound = errors.New("term: 终端实例不存在")
	// ErrClosed 表示终端实例或管理器已关闭，无法继续写入、缩放或重建。
	ErrClosed = errors.New("term: 终端已关闭")
	// ErrStartFailed 表示 ConPTY 或子进程启动失败。
	ErrStartFailed = errors.New("term: 启动终端进程失败")
	// ErrInvalidSize 表示终端行列尺寸超出合法范围。
	ErrInvalidSize = errors.New("term: 终端行列尺寸非法")
)

// ManagerConfig 是终端管理器的构造参数。
type ManagerConfig struct {
	// ScrollbackBytes 是每个终端实例保留的历史输出字节数；非正数取 DefaultScrollbackBytes。
	ScrollbackBytes int
	// OnOutput 在读取到终端输出片段时回调（在单实例读协程上串行触发，不得长时间阻塞）。
	OnOutput func(termID, workspacePath string, data []byte, seq int64)
	// OnStatus 在终端状态变更（退出、异常或显式关闭）时回调。
	OnStatus func(termID, workspacePath, status string, exitCode int, errMsg string)
}

// CreateOptions 是创建终端实例的入参。
type CreateOptions struct {
	WorkspacePath string
	PresetID      string
	Title         string
	Command       string
	Args          []string
	Env           map[string]string
	Cols          int
	Rows          int
}

// Info 描述一个终端实例的只读状态快照。
type Info struct {
	ID            string            `json:"id"`
	WorkspacePath string            `json:"workspacePath"`
	PresetID      string            `json:"presetId"`
	Title         string            `json:"title"`
	Command       string            `json:"command"`
	Args          []string          `json:"args"`
	Env           map[string]string `json:"env,omitempty"`
	Cols          int               `json:"cols"`
	Rows          int               `json:"rows"`
	Status        string            `json:"status"`
	ExitCode      int               `json:"exitCode"`
	Error         string            `json:"error"`
	Seq           int64             `json:"seq"`
	StartedAt     int64             `json:"startedAt"`
	ExitedAt      int64             `json:"exitedAt"`
}

// SnapshotResult 是 Snapshot 返回的实例元数据与历史缓冲拼接字节。
type SnapshotResult struct {
	Info Info
	Data []byte
}
