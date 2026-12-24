# S02 React前端骨架、皮肤与通用组件库（委派）

- **参照样例**：净新类别（Web桌面端基础架构与组件库，本轮首例），要求严格遵循 `Document/架构设计/MyAgent架构设计.md` 第 7.5~7.6 节与 `Document/架构设计/桌面端技术方案.md` 第 4 节。

## 差异点

设计稿位置：`Document/架构设计/MyAgent架构设计.md` 第 7.5~7.6 节（表 7-2 语义色、表 7-3 组件样式、表 7-4 状态符号）；`Document/架构设计/桌面端技术方案.md` 第 3.2 节、第 4 节；后端契约：`internal/api/api.go`。

- 新建 `web/` 前端工程（pnpm + Vite + React 19 + TypeScript 严格模式，`vite.config.ts` 输出到默认 `web/dist`，不要写入 `internal/desktop/dist`）：
  - `web/src/api/types.ts`：与 `internal/api/api.go` 逐字段对齐的 TypeScript 类型定义（全部 M0 + M1 方法参数/结果结构体、状态常量、事件负载、错误码）。
  - `web/src/api/client.ts`：封装 `bootstrap()`、`rpc<P, R>(method, params)`（自动附带 `X-MyAgent-Token`，支持从 URL query 读取 `bridge` 基址与 `token` 以便开发联调）与 `subscribeEvents(onEvent)`（`EventSource` 订阅 `/api/events?token=...`）。
  - `web/src/theme/tokens.css` & `base.css`：严格按架构设计表 7-2 定义 `[data-theme="night"]` 与 `[data-theme="paper"]` 全部 24 个语义色 CSS 变量；扁平无阴影无渐变无厚底边风格、1px 圆角线框（`border-radius: 6px`）、焦点 2px `accent` 边框、清晰现代桌面排版与自定义细滚动条。
  - `web/src/components/`：按表 7-3、表 7-4 实现全部通用组件（纯消费 CSS 语义色变量，不硬编码颜色）：
    - `Panel.tsx`、`Button.tsx`（primary / secondary / danger / disabled）、`Input.tsx`（含错误态与错误说明）、`Tag.tsx`（neutral / accent / ok / warn / err）、`Keycap.tsx`、`ListRow.tsx`（状态符号 + 编号 + 名称 + 附加信息 + 选中态左强调条 + 禁用删除线）、`Table.tsx`、`ProgressBar.tsx`（<70% accent / >=70% warn / >=90% err）、`Dialog.tsx`（含 `scrim` 遮罩）、`Toast.tsx`、`StatusGlyph.tsx`（含运行中旋转加载态）、`ApprovalCard.tsx`（表 7-3 审批块：`warn` 线框与标题行、`inset` 命令块、`Y 允许` / `A 总是允许` / `N 拒绝` 三按钮）。
  - `web/src/views/GalleryView.tsx`：组件样例页，平铺展示上述全部组件与全部状态，顶部提供一键切换「夜航 / 纸白」皮肤预览按钮。
  - `web/src/main.tsx` & `web/src/App.tsx`：先挂载 `GalleryView` 作为默认预览入口（S03 将替换为完整桌面外壳）。
- 不编写单元测试文件。

## 验收标准

- 在 `web/` 下执行 `pnpm install` 与 `pnpm build`（含 `tsc --noEmit`）无报错，产出 `web/dist/`（验证：编译）
- 24 个语义色 CSS 变量与架构设计表 7-2 逐一核对一致；12 个通用组件与 `GalleryView` 全部落地，无硬编码颜色散落（验证：静态核对）
