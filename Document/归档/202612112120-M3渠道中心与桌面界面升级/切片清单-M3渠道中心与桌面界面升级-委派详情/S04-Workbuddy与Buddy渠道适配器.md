# S04 Workbuddy与Buddy渠道适配器（委派）

- **参照样例**：流式协议客户端与路由，首例见 T002/S02@M1Agent核心与会话（commit T002/S02），接口契约严格对齐 T005/S02 的 `internal/providers/core.Provider`。

## 差异点

前置必读（只读参考，不修改其中文件）：
- `<REF_REPOS>\JetHub\docs\agent-notes\providers-buddy.md`
- `<REF_REPOS>\JetHub\docs\agent-notes\protocol-wire.md`
- `<REF_REPOS>\JetHub\src\buddy*.ts`、`workbuddy-intl-activity.ts`

所有翻译/借鉴自 JetHub 的 Go 文件头部须保留 JetHub（MIT）版权声明，并将 `providers-buddy.md` 中的协议要点、换号与余额分档规则写入包注释。

1. **`internal/providers/buddy/`（新建）**：
   - 通过产品配置参数化同时提供两个 `core.Provider` 实例：`NewBuddyProvider(...)`（ID=`"buddy"`，显示名 `"Buddy"`）与 `NewWorkbuddyProvider(...)`（ID=`"workbuddy"`，显示名 `"Workbuddy"`），共用核心协议实现，互不硬编码干扰。
   - **登录与续期（`auth.go`）**：实现 Buddy / Workbuddy 的 OAuth 登录流程（通过 `browser.OpenURL` / 设备码或回环回调，并实时回调 `core.LoginProgress` 推送步骤化进度与友好中文提示）及静默 `Refresh` 令牌刷新，将凭据结构化序列化交由 `core.Pool` 加密保存。
   - **额度与余额分档（`credits.go`）**：实现 `ProbeQuota` 查询个人额度/积分/到期时间，以及 `providers-buddy.md` 中的余额分档与免费模型短路判断（用于指导账号挑选与前端卡片额度进度展示）。
   - **模型目录与流式对话（`adapter.go`）**：实现 `ListModels`（拉取远端或内置规范模型目录）与 `Stream`（按 Buddy 上游 wire 协议组装请求头/消息/工具调用/推理强度，解析 SSE 流转为 `llm.StreamEvent`，识别限流/凭据失效/额度耗尽/永久锁定并映射为 `core` 标准错误及友好中文提示）。

## 验收标准

- 执行 `go build ./...` 与 `go vet ./...` 零报错（验证：编译）
- 核对 `internal/providers/buddy/` 同时导出 `buddy` 与 `workbuddy` 两个 `core.Provider` 构造函数，文件头含 JetHub MIT 声明，且未 import `internal/core`、`internal/daemon` 或其他渠道包（验证：静态核对）
