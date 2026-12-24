# S04 后台终端服务、统一下发工具与主Agent默认注入（委派）

- **参照样例**：后台服务装配与RPC处理函数注册，首例见 T001/S04@M0工程骨架与TUI外壳（commit T001/S04），要求严格对齐 `internal/daemon/` 的 `Service` 生命周期、`rpc.Register` 与 `bus.Publish` 风格

## 差异点

- `internal/daemon/terminal.go`（新建）：
  1. 实现 `terminalService`（实现 `Service` 接口），持有 `term.Manager`，初始化时注入输出/状态回调：收到输出时向总线发布 `api.TopicTerminalOutput`，状态变化时发布 `api.TopicTerminalStatus`，新建/关闭/重启终端时发布 `api.TopicTerminalList`；`Stop` 时调用 `CloseAll()` 彻底清理全部终端进程树。
  2. 注册 `internal/api/api.go` 中 S01 声明的全部终端 RPC：`TerminalList`、`TerminalCreate`（支持按 `PresetID` 从 `cfg.Get().Terminal.Presets` 解析命令与参数，或直接使用传入 `Command`/`Args`，缺省走 `DefaultShell`/`DefaultArgs`）、`TerminalWrite`、`TerminalResize`、`TerminalClose`、`TerminalRestart`、`TerminalPresets`、`TerminalSnapshot`。
  3. 将 `term.ErrNotFound` 映射为 `api.ErrTerminalNotFound`，`term.ErrStartFailed` 映射为 `api.ErrTerminalStartFailed`。
- `internal/daemon/dispatch.go`：
  1. 扩展 `dispatchService` 的提交流程以支持 `DispatchSubmitParams.Executor` 与 `Coord`：当 `Executor` 非空且不等于 `"self"` 时，从 `cfg.Get().Executors`（叠加 `executor.DefaultRegistry`）查找对应模板并调用统一 `executor.RunExternal`（自动对接 `logwatch.Follower` 直推与对应日志格式），未找到模板返回 `api.ErrExecutorTemplateNotFound`；原 `self` 路径与无 `Executor` 时的默认行为保持完全兼容。
  2. 为同包其他服务提供可复用的内部方法（提交外部或内置执行器任务、查询状态/等待结果、取消任务），供下方 `dispatch` 原生工具调用。
- `internal/tools/dispatch.go` 与 `internal/tools/tools.go`：
  1. 在 `internal/tools/` 新增原生工具 `dispatch`（通过接口依赖注入后端下发能力，避免 `tools` 反向 import `daemon`），支持三类动作：`submit`（指定 `executor`（如 `self`/`claude`/`agy`/`agy-wsl`/`codex`/`kimi`）、`tier`/`coord`、`project`、`prompt`、`title`、`list`、`slice`、`timeout`，返回 `run_id` 与初始状态）、`status`（查询/可选 `wait: true` 阻塞等待终态并返回结果摘要）、`cancel`（取消运行中的任务）。
  2. 在 `tools.go` 装配入口支持可选注册 `dispatch` 工具，并支持按 `AllowTools []string`（非空时白名单过滤，空时全量注册）构建工具集。
- `internal/daemon/session.go` 与 `internal/daemon/daemon.go`：
  1. 在 `sessionService` 注册 `api.MainAgentOptions`（`main_agent.options`）RPC，返回 `cfg.Get()` 中的可用 MyAgent 档位、默认注入的 `DefaultSkills` / `DefaultTools` 与 `ExternalPresets`。
  2. 扩展 `session.create` 与会话运行构建逻辑：当 `SessionCreateParams.MainAgent == true` 时，读取 `InjectSkills`（缺省用 `cfg.MainAgent.DefaultSkills`）在系统提示中显式声明本会话默认启用的技能清单并引导模型按需加载；读取 `AllowTools`（缺省用 `cfg.MainAgent.DefaultTools`）构建工具集，并为主Agent 交互会话注册 `dispatch` 原生工具，使 MyAgent 主Agent 可直接调用各类外部/内置执行器。
  3. 在 `internal/daemon/daemon.go` 装配 `terminalService`，并将 `dispatchService` 的下发能力桥接给 `sessionService`。

## 验收标准

- 执行 `go build ./...` 与 `go vet ./...` 零报错（验证：编译）
- 核对 `internal/daemon/terminal.go` 已注册全部 8 个 `terminal.*` RPC 并接入 `term.Manager` 与事件总线，且 `daemon.go` 已完成服务装配（验证：静态核对）
- 核对 `internal/tools/dispatch.go`、`internal/daemon/dispatch.go`、`internal/daemon/session.go` 已打通配置模板下发（含 `agy-wsl`）、`dispatch` 原生工具与 `main_agent.options` / 默认注入 SKILL 与 TOOL 列表（验证：静态核对）
