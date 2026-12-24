# S06 主Agent选择弹窗、会话/切片联动与架构文档同步（委派）

- **参照样例**：Web桌面端基础架构与组件库，首例见 T003/S02@桌面端客户端重构（commit T003/S02），严格复用 `web/src/components/` 现有 `Dialog`/`Button`/`Tag`/`Input` 与皮肤语义色 CSS 变量

## 差异点

- `web/src/components/MainAgentDialog.tsx` 与 `web/src/components/index.ts`（新建并导出）：
  1. 复用现有 `Dialog` 组件，打开时调用 `main_agent.options` 拉取可选主Agent 选项（含可用 MyAgent 档位、默认注入的 `defaultSkills` 与 `defaultTools`，以及外部主Agent 预设列表如 `claude`、`agy`、`codex`）。
  2. 提供两类切换选项：
     - **MyAgent（指定档位）**：选择档位，只读展示将默认注入的 SKILL 列表与 TOOL 列表摘要（可勾选或保留默认），确认后回调 `onSelectMyAgent({ tier, injectSkills, allowTools })`；
     - **外部工具**：选择预设（展示工具名、模型与启动命令），确认后回调 `onSelectExternal(preset)`。
  3. 遵循扁平 1px 圆角与语义色变量规范，不写硬编码裸色。
- `web/src/views/SessionView.tsx` 与 `web/src/views/SlicesView.tsx`：
  1. 在 `SessionView` 顶栏与 `SlicesView` 顶栏新增「选择主Agent」入口按钮（通过新增可选回调 `onOpenMainAgentPicker?: () => void` 触发，点击即打开 `MainAgentDialog`）。
- `web/src/App.tsx`：
  1. 挂载 `MainAgentDialog` 作为受管浮层（与命令面板/帮助互斥，支持 `Esc` 关闭）；同时在命令面板增加「选择主Agent 开工」快捷项。
  2. 用户选择 **MyAgent** 时：调用 `session.create`（传入 `workspacePath`、`mode: 'interactive'`、`tier`、`mainAgent: true`、`injectSkills`、`allowTools`），打开并聚焦会话窗口切换到新会话。
  3. 用户选择 **外部工具** 时：打开并聚焦当前工作目录的终端窗口，调用 `terminal.create`（传入 `workspacePath`、`title`、`command`、`args`）或经 `TerminalViewHandle` 在内置终端中直接新建标签启动该外部工具。
- `Document/架构设计/MyAgent架构设计.md`：
  1. 更新「第六章 dev-pro 流程编排」与「第十三章 里程碑表 13-1 的 M4 行」：按 M4 定稿方案同步描述（不写死 dev-pro 状态机，流程规则留在 SKILL 由主Agent 自主推进；MyAgent 提供统一配置化外部软件下发框架、主Agent 开局选择与默认注入 SKILL/TOOL 环境、以及多标签后台保活内置终端），日期与版本号顺次递增。

## 验收标准

- 执行 `pnpm --dir web build`（含 `tsc --noEmit` 与 `vite build`）零报错（验证：编译）
- 核对 `MainAgentDialog.tsx`、`SessionView.tsx`、`SlicesView.tsx`、`App.tsx` 已打通「选择 MyAgent → 创建默认注入环境会话」与「选择外部工具 → 内置终端直启」两条完整链路，且样式全部使用语义色变量（验证：静态核对）
- 核对 `Document/架构设计/MyAgent架构设计.md` 第六章与第十三章 M4 描述已与定稿方案一致（验证：静态核对）
