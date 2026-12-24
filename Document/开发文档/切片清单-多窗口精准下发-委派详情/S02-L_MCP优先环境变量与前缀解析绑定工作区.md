# T016/S02 L MCP 优先环境变量与前缀解析绑定工作区

## 目标

让 `L mcp` 启动时优先识别 L 内置终端注入的 `L_WORKSPACE_PATH`，无该环境变量时调用 Daemon 的 `window.resolve_workspace` 将子目录 `cwd` 归属到已打开窗口的工作区根目录，保证设计稿与任务精准路由到对应 L 窗口。

## 上下文与边界

- **文件范围**：改：`internal/mcpbridge/server.go`；读：`internal/api/api.go`
- **参照样例**：MCP服务端工具适配，首例见 T011/S04@本地设计工作台（commit T011/S04），对齐实现风格与结构
- **上游依赖**：S01 已在 `internal/api/api.go` 提供 `api.WindowResolveWorkspace`（`window.resolve_workspace`）及 `WindowResolveWorkspaceParams` / `WindowResolveWorkspaceResult`，并在终端启动时注入 `L_WORKSPACE_PATH`。

## 实现要点

1. **绑定工作区解析优先级**（对照 `internal/mcpbridge/server.go` 中 `RunStdio`）
   - 先建立 Daemon RPC 连接（`Connect()`），再解析绑定工作区 `workspace`：
     1. **第一优先级（环境变量 `L_WORKSPACE_PATH`）**：读取 `strings.TrimSpace(os.Getenv("L_WORKSPACE_PATH"))`；若非空且经 `store.NormalizePath` 规范化后为已存在目录（`os.Stat` 且 `IsDir()`），直接使用该目录作为 `workspace`。
     2. **第二优先级（`cwd` + Daemon 最长前缀匹配）**：若未命中环境变量，则取 `os.Getwd()` 并经 `store.NormalizePath` 规范化得到 `cwd`；使用短超时（如 500ms~1s）调用 `rpc.Call(ctx, client, api.WindowResolveWorkspace, api.WindowResolveWorkspaceParams{Path: cwd})`；若调用成功且 `res.Matched && strings.TrimSpace(res.WorkspacePath) != ""`，采用规范化后的 `res.WorkspacePath`。
     3. **回退兜底**：若 `window.resolve_workspace` 未命中或调用失败，回退使用规范化后的 `cwd`，不阻断 MCP 启动。

## 约束与边界

- 不得向 `stdout` 输出任何日志或调试信息（`stdout` 仅用于 stdio MCP 协议帧）。
- 不修改各工具（`design_*`、`task_*`、`log_*`）的参数契约，仅调整 `RunStdio` 注入给 `register(server, client, workspace)` 的 `workspace` 解析逻辑。
- **不做事项**：不修改 `internal/designmcp/`、`internal/dispatchmcp/` 或 `internal/daemon/`；不编写新测试文件。

## 验收标准

- 执行 `go build ./internal/mcpbridge/... ./cmd/myagent` 编译通过无错误。
- 静态核对：
  - `L_WORKSPACE_PATH` 为有效目录时优先采用，不因终端 `cd` 子目录跑偏；
  - 无 `L_WORKSPACE_PATH` 时调用 `api.WindowResolveWorkspace` 归属到已打开窗口根目录，未命中或 RPC 失败时平滑回退 `cwd`。
