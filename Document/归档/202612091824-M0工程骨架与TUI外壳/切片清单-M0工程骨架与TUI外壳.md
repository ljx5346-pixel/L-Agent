# M0工程骨架与TUI外壳 切片清单

**切片清单编号：** T001
**日期：** 2026-12-09

---

## 切片清单（流水）

| 编号 | 执行序 | 切片描述 | 目录/技术栈 | 文件范围 | Agent | 粒度 | 任务类别 | 模型 | 执行坐标 | 同类别参照 | 状态 | 备注 |
|------|-------|---------|-------------|---------|-------|------|---------|---------|-------|-----------|------|------|
| S01 | — | 搭好可编译的 Go 工程底座<br/>go.mod 与全部 M0 依赖、子命令分派、buildinfo、paths、logx、api 契约全集、build.ps1；`build.ps1 build` 产出可运行的 exe | `cmd/`、`internal/`、Go | 改：`go.mod`、`go.sum`、`build.ps1`、`.gitignore`、`THIRD_PARTY_NOTICES.md`、`cmd/myagent/`、`internal/buildinfo/`、`internal/paths/`、`internal/logx/`、`internal/api/`、`internal/deps/`、`internal/daemon/cli.go`、`internal/tui/app/run.go` | general-purpose | 4 | 工程骨架搭建 | Sonnet 5.5 | 子代理 agent:general-purpose model:sonnet | — | ✅ | 一次性骨架，不登记类别 |
| S02 | — | 服务进程能持久化配置与目录记录<br/>store：config.yaml 保留注释读写、state.db 嵌入式迁移、WorkspaceRepo 与 LayoutRepo；编译通过 | `internal/store/`、Go | 改：`internal/store/`；读：`internal/paths/` | general-purpose | 4 | 配置文件与嵌入式库持久化层 | Sonnet 5.5 | 子代理 agent:general-purpose model:sonnet | — | ✅ | 新项目各层均为首次出现，净新类别保留；L0 红灯：DSH 会话运行 366s 正常结束，但未产出正文与结构化结果，internal/store/ 无任何文件（退出码 3）；用户未答复，按推荐改由 Sonnet 子代理重做 |
| S03 | — | 客户端与服务进程能互相通信<br/>rpc：命名管道 NDJSON JSON-RPC 服务端与客户端、ACL、握手、事件通知；bus：进程内事件总线；编译通过 | `internal/rpc/`、`internal/bus/`、Go | 改：`internal/rpc/`、`internal/bus/`；读：`internal/api/`、`internal/paths/` | general-purpose | 6 | 进程间RPC传输层与事件总线 | Gemini 4 Neon（high） | agy --model gemini-4-neon-high | — | ✅ | 同上 |
| S04 | — | myagent daemon 可启停并响应 M0 全部方法<br/>单实例、生命周期、Service 注册、四个服务的 RPC 处理函数、daemon 子命令与自启；daemon start/status/stop 实跑通过 | `internal/daemon/`、Go | 改：`internal/daemon/`；读：`internal/store/`、`internal/rpc/`、`internal/bus/`、`internal/api/` | general-purpose | 5 | 后台服务装配与RPC处理函数注册 | Sonnet 5.5 | 子代理 agent:general-purpose model:sonnet | — | ✅ | 同上 |
| S05 | — | 两套皮肤与通用组件可视<br/>theme 语义色、widget 全部组件、组件样例页、`myagent --gallery` 入口；编译通过 | `internal/tui/`、Go | 改：`internal/tui/theme/`、`internal/tui/widget/`、`internal/tui/view/gallery.go`、`internal/tui/app/run.go` | general-purpose | 5 | TUI主题与通用组件库 | MiniMax M4（high） | DeepSeek Harness --tier minimax | — | ✅ | 同上 |
| S06 | — | TUI 连上服务、选目录、显示主界面<br/>app 根模型、连接与自动拉起、目录选择窗口、导航、占位窗口、状态栏；实跑进入主界面 | `internal/tui/`、Go | 改：`internal/tui/app/`、`internal/tui/layout/`、`internal/tui/view/`；读：`internal/tui/widget/`、`internal/tui/theme/` | general-purpose | 5 | TUI画面模型与RPC数据接线 | Sonnet 5.5 | 子代理 agent:general-purpose model:sonnet | — | ✅ | 同上；DSH MiniMax 首次下发 L0 红灯（会话中途结束、未产出文件，退出码 3），按 S02 同样处理改由 Sonnet 子代理重做 |
| S07 | — | 命令面板、帮助、通知与皮肤切换<br/>浮层栈、命令面板、帮助、对话框、通知堆叠、皮肤切换同步、断线重连提示；实跑切换皮肤 | `internal/tui/`、Go | 改：`internal/tui/app/`、`internal/tui/layout/`、`internal/tui/view/` | general-purpose | 5 | TUI画面模型与RPC数据接线 | Gemini 4 Hydrogen（high） | agy --model gemini-4-hydrogen-high | 首例见 S06 | ✅ | |

---

## 委派详情索引

| 编号 | 详情文件 |
|------|---------|
| S02  | 切片清单-M0工程骨架与TUI外壳-委派详情/S02-store持久化层.md |
| S03  | 切片清单-M0工程骨架与TUI外壳-委派详情/S03-rpc传输层与事件总线.md |
| S05  | 切片清单-M0工程骨架与TUI外壳-委派详情/S05-主题与通用组件.md |
| S06  | 切片清单-M0工程骨架与TUI外壳-委派详情/S06-TUI外壳主画面.md |
| S07  | 切片清单-M0工程骨架与TUI外壳-委派详情/S07-浮层与皮肤切换.md |
