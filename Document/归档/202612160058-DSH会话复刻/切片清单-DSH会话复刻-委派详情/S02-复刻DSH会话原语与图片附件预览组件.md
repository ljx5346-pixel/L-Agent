# S02 复刻DSH会话原语与图片附件预览组件（委派）

- **参照样例**：Web桌面端基础架构与组件库，首例见 T003/S02@桌面端客户端重构（commit T003/S02），要求对齐该样例的实现风格/质量水准

## 差异点

参照最新版 DSH 源码目录（只读）：
- `<REF_REPOS>\DSH\packages\client\ui-primitives\src\`
- `<REF_REPOS>\DSH\packages\client\ui-attachment\src\`

所有样式严格消费本项目 `web/src/theme/tokens.css` 的语义色令牌（兼容夜航与纸白双皮肤），不引入新 npm 依赖，图标复用 `web/src/components/Icons.tsx` 或内联极简 SVG。

- `web/src/views/session/primitives/`（新建目录，1:1 复刻 DSH `ui-primitives` 会话相关原语并导出 `index.ts`）：
  - `ImageLightbox.tsx` + `ImageLightbox.css`（参照 DSH `ImageLightbox.tsx/.module.css`）：全屏图片预览器，支持单图/多图数组、左右切换（按钮与 `ArrowLeft`/`ArrowRight`）、滚轮与按钮缩放（25%~400%、自适应/1:1 重置）、缩放后鼠标拖拽平移、复制图片/下载原图、`Esc` 或点击遮罩关闭、底部文件名与缩放百分比状态栏。
  - `ImagePreview.tsx` + `ImagePreview.css`（参照 DSH `ImagePreview.tsx/.module.css`）：缩略图展示组件，含加载骨架、错误回退、悬浮放大图标，点击触发 `onPreview`。
  - `JsonTree.tsx` + `JsonTree.css`（参照 DSH `JsonTree.tsx/.module.css`）：可折叠结构化 JSON 树渲染器，支持自动解析 JSON 字符串或对象、节点展开/收起、一键复制、长字符串换行切换（wrap/nowrap）、语法着色（key/string/number/boolean/null）。
  - `DiffBlock.tsx` + `DiffBlock.css`（参照 DSH `DiffBlock.tsx/.module.css`）：统一 Diff 展示块（支持 `oldText`/`newText` 计算行级 diff 或直接渲染 unified diff），红绿背景与 `+`/`-` 标记、行号与折叠上下文。
  - `CodeCard.tsx` + `CodeCard.css`（参照 DSH `CodeCard.tsx/.module.css`）：带语言图标栏、行号可选、一键复制的代码块卡片与语法高亮。
  - `DisclosureRow.tsx` + `DisclosureRow.css`（参照 DSH `DisclosureRow.tsx/.module.css`）：通用可折叠标题行原语（箭头、图标、标题、摘要、元信息徽章、平滑展开内容区）。
- `web/src/views/session/attachments/`（新建目录，1:1 复刻 DSH `ui-attachment` 并导出 `index.ts`）：
  - 定义通用附件展示类型（`PendingAttachment`、`SessionAttachmentView`）与前端文件读取/校验帮助函数（支持从 `File` / `ClipboardEvent` / `DragEvent` 读取为 base64 + 预览 ObjectURL，限制单文件 ≤ 20 MiB，拒绝 SVG/HTML/空文件）。
  - `AttachmentRail.tsx` + `AttachmentRail.css`（参照 DSH `AttachmentRail.tsx/.module.css` 与 `ComposerAttachments.tsx`）：输入区待发送附件横向条，图片显示缩略图、非图片显示 `FileCard`，悬浮右上角移除按钮，点击图片可触发 `onPreview` 打开 Lightbox。
  - `FileCard.tsx` + `FileCard.css`（参照 DSH `FileCard.tsx/.module.css`）：非图片附件卡片（按扩展名显示文件类型标记、文件名、格式化文件大小、可选移除按钮）。
  - `MessageImages.tsx` + `MessageImages.css`（参照 DSH `MessageImage.tsx` 与 `client/MessageImages.tsx`）：对话消息内附件列表（图片网格走 `ImagePreview` 并支持点击按全部图片索引打开 `ImageLightbox`，非图片走 `FileCard`）。
  - `DropOverlay.tsx` + `DropOverlay.css`（参照 DSH `DropOverlay.tsx/.module.css`）：拖拽文件进入会话窗口时的半透明虚线高亮遮罩提示层。

## 验收标准

- 在 `web/` 目录执行 `npm run build`（`tsc --noEmit && vite build`）零错误通过（验证：编译）
- 核对 `web/src/views/session/primitives/index.ts` 与 `web/src/views/session/attachments/index.ts` 完整导出 `ImageLightbox`、`ImagePreview`、`JsonTree`、`DiffBlock`、`CodeCard`、`DisclosureRow`、`AttachmentRail`、`FileCard`、`MessageImages`、`DropOverlay`，且全部 CSS 只使用 `tokens.css` 语义变量（验证：静态核对）
