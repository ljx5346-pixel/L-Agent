# S06 Trae与Raccoon渠道适配器（委派）

- **参照样例**：流式协议客户端与路由，首例见 T002/S02@M1Agent核心与会话（commit T002/S02），接口契约严格对齐 T005/S02 的 `internal/providers/core.Provider`，代码组织可参考同轮已提交的 T005/S05（`internal/providers/codearts/` 与 `internal/providers/qwenwork/`）。

## 差异点

前置必读（只读参考，不修改其中文件）：
- `<REF_REPOS>\JetHub\docs\agent-notes\providers-trae.md`
- `<REF_REPOS>\JetHub\docs\agent-notes\providers-loomy-raccoon-minimax.md`（只看 Raccoon 部分）
- `<REF_REPOS>\JetHub\docs\agent-notes\protocol-wire.md`
- `<REF_REPOS>\JetHub\src\trae*.ts`、`raccoon*.ts`

所有翻译/借鉴自 JetHub 的 Go 文件头部须保留 JetHub（MIT）版权声明，并将协议要点、冷却表与调用预算规则写入包注释。

1. **`internal/providers/trae/`（新建）**：
   - 导出 `NewProvider(...)`（ID=`"trae"`，显示名 `"Trae"`），实现 `core.Provider`：
     - OAuth 登录（浏览器打开 / 回环回调，推送 `core.LoginProgress`）与静默续期 `Refresh`。
     - `ProbeQuota`：按 `trae-credits.ts` 查询个人额度、套餐与到期时间。
     - `ListModels` 与 `Stream`：按 `trae-adapter.ts`、`trae-cooldown-table.ts`、`trae-errors.ts` 实现模型目录、流式对话、工具调用、推理字段解析、错误码到 `core` 标准错误及冷却时长映射（附友好中文提示）。
2. **`internal/providers/raccoon/`（新建）**：
   - 导出 `NewProvider(...)`（ID=`"raccoon"`，显示名 `"Raccoon"`），实现 `core.Provider`：
     - 授权/扫码登录（按 `raccoon-qr.ts`、`raccoon-oauth.ts`、`raccoon-authorize.ts`，通过 `core.LoginProgress` 推送 `QRData`/`VerifyURL` 与步骤进度）与静默续期 `Refresh`。
     - `ProbeQuota`：按 `raccoon-credits.ts` 与 `raccoon-call-budget.ts` 查询额度与调用预算信息。
     - `ListModels` 与 `Stream`：按 `raccoon-adapter.ts` 实现模型目录、流式对话、工具调用、推理字段解析与标准错误映射（附友好中文提示）。

## 验收标准

- 执行 `go build ./internal/providers/trae/... ./internal/providers/raccoon/...` 与 `go vet ./internal/providers/trae/... ./internal/providers/raccoon/...` 零报错（验证：编译）
- 核对 `internal/providers/trae/` 与 `internal/providers/raccoon/` 均实现 `core.Provider`，文件头含 JetHub MIT 声明，两包互不引用且未 import `internal/core`、`internal/daemon` 或其他渠道包（验证：静态核对）
