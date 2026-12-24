# S05 渠道中心：官方API配置页、供应商模型管理与一键签到（委派）

- **参照样例**：Web桌面端基础架构与组件库，首例见 T003/S02@桌面端客户端重构（commit T003/S02），要求对齐该样例的实现风格/质量水准

## 差异点

- 复用 `web/src/api/client.ts` 与 `web/src/api/types.ts` 中 S04 已补全的 `endpoints*`、`providersModels*`、`providersCheckin*` 类型与封装，以及 `web/src/components/` 现有扁平组件库与 `tokens.css` 语义色变量。
- `web/src/views/providers/OfficialEndpointsTab.tsx`（新建）：
  - **官方 API / 自定义端点配置页**：挂载为 `ProvidersView` 的独立页签（对应 `official` tab）。
  - 顶部提供「一键添加 DeepSeek 官方」快捷按钮（按 `endpointsList` 返回的预置模板填充）与「新建自定义端点」按钮（支持 OpenAI 兼容 / Anthropic 兼容协议）。
  - 端点列表卡片：展示名称、协议与地址、启用开关、Key 状态（已配置并显示脱敏掩码 / 未配置）、已配置模型数、余额信息（若 `supports_balance=true`），以及「连通性测试」「同步上游模型」「查余额」「编辑」「删除（带二次确认）」操作。
  - 新增/编辑表单弹窗：支持编辑名称、协议、接口地址、API Key（密码框，编辑已有端点时留空表示保留原加密 Key）、默认推理强度、上下文窗口、支持余额查询开关，以及模型清单增删与「从上游拉取模型」按钮；保存前支持直接点「测试连接」验证。
- `web/src/views/providers/ModelManagerModal.tsx`（新建）：
  - 支持两种模式（均调用 `providersModelsList` / `providersModelsSetDisabled` / `providersModelsSetDisabledBatch` / `providersModelsClearDead`）：
    1. **单供应商模型列表**（从供应商卡片的「模型列表」按钮打开，展示当前已启用/总数徽标）：逐个开关模型、关键词搜索、状态筛选（全部 / 已启用 / 已停用 / 已失效）、一键全开/全关、对标记为 `dead` 的失效模型展示「重新显示」按钮。
    2. **跨供应商统一模型中心**（从渠道中心顶部「模型中心」按钮打开）：按需加载全部 6 家供应商模型目录，支持跨供应商/模型名搜索、状态筛选、按供应商分组折叠与批量全开/全关及失效恢复。
- `web/src/views/ProvidersView.tsx` + `web/src/views/ProvidersView.css`：
  - 接入 `OfficialEndpointsTab`（确保从 `SessionView` 跳转至 `official` tab 时直接定位到该页签，不再显示占位）与 `ModelManagerModal`。
  - 渠道中心顶部操作栏新增「模型中心」按钮与「一键签到」按钮：
    - 点击「一键签到」调用 `providersCheckinAll`，执行中显示加载态，完成后展示汇总提示/弹窗（按单位分别汇总各渠道/账号签到获得额度、已签到、失败原因），并自动触发总览刷新。
  - 供应商卡片中：① 展示模型计数与「模型列表」按钮；② 对 `supports_checkin=true` 的 5 家供应商（WorkBuddy、CodeBuddy、TRAE、CodeArts、小浣熊）提供单渠道「签到」按钮（调用 `providersCheckin`），对千问办公自动隐藏。

## 验收标准

- 在 `web/` 目录下执行 `npx tsc --noEmit && npm run build` 全部通过，零 TypeScript 类型错误与打包错误（验证：编译）
- `web/src/views/providers/OfficialEndpointsTab.tsx` 已实现 DeepSeek 官方预置添加、自定义端点增删改、API Key 留空保留逻辑、连通性测试、模型拉取与余额查询，并接入 `ProvidersView.tsx` 的 `official` 页签（验证：静态核对）
- `web/src/views/providers/ModelManagerModal.tsx` 已支持单供应商模型列表与跨供应商模型中心（搜索、状态筛选、单条与批量开关、失效模型「重新显示」）（验证：静态核对）
- `ProvidersView.tsx` 顶部已接入「一键签到」（`providersCheckinAll`）与「模型中心」按钮，单供应商卡片按 `supports_checkin` 控制签到按钮显示（验证：静态核对）
