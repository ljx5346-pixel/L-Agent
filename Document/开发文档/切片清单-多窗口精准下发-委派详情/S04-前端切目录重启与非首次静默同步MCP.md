# T016/S04 前端切目录重启与非首次静默同步 L MCP

## 目标

前端接入宿主 `POST /api/window/switch` 实现“切换目录等价于重启 L”（目标目录已被其他窗口占用时直接切到对方窗口并给出反馈），并在打开已初始化项目时，对仅需更新 L MCP 的待配置/冲突项自动后台静默同步、不弹窗打扰用户（首次初始化仍弹窗确认）。

## 上下文与边界

- **文件范围**：改：`web/src/api/client.ts`、`web/src/App.tsx`、`web/src/views/WorkspaceSetup.tsx`；读：`internal/desktop/bridge.go`
- **参照样例**：交互管理视图与数据接线，首例见 T014/S09@微信与定时任务（commit T014/S09），对齐实现风格与结构
- **上游依赖**：S03 已在 `internal/desktop/bridge.go` 提供 `POST /api/window/switch`（入参 `{path?: string, workspacePath?: string}`，返回 `{switched: boolean, focusedExisting?: boolean, workspace?: string}`），并在工作区绑定接口（`designBindWorkspace`）对冲突目录返回 `409 Conflict`（含提示信息与 `focusedExisting: true`）。

## 实现要点

1. **客户端 API 封装**（对照 `web/src/api/client.ts` 中 `openNewWindow`）
   - 新增 `switchWindowWorkspace(workspacePath: string, signal?: AbortSignal): Promise<{ switched: boolean; focusedExisting?: boolean; workspace?: string }>`，请求 `POST /api/window/switch`（复用既有 bridge 鉴权头与错误解析风格）。

2. **前端切换目录走重启/互斥逻辑**（对照 `web/src/App.tsx` 中 `onSwitchWorkspace`、工作区选择/打开入口及 `designBindWorkspace` 调用处）
   - 当当前窗口已处于某个工作区、用户触发切换工作区（包括设置里的 `onSwitchWorkspace` 回到选目录或选择另一目录）时：
     - 若从已有工作区切往另一目录（或切回选目录页），调用 `switchWindowWorkspace(targetPath)`：
       - `switched === true` 时等待宿主关闭旧窗（不重复在旧窗内加载新目录状态）；
       - `focusedExisting === true` 时保持当前窗口不动，并给出轻量提示（如已切到对应 L 窗口）。
   - 当窗口在“尚未选目录（欢迎/选择目录页）”首次选择目录进入时：
     - 调用 `designBindWorkspace(item.path)`（或先经 `switchWindowWorkspace` 校验）；若宿主返回 `409 Conflict`（目标目录已在另一 L 窗口打开，宿主已激活对方），停留在选择页并提示用户，不强行进入重复工作区。

3. **非首次打开自动静默同步 L MCP**（对照 `web/src/views/WorkspaceSetup.tsx` 第 64-78 行 `useEffect`）
   - 自动检测（`!open`，即打开目录触发 `action: 'auto'`）返回报告 `r` 后：
     - 若用户已全局禁用（`r.preferences.disabled`）或忽略了当前目录（`r.preferences.ignored`），保持现状不动作。
     - 当项目**已初始化过**（`r.mode !== 'init'`）时，检查处于 `pending` 或 `conflict` 状态且未被 `excluded` 排除的 `L MCP` 组条目（`i.group === 'L MCP'`）：
       - 若存在此类 L MCP 待更新/冲突项，直接在后台静默调用 `setup({ path, action: 'apply', selected: mcpIds })`（仅传这些 `L MCP` 条目 ID，**不要**附带 `commit` 或其他非 MCP 条目），完成后再 `setup({ path, action: 'inspect' })` 刷新本地报告状态，**不调用 `show.current()` 弹窗**。
       - 仅当存在其他非 `L MCP`、非 `commit` 的待处理/冲突项，或者属于首次初始化（`r.mode === 'init'`）时，才按原逻辑调用 `show.current()` 弹窗让用户确认。

## 约束与边界

- 静默同步 L MCP 仅在 `r.mode !== 'init'`（非首次打开）时生效；首次打开新项目（`r.mode === 'init'`）必须保留弹窗让用户确认。
- 静默同步只选中 `group === 'L MCP'` 的条目，严禁静默执行 `commit` 或改动其他项目文件。
- 遵守 React Hooks 规则与组件卸载清理（`active` 标志），避免竞态或向已卸载组件写入状态。
- **不做事项**：不修改 Go 后端代码；不编写新测试文件；不执行完整桌面打包脚本（仅做前端类型检查与构建验收）。

## 验收标准

- 在 `web/` 目录执行前端构建验收（如 `pnpm build` 或 `npm run build` / `npx tsc --noEmit`）通过无错误。
- 静态核对：
  - `web/src/api/client.ts` 导出 `switchWindowWorkspace` 且与 `bridge.go` 的 `POST /api/window/switch` 请求/响应字段一致；
  - `App.tsx` 中切换工作区调用 `switchWindowWorkspace`，命中 `focusedExisting` 时保留当前窗口不误关，首次选目录命中冲突时不进入重复工作区；
  - `WorkspaceSetup.tsx` 对 `r.mode !== 'init'` 的纯 L MCP 变更后台静默 `apply` 且不弹窗，首次初始化（`r.mode === 'init'`）或其他非 MCP 项变更仍正常弹窗。
