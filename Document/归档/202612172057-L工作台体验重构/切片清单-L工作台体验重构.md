# L 工作台体验重构 切片清单

**切片清单编号：** T012
**日期：** 2026-12-17

---

## 切片清单（流水）

本轮仅编制计划，📤 表示详情已备、未下发。执行序为候选顺序，前置见各详情。后续同一时刻最多 3 个执行器，写写、读写重叠互斥。保留原切片编号，按执行序推进。仅使用 DSH 与 agy-wsl。现有未提交工作不归本轮认领，接手时先核对基线。

| 编号 | 执行序 | 切片描述 | 目录/技术栈 | 文件范围 | Agent | 粒度 | 任务类别 | 模型 | 执行坐标 | 同类别参照 | 状态 | 备注 |
|------|-------|---------|-------------|---------|-------|------|---------|---------|-------|-----------|------|------|
| S01 | — | 全局字体图标与页面减噪<br>统一两套皮肤和功能图标，切片、日志和项目页同步简化。 | `web/` React + TS | 改：`web/src/theme/tokens.css`、`web/src/theme/base.css`、`web/src/components/components.css`、`web/src/layout/layout.css`、`web/src/layout/dock.css`、`web/src/layout/TitleBar.css`、`web/src/views/TerminalView.tsx`、`web/src/views/TerminalView.css`、`web/package.json`、`web/pnpm-lock.yaml`、`web/src/components/Icons.tsx`、`web/src/components/index.ts`、`web/src/components/StatusGlyph.tsx`、`web/src/layout/PaneToolbar.tsx`、`web/src/layout/TitleBar.tsx`、`web/src/layout/DockWorkspace.tsx`、`web/src/views/SlicesView.tsx`、`web/src/views/SlicesView.css`、`web/src/views/LogWatchView.tsx`、`web/src/views/LogWatchView.css`、`web/src/views/WorkspacePicker.tsx`、`web/src/views/WorkspacePicker.css`、`web/src/views/PlaceholderView.css` | react-developer（`~/agents/react-developer.md`） | 5 | Web桌面端基础架构与组件库 | DeepSeek V4.1 Flash 1214（high） | DeepSeek Harness --tier flash | 首例见 T003/S02@桌面端客户端重构 | ✅ | |
| S03 | — | 导航设置与渠道弹窗<br>左下仅留设置，设计稿一级可达，渠道弹窗按点击目标定位。 | `web/` React + TS、`internal/` Go 状态字段 | 改：`web/src/App.tsx`、`web/src/layout/AppShell.tsx`、`web/src/layout/Settings.tsx`、`web/src/layout/layout.css`、`web/src/layout/TitleBar.tsx`、`web/src/layout/CommandPalette.tsx`、`web/src/layout/HelpModal.tsx`、`web/src/views/WorkspaceSetup.tsx`、`web/src/layout/layoutState.ts`、`web/src/views/ProvidersView.tsx`、`web/src/views/ProvidersView.css`、`internal/daemon/services.go`、`web/src/api/types.ts`、`web/src/api/parse.ts`、`internal/api/api.go`、`web/src/views/design/DesignListDialog.tsx`、`web/src/views/design/DesignView.css`、`web/src/api/design.ts`；读：`web/src/components/Icons.tsx`、`web/src/views/design/DesignView.tsx` | react-developer（`~/agents/react-developer.md`） | 5 | Web桌面端多窗口布局引擎 | Gemini 4 Hydrogen（high） | agy-wsl --model gemini-4-hydrogen-high | 首例见 T004/S06@M2下发与桌面窗口管理 | ✅ | |
| S05 | — | 会话输入消息与轨迹精简<br>移除冗余入口，保留必要动作、异常和执行证据。 | `web/` React + TS | 改：`web/src/App.tsx`、`web/src/views/SessionView.tsx`、`web/src/views/SessionView.css`、`web/src/views/session/composer/InputBar.tsx`、`web/src/views/session/composer/InputBar.css`、`web/src/views/session/composer/ContextMeter.css`、`web/src/views/ProvidersView.tsx`、`web/src/views/providers/BalanceOverviewTab.tsx`、`web/src/views/session/chat/ChatFlow.tsx`、`web/src/views/session/chat/ChatFlow.css`、`web/src/views/session/chat/TurnProcessGroup.tsx`、`web/src/views/session/chat/TurnProcessGroup.css`、`web/src/views/session/chat/ToolCallCard.tsx`、`web/src/views/session/chat/ToolCallCard.css`、`web/src/views/session/chat/ReasoningRow.tsx`、`web/src/views/session/chat/ReasoningRow.css`、`web/src/views/session/chat/AssistantMarkdown.css`、`web/src/views/session/trajectory/TrajectoryTable.css`、`web/src/views/session/trajectory/TrajectoryTimeline.css`；读：`web/src/layout/Settings.tsx`、`web/src/components/Icons.tsx`、`web/src/theme/tokens.css` | react-developer（`~/agents/react-developer.md`） | 5 | Web桌面端基础架构与组件库 | DeepSeek V4.1 Flash 1214（high） | DeepSeek Harness --tier flash | 首例见 T003/S02@桌面端客户端重构 | ✅ | |
| S09 | — | 设计预览与定稿服务<br>复用设计工具链，提供预览认领、元素定位和不可变定稿。 | `internal/` Go + 预览客户端 | 改：`internal/daemon/design_agent.go`、`internal/daemon/design_preview.go`、`internal/design/preview/manager.go`、`internal/tools/design.go`、`internal/designmcp/preview.go`、`.lhub/skills/l-design/SKILL.md`、`internal/design/preview/http_server.go`、`internal/design/preview/selection.go`、`internal/api/design_history.go`、`internal/daemon/design_history.go`、`internal/design/history/store.go`、`internal/design/history/confirmation.go`；读：`internal/desktop/bridge.go` | general-purpose | 6 | 后台服务装配与RPC处理函数注册 | DeepSeek V4.1 Flash 1214（high） | DeepSeek Harness --tier flash | 首例见 T001/S04@M0工程骨架与TUI外壳 | ✅ | |
| S11 | — | 设计稿实时协作与开发交接<br>会话旁自动显示，点选局部改稿，确认后引用固定版本。 | `web/` React + TS | 改：`web/src/App.tsx`、`web/src/layout/layoutState.ts`、`web/src/api/design.ts`、`web/src/views/design/DesignView.tsx`、`web/src/views/SessionView.tsx`、`web/src/views/design/DesignView.css`、`web/src/views/design/elementSelection.ts`、`web/src/views/session/composer/InputBar.tsx`、`web/src/views/session/composer/InputBar.css`、`web/src/views/design/designReference.ts`；读：`web/src/views/design/DesignListDialog.tsx`、`web/src/components/Icons.tsx`、`internal/api/design_history.go`、`internal/design/preview/http_server.go`、`.lhub/skills/l-design/SKILL.md` | react-developer（`~/agents/react-developer.md`） | 6 | Web桌面端多窗口布局引擎 | DeepSeek V4.1 Flash 1214（high） | DeepSeek Harness --tier flash | 首例见 T004/S06@M2下发与桌面窗口管理 | ✅ | |
| S14 | — | 原生窗口与多屏生命周期<br>宿主管理独立窗口、状态同步、DPI 和显示器变化。 | `internal/desktop/` Go + WebView2 | 改：`internal/desktop/run.go`、`internal/desktop/frame_windows.go`、`internal/desktop/bridge.go`、`internal/desktop/popout_windows.go`、`internal/desktop/conn.go`、`internal/desktop/monitor_windows.go` | general-purpose | 6 | 桌面宿主与本地协议桥接 | Gemini 4 Hydrogen（high） | agy-wsl --model gemini-4-hydrogen-high | 首例见 T003/S01@桌面端客户端重构 | ✅ | Windows GUI/双屏实跑待终验 |
| S15 | — | 设计稿跨屏停靠与恢复<br>副屏可独立编辑，回停、重启和断屏后不丢工作状态。 | `web/` React + TS | 改：`web/src/App.tsx`、`web/src/layout/layoutState.ts`、`web/src/layout/DockWorkspace.tsx`、`web/src/layout/PaneToolbar.tsx`、`web/src/layout/dock.css`、`web/src/api/popout.ts`、`web/src/views/design/DesignView.tsx`、`web/src/api/design.ts`；读：`internal/desktop/bridge.go`、`internal/desktop/popout_windows.go`、`web/src/views/design/designReference.ts`、`web/src/views/design/elementSelection.ts`、`internal/desktop/monitor_windows.go` | react-developer（`~/agents/react-developer.md`） | 5 | Web桌面端多窗口布局引擎 | MiniMax M4（high） | DeepSeek Harness --tier minimax | 首例见 T004/S06@M2下发与桌面窗口管理 | ✅ | 异构 DPI 双屏/真实拔屏及预览选区联调待终验 |

---

## 委派详情索引

| 编号 | 详情文件 |
|------|---------|
| S01 | 切片清单-L工作台体验重构-委派详情/S01-全局字体图标与页面减噪.md |
| S03 | 切片清单-L工作台体验重构-委派详情/S03-导航设置与渠道弹窗.md |
| S05 | 切片清单-L工作台体验重构-委派详情/S05-会话输入消息与轨迹精简.md |
| S09 | 切片清单-L工作台体验重构-委派详情/S09-设计预览与定稿服务.md |
| S11 | 切片清单-L工作台体验重构-委派详情/S11-设计稿实时协作与开发交接.md |
| S14 | 切片清单-L工作台体验重构-委派详情/S14-原生窗口与多屏生命周期.md |
| S15 | 切片清单-L工作台体验重构-委派详情/S15-设计稿跨屏停靠与恢复.md |
