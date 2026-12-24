# S06 TUI外壳主画面（委派）

- **参照样例**：本类别项目级首例，无参照样例。组件一律复用 `internal/tui/widget/`、`internal/tui/theme/`（T001/S05），RPC 一律经 `internal/rpc/client.go` 的 `Dial`、`Call`、`Events`（T001/S03），契约取 `internal/api/`。

## 差异点

设计稿位置：`Document/架构设计/M0技术方案.md` 2.3 节「TUI 窗口」、2.4 节、2.5 节、2.6 节「TUI 启动」「运行中断线」、7.3 节、7.4 节、7.5 节、7.6 节；`Document/架构设计/MyAgent架构设计.md` 7.1 节、7.2 节。

- `internal/tui/layout/window.go`：按 2.3 节定义 `Window` 接口与 `Scope`。
- `internal/tui/layout/`：导航（展开 26 列、收起 4 列状态条，分组与分隔线按架构设计 7.2 节）、中央区（容纳一个 `Window`）、状态栏（渲染 `status.snapshot` 字段，空值 `—`，断开时「服务已断开」）、标题行 `MyAgent · <路径>`、按终端尺寸计算各区域矩形。
- `internal/tui/view/picker.go`：目录选择窗口，按 7.3 节；输入框用 bubbles textinput 套 widget 输入框样式；列表行用 `widget.ListRow`；不存在的目录显示禁用行。
- `internal/tui/view/placeholder.go`：占位窗口，实现 `Window`；导航六项各对应正文「<功能名>将在 <里程碑> 提供」：会话 M1、切片 M2、终端 M4、自动化 M6、渠道 M3、微信 M5。
- `internal/tui/app/`：根模型按 2.4 节（本切片不含 overlay 与 toasts，留给 S07）；`run.go` 非 gallery 分支启动根模型，Bubble Tea v2 开启鼠标单元格移动模式与备用屏；TUI 日志用 `internal/logx`，前缀 tui、带 pid。
- 连接：按 2.6 节「TUI 启动」；Dial 失败时以 `os.Executable()` 执行 `daemon start` 后重试一次，仍失败则在退出前向 stderr 输出提示并返回 1。连接成功后订阅表 5-4 全部主题，取 `config.get`、`status.snapshot`。
- 事件桥接：后台协程读 `Client.Events()`，经 `Program.Send` 投递；`config.changed` 换皮肤，`workspace.changed` 刷新目录列表，`status.changed` 刷新状态栏，`events.overflow` 重新取全部快照。
- 断线：`Events()` 关闭后状态栏显示「服务已断开」，每 2 秒重连；重连成功后重新订阅并取全部快照（2.6 节「运行中断线」）。
- 键位：Ctrl+O 回到目录选择，Ctrl+B 收起或展开导航并 `layout.save`，Tab 循环焦点，Ctrl+C 退出；终端小于 80×24 时只显示 7.6 节提示。进入目录时 `layout.get` 恢复导航收起状态。
- 鼠标：单击导航项打开对应占位窗口；目录列表单击选中、双击打开。
- 不改 go.mod/go.sum；不依赖 `internal/store`、`internal/daemon`、`internal/bus`。

## 验收标准

- `go build ./...` 与 `go vet ./internal/tui/...` 通过（验证：编译）
- 执行 `pwsh -File build.ps1` 后，用临时 MYAGENT_HOME 运行 `dist/myagent.exe daemon start`，再以 `dist/myagent.exe <PROJECT_ROOT>` 启动 TUI，能直接进入主界面并显示导航与状态栏；验证后执行 `dist/myagent.exe daemon stop`（验证：实跑）
- 导航六项占位文字与里程碑对应关系与本文件一致（验证：静态核对）
