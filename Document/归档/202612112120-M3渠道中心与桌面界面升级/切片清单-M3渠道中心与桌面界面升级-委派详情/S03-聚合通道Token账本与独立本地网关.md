# S03 聚合通道、Token账本与独立本地网关（委派）

- **参照样例**：流式协议客户端与路由，首例见 T002/S02@M1Agent核心与会话（commit T002/S02），另参考 `<REF_REPOS>\JetHub\src` 中的 `aggregate-*.ts`、`canonical-models.ts`、`token-ledger*.ts` 与 `openai-gateway/`（只读参考，借鉴/翻译的文件头保留 JetHub MIT 版权声明）。

## 差异点

设计稿位置：`Document/架构设计/MyAgent架构设计.md` 第 8.1 节；模块严格遵循 `internal/providers/*` 仅依赖 `internal/llm`、`internal/store`、`internal/providers/core`，不得依赖 `internal/core` 或 `internal/daemon`。

1. **`internal/providers/aggregate/`（新建）**：
   - 基于 `core.Registry`、`core.Pool` 与 `store.ProviderRepo` 的 `aggregate_settings` 实现聚合通道引擎：
     - 跨 6 家已注册渠道汇总模型目录，支持规范模型名归并（`merges` 别名映射、`allowed` 白名单、`rejections` 排除表），对外暴露统一逻辑模型清单及每个模型下参与供应的候选渠道列表与可用状态。
     - 选路与故障转移：`OrderMode` 支持 `expiry`（优先快到期/免费可用账号）与 `custom`（按用户配置的通道顺序），单次 `Stream` 调用按候选顺序尝试，遇到可恢复错误（限流/额度耗尽/单路临时失败）自动顺延切换下一个候选渠道，并记录路由追踪（`TraceEntry`）供诊断。
     - 提供 `GetSettings` / `UpdateSettings` / `ListModels` / `Stream` 方法，供网关与 daemon RPC 直接调用。
2. **`internal/providers/ledger/`（新建）**：
   - 基于 `store.LedgerRepo` 实现线程安全的 Token 用量账本服务 `Service`：
     - `Record(ctx, UsageRecord)`：记录单次请求的 `provider`、`model`、`task_id`、`title` 与 `llm.Usage`（input/output/cache_read/cache_write），写入 `LedgerRepo` 并触发可选回调 `onUpdated`（供 daemon 推送 `ledger.updated` 与更新状态栏今日用量）。
     - `Summary(ctx, rangeKey)`：按 `today`/`7d`/`30d`/`all` 返回按日序列、按渠道、按模型、按任务汇总，结构对齐 `internal/api/api.go` 的 `LedgerSummaryResult`。
     - `TodayTotal(ctx)`：快速返回今日累计总 Token 与请求数（供状态栏展示）。
3. **`internal/providers/gateway/`（新建）**：
   - 独立本地 OpenAI 兼容 HTTP 网关，仅绑定本机回环地址（默认 `127.0.0.1:8327`，由 `store.GatewayConfig` 指定）：
     - 启动时检查 `APIKeyFile`（如 `~/.myagent/gateway-api-key`），不存在时自动生成 32 字节高强度随机令牌（前缀 `ma-`）并原子写入（权限 `0600`）；提供 `Status()` 返回运行态、监听地址、脱敏令牌与完整令牌。
     - 鉴权中间件校验 `Authorization: Bearer <token>`，失败返回标准 OpenAI 风格 `401` JSON。
     - 实现 `GET /v1/models`（汇总 `aggregate/<model>` 与各启用渠道 `<provider>/<model>`）与 `POST /v1/chat/completions`（支持流式 SSE 与非流式 JSON，解析 `model` 字段支持 `aggregate/<id>`、`<provider>/<id>` 或直接逻辑模型名走聚合，透传 `reasoning_effort`、`tools`、`tool_choice`，支持 `X-MyAgent-Task-ID` / `X-MyAgent-Task-Title` 请求头并将流结束后的 `Usage` 自动写入 `ledger.Service`）。
     - 同时实现一个实现 `llm.Client` 接口的进程内直连适配器 `DirectClient`（可直接经 `aggregate` / `core.Registry` 调用并记账，供 MyAgent 进程内零网络开销或经网关调用灵活选用）。

## 验收标准

- 执行 `go build ./...` 与 `go vet ./...` 零报错（验证：编译）
- 核对 `internal/providers/aggregate/`、`internal/providers/ledger/`、`internal/providers/gateway/` 完整实现上述归并选路、多维记账与 OpenAI 兼容网关，且未 import `internal/core`、`internal/daemon` 或 `internal/desktop`（验证：静态核对）
