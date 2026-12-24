# S03 前端终端改用 xterm.js 并改造载体/工具分层交互（委派）

- **参照样例**：Web桌面端基础架构与组件库，首例见 T003/S02@桌面端客户端重构（commit T003/S02），要求对齐该样例的实现风格/质量水准

## 差异点

- 依赖安装：在 `web/` 下通过 `pnpm --dir web add @xterm/xterm @xterm/addon-fit` 安装 `@xterm/xterm` 与 `@xterm/addon-fit`（更新 `web/package.json` 与 `web/pnpm-lock.yaml`）。
- `web/src/api/types.ts` 与 `web/src/api/parse.ts`：对齐 `internal/api/api.go` 的最新终端契约：
  - `TerminalPreset` 增加 `kind: 'shell' | 'tool'`（解析时兼容缺省值，按命令是否为常见 shell 推导或默认 `'tool'`）；
  - `TerminalCreateParams`（若存在）补充可选 `initialCommand?: string`。
- `web/src/views/TerminalView.tsx` 与 `web/src/views/TerminalView.css`：
  - **彻底删除手写的简化 ANSI 解析器与行渲染逻辑**（`TermCell`、`TermBuffer`、`writeToBuffer`、`lineSegments`、`KEY_SEQUENCES`、`CTRL_SEQUENCES` 等），引入 `@xterm/xterm`（含 `@xterm/xterm/css/xterm.css`）与 `@xterm/addon-fit`。
  - **每个打开的终端标签维护独立的 `Terminal` + `FitAddon` 实例**（挂在对应容器 DOM 上，切换标签时显隐切换并 `fit()` + `focus()`，销毁/关闭标签时 `dispose()`）：
    - `term.onData` 直接调用 `terminal.write`（自动承载键盘输入、IME 中文输入、粘贴以及 ConPTY 的 `\x1b[6n` 等 DSR 查询自动回包，彻底解决卡死）；
    - 拉取 `terminal.snapshot` 时调用 `term.reset()` + `term.write(snapshot.data)` 并记录 `lastSeq`；收到 `terminal.output` 事件时按 `seq > lastSeq` 去重后直接 `term.write(payload.data)`，不再触发 React 全量重绘；
    - 经 `ResizeObserver` 防抖触发 `fitAddon.fit()`，按 `term.cols` / `term.rows` 调用 `terminal.resize`；
    - 通过 `term.attachCustomKeyEventHandler` 处理 `Ctrl+]` 主动释放焦点给桌面宿主（调用 `blur()` 并通知 `isFocused() === false`），处理 `Ctrl+C`（有选区时复制选区并拦截、无选区时放行发 `\x03`）与 `Ctrl+V` 粘贴；
    - 配色主题从当前文档根元素的 CSS 语义变量（`--bg`、`--inset`、`--text`、`--dim`、`--accent`、`--ok`、`--warn`、`--err`、`--sel` 等）动态读取 `ITheme`，监听 `document.documentElement` 的 `class` 变化实时更新全部已打开 xterm 实例的 `options.theme`，确保切换「夜航 / 纸白」皮肤立即生效。
  - **载体与程序分层交互**：
    - 顶部操作栏明确区分两类入口，不再把 Shell 与 CLI 工具平级混排：
      1. **「+ 新建终端」**：点击直接启动默认 Shell 载体；若 `presets` 中有多个 `kind === 'shell'` 项（如 PowerShell、CMD），可提供 Shell 下拉选择。
      2. **「运行工具」**（仅列出 `kind === 'tool'` 的预设，如 Claude Code、Antigravity、Codex）：点击后调用 `terminal.create({ workspacePath, presetId: tool.id, ... })`（后端自动以 Shell 载体启动并注入该工具命令）；若当前已有运行中的终端标签，也可在菜单顶部/项旁提示“在新终端运行”或提供“在当前终端运行”（直接向当前活跃终端写入 `command + '\r'`），清晰体现“终端是载体，工具在终端中运行”。
    - 保留多标签栏、状态符号、退出码条（原地重启/关闭标签）、`Ctrl+]` 交还焦点提示。
- `web/src/App.tsx`（`handleSelectExternal`）：当用户从「主Agent 选择弹窗」选择外部工具（如 Claude Code / Antigravity / Codex）时，调用 `terminal.create` 改为传 `title: preset.name`、`initialCommand: formatCommand(preset.command, preset.args)`（不传 `command`，让后端以默认 Shell 载体启动并自动执行该工具命令），使工具退出后仍留在 Shell 终端中。

## 验收标准

- 执行 `pnpm --dir web build`（`tsc --noEmit && vite build`）退出码 0（验证：编译）
- 确认 `TerminalView.tsx` 已完全移除手写 `writeToBuffer`/`lineSegments`，使用 `@xterm/xterm` 与 `@xterm/addon-fit`，并响应皮肤切换与 `Ctrl+]` 交还焦点（验证：静态核对）
- 确认前端界面与 `App.tsx` 的外部主Agent 启动路径均将 Shell 载体与终端内运行的 CLI 工具清晰分层（验证：静态核对）
- 严禁运行 `go test` 或任何自动化测试脚本（用户明确禁令）
