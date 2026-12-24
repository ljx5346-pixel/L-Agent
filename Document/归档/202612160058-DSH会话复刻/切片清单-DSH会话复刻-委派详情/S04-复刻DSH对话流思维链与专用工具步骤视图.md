# S04 复刻DSH对话流、思维链与专用工具步骤视图（委派）

- **参照样例**：Web桌面端基础架构与组件库，首例见 T003/S02@桌面端客户端重构（commit T003/S02），要求对齐该样例的实现风格/质量水准

## 差异点

参照最新版 DSH 源码目录（只读）：
- `<REF_REPOS>\DSH\packages\client\ui-chat\src\client\chat\`（`ChatView`、`ChatFlow`、`MessageItem`、`MessageIconActions`、`ReasoningRow`、`ReasoningContent`、`AssistantMarkdown`、`RunningStatus`）
- `<REF_REPOS>\DSH\packages\client\ui-tool\src\client\tool\`（`ToolCallTree`、`ToolRow`、`ToolDetails`、`ExitCodeBadge`、`toolviews/*`）
- `<REF_REPOS>\DSH\packages\client\ui-conversation\src\client\skeleton\EmptyHero.tsx`

复用本项目已有组件与模型（勿重复造轮子）：
- 模型：`web/src/views/session/model/`（`ChatFlowState`、`ChatItem`、`ProcessGroup`、`ProcessStep`、`ReasoningStep`、`ToolCallStep`、`SessionAttachment`、`classifyTool`）
- 原语与附件：`web/src/views/session/primitives/`（`CodeCard`、`DiffBlock`、`JsonTree`、`DisclosureRow`、`ImagePreview`）与 `web/src/views/session/attachments/`（`MessageImages`）
- 通用组件：`web/src/components/`（`ApprovalCard`、`Button`、`Input`、`StatusGlyph`、`Tag`、`Icons`）
- 样式严格消费 `web/src/theme/tokens.css` 语义色变量，兼容夜航与纸白双皮肤，不引入新 npm 依赖。

在 `web/src/views/session/chat/`（新建目录并导出 `index.ts`）中实现：
- `AssistantMarkdown.tsx` + `AssistantMarkdown.css`（参照 DSH `AssistantMarkdown.tsx`）：完整 Markdown 渲染（h1~h6 标题、粗体/斜体/删除线/行内代码、有序与无序列表、引用块、水平分隔线、GFM 表格带横向滚动、安全链接、内嵌图片点击触发 `onPreviewImage`、代码块复用 `CodeCard`）。
- `ReasoningRow.tsx` + `ReasoningRow.css`（参照 DSH `ReasoningRow.tsx`）：流式思考状态动画、实时耗时与字数徽章、点击展开/收起，展开后使用 `AssistantMarkdown` 渲染思维链内容（保留左侧 accent 竖线视觉层次）。
- `ToolCallCard.tsx` + `ToolCallCard.css`（参照 DSH `ToolRow.tsx`、`ToolDetails.tsx`、`ExitCodeBadge.tsx` 与 `toolviews/*`）：
  - 头部显示状态图标（running/done/failed）、工具类型徽章、智能单行摘要（如 shell 命令文本、read/edit/write 文件路径、search 关键词、todo 项数）、耗时、退出码徽章（如能从结果提取）、已落盘标记与展开箭头；
  - 展开面板**同时保留并区分展示入参与出参**，按 `ToolCallStep.kind` 分发专用视图：
    - `shell`：命令栏（带复制）+ 终端风格输出区 + 退出码徽章；
    - `edit` / `write`：文件路径栏 + `DiffBlock`（`edit` 从入参提取 old/new 计算 diff，`write` 展示写入预览）+ 工具结果状态；
    - `read`：文件路径与行号范围 + `CodeCard` 展示读取内容；
    - `search`：查询模式与路径 + 匹配结果列表；
    - `todo`：任务列表状态展示；
    - `generic` / 其他：入参区用 `JsonTree`（可切换换行/复制）+ 出参区（支持 JSON 自动走 `JsonTree` 或等宽文本展示）。
- `TurnProcessGroup.tsx` + `TurnProcessGroup.css`（参照 DSH `ui-chat` 过程组与 `ChatGroupSeat`）：将 `ProcessGroup` 中的连续思考与工具步骤聚合展示；支持两种展示模式（由外部 prop `detailMode: 'compact' | 'detailed'` 控制）：
  - `compact`（精简）：折叠为单行摘要卡（如“思考 Xs · 执行了 N 个工具步骤”，运行中自动显示当前正在执行的步骤），点击展开查看全部步骤；
  - `detailed`（详细步骤）：默认展开组内每条 `ReasoningRow` 与 `ToolCallCard`，并提供「全部展开/收起详情」快捷按钮。
- `ChatFlow.tsx` + `ChatFlow.css`（参照 DSH `ChatFlow.tsx`、`MessageItem.tsx`、`MessageIconActions.tsx`、`RunningStatus.tsx`、`EmptyHero.tsx`）：
  - 空会话时渲染 DSH 风格 `EmptyHero`（欢迎引导与快捷提示）；
  - 用户消息气泡：文本 + `MessageImages`（点击图片调用 `onPreviewImages(images, index)` 打开 Lightbox），带 `data-prompt={item.id}` 供会话目录定位；
  - 助手消息：模型/渠道来源标注 + `AssistantMarkdown` + 悬浮/底部 `MessageIconActions`（一键复制、按此消息序号分叉、跳转轨迹定位）；
  - 内嵌渲染 `TurnProcessGroup`、事件微提示（`note`）、待办审批（`ApprovalCard`）、内嵌提问卡片（支持选项快捷点击与文本回答）、底部运行中状态条（`RunningStatus`）。

## 验收标准

- 在 `web/` 目录执行 `npm run build`（`tsc --noEmit && vite build`）零错误通过（验证：编译）
- 核对 `web/src/views/session/chat/index.ts` 导出 `ChatFlow`、`AssistantMarkdown`、`ReasoningRow`、`ToolCallCard`、`TurnProcessGroup`，且 `ToolCallCard` 完整展示入参（`argsRaw`/`parsedArgs`）与出参（`resultContent`），全部 CSS 仅使用 `tokens.css` 语义变量（验证：静态核对）
