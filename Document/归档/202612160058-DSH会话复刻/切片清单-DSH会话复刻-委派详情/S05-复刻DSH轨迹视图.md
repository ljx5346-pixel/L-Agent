# S05 复刻DSH轨迹视图（TrajectoryView）（委派）

- **参照样例**：Web桌面端基础架构与组件库，首例见 T003/S02@桌面端客户端重构（commit T003/S02），要求对齐该样例的实现风格/质量水准

## 差异点

参照最新版 DSH 源码目录（只读）：
- `<REF_REPOS>\DSH\packages\client\ui-trajectory\src\client\`（`TrajectoryView.tsx`、`TrajectoryToolbar.tsx`、`TrajectoryTimeline.tsx`、`TrajectoryTable.tsx`、`TrajectoryTurn.tsx`、`TrajectoryTurnHeader.tsx`、`TrajectoryGroupHeader.tsx`、`TrajectoryCell.tsx` 及对应 `.module.css`）

复用本项目已有组件与模型（勿重复造轮子）：
- 模型：`web/src/views/session/model/`（`TrajectoryModel`、`TrajectoryTurn`、`TrajectoryRequestGroup`、`TrajectoryCell`、`TrajectoryKindFilter`、`filterTrajectoryModel`、`TokenUsage`）
- 原语与附件：`web/src/views/session/primitives/`（`JsonTree`、`CodeCard`、`DiffBlock`）与 `web/src/views/session/attachments/`（`MessageImages`）
- 通用组件：`web/src/components/`（`Button`、`StatusGlyph`、`Tag`、`Icons`）
- 样式严格消费 `web/src/theme/tokens.css` 语义色变量，兼容夜航与纸白双皮肤，不引入新 npm 依赖。

在 `web/src/views/session/trajectory/`（新建目录并导出 `index.ts`）中实现：
- `TrajectoryToolbar.tsx` + `TrajectoryToolbar.css`（参照 DSH `TrajectoryToolbar`）：
  - 关键词搜索框（实时过滤步骤、文本、工具名、参数与结果，显示命中数）；
  - 类型筛选按钮组（全部 / 思考 / 工具 / 回复 / 错误）；
  - 展开全部 / 收起全部按钮；
  - 耗时显示模式切换（步耗时 vs 实际墙钟累计时间）与 JSON 字符串换行开关；
  - 汇总徽章（总轮次、总步骤、总耗时、总 Token 输入/缓存读/输出）。
- `TrajectoryTimeline.tsx` + `TrajectoryTimeline.css`（参照 DSH `TrajectoryTimeline`）：
  - 横向可视化时间线色块条，按 `TrajectoryCell` 的类型着色（用户/思考/工具成功/工具失败/助手回复），宽度按耗时占比（带最小可见宽度）；
  - 鼠标悬浮提示步骤类型、工具名与耗时，点击色块平滑滚动并高亮定位到表格中对应行。
- `TrajectoryCell.tsx` + `TrajectoryCell.css`（参照 DSH `TrajectoryCell`）：
  - 单行表格行：序号（`#index`）、类型/工具徽章、状态图标、单行摘要、Token 简要列（in/out/cache）、耗时列；
  - 点击展开详情面板：
    - `reasoning`：完整思维链文本（带复制）；
    - `tool`：分栏/分段展示「调用入参（`JsonTree`）」与「执行结果（JSON 走 `JsonTree`，否则等宽代码/文本，带复制与落盘提示）」；
    - `user`：用户输入全文 + `MessageImages`（支持点击打开 Lightbox）；
    - `assistant`：助手回复全文 + Token 用量明细；
    - 所有类型底部提供可折叠的「原始事件 JSON（`JsonTree`）」检视入口。
- `TrajectoryTable.tsx` + `TrajectoryTable.css`（参照 DSH `TrajectoryTable`、`TrajectoryTurn`、`TrajectoryTurnHeader`、`TrajectoryGroupHeader`）：
  - 按 `TrajectoryTurn` 分组（可折叠轮次头：显示 Turn #N、用户输入摘要、步数、总耗时、该轮 Token 汇总、错误数）；
  - 轮次内按 `TrajectoryRequestGroup` 显示请求编号头（Req #M、模型/渠道与单次请求 Token）并渲染旗下 `TrajectoryCell` 列表；
  - 支持外部传入 `focusSeq` 或时间线点击高亮定位并自动展开目标单元格。
- `TrajectoryView.tsx` + `TrajectoryView.css`（参照 DSH `TrajectoryView.tsx`）：
  - 接收 `events: SessionLogEvent[]`（或 `model: TrajectoryModel`）、`sessionId`、`focusSeq?`、`onPreviewImages` 等 props；
  - 组合 `TrajectoryToolbar` + `TrajectoryTimeline` + `TrajectoryTable`，无事件或搜索无结果时展示清晰空态。

## 验收标准

- 在 `web/` 目录执行 `npm run build`（`tsc --noEmit && vite build`）零错误通过（验证：编译）
- 核对 `web/src/views/session/trajectory/index.ts` 导出 `TrajectoryView`、`TrajectoryToolbar`、`TrajectoryTimeline`、`TrajectoryTable`、`TrajectoryCell`，支持搜索、类型筛选、时间线跳转、Token/耗时展示与原始 JSON 展开，全部 CSS 仅使用 `tokens.css` 语义变量（验证：静态核对）
