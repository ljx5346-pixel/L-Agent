# S03 API附件契约接线与对话/轨迹投影引擎（委派）

- **参照样例**：Web桌面端基础架构与组件库，首例见 T003/S02@桌面端客户端重构（commit T003/S02），要求对齐该样例的实现风格/质量水准

## 差异点

参照最新版 DSH 源码目录（只读）：
- `<REF_REPOS>\DSH\packages\client\ui-chat\src\client\conversation-nodes\`
- `<REF_REPOS>\DSH\packages\client\ui-trajectory\src\client\layout.ts`、`timeline.ts`、`trajectory-search-index.ts`

后端已就绪契约指针：
- `internal/api/api.go`：`SessionAttachmentGet`、`AttachmentInput`、`AttachmentMeta`、`SessionSendParams.Attachments`、`SessionAttachmentGetParams`、`SessionAttachmentGetResult`
- `internal/session/event.go`：`Attachment`、`UserMessage.Attachments`、`AssistantMessage`（含 `Usage`、`FinishReason`、`ToolCalls`）、`ToolResult`、`TurnEnd`（含 `Steps`、`Usage`）
- `internal/desktop/bridge.go`：`GET /api/sessions/{sessionId}/attachments/{attachmentId}?token=...`

具体改动：
- `web/src/api/types.ts`、`web/src/api/parse.ts`、`web/src/api/client.ts`：
  - 新增 `SessionAttachmentInput`、`SessionAttachmentMeta`、`SessionAttachmentGetParams`、`SessionAttachmentGetResult` 与 `RPC_METHODS.SessionAttachmentGet = 'session.attachment.get'`；
  - 扩展 `SessionSendParams` 新增可选 `attachments?: SessionAttachmentInput[]`；
  - 在 `web/src/api/client.ts` 中新增 `sessionAttachmentUrl(sessionId: string, attachmentId: string): string`（拼装 `/api/sessions/${encodeURIComponent(sessionId)}/attachments/${encodeURIComponent(attachmentId)}?token=${encodeURIComponent(token)}` 供 `<img src>` 直接加载）；
  - 在 `web/src/api/parse.ts` 中补充附件元信息解析辅助函数（兼容蛇形与驼峰键名）。
- `web/src/views/session/model/`（新建目录并导出 `index.ts`，纯 TypeScript，不依赖 React DOM）：
  - `types.ts`：定义会话前端统一投影模型：
    - `SessionAttachment`、`TokenUsage`（`inputTokens`、`outputTokens`、`cacheReadTokens`、`cacheWriteTokens`）；
    - `ToolKind`（`'shell' | 'read' | 'edit' | 'write' | 'search' | 'todo' | 'read-image' | 'ask' | 'generic'`）及工具名归类函数 `classifyTool(name: string): ToolKind`；
    - `ToolCallStep`：**同时完整保留** `argsRaw`（调用入参原始字符串）、`parsedArgs`（安全 JSON 解析结果）、`resultContent`（工具输出结果）、`isError`、`spilledPath`、`status`（`'running' | 'done' | 'failed'`）、`startedAt`、`endedAt`、`durationMs`、`kind`（绝不用结果覆盖入参）；
    - `ReasoningStep`（`id`、`text`、`live`、`startedAt`、`durationMs`）；
    - `ProcessStep`（`ReasoningStep | ToolCallStep` 联合类型）与 `ProcessGroup`（按相邻推理与工具调用聚合为过程组，含 `steps`、`totalDurationMs`、`toolCount`、`failedCount`、`running`、`summary`）；
    - `ChatItem`（`'user' | 'process' | 'assistant' | 'note'`）：用户消息含 `text` + `attachments` + `seq` + `ts`；助手消息含 `text` + `route` + `usage` + `live` + `seq` + `ts`；
    - `ChatFlowState`（`items`、`forkPoints`、`approvals`、`questions`、`turnActive`、`lastStepTs`、`totalUsage`、`nextId`）；
    - 轨迹视图模型：`TrajectoryCell`（`index`、`seq`、`ts`、`durationMs`、`kind`：`'user' | 'reasoning' | 'tool' | 'assistant' | 'note' | 'compaction' | 'approval'`、`title`、`summary`、`status`、`toolName`、`argsRaw`、`resultContent`、`text`、`attachments`、`usage`、`rawEvent`）、`TrajectoryRequestGroup`（按单次 `message.assistant` 请求编号聚合）、`TrajectoryTurn`（按 `turn.start`/`message.user` 划分轮次，汇总该轮耗时、步数、Token 用量与错误数）、`TrajectoryModel`。
  - `chatProjection.ts`：实现 `createEmptyFlowState()`、`applyLogEventToFlow(state, ev)`、`appendStreamDeltaToFlow(state, kind, delta)`、`rebuildFlowFromEvents(events)`，完整支持 `message.user`（含 `attachments`）、`message.assistant`（含 `reasoning`/`content`/`tool_calls`/`usage`/`last_route`）、`tool.result`（按 `tool_call_id` 精确回填到对应 `ToolCallStep.resultContent`，完整保留 `argsRaw` 并计算 `durationMs`）、`turn.start`、`turn.end`、`context.summary`、`approval.decision`、`todo.updated`。
  - `trajectoryProjection.ts`：参照 DSH `ui-trajectory` 的 `layout.ts`、`timeline.ts`、`trajectory-search-index.ts`，实现 `buildTrajectoryModel(events)` 与 `filterTrajectoryModel(model, query, kindFilter)`，计算每步耗时与时间线占比、按轮汇总 Token，并支持按文本/工具名/参数/结果全文搜索。

## 验收标准

- 在 `web/` 目录执行 `npm run build`（`tsc --noEmit && vite build`）零错误通过（验证：编译）
- 核对 `web/src/api/client.ts` 已导出 `sessionAttachmentUrl`，`web/src/views/session/model/index.ts` 已完整导出 `chatProjection` 与 `trajectoryProjection`，且 `tool.result` 回填不会覆盖 `ToolCallStep.argsRaw`（验证：静态核对）
