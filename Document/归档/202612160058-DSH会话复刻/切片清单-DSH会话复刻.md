# DSH会话复刻 切片清单

**切片清单编号：** T010
**日期：** 2026-12-15

---

## 切片清单（流水）

| 编号 | 执行序 | 切片描述 | 目录/技术栈 | 文件范围 | Agent | 粒度 | 任务类别 | 模型 | 执行坐标 | 同类别参照 | 状态 | 备注 |
|------|-------|---------|-------------|---------|-------|------|---------|---------|-------|-----------|------|------|
| S01  | — | 后端会话附件落盘与多模态透传<br>打通附件持久化、HTTP预览端点与OpenAI/Anthropic双协议多模态发送，Go编译通过 | `internal/`、Go | 改：`internal/llm/anthropic.go`、`internal/session/event.go`、`internal/session/derive.go`、`internal/session/attachment.go`、`internal/api/api.go`、`internal/store/session.go`、`internal/core/runner.go`、`internal/daemon/session.go`、`internal/desktop/bridge.go` | general-purpose | 5 | 事件驱动循环与会话引擎 | Gemini 4 Hydrogen（high） | agy-wsl --model gemini-4-hydrogen-high | 首例见 T002/S03@M1Agent核心与会话 | ✅ | |
| S02  | — | 复刻DSH会话原语与图片附件预览组件<br>1:1复刻ImageLightbox/ImagePreview/JsonTree/DiffBlock/CodeCard及AttachmentRail/DropOverlay/FileCard/MessageImages，前端编译通过 | `web/`、React + TypeScript | 改：`web/src/views/session/primitives/`、`web/src/views/session/attachments/` | react-developer（`~/agents/react-developer.md`） | 5 | Web桌面端基础架构与组件库 | GPT-6.1 Terra high | codex -m gpt-6.1-terra -c model_reasoning_effort=high | 首例见 T003/S02@桌面端客户端重构 | ✅ | |
| S03  | — | API附件契约接线与对话/轨迹投影引擎<br>扩展前端API附件与事件类型，复刻DSH对话过程组投影与轨迹轮次/请求/时间线投影模型，前端编译通过 | `web/`、React + TypeScript | 改：`web/src/api/types.ts`、`web/src/api/parse.ts`、`web/src/api/client.ts`、`web/src/views/session/model/`；读：`internal/api/api.go`、`internal/desktop/bridge.go` | react-developer（`~/agents/react-developer.md`） | 5 | Web桌面端基础架构与组件库 | MiniMax M4（high） | DeepSeek Harness --tier minimax | 首例见 T003/S02@桌面端客户端重构 | ✅ | |
| S04  | — | 复刻DSH对话流、思维链与专用工具步骤视图<br>1:1复刻AssistantMarkdown/ReasoningRow/TurnProcessGroup/ToolCallCard/ChatFlow，保留完整入参出参与精简/详细切换，前端编译通过 | `web/`、React + TypeScript | 改：`web/src/views/session/chat/`；读：`web/src/views/session/model/`、`web/src/views/session/primitives/`、`web/src/views/session/attachments/` | react-developer（`~/agents/react-developer.md`） | 6 | Web桌面端基础架构与组件库 | DeepSeek V4.1 Flash 1214（high） | DeepSeek Harness --tier flash | 首例见 T003/S02@桌面端客户端重构 | ✅ | |
| S05  | — | 复刻DSH轨迹视图（TrajectoryView）<br>1:1复刻TrajectoryToolbar/Timeline/Table/Cell，支持搜索过滤、时间线跳转、Token与耗时检视及JSON展开，前端编译通过 | `web/`、React + TypeScript | 改：`web/src/views/session/trajectory/`；读：`web/src/views/session/model/`、`web/src/views/session/primitives/`、`web/src/views/session/attachments/` | react-developer（`~/agents/react-developer.md`） | 5 | Web桌面端基础架构与组件库 | Gemini 4 Hydrogen（high） | agy-wsl --model gemini-4-hydrogen-high | 首例见 T003/S02@桌面端客户端重构 | ✅ | |
| S06  | — | 复刻DSH纵向输入区与SessionView总装集成<br>1:1复刻InputBar/ContextMeter并重构SessionView顶栏对话/轨迹Tab、粘贴拖拽上传与全局Lightbox，前后端完整编译通过 | `web/`、React + TypeScript | 改：`web/src/views/session/composer/`、`web/src/views/SessionView.tsx`、`web/src/views/SessionView.css`；读：`web/src/views/session/model/`、`web/src/views/session/primitives/`、`web/src/views/session/attachments/`、`web/src/views/session/chat/`、`web/src/views/session/trajectory/`、`web/src/api/types.ts`、`web/src/api/client.ts` | react-developer（`~/agents/react-developer.md`） | 6 | Web桌面端基础架构与组件库 | DeepSeek V4.1 Flash 1214（high） | DeepSeek Harness --tier flash | 首例见 T003/S02@桌面端客户端重构 | ✅ | |

---

## 委派详情索引

| 编号 | 详情文件 |
|------|---------|
| S01  | 切片清单-DSH会话复刻-委派详情/S01-后端会话附件落盘与多模态透传.md |
| S02  | 切片清单-DSH会话复刻-委派详情/S02-复刻DSH会话原语与图片附件预览组件.md |
| S03  | 切片清单-DSH会话复刻-委派详情/S03-API附件契约接线与对话轨迹投影引擎.md |
| S04  | 切片清单-DSH会话复刻-委派详情/S04-复刻DSH对话流思维链与专用工具步骤视图.md |
| S05  | 切片清单-DSH会话复刻-委派详情/S05-复刻DSH轨迹视图.md |
| S06  | 切片清单-DSH会话复刻-委派详情/S06-复刻DSH纵向输入区与SessionView总装集成.md |
