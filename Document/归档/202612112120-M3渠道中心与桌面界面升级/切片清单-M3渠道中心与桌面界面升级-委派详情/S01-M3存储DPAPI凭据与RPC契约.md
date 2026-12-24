# S01 M3存储、DPAPI凭据与RPC契约（委派）

- **参照样例**：配置文件与嵌入式库持久化层，首例见 T001/S02@M0工程骨架与TUI外壳（commit T001/S02），另参考 T004/S01@M2下发与桌面窗口管理 的迁移与 RPC 扩展写法，要求对齐该样例的实现风格与质量水准。

## 差异点

设计稿位置：`Document/架构设计/MyAgent架构设计.md` 第 2.3 节、第 8 章（注意：本轮供应商范围收窄为 6 家：`workbuddy`、`buddy`、`qwenwork`、`trae`、`codearts`、`raccoon`；MyAgent 为独立 Agent，本地网关使用独立回环端口默认 `8327`，不接管 DSH）。

1. **`internal/store/migrations/0004_providers.sql`（新建）**：
   - `provider_configs` 表：保存各渠道启用状态与配置 JSON（`provider TEXT PRIMARY KEY, enabled INTEGER NOT NULL DEFAULT 1, order_index INTEGER NOT NULL DEFAULT 0, settings_json TEXT NOT NULL DEFAULT '{}', updated_at INTEGER NOT NULL`）。
   - `provider_accounts` 表：保存账号非敏感元数据（`id TEXT PRIMARY KEY, provider TEXT NOT NULL, nickname TEXT NOT NULL DEFAULT '', enabled INTEGER NOT NULL DEFAULT 1, credential_ref TEXT NOT NULL, refreshable INTEGER NOT NULL DEFAULT 0, status TEXT NOT NULL DEFAULT 'ok', last_error TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL, expires_at INTEGER NOT NULL DEFAULT 0, last_refresh_at INTEGER NOT NULL DEFAULT 0, rate_limits_json TEXT NOT NULL DEFAULT '{}', quota_json TEXT NOT NULL DEFAULT '{}', meta_json TEXT NOT NULL DEFAULT '{}'`），建 `provider` 索引。
   - `aggregate_settings` 表：单行配置（`id INTEGER PRIMARY KEY CHECK (id = 1), order_mode TEXT NOT NULL DEFAULT 'expiry', merges_json TEXT NOT NULL DEFAULT '{}', allowed_json TEXT NOT NULL DEFAULT '{}', rejections_json TEXT NOT NULL DEFAULT '{}', order_json TEXT NOT NULL DEFAULT '{}', updated_at INTEGER NOT NULL`）。
   - `refresh_logs` 表：记录后台续期/探测/换号活动日志（`id INTEGER PRIMARY KEY AUTOINCREMENT, ts INTEGER NOT NULL, provider TEXT NOT NULL, account_id TEXT NOT NULL DEFAULT '', action TEXT NOT NULL, status TEXT NOT NULL, summary TEXT NOT NULL DEFAULT '', detail TEXT NOT NULL DEFAULT ''`），建 `ts` 索引。
   - `token_ledger_daily` 表：按日/渠道/模型聚合用量（`day TEXT NOT NULL, provider TEXT NOT NULL, model TEXT NOT NULL, requests INTEGER NOT NULL DEFAULT 0, input_tokens INTEGER NOT NULL DEFAULT 0, output_tokens INTEGER NOT NULL DEFAULT 0, cache_read_tokens INTEGER NOT NULL DEFAULT 0, cache_write_tokens INTEGER NOT NULL DEFAULT 0, updated_at INTEGER NOT NULL, PRIMARY KEY (day, provider, model)`）。
   - `token_ledger_tasks` 表：按任务身份/渠道/模型聚合用量（`task_id TEXT NOT NULL, title TEXT NOT NULL DEFAULT '', provider TEXT NOT NULL, model TEXT NOT NULL, requests INTEGER NOT NULL DEFAULT 0, input_tokens INTEGER NOT NULL DEFAULT 0, output_tokens INTEGER NOT NULL DEFAULT 0, cache_read_tokens INTEGER NOT NULL DEFAULT 0, cache_write_tokens INTEGER NOT NULL DEFAULT 0, first_ts INTEGER NOT NULL, last_ts INTEGER NOT NULL, PRIMARY KEY (task_id, provider, model)`），建 `last_ts` 索引。
   - `imported_automations` 与 `imported_contacts` 表：承接 `myagent migrate` 导入的自动签到任务草稿与微信通讯录（供 M5/M6 直接读取），字段简洁含主键、名称、启用态、JSON 载荷、更新时间。
2. **`internal/store/credentials_windows.go` 与 `internal/store/credentials_other.go`（新建）**：
   - 基于 `golang.org/x/sys/windows` 调用 Win32 `CryptProtectData` / `CryptUnprotectData`（当前用户范围，零 CGO），在 `<MYAGENT_HOME>/credentials/<safe_ref>.dpapi` 逐条加密读写与删除账号凭据 JSON；写文件走 `writeFileAtomic`。非 Windows 构建标签提供编译占位错误返回，保持跨平台可静态检查。
   - 导出 `CredentialStore`（`Save(ref string, plaintext []byte) error`、`Load(ref string) ([]byte, error)`、`Delete(ref string) error`、`Exists(ref string) bool`）。
3. **`internal/store/provider.go`、`internal/store/ledger.go`（新建）与 `internal/store/db.go`（修改）**：
   - `ProviderRepo`：提供 6 家渠道启停与配置读写、账号 CRUD 与状态/限流/额度更新、聚合配置读写、续期日志追加与按条件分页查询、以及 `imported_automations` / `imported_contacts` 的幂等 Upsert。
   - `LedgerRepo`：提供 `RecordUsage`（事务内同时累加 `token_ledger_daily` 与可选的 `token_ledger_tasks`）、按日期范围汇总、按渠道汇总、按模型汇总、按任务列表查询与今日总用量查询。
   - `db.go`：暴露 `(d *DB) Providers() ProviderRepo` 与 `(d *DB) Ledger() LedgerRepo`。
4. **`internal/store/config.go`（修改）**：
   - 在 `Config` 中新增 `Gateway GatewayConfig`（`Enabled bool` 默认 `true`、`Host string` 默认 `"127.0.0.1"`、`Port int` 默认 `8327`、`APIKeyFile string` 默认 `~/.myagent/gateway-api-key`），校验 `Host` 仅允许本机回环（`127.0.0.1` / `localhost` / `::1`）且 `Port` 在 `1..65535`。
   - `defaultConfigText` 与 `defaultConfig()` 中新增 `myagent` 端点（指向 `http://127.0.0.1:8327/v1` 与 `api_key_file: ~/.myagent/gateway-api-key`）并保留既有端点兼容；`applyToNode` 同步维护 `gateway` 配置段。
5. **`internal/api/api.go`（修改）**：
   - 新增 M3 错误码：`ErrProviderNotFound = -32040`、`ErrAccountNotFound = -32041`、`ErrLoginInProgress = -32042`、`ErrGatewayUnavailable = -32043`。
   - 新增 M3 事件主题：`TopicProvidersChanged = "providers.changed"`、`TopicProviderLogin = "provider.login"`、`TopicLedgerUpdated = "ledger.updated"`、`TopicRefreshLog = "provider.refresh_log"`。
   - 新增 M3 RPC 方法描述符与请求/响应结构体：
     - `ProvidersOverview`（`providers.overview`）：返回网关状态（地址/端口/运行态/令牌掩码及可复制令牌）、6 家渠道卡片列表（含账号数、健康数、额度汇总、启用态、最近刷新时间）、全部账号详情、今日用量摘要。
     - `ProviderSetEnabled`（`providers.set_enabled`）
     - `AccountSetEnabled`（`providers.account.set_enabled`）
     - `AccountDelete`（`providers.account.delete`）
     - `AccountRefresh`（`providers.account.refresh`）
     - `AccountProbe`（`providers.account.probe`）
     - `AccountLoginStart`（`providers.account.login.start`）与 `AccountLoginCancel`（`providers.account.login.cancel`）：支持步骤化登录进度推送（`step`、`message`、`verify_url`、`user_code`、`qr_data`、`done`、`error`、`friendly_hint`）。
     - `ProvidersRefreshAll`（`providers.refresh_all`）
     - `AggregateGet`（`providers.aggregate.get`）与 `AggregateUpdate`（`providers.aggregate.update`）
     - `LedgerSummary`（`providers.ledger.summary`）：按范围（`today`/`7d`/`30d`/`all`）返回按日序列、按渠道、按模型、按任务汇总。
     - `RefreshLogsList`（`providers.logs.list`）：按渠道/状态筛选返回最近续期与活动日志。
     - `MigratePreview`（`migrate.preview`）与 `MigrateRun`（`migrate.run`）：返回只读迁移预览与执行结果摘要。

## 验收标准

- 执行 `go build ./...` 与 `go vet ./...` 零报错（验证：编译）
- 核对 `0004_providers.sql`、`credentials_windows.go`、`provider.go`、`ledger.go`、`config.go`、`api.go` 已按上述表结构、DPAPI 加密与 RPC 方法名完整落位，且未引入任何新外部依赖或破坏既有迁移（验证：静态核对）
