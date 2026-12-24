# S01 官方API端点与会话直连去借道（委派）

- **参照样例**：后台服务装配与RPC处理函数注册，首例见 T001/S04@M0工程骨架与TUI外壳（commit T001/S04），要求对齐该样例的实现风格/质量水准

## 差异点

- `internal/store/config.go`（`defaultConfigText`、`defaultConfig`）：彻底修复默认借道外部 DSH（8326 端口）的缺陷。默认 `llm.endpoints` 不再把 `jethub`（8326、`~/.dsh/openai-gateway/api-key`）作为默认端点；所有默认 `tiers` 的 `endpoint` 改为 `myagent`（本机内置通道）。新增配置辅助方法 `HasLegacyExternalJetHub()`（检测现存 `config.yaml` 中是否存在指向 `127.0.0.1:8326` 或名为 `jethub` 的档位）与 `MigrateTiersToLocal()`（将此类残留档位一键改写为 `myagent` 并保留原注释落盘）。
- `internal/store/migrations/0005_channels_v2.sql` + `internal/store/official_endpoints.go` + `internal/store/db.go`：
  - 新增 `official_endpoints` 表：存储可视化配置的官方 API / 自定义端点，字段含 `id`（主键，如 `deepseek-official` 或自定义短 ID）、`name`（显示名）、`preset`（`deepseek` / `openai` / `anthropic`）、`protocol`（`openai` / `anthropic`）、`base_url`、`credential_ref`（经现有 Windows DPAPI `CredentialStore` 加密存放 API Key，不在数据库或配置中存明文）、`enabled`、`models_json`（模型清单 JSON 数组，每项含 `id`/`name`/`context_window`/`reasoning`）、`default_reasoning`、`supports_balance`（DeepSeek 官方为 true）、`created_at`、`updated_at`。
  - 扩展 `sessions` 表（在 `0005_channels_v2.sql` 中 `ALTER TABLE sessions ADD COLUMN`）：新增 `model_source`（`aggregate` / `provider` / `official` / `tier`）、`model_id`（如 `aggregate/deepseek-v4-1-flash`、`workbuddy/xxx`、`official:deepseek-official/deepseek-chat`）、`reasoning`、`last_route_json`（记录最近一轮实际命中的来源/供应商/账号/模型，供界面透明展示），同时保留既有 `tier` 列向后兼容。
  - 在 `internal/store/session.go` 与 `internal/store/db.go` 同步读写上述新列，并暴露 `OfficialEndpointRepo`；若 `official_endpoints` 表为空，内置只读模板列表（不自动启用）供前端「一键添加 DeepSeek 官方」使用（DeepSeek 官方默认 `base_url: https://api.deepseek.com/v1`，`protocol: openai`，`supports_balance: true`，默认模型 `deepseek-chat`、`deepseek-reasoner`）。
- `internal/daemon/endpoints.go` + `internal/daemon/daemon.go`：
  - 新增官方端点管理服务 `endpointService`（挂载到 `daemon.go`），复用 `CredentialStore` 加密读写 API Key，注册以下 RPC（契约定义放入 `internal/api/api.go`）：
    - `endpoints.list`：返回全部已配置官方端点（API Key 仅返回脱敏摘要 `has_key`/`masked_key`，不返回明文）及预置模板清单。
    - `endpoints.save`：新建或更新端点（传入空 `api_key` 且为编辑已有端点时保留原加密凭据；传入新 `api_key` 时覆盖加密保存）。
    - `endpoints.delete`：删除端点并清理对应加密凭据。
    - `endpoints.test`：使用保存的或临时传入的参数对 `{base_url}/models`（或 Anthropic 兼容探活）发起连通性测试，返回 `ok`/`latency_ms`/`models`/`error`。
    - `endpoints.models`：拉取指定端点的上游 `/models` 列表供界面一键同步。
    - `endpoints.balance`：对 `supports_balance=true`（如 DeepSeek 官方 `GET https://api.deepseek.com/user/balance`）查询官方账户余额，返回各币种 `total_balance`、`granted_balance`、`topped_up_balance`、`is_available`。
    - `config.migrate_local`：调用 `MigrateTiersToLocal()` 并热重载 `sessionService` 的 `router`，返回更新后的档位信息。
- `internal/daemon/session.go` + `internal/daemon/daemon.go` + `internal/llm/router.go`：
  - 将 `internal/providers/gateway/direct.go` 中已实现但未接线的 `DirectClient` 真正接入 `sessionService`（在 `daemon.go` 把 `providers` 引擎/账本和 `endpoints` 注入 `sessions`）。
  - 解析会话模型优先级：若 `row.ModelID` 非空，按前缀路由：① `official:<epID>/<model>` → 由 `endpointService` 构造对应 `OpenAIClient`/`AnthropicClient`（动态读取解密 Key），并计入账本（provider 记为 `official:<epID>`）；② `aggregate/<model>` 或 `<provider>/<model>` → 直接使用进程内 `DirectClient` 调用内置渠道引擎并自动记账，零网络开销；③ 否则回退到 `resolveTier(row.Tier)`，且若该 tier 指向 `myagent` 端点也直接走进程内 `DirectClient`（不再经过 HTTP 回环）。
  - 当所选渠道无可用账号且未配置官方端点时，返回清晰中文错误（含错误码提示引导去配置渠道或官方 API），绝不静默回退到外部 DSH。
  - 新增 RPC：`session.models`（聚合返回：① 内置 `aggregate` 可用模型；② 6 家已启用供应商的可用模型及健康账号数；③ 已启用且有 Key 的官方端点模型；④ `legacy_jethub_warning` 布尔值，标识当前 `config.yaml` 是否仍残留外部 DSH 8326 档位）与 `session.set_model`（更新会话的 `model_source`/`model_id`/`reasoning` 并广播 `session.updated`）。
  - 在 `session.get` 与 `session.list` 返回的会话摘要中补全 `model_source`、`model_id`、`reasoning`、`last_route`（含来源类型、展示名、模型、实际命中的供应商/账号），让前端界面透明体现当前调用归属。

## 验收标准

- 执行 `go build ./...` 与 `go vet ./...` 全部通过，无编译错误与告警（验证：编译）
- `internal/store/config.go` 中默认 `tiers` 不再指向 `jethub` 或 `127.0.0.1:8326`，均指向 `myagent`；且 `HasLegacyExternalJetHub` / `MigrateTiersToLocal` 存在（验证：静态核对）
- `internal/daemon/session.go` 已接入 `gateway.NewDirectClient`，支持 `aggregate/`、`<provider>/`、`official:<id>/` 三类模型解析，且 `session.models`、`session.set_model`、`endpoints.list`/`save`/`delete`/`test`/`models`/`balance`、`config.migrate_local` 全部在 `internal/api/api.go` 定义并完成 RPC 注册（验证：静态核对）
- 官方 API Key 仅通过 `store.CredentialStore` 加密存储，`endpoints.list` 返回结构中不含明文 `api_key` 字段（验证：静态核对）
