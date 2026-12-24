# M1 Agent核心与会话 切片清单

**切片清单编号：** T002
**日期：** 2026-12-10

---

## 切片清单（流水）

| 编号 | 执行序 | 切片描述 | 目录/技术栈 | 文件范围 | Agent | 粒度 | 任务类别 | 模型 | 执行坐标 | 同类别参照 | 状态 | 备注 |
|------|-------|---------|-------------|---------|-------|------|---------|---------|-------|-----------|------|------|
| S01 | — | 扩展配置与会话索引及RPC契约<br/>完成 config.yaml 扩展、0002_sessions.sql、SessionRepo 与 api/rpc 契约，可编译 | `internal/store/`、`internal/api/`、`internal/rpc/`、Go | 改：`internal/store/config.go`、`internal/store/migrations/0002_sessions.sql`、`internal/store/session.go`、`internal/store/db.go`、`internal/store/errors.go`、`internal/api/api.go`、`internal/rpc/errors.go` | general-purpose | 4 | 配置文件与嵌入式库持久化层 | DeepSeek V4.1 Flash（high） | DSH --tier flash | 首例见 T001/S02@M0工程骨架与TUI外壳 | ✅ | |
| S02 | — | 实现模型层流式接口与档位路由<br/>完成统一流式接口、OpenAI/Anthropic 适配器与 JetHub 网关档位路由，可编译 | `internal/llm/`、Go | 改：`internal/llm/` | general-purpose | 5 | 流式协议客户端与路由 | Gemini 4 Hydrogen（high） | agy --model gemini-4-hydrogen-high | — | ✅ | 净新类别：外部流式协议适配与路由 |
| S03 | — | 实现会话日志与Agent核心循环<br/>完成 JSONL 日志、deriveMessages、恢复/分叉、落盘、压缩、Turn/Step 循环与 8 个 Hook 及循环防护，可编译 | `internal/session/`、`internal/core/`、Go | 改：`internal/session/`、`internal/core/`；读：`internal/llm/` | general-purpose | 6 | 事件驱动循环与会话引擎 | Gemini 4 Neon（high） | agy --model gemini-4-neon-high | — | ✅ | 净新类别：核心事件循环与状态引擎 |
| S04 | — | 实现审批禁令、技能加载与内置工具<br/>完成三种策略与部署/git禁令 Hook、技能与说明加载、10 个内置工具含 Job Object shell，可编译 | `internal/approval/`、`internal/skills/`、`internal/tools/`、Go | 改：`internal/approval/`、`internal/skills/`、`internal/tools/`；读：`internal/core/`、`internal/session/` | general-purpose | 6 | 事件驱动循环与会话引擎 | MiniMax M4（high） | DSH --tier minimax | 首例见 S03 | ✅ | |
| S05 | — | 实现MCP客户端与self执行器<br/>引入 MCP Go SDK 完成 stdio/HTTP 客户端桥接，完成 self 执行器与 schema 校验，可编译 | `internal/mcp/`、`internal/executor/`、Go | 改：`go.mod`、`go.sum`、`internal/mcp/`、`internal/executor/`；读：`internal/core/`、`internal/llm/`、`internal/session/`、`internal/approval/` | general-purpose | 5 | 流式协议客户端与路由 | MiniMax M4（high） | DSH --tier minimax | 首例见 S02 | ✅ | |
| S06 | — | 装配daemon会话服务与RPC接线<br/>完成 sessionService、11 个会话 RPC 与 tiers.list、审批/提问挂起、事件推送与 MCP 生命周期，可编译 | `internal/daemon/`、Go | 改：`internal/daemon/`；读：`internal/api/api.go`、`internal/store/`、`internal/llm/`、`internal/session/`、`internal/core/`、`internal/approval/`、`internal/skills/`、`internal/tools/`、`internal/mcp/`、`internal/executor/` | general-purpose | 5 | 后台服务装配与RPC处理函数注册 | DeepSeek V4.1 Flash（high） | DSH --tier flash | 首例见 T001/S04@M0工程骨架与TUI外壳 | ✅ | |
| S07 | — | 实现TUI审批块与会话窗口接线<br/>完成审批块组件、样例页接入、会话窗口与流式/审批/提问/分叉交互，替换 M0 占位，可编译 | `internal/tui/`、Go | 改：`internal/tui/widget/approval.go`、`internal/tui/widget/widget.go`、`internal/tui/view/gallery.go`、`internal/tui/view/session.go`、`internal/tui/view/placeholder.go`、`internal/tui/app/`；读：`internal/api/api.go` | general-purpose | 6 | TUI画面模型与RPC数据接线 | MiniMax M4（high） | DSH --tier minimax | 首例见 T001/S06@M0工程骨架与TUI外壳 | ✅ | |

---

## 委派详情索引

| 编号 | 详情文件 |
|------|---------|
| S01 | 切片清单-M1Agent核心与会话-委派详情/S01-配置扩展与会话索引及RPC契约.md |
| S02 | 切片清单-M1Agent核心与会话-委派详情/S02-模型层流式接口与档位路由.md |
| S03 | 切片清单-M1Agent核心与会话-委派详情/S03-会话日志与Agent核心循环.md |
| S04 | 切片清单-M1Agent核心与会话-委派详情/S04-审批禁令技能加载与内置工具.md |
| S05 | 切片清单-M1Agent核心与会话-委派详情/S05-MCP客户端与self执行器.md |
| S06 | 切片清单-M1Agent核心与会话-委派详情/S06-daemon会话服务装配与RPC接线.md |
| S07 | 切片清单-M1Agent核心与会话-委派详情/S07-TUI审批块与会话窗口接线.md |
