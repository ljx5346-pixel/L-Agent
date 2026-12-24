# T016/S01 Daemon 单目录单窗口注册表与终端注入

## 目标

在 Daemon 侧建立“规范化工作目录 ↔ 唯一在线桌面窗口”的单占注册表与最长前缀解析能力，按单连接隔离桌面断连时的终端清理，并在创建内置终端时注入 `L_WORKSPACE_PATH`（含 WSL 透传），为多窗口互斥与 MCP 精准路由提供统一服务端底座。

## 上下文与边界

- **文件范围**：改：`internal/api/api.go`、`internal/rpc/server.go`、`internal/daemon/daemon.go`、`internal/daemon/window.go`（新建）、`internal/daemon/terminal.go`
- **参照样例**：后台服务装配与RPC处理函数注册，首例见 T001/S04@M0工程骨架与TUI外壳（commit T001/S04），对齐实现风格与结构
- **下游交付**：
  - `api.TopicWindowFocus`（`"window.focus"`）及 `api.WindowFocusEvent`（`WindowID`、`WorkspacePath`）
  - `api.WindowClaim`（`"window.claim"`）及 `api.WindowClaimParams`（`WindowID`、`WorkspacePath`、`FocusOnConflict`）/ `api.WindowClaimResult`（`Claimed`、`Conflict`、`OwnerWindowID`、`WorkspacePath`）
  - `api.WindowResolveWorkspace`（`"window.resolve_workspace"`）及 `api.WindowResolveWorkspaceParams`（`Path`）/ `api.WindowResolveWorkspaceResult`（`WorkspacePath`、`Matched`、`WindowID`）

## 实现要点

1. **RPC 契约定义**（对照 `internal/api/api.go`）
   - 新增事件主题常量 `TopicWindowFocus = "window.focus"` 及负载 `WindowFocusEvent{WindowID string, WorkspacePath string}`（json tag 为 `windowId`、`workspacePath`）。
   - 新增方法 `WindowClaim = Method[WindowClaimParams, WindowClaimResult]{Name: "window.claim"}`：`WindowClaimParams` 含 `WindowID`、`WorkspacePath`、`FocusOnConflict`（bool）；`WindowClaimResult` 含 `Claimed`（bool）、`Conflict`（bool）、`OwnerWindowID`（string）、`WorkspacePath`（string）。
   - 新增方法 `WindowResolveWorkspace = Method[WindowResolveWorkspaceParams, WindowResolveWorkspaceResult]{Name: "window.resolve_workspace"}`：`Params` 含 `Path`；`Result` 含 `WorkspacePath`、`Matched`（bool）、`WindowID`（string）。

2. **RPC 服务端单连接断连钩子**（对照 `internal/rpc/server.go`）
   - 在 `rpc.Server` 上增加 `OnDisconnect func(c *Conn)`（在连接移除并释放对应状态时触发，与既有 `OnLastDisconnect`、`OnIdle` 保持同一并发与锁纪律，不破坏既有回调行为）。

3. **窗口单占注册表与服务装配**（新建 `internal/daemon/window.go`，接入 `internal/daemon/daemon.go`）
   - 实现 `windowService`（实现 `Service` 接口，注册 `window.claim` 与 `window.resolve_workspace`），内部维护并发安全的 `conn -> {windowId, workspacePath}` 与 `lowerNormWorkspace -> conn` 双向映射。
   - `window.claim` 逻辑：
     - `windowId` 为空时返回参数错误；`workspacePath` 为空时释放该 `conn` 之前占用的目录并返回 `Claimed: true`。
     - `workspacePath` 非空时用 `store.NormalizePath` 规范化（Windows 大小写不敏感匹配键用 `strings.ToLower`）。若该目录已被**另一个不同 `conn`** 占用，返回 `Claimed: false, Conflict: true, OwnerWindowID: owner.windowID, WorkspacePath: norm`；当 `FocusOnConflict` 为 true 时向事件总线发布 `TopicWindowFocus`（带 `OwnerWindowID` 和 `WorkspacePath`）。
     - 若未被占用或已归属当前 `conn`，则更新登记（若该 `conn` 之前占了旧目录则同步释放旧映射），返回 `Claimed: true, Conflict: false, OwnerWindowID: windowId, WorkspacePath: norm`。
   - `window.resolve_workspace` 逻辑：对输入 `Path` 做 `store.NormalizePath`，在当前在线已登记的所有窗口工作区中查找**精确相等或目录边界前缀匹配的最深目录**（注意避免 `D:\Proj` 误匹配 `D:\Proj2`，须校验路径分隔符边界），命中返回 `Matched: true, WorkspacePath, WindowID`，未命中返回 `Matched: false, WorkspacePath: norm`。
   - 断连清理：在 `daemon.go` 中装配 `windowService`，并在 `server.OnDisconnect` 回调中调用 `windows.releaseConn(c)`；若该断连的桌面连接曾占用某个 `workspacePath`，仅关闭该工作区的终端（调用 `terminals.closeWorkspaceTerminals(ws)`），不影响其他在线桌面窗口的终端。保留 `OnLastDisconnect` 兜底全清逻辑。

4. **终端环境变量注入与按工作区回收**（对照 `internal/daemon/terminal.go`）
   - 在 `terminalService.createOptions` 中，当 `opts.WorkspacePath` 非空时，规范化路径后写入 `opts.Env["L_WORKSPACE_PATH"] = normWorkspace`（注意先初始化或克隆 `opts.Env`，不覆盖预设已有其他变量）。
   - 同时维护 `opts.Env["WSLENV"]`：以当前进程 `os.Getenv("WSLENV")`（或预设已有 `WSLENV`）为基础，若尚未包含 `L_WORKSPACE_PATH/u` 则以冒号 `:` 追加 `L_WORKSPACE_PATH/u`，使 WSL 内子进程也能继承原始 Windows 工作区路径。
   - 新增 `closeWorkspaceTerminals(workspacePath string)`：列出并异步关闭属于该 `workspacePath` 的全部终端实例并发布 `publishList(workspacePath)`，不干扰其他工作区的终端。

## 约束与边界

- Windows 路径比较一律忽略大小写且先经 `store.NormalizePath` 规范化；前缀匹配必须校验目录边界（精确相等或紧跟路径分隔符 `filepath.Separator`），严禁出现 `D:\foo` 匹配 `D:\foobar` 的前缀误判。
- `server.OnDisconnect` 中调用终端关闭必须异步或先释放 RPC 服务端锁，避免在连接清理锁内阻塞等待子进程树退出（沿用既有 `releaseDesktopTerminals` 的防死锁思路）。
- **不做事项**：不修改 `internal/mcpbridge/`、`internal/desktop/` 或前端代码；不编写新测试文件。

## 验收标准

- 执行 `go build ./internal/api/... ./internal/rpc/... ./internal/daemon/... ./cmd/myagent` 编译通过无错误。
- 静态核对：
  - `window.claim` 对同目录不同连接返回 `conflict=true` 且在 `focusOnConflict=true` 时广播 `window.focus`；
  - `window.resolve_workspace` 对子目录命中目录边界最长前缀，且不误匹配同前缀兄弟目录；
  - 单桌面窗口断连仅回收其所属工作区终端，不误杀其他在线窗口终端；
  - 终端创建同时注入 `L_WORKSPACE_PATH` 与 `WSLENV` 中的 `L_WORKSPACE_PATH/u`。
