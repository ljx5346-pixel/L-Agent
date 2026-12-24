# S05 CodeArts与Qwenwork渠道适配器（委派）

- **参照样例**：流式协议客户端与路由，首例见 T002/S02@M1Agent核心与会话（commit T002/S02），接口契约严格对齐 T005/S02 的 `internal/providers/core.Provider`。

## 差异点

前置必读（只读参考，不修改其中文件）：
- `<REF_REPOS>\JetHub\docs\agent-notes\providers-codearts.md`
- `<REF_REPOS>\JetHub\docs\agent-notes\providers-qwenwork.md`
- `<REF_REPOS>\JetHub\docs\agent-notes\providers-qoder.md`
- `<REF_REPOS>\JetHub\docs\agent-notes\protocol-wire.md`
- `<REF_REPOS>\JetHub\src\codearts-credits.ts`、`codearts-vision.ts`、`oauth.ts`、`llm-adapter.ts`、`qwenwork-mint.ts`、`qwenwork-adapter.ts`、`qoder-oauth.ts`、`qoder-credits.ts`、`qoder-product.ts`、`qoder-catalog.ts`

所有翻译/借鉴自 JetHub 的 Go 文件头部须保留 JetHub（MIT）版权声明，并将协议要点写入包注释。

1. **`internal/providers/codearts/`（新建）**：
   - 导出 `NewProvider(...)`（ID=`"codearts"`，显示名 `"CodeArts"`），实现 `core.Provider`：
     - OAuth 登录（回环回调 / 浏览器打开，推送 `core.LoginProgress`）与静默续期 `Refresh`。
     - `ProbeQuota`：按 `codearts-credits.ts` 协议查询额度与重置时间。
     - `ListModels` 与 `Stream`：按 `providers-codearts.md` 与 `llm-adapter.ts` 实现模型目录与 OpenAI 兼容流式对话、工具调用、推理字段解析及标准错误映射（附友好中文提示）。
2. **`internal/providers/qwenwork/`（新建）**：
   - 导出 `NewProvider(...)`（ID=`"qwenwork"`，显示名 `"千问办公 (Qwenwork)"`），实现 `core.Provider`（独立实现所需协议，不额外暴露 `qoder` 渠道）：
     - 设备码 OAuth 登录（`https://gateway.qwenwork.cn`，带 `X-QwenWork-*` 请求头，推送 `VerifyURL`/`UserCode` 给前端引导复制）与静默续期 `Refresh`。
     - 会话密钥状态机（`mint.go`）：按 `qwenwork-mint.ts` 与 `providers-qwenwork.md` 实现会话密钥 mint、寿命过半提前续换、失败 30 秒退避、同账号并发合并、使用相对 `ttl_ms` 计算过期时间，以及服务端下发 `base_url` 的 `https:` 安全校验（不得写死域名）。
     - `ProbeQuota`（wallets 积分分支）、`ListModels` 与 `Stream`（流式对话、错误映射及友好中文提示）。

## 验收标准

- 执行 `go build ./...` 与 `go vet ./...` 零报错（验证：编译）
- 核对 `internal/providers/codearts/` 与 `internal/providers/qwenwork/` 均实现 `core.Provider`，文件头含 JetHub MIT 声明，两包互不引用且未 import `internal/core` 或 `internal/daemon`（验证：静态核对）
