# S06 复刻DSH纵向输入区与SessionView总装集成（委派）

- **参照样例**：Web桌面端基础架构与组件库，首例见 T003/S02@桌面端客户端重构（commit T003/S02），要求对齐该样例的实现风格/质量水准

## 差异点

参照最新版 DSH 源码目录（只读）：
- `<REF_REPOS>\DSH\packages\client\ui-conversation\src\client\skeleton\`（`InputBar.tsx/.module.css`、`ContextMeter.tsx/.module.css`、`ConversationRoot.tsx/.module.css`、`ConversationHeader.tsx`、`TodoPanel.tsx/.module.css`）

已就绪的本地模块（直接 import 复用，不重复实现）：
- 模型：`web/src/views/session/model/`（`createEmptyFlowState`、`applyLogEventToFlow`、`appendStreamDeltaToFlow`、`rebuildFlowFromEvents`、`buildTrajectoryModel`、`ChatFlowState`）
- 原语：`web/src/views/session/primitives/`（`ImageLightbox`）
- 附件：`web/src/views/session/attachments/`（`AttachmentRail`、`DropOverlay`、文件/剪贴板/拖拽读取与校验函数）
- 对话流：`web/src/views/session/chat/`（`ChatFlow`）
- 轨迹视图：`web/src/views/session/trajectory/`（`TrajectoryView`）
- API：`web/src/api/client.ts`（`sessionAttachmentUrl`、`rpc` 等）、`web/src/api/types.ts`（`SessionSendParams.attachments`）

具体改动：
- `web/src/views/session/composer/`（新建目录并导出 `index.ts`）：
  - `ContextMeter.tsx` + `ContextMeter.css`（参照 DSH `ContextMeter`）：显示当前会话 Token 用量（输入 / 输出）与上下文占用进度提示（无窗口上限时显示简洁 Token 计数胶囊）。
  - `InputBar.tsx` + `InputBar.css`（参照 DSH `InputBar`）：
    - **始终纵向堆叠卡片**（彻底删除原有 `@container (min-width: 500px)` 将输入卡片改成 `flex-direction: row` 的错误布局！）；
    - 上部：待发送附件条 `AttachmentRail`（存在附件时显示，支持点击图片打开 Lightbox 与移除单个附件）；
    - 中部：全宽多行自适应 `<textarea>`（`width: 100%`、`min-height: 56px`、`max-height: 240px`，支持 `Enter` 发送 / `Shift+Enter` 换行、`onPaste` 捕获剪贴板图片自动加入待发附件、无文本但有附件时允许直接发送）；
    - 底部左右分栏工具条：
      - 左侧：上传图片/文件按钮（触发隐藏 `<input type="file" multiple>`）、当前会话模式（或新建会话按钮）、档位/模型切换胶囊、渠道余量胶囊浮层插槽、余量/任务用量快捷入口；
      - 右侧：`ContextMeter` + 发送 / 中断按钮。
- `web/src/views/SessionView.tsx` 与 `web/src/views/SessionView.css`（总装重构）：
  - 保留 `SessionViewHandle` 与 `SessionViewProps` 对外接口完全不变（不破坏 `web/src/App.tsx` 与 `DockWorkspace.tsx`）；
  - 顶栏增加 DSH 风格会话视图切换控制：
    - **对话** / **轨迹** 视图 Tab 切换；
    - 对话视图下提供 **精简 / 详细步骤**（`detailMode: 'compact' | 'detailed'`）一键切换按钮；
    - 保留原有会话状态标签、切换会话、选择主 Agent、新建会话、分叉、会话目录按钮；
  - 状态管理从原简单 `FlowBlock` 迁移至 `web/src/views/session/model/` 的 `ChatFlowState`（同时保留原始 `events: SessionLogEvent[]` 供 `TrajectoryView` 实时投影，并在 `session.event` 到达时同步增量追加）；
  - 对话视图挂载 `ChatFlow`（支持点击助手消息“跳转轨迹”切到轨迹 Tab 并聚焦该 `seq`，支持点击“按此分叉”）；轨迹视图挂载 `TrajectoryView`；
  - 整个会话容器支持拖拽文件/图片上传（`onDragEnter`/`onDragOver`/`onDragLeave`/`onDrop` 驱动 `DropOverlay` 显示并将拖入文件加入待发附件）；
  - 挂载统一 `ImageLightbox`：输入区附件、对话消息图片、Markdown 内嵌图片、轨迹视图图片点击后均可全屏放大、缩放、切换、复制与下载；
  - 发送消息时将待发附件转为 `SessionSendParams.attachments` 随 `session.send` 一并发送，发送成功后清空草稿与待发附件（并释放 ObjectURL）；
  - 保留既有渠道余额轮询与浮层、一键签到、每日自动签到、官方 API 提示、旧 8326 迁移横幅、右侧会话目录与全部快捷键（`Ctrl+N` / `Ctrl+L` / `Ctrl+T` / `Ctrl+F` / `Esc`）；
  - 样式严格消费 `web/src/theme/tokens.css` 语义色令牌，兼容夜航与纸白双皮肤。

## 验收标准

- 在 `web/` 目录执行 `npm run build`（`tsc --noEmit && vite build`）零错误通过（验证：编译）
- 核对 `SessionView.tsx` 与 `SessionView.css`：已集成 `InputBar`（纵向卡片、无 500px 横排挤压规则）、`ChatFlow`、`TrajectoryView`、`DropOverlay`、`ImageLightbox`、顶栏「对话 / 轨迹」Tab 与「精简 / 详细步骤」切换、`Ctrl+V` 粘贴图片与拖拽上传、`session.send` 携带 `attachments`，且 `SessionViewHandle`/`SessionViewProps` 与 `web/src/App.tsx` 保持兼容（验证：静态核对）
