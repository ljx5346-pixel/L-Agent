# S07 daemon渠道服务装配、状态栏与migrate子命令（委派）

- **参照样例**：后台服务装配与RPC处理函数注册，首例见 T001/S04@M0工程骨架与TUI外壳（commit T001/S04），另参考 T004/S04@M2下发与桌面窗口管理 的服务装配与状态栏源接入模式。

## 差异点

设计目标：将 6 家供应商（`workbuddy`、`buddy`、`qwenwork`、`trae`、`codearts`、`raccoon`）、渠道核心引擎、聚合通道、Token 用量账本、独立本地网关（默认 `127.0.0.1:8327`）与可选只读迁移能力完整装配进 `daemon` 和 `cmd/myagent`。

1. **`internal/migrate/`（新建，只读幂等迁移包）**：
   - 提供 `Preview(ctx, opts)` 与 `Run(ctx, db, creds, opts)`（默认源目录 `~/.dsh` 与 `~/skills/chatbot-contacts/contacts.json`，绝不修改/删除任何源文件，重复执行幂等合并或跳过）：
     - 渠道与聚合配置：读取 `~/.dsh/jet-hub/state.json`，仅导入 6 家目标供应商（`workbuddy`、`buddy`、`qwenwork`、`trae`、`codearts`、`raccoon`）的启停态、账号元数据与聚合规则（其余供应商记录为跳过并说明原因）。
     - 渠道凭据：读取 `~/.dsh/.credentials.yaml`（或 DSH 既有凭据存储），提取上述 6 家账号对应的 `credentialRef` 内容，经 `store.CredentialStore` 重新用 Windows DPAPI 加密写入 MyAgent 凭据目录；缺失凭据的账号如实记录跳过/需重新登录，不中断整体导入。
     - Token 账本：读取 `~/.dsh/jet-hub/token-ledger.json` 与 `~/.dsh/jet-hub/token-tasks/`，幂等导入历史日用量与任务用量至 `store.LedgerRepo`。
     - 自动签到配置与通讯录：读取 `~/.dsh/jet-hub/auto-checkin.json` 与 `~/skills/chatbot-contacts/contacts.json`，幂等写入 `imported_automations` 与 `imported_contacts`。
   - 返回结构化汇总（与 `api.MigratePreviewResult` / `api.MigrateRunResult` 对齐）。
2. **`internal/daemon/providers.go`（新建）**：
   - 实现 `Service` 接口的 `providerService`：
     - `Start`：初始化 `CredentialStore`、`core.Pool`、`core.Registry`（注册 6 家：`buddy.NewWorkbuddyProvider`、`buddy.NewBuddyProvider`、`qwenwork.NewProvider`、`trae.NewProvider`、`codearts.NewProvider`、`raccoon.NewProvider`）、`core.RefreshScheduler`、`aggregate.Engine`、`ledger.Service`、`gateway.Server`；按 `config.yaml` 的 `gateway` 段启动本地独立 OpenAI 兼容网关并启动后台静默续期调度器。
     - `Stop`：按逆序优雅停止本地网关、续期调度器与进行中的登录任务。
     - `RegisterRPC`：注册 `internal/api/api.go` 中定义的全部 16 个 M3 RPC 方法（`providers.overview`、`providers.set_enabled`、`providers.account.set_enabled`、`providers.account.delete`、`providers.account.refresh`、`providers.account.probe`、`providers.account.login.start`、`providers.account.login.cancel`、`providers.refresh_all`、`providers.aggregate.get`、`providers.aggregate.update`、`providers.ledger.summary`、`providers.logs.list`、`migrate.preview`、`migrate.run`），并将状态变化、登录步骤进度、账本更新、续期日志通过 `bus.Publish` 推送至对应事件主题（`providers.changed`、`provider.login`、`ledger.updated`、`provider.refresh_log`）。
     - 登录、续期、探测等错误统一映射友好中文提示与标准 RPC 错误码（`-32040..-32043`）。
3. **`internal/daemon/daemon.go`、`internal/daemon/services.go`、`internal/daemon/session.go`（修改）**：
   - `daemon.go`：在 `deps` 中补充 `providers store.ProviderRepo`、`ledger store.LedgerRepo` 与 `providerSvc *providerService`，按依赖顺序注册并启动 `providerService`。
   - `services.go`：将 `providerService` 接入状态栏动态源：实时更新 `quota`（额度池：展示健康账号数/在线供应商数，异常时 `warn`/`err`）与 `today`（今日用量：格式化今日总 Token 如 `12.4K` / `1.8M`），同时保持 `wip` 等既有字段不变。
   - `session.go`：在会话 Turn 结束或流式用量产出时，将本次调用的 `Usage`（结合会话档位渠道/模型与 `task_id`）记入 `ledger.Service`（如果请求经 MyAgent 本地网关已记账则避免重复双计，按实际调用路径精准记一次）。
4. **`cmd/myagent/main.go`（修改）**：
   - 新增 `migrate` 子命令（`myagent migrate [--preview]`）：优先通过命名管道调用 daemon 的 `migrate.preview` / `migrate.run`，若 daemon 未运行则直接本地打开 `state.db` 与 `CredentialStore` 执行只读迁移并打印清晰中文摘要。

## 验收标准

- 执行 `go build ./...` 与 `go vet ./...` 零报错（验证：编译）
- 核对 `internal/daemon/providers.go` 已注册全部 6 家供应商（仅此 6 家）与全部 16 个 M3 RPC 方法，`services.go` 已接入 `quota` 与 `today` 状态栏字段，`cmd/myagent/main.go` 已接入 `migrate` 子命令且 `internal/migrate/` 只读不写任何 DSH 源文件（验证：静态核对）
