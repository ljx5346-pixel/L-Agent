# S02 Windows ConPTY 伪终端托管引擎（委派）

- **参照样例**：净新类别首例（Windows伪终端进程托管引擎）；进程树托管参考 `internal/executor/job_windows.go`，错误与并发风格对齐仓库 Go 惯例

## 差异点

- **WSL 执行环境约束**：本切片运行在 WSL（Linux）侧，WSL 内未安装 Linux `go`。禁止执行 `go.exe doc` 查文档，也不要在 WSL 内运行 Windows ConPTY 实跑程序（ConPTY 实跑留给 Windows 侧主Agent 回收时验证）。编译与静态检查使用 `timeout 60 "/mnt/c/Program Files/Go/bin/go.exe" build ./...` 与 `timeout 60 "/mnt/c/Program Files/Go/bin/go.exe" vet ./...`；如需查看 `golang.org/x/sys/windows` 签名，直接读取本地 Go 模块缓存或按标准 Win32 `kernel32.dll` 导出函数（`CreatePseudoConsole`、`ResizePseudoConsole`、`ClosePseudoConsole`）实现。
- `internal/term/`（新建包，Windows 专用实现放在 `*_windows.go`，按需配非 Windows 存根以保持跨平台静态检查清晰）：
  1. **ConPTY 封装**：通过 `golang.org/x/sys/windows`（零 CGO）调用 `CreatePseudoConsole`、`ResizePseudoConsole`、`ClosePseudoConsole`、`NewProcThreadAttributeList`、`Update`（`PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE`）与 `CreateProcess`（`EXTENDED_STARTUPINFO_PRESENT`）启动交互式子进程，并把子进程挂入 Job Object（参考 `internal/executor/job_windows.go`，`JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE` 确保关闭或终止时整棵进程树无残留）。
  2. **多实例终端管理器（`Manager`）**：
     - 支持按工作目录（`WorkspacePath`）管理多个并发终端实例（每个实例具备唯一 `ID`、`WorkspacePath`、`PresetID`、`Title`、`Command`、`Args`、`Cols`、`Rows`、`Status`（`running`/`exited`）、`ExitCode`、`Error`、`StartedAt`、`ExitedAt`）；
     - 提供 `Create`、`List(workspacePath)`、`Get(id)`、`Write(id, data)`、`Resize(id, cols, rows)`、`Close(id)`、`Restart(id)`、`Snapshot(id)`、`CloseAll()` 方法；
     - 并发安全；切换工作目录或客户端断开时不终止终端进程（后台保活）；仅在显式 `Close(id)` 或 `CloseAll()` 时关闭 ConPTY 并结束整棵进程树。
  3. **输出读取与环形缓冲**：
     - 独立协程持续读取 ConPTY 输出管道，按单调递增 `Seq` 写入容量可配的环形字节缓冲（默认 `262144` 字节，来自 `store.TerminalConfig.ScrollbackBytes`），同时触发回调 `OnOutput(termID, workspacePath, data, seq)`；
     - 进程退出时更新状态与 `ExitCode` 并触发 `OnStatus(termID, workspacePath, status, exitCode, errMsg)`，保留环形缓冲内容供前端继续查看或重连回放；
     - `Write` 支持向 ConPTY 输入管道写入原始字节（UTF-8 / VT 控制序列如 `\r`、`\x03`、方向键序列等）；`Resize` 校验合法行列范围后调用 `ResizePseudoConsole`。
  4. **哨兵错误**：定义 `ErrNotFound`、`ErrClosed`、`ErrStartFailed` 等哨兵错误，供上层 `daemon` 映射为 `api.ErrTerminalNotFound` / `api.ErrTerminalStartFailed`。

## 验收标准

- 执行 `timeout 60 "/mnt/c/Program Files/Go/bin/go.exe" build ./...` 与 `timeout 60 "/mnt/c/Program Files/Go/bin/go.exe" vet ./...` 零报错（验证：编译）
- 核对 `internal/term/` 零 CGO，仅使用 `golang.org/x/sys/windows` 调用 ConPTY 与 Job Object，具备 `Create`/`List`/`Get`/`Write`/`Resize`/`Close`/`Restart`/`Snapshot`/`CloseAll` 完整接口与环形缓冲（验证：静态核对）
