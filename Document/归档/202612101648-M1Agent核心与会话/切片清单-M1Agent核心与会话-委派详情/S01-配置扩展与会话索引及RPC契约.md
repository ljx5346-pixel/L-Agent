# S01 配置扩展与会话索引及RPC契约（委派）

- **参照样例**：配置文件与嵌入式库持久化层，首例见 T001/S02@M0工程骨架与TUI外壳（commit T001/S02），要求对齐该样例的实现风格/质量水准——保持 `yaml.Node` 保留注释与未知字段、哨兵错误风格、`embed` 迁移与 `api.Method[P, R]` 泛型契约。

## 差异点

设计稿位置：`Document/架构设计/M1技术方案.md` 第 4.4 节、第 10 节。

- `internal/store/config.go`：在 `Config` 结构与默认配置模板中扩展 `llm`、`tiers`、`approval`、`context`、`mcp` 字段（默认值按方案第 10.1 节，含预置 5 档位及 `context7` / `chrome-devtools` 两个 MCP 服务器）；`validate()` 校验新增字段合法性；`applyToNode` 仅更新已识别标量或保留原节点不破坏用户注释与自定义段。
- `internal/store/migrations/0002_sessions.sql`：新建迁移脚本，按方案表 4-2 创建 `sessions` 表与 `idx_sessions_workspace` 索引。
- `internal/store/session.go`、`internal/store/db.go`：新增 `Session` 结构体与 `SessionRepo` 接口及 SQLite 实现（`ListByWorkspace`、`Get`、`Create`、`UpdateStatus`、`UpdateStats`、`UpdateTier`、`Delete`），在 `DB` 中暴露 `Sessions()`，路径沿用 `NormalizePath`；不存在记录时返回哨兵错误 `ErrNotFound`（补充至 `internal/store/errors.go`）。
- `internal/api/api.go`、`internal/rpc/errors.go`：保持 `ProtocolVersion = 1`；按方案第 10.2 节新增 4 个错误码（`-32020`~`-32023`）及 `rpc/errors.go` 构造函数、表 10-1 全部 12 个 `Method` 描述符与对应参数/结果结构体、表 10-2 全部事件主题常量与事件负载结构体。
- 不编写单元测试文件。

## 验收标准

- 执行 `.\build.ps1 build` 编译生成 `dist/myagent.exe` 无报错（验证：编译）
- `internal/store/migrations/0002_sessions.sql` 建表字段与索引、`internal/store/config.go` 默认预填 5 档位与 `context7`/`chrome-devtools`、`internal/api/api.go` 新增 12 个方法与 4 个错误码均与 `Document/架构设计/M1技术方案.md` 第 4.4 节与第 10 节一致（验证：静态核对）
