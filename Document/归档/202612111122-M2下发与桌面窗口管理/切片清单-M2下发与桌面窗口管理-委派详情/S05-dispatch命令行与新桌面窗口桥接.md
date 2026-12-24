# S05 dispatch命令行与新桌面窗口桥接（委派）

- **参照样例**：后台服务装配与RPC处理函数注册，首例见 T001/S04@M0工程骨架与TUI外壳（commit T001/S04）；子命令 CLI 写法参照 `internal/daemon/cli.go` 与 `cmd/myagent/main.go`；桌面桥接端点写法参照 `internal/desktop/bridge.go` 的 `handleWindowTitle`。

## 差异点

设计稿位置：`Document/架构设计/MyAgent架构设计.md` 第五章 5.2 节（表 5-2、表 5-3）、第七章 7.4 与 7.7 节（`Ctrl+W n`）。后端 RPC 契约见 `internal/api/api.go`，`dispatchService` 实现见 `internal/daemon/dispatch.go`。

- `internal/daemon/dispatch_cli.go`：实现 `RunDispatchCLI(args []string) int`：
  - 严格按表 5-2 解析命令行参数：`--tier`、`--list`、`--slice`、`--project`、`--scratchpad`、`--prompt-file`、`--title`、`--timeout`（整型秒数，默认 `api.DefaultDispatchTimeoutSec = 900`）。不引入 `--mode`、`--list-tiers`、`--max-timeout`。
  - 参数与前置环境校验：必填参数缺失、`--project` 目录不存在、`--prompt-file` 文件不存在或内容为空、命名管道连接 `myagent daemon` 失败（服务未运行）或 `dispatch.submit` 返回参数/档位错误（`ErrInvalidParams`/`ErrTierUnavailable`/`ErrPathNotDir`），一律向 `stderr` 打印清晰原因并以退出码 **1** 退出。
  - 连接 `myagent daemon`（复用 `rpc.Dial` + `system.hello` 握手），先订阅 `dispatch.finished`（与 `daemon.stopping`）事件，再调用 `dispatch.submit` 提交任务，然后阻塞等待匹配 `runId` 的 `dispatch.finished` 事件（同时可兜底查询 `dispatch.get` 防漏事件）。
  - 信号中断处理：监听 `os.Interrupt` / `SIGTERM`，收到信号时调用 `dispatch.cancel` 取消服务端对应会话，向 `stderr` 输出取消说明并以退出码 **2** 退出。
  - 结束判定与输出：
    - 退出码 **0**：向 `stdout` 输出且仅输出一行 JSON，固定 5 个字段：`{"status":"...","files_changed":N,"log":"...","result":"...","elapsed":12.3}`（其中 `status` 照填执行器自报的 `done`/`partial`/`blocked`，`files_changed` 为改动文件数量，`elapsed` 为耗时秒数保留 1 位小数）。
    - 退出码 **2**（执行器异常/超时/取消）或退出码 **3**（结果缺失或不符合 schema）：向 `stderr` 输出事件中的真实原因（`Error` / `StderrDetail`），返回对应退出码。
- `cmd/myagent/main.go`：在 `run(args []string)` 的子命令分派 `switch args[0]` 中新增 `case "dispatch": return daemon.RunDispatchCLI(args[1:])`。
- `internal/desktop/bridge.go`：
  - 注册端点 `POST /api/window/new`（`b.handleWindowNew`），校验 Token 与 CORS（同 `handleWindowTitle`），解析 JSON 请求体 `{ "workspacePath": "..." }`（对齐前端 `web/src/api/client.ts` 中 `openNewWindow` 的请求体格式）。
  - 获取当前可执行文件路径（`os.Executable()`），以独立子进程启动新的桌面窗口（参数为 `workspacePath`，若非空则传入；如当前宿主运行在 devURL 模式则透传 `--dev-url`），不等待子进程退出，返回 `200 OK` JSON。

## 验收标准

- `go build ./...` 编译通过（验证：编译）
- `myagent dispatch` 参数集合、退出码 0/1/2/3、stdout 5 字段 JSON 与 Ctrl+C 取消会话逻辑与架构 5.2 节一致（验证：静态核对）
- `internal/desktop/bridge.go` 注册 `/api/window/new` 并与 `web/src/api/client.ts` 的 `openNewWindow` 请求格式一致（验证：静态核对）
