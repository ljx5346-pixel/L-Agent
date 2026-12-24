# S07 任务下发MCP（委派）

- **参照样例**：MCP服务端工具适配，首例见 T011/S04@本地设计工作台（commit T011/S04）。
- **前置切片**：S04、S05、S06。文件范围见 [T013 主表](../切片清单-M4任务下发.md) 的 S07 行。
- **执行坐标**：mcp-developer（`~/agents/mcp-developer.md`），Gemini 4 Hydrogen（high），`agy-wsl --model gemini-4-hydrogen-high`。

## 前置约束

- 沿用现有本机 RPC 连接与权限边界，由服务端核对工作区和会话。查询、列表、等待、写入和按 ID 取回均限定到已绑定范围，拒绝请求体伪造来源、跨工作区访问及越权取消。
- 查询使用强类型参数与参数化 SQL，对分页和集合大小设限，拒绝非法值及重复参数绕过。按协议校验请求键。正文、输入和日志按文本处理，保留代码字面量，禁止拼接 HTML 或直接注入 DOM。

## 差异点

- `cmd/myagent/main.go`、`internal/designmcp/server.go`、`internal/mcpbridge/server.go`：提取连接与按需启动 daemon 的逻辑，增加 myagent mcp dispatch。Design 和 Dispatch 分开注册工具，stdout 仅传协议数据，绑定启动工作区。
- `internal/dispatchmcp/server.go`、`tools.go`：把 executor_list、task_submit、task_get、task_list、task_wait、task_cancel、task_message 映射到已完成的服务。沿用 runId、requestId 和工作区规则，支持提交即返回与提交后限时等待，原样传递主 Agent 的提示词及可选约束。
- `internal/dispatchmcp/tools.go`：log_watch、log_unwatch 仅管理独立观察。工具间输入输出名称一致，保留可机器识别的错误和结构化结果。长等待不能阻塞查询或取消，断线后按原请求键恢复，不自动重投。

## 验收标准

- 在仓库根执行 `go build -o "$env:TEMP/MyAgent-T013-S07.exe" ./cmd/myagent`，确认程序可编译。（验证：编译）
- 两个入口互不注册对方工具，保留现有 Design 调用方式。缺失字段、未知执行器和跨工作区访问返回可识别错误。（验证：静态核对）
- 由项目根启动 stdio 服务并列出工具，提交只读任务，断开再连接，用相同请求键取回同一运行。（验证：实跑）
- 通过 log_watch 打开已有文件，再调用 log_unwatch，核对只释放该观察。（验证：实跑）
