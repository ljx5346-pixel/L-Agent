# S03 会话日志与Agent核心循环（委派）

- **参照样例**：净新类别（事件驱动循环与会话引擎，本轮首例），要求对齐仓库既有 Go 代码风格与 `internal/llm/` 的接口风格（简洁中文注释、错误包装、并发安全与 `context.Context` 取消传播）。

## 差异点

设计稿位置：`Document/架构设计/M1技术方案.md` 第 4 节（4.1~4.3）、第 5 节。

- 新建 `internal/session/` 包（仅依赖 `internal/llm` 与 `internal/paths`）：
  - `event.go`：定义 `Event`（`seq`、`ts`、`type`、`data`）及方案表 4-1 的全部 9 种事件类型与负载结构体（`SessionMeta`、`TurnStart`、`TurnEnd`、`UserMessage`、`AssistantMessage`、`ToolResult`、`ContextSummary`、`ApprovalDecision`、`TodoUpdated`）。
  - `log.go`：实现只追加 JSONL 会话日志（`sessions/<id>.jsonl`），提供 `Create`、`Open`（恢复 `nextSeq` 与待办，忽略末尾残缺行）、`Append`（单调递增序号 + 立即 flush）、`Events`（支持 `afterSeq` 过滤）、`Fork`（复制 `seq <= targetSeq` 至新会话并重写首行 `session.meta`）。
  - `derive.go`：实现 `DeriveMessages(systemPrompt string, events []Event) []llm.Message`（支持取最后一条 `context.summary` 折叠旧历史并拼接后续消息）。
  - `spill.go`：实现超长工具输出落盘（超 `spillBytes` 阈值写入 `spill/<sessionID>-<seq>-<tool>.txt`，返回头尾截断文本与落盘绝对路径提示）。
  - `compact.go`：实现上下文估算与自动压缩（达到 `compactRatio` 时保留最近完整 Step，将其余较早 Step 交给传入的 `llm.Client` 生成摘要并写入 `context.summary` 事件）。
- 新建 `internal/core/` 包（仅依赖 `internal/llm` 与 `internal/session`）：
  - `tool.go`：定义 `Tool` 接口（`Name()`、`Description()`、`Parameters()` JSON Schema、`Execute(ctx, args)`）与 `Registry`（注册、查询、导出 `[]llm.ToolDef`）。
  - `hook.go`：定义 8 个 Hook 点（`turn/start`、`step/pre`、`llm/request`、`llm/stream`、`tool/pre-execute`、`tool/post-execute`、`step/post`、`turn/end`）及 `HookChain`；`tool/pre-execute` 返回拒绝决策时跳过执行并把拒绝原因作为 `is_error: true` 工具结果返回模型。
  - `loopguard.go`：实现循环防护 Hook（挂在 `tool/pre-execute`，对 `(toolName, canonicalArgsJSON)` 连续调用达到 `loopLimit` 次时拒绝调用并提示模型）。
  - `runner.go`：实现 `Runner.RunTurn(ctx, userInput)` Turn/Step 循环（默认上限 100 步）；单 Step 内并发执行全部 `tool_calls` 并按原始顺序写入 `tool.result`；Step 取消或异常时为所有未完成工具调用补写失败 `tool.result` 保证消息序列合法；内置超长输出落盘与 `step/pre` 自动压缩接入。
- 不编写单元测试文件。

## 验收标准

- 执行 `go build ./internal/session/... ./internal/core/...` 与 `go vet ./internal/session/... ./internal/core/...` 均无报错（验证：编译）
- `internal/session` 仅依赖 `internal/llm` 与 `internal/paths`，`internal/core` 仅依赖 `internal/llm` 与 `internal/session`；9 种事件、`DeriveMessages`、`Fork`、落盘、压缩、8 个 Hook 点、并发工具按序写回、失败补写与循环防护完整落地（验证：静态核对）
