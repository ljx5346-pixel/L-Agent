# S07 TUI审批块与会话窗口接线（委派）

- **参照样例**：TUI画面模型与RPC数据接线，首例见 T001/S06@M0工程骨架与TUI外壳（commit T001/S06），同时审批块组件对齐 T001/S05（`internal/tui/widget/` 纯渲染函数 + `widget.Ctx` 语义色风格）。要求严禁 `tui/*` import `store`/`daemon`/`bus`/`core`/`llm`，所有数据均经 `api` 与 `rpc.Client` 异步 `tea.Cmd` 交互。

## 差异点

设计稿位置：`Document/架构设计/MyAgent架构设计.md` 第 7.6 节表 7-3（审批块）、第 7.8 节；`Document/架构设计/M1技术方案.md` 第 10.2 节、第 11 节。

- `internal/tui/widget/approval.go`：新建审批块纯渲染组件，按架构设计表 7-3 实现 `warn` 色圆角线框（焦点时强调色粗线框）、`warn` 底 `onWarn` 字标题行（工具名 + 所属切片/模式）、`inset` 底命令块、底部三个按钮（`Y 允许` 主要按钮、`A 总是允许` 次要按钮、`N 拒绝` 危险描边）。
- `internal/tui/view/gallery.go`：在组件样例页中补充展示审批块组件（普通态与焦点态）。
- `internal/tui/view/session.go`：新建会话窗口（实现 `layout.Window`），按 M1 技术方案第 11.2 节实现：
  - 顶部栏：会话标题、状态符号（运行中带 10 帧加载动画）、档位标签、模式标签（`交互`/`执行器`）及快捷键提示（`Ctrl+N` 新建、`Ctrl+L` 切换会话、`Ctrl+T` 切换档位、`Ctrl+F` 分叉、`Esc` 中断）。
  - 新建会话支持选择模式（`interactive` / `executor`）与档位；支持切换当前工作目录下已有会话、按事件序号分叉会话。
  - 中间对话流区：支持滚轮与 `PgUp`/`PgDn` 滚动并默认跟随底部；渲染用户消息、可折叠推理块（按 `r` 展开/收起）、模型流式正文、工具调用折叠行（状态符号 + 工具名 + 摘要）、以及嵌在流末尾的审批块（响应 `y`/`a`/`n` 与鼠标点击）和 `ask_user` 提问交互块（支持选项或文本回答）。
  - 底部多行输入区：`Enter` 发送、`Alt+Enter` 换行；运行中按 `Esc` 取消当前 Turn。
- `internal/tui/view/placeholder.go` 与 `internal/tui/app/`：
  - 导航选中 `NavSession` 时挂载真实 `view.Session` 窗口替代 M0 占位窗口。
  - `app` 订阅 `api` 中全部 M1 会话事件主题（`session.created`、`session.updated`、`session.stream`、`session.event`、`session.approval`、`session.question`），进入工作目录时自动拉取 `tiers.list` 与 `session.list`（以及当前活跃会话快照 `session.get`），重连或 `events.overflow` 时重新拉取快照。
  - 按架构设计 7.8 节：收到 `session.approval` 时关闭/打断当前浮层并将焦点切到会话窗口。
- 不编写单元测试文件。

## 验收标准

- 执行 `pwsh -NoProfile -File .\build.ps1 build` 编译生成 `dist/myagent.exe` 无报错（验证：编译）
- `internal/tui/*` 未 import `store`/`daemon`/`bus`/`core`/`llm`；审批块已接入样例页、`NavSession` 已替换占位、会话窗口全部 RPC 接线与事件主题订阅完整落地（验证：静态核对）
