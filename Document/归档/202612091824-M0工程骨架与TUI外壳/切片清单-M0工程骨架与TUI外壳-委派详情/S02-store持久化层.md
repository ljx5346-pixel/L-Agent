# S02 store持久化层（委派）

- **参照样例**：本类别项目级首例，无参照样例。

## 差异点

设计稿位置：`Document/架构设计/M0技术方案.md` 第四章，2.3 节「store」接口，2.5 节状态归属。

- `internal/store/config.go`：`ConfigFile`（Load、Get、Update），按 4.2 节结构定义 `Config`；以 yaml.v3 Node 读写，写回保留注释与未识别字段；文件不存在时写入 4.2 节带注释的默认内容；Update 先写临时文件再改名；`ui.skin` 只接受 `night`/`paper`，`log.level` 只接受 debug/info/warn/error，非法值返回带类型的错误供 RPC 层映射到 -32011。
- `internal/store/db.go`：`Open(path)` 打开 modernc.org/sqlite，设置 WAL 与 busy_timeout=5000，执行迁移；`Close`。
- `internal/store/migrations/0001_init.sql`：按表 4-1、表 4-2 建 `workspaces`、`layouts`；迁移以 embed 嵌入，版本记在 `PRAGMA user_version`，按文件编号顺序执行未应用的脚本，单脚本在事务内执行。
- `internal/store/workspace.go`：`WorkspaceRepo` 按 2.3 节签名实现；`NormalizePath` 按 4.3 节最后一段实现并导出（daemon 与 TUI 不再自写归一化）；`Touch` 校验路径存在且为目录，不满足时返回带类型的错误供映射到 -32010；`List` 按 `last_opened_at` 倒序。
- `internal/store/layout.go`：`LayoutRepo` 按 2.3 节签名实现，Save 为 upsert。
- 依赖只用 go.mod 中已有的包，不改 go.mod/go.sum；不依赖 `internal/api`、`internal/rpc`、`internal/bus`。

## 验收标准

- `go build ./...` 与 `go vet ./internal/store/...` 通过（验证：编译）
- 迁移 SQL 字段与表 4-1、表 4-2 一致；Update 采用临时文件改名（验证：静态核对）
