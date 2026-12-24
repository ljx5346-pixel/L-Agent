# S05 MCP客户端与self执行器（委派）

- **参照样例**：流式协议客户端与路由，首例见 S02（commit T002/S02），要求对齐该样例的外部协议客户端封装、错误包装与取消传播风格；阅读 `internal/core/tool.go`、`internal/core/runner.go`、`internal/approval/policy.go` 对齐内部接口。

## 差异点

设计稿位置：`Document/架构设计/M1技术方案.md` 第 8.2 节、第 9 节；结构化输出 schema 原件：`~\.gemini\config\skills\dev-pro\assets\codex-result.schema.json`。

- `go.mod`、`go.sum`：引入官方 MCP Go SDK `github.com/modelcontextprotocol/go-sdk`。不确定的 SDK API 请用 `context7` MCP 查官方文档后再写。
- 新建 `internal/mcp/` 包（仅依赖 `internal/core` 与外部 SDK）：
  - `manager.go`：管理配置中的 MCP 服务器集合（支持 `stdio` 与 `http` Streamable HTTP 两种传输；`stdio` 命令参数支持 `%ENV%` 环境变量展开且子进程在关闭时清理）；提供 `Start(ctx)`（并发/懒连接，单服务失败记日志降级不阻塞）、`Stop(ctx)`、`RegisterTools(reg *core.Registry)`。
  - `tool.go`：将远端 MCP 工具适配为 `core.Tool`，统一注册名为 `mcp__<服务名>__<工具名>`，保留工具说明与参数 JSON Schema，调用结果转换为文本返回。
- 新建 `internal/executor/` 包（仅依赖 `internal/core`、`internal/llm`、`internal/session`、`internal/approval`）：
  - `schema.go`：定义 `Result` 结构（对应 `codex-result.schema.json` 全部字段），实现 `ExtractAndValidate(text string) (*Result, error)`：从回复文本提取最后一个完整 JSON 对象，严格校验必填字段、`status` 枚举（`done`/`partial`/`blocked`）、`acceptance`/`verify_commands` 元素必填与 `maxLength`（100/200）、`notes` 长度上限 200 及 `additionalProperties: false`（未知字段报错）。
  - `self.go`：实现 `SelfExecutor` 封装——构造 `executor` 模式系统提示追加段落（要求结束回复包含符合 schema 的 JSON 对象），在 `core.Runner.RunTurn` 完成后调用 `ExtractAndValidate`；校验失败时自动追加纠错提示再跑一轮，最多自动修正 2 轮，最终返回校验通过的 `*Result` 或明确错误。
- 不编写单元测试文件。

## 验收标准

- 执行 `go build ./internal/mcp/... ./internal/executor/...` 与 `go vet ./internal/mcp/... ./internal/executor/...` 均无报错（验证：编译）
- `internal/mcp` 支持 stdio 与 Streamable HTTP 并按 `mcp__<服务名>__<工具名>` 注册；`internal/executor` 完整落地 `codex-result.schema.json` 严格校验与最多 2 轮自动纠错（验证：静态核对）
