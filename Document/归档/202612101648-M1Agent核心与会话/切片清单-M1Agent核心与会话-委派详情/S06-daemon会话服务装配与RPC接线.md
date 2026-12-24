# S06 daemon会话服务装配与RPC接线（委派）

- **参照样例**：后台服务装配与RPC处理函数注册，首例见 T001/S04@M0工程骨架与TUI外壳（commit T001/S04），要求对齐 `internal/daemon/daemon.go` 与 `internal/daemon/services.go` 的 `Service` 生命周期接口、泛型 `rpc.Register`、`bus.Publish` 及存储错误映射风格。

## 差异点

设计稿位置：`Document/架构设计/M1技术方案.md` 第 2 节、第 9 节、第 10.2 节。

- `internal/daemon/daemon.go` 与 `internal/daemon/services.go`：
  - 将 `store.DB.Sessions()` 注入 `deps`，并注册新增的 `sessionService`（实现 `Service` 接口：`Start` 初始化 `llm.Router` 与 `mcp.Manager` 并后台连接已配置的 MCP 服务器；`Stop` 取消全部运行中会话并关闭 `mcp.Manager`）。
  - 扩展 `mapStoreError`（将 `store.ErrNotFound` 映射为 `rpc.SessionNotFound` 或对应业务错误；`llm.ErrUnknownTier` 映射为 `rpc.TierUnavailable`）。
  - 更新状态栏 `tasks` 字段数据源，使其反映当前运行中会话数量（运行态变化时触发 `status.NotifyChanged()`）。
- `internal/daemon/session.go`（新建）：
  - 注册表 10-1 全部 11 个 RPC 方法：`session.list`、`session.create`、`session.get`、`session.send`、`session.cancel`、`session.fork`、`session.delete`、`session.approve`、`session.answer`、`session.setTier`、`tiers.list`。
  - 实现会话运行管理器：每个运行中会话持有独立 `cancelFunc`、审批挂起表（`requestId -> chan`）与提问挂起表（`requestId -> chan`）；`session.send` 校验会话未运行（否则返回 `-32021`）后异步启动 goroutine：
    - 构造 `skills.Loader` 与系统提示、装配 `core.Registry`（内置工具 + MCP 工具 + `subagent` 回调）、挂载审批 Hook（`interactive` 用配置默认策略，`executor` 强制 `bypass` + 执行器 git 写禁令）、循环防护 Hook、流式与事件广播 Hook（经 `bus` 发布 `session.stream` / `session.event` / `session.approval` / `session.question` / `session.updated`）。
    - `mode == executor` 时走 `executor.SelfExecutor` 执行（含 `codex-result.schema.json` 校验与最多 2 轮自动纠错）；`mode == interactive` 走 `core.Runner.RunTurn`。
    - Turn 结束（完成/取消/失败）时更新 SQLite 会话状态、事件计数与累计 token 用量并发布 `session.updated`。
  - `session.create` 创建 JSONL 日志与 SQLite 索引并发布 `session.created`；`session.fork` 复制日志并注册新索引；`session.delete` 校验未运行后删索引与日志文件；`session.approve` / `session.answer` 唤醒对应挂起通道（不存在时返回 `-32023`）。
- 不编写单元测试文件。

## 验收标准

- 执行 `go build ./internal/daemon/... ./cmd/myagent/...` 与 `go vet ./internal/daemon/... ./cmd/myagent/...` 均无报错（验证：编译）
- 11 个 RPC 方法全部注册到 `rpc.Router`，5 类会话事件主题全部经 `bus` 发布，`executor` 模式接入 `executor.SelfExecutor`，`mcp.Manager` 随服务启停管理（验证：静态核对）
