# S01 M2存储、RPC契约与超长照收（委派）

- **参照样例**：配置文件与嵌入式库持久化层，首例见 T001/S02@M0工程骨架与TUI外壳（commit T001/S02），会话索引参照 T002/S01（commit T002/S01），要求对齐该样例的实现风格与质量水准。

## 差异点

设计稿位置：`Document/架构设计/MyAgent架构设计.md` 第五章、第七章 7.3 节。

- `internal/store/migrations/0003_dispatches.sql`：新建迁移脚本，创建 `dispatches` 表用于持久化下发运行记录，字段覆盖：`run_id`（主键 TEXT）、`task_key`（TEXT，`项目名/清单编号/切片编号`）、`workspace_path`（TEXT `COLLATE NOCASE`）、`list_id`（TEXT）、`slice_id`（TEXT）、`title`（TEXT）、`tier`（TEXT）、`session_id`（TEXT）、`log_path`（TEXT）、`result_path`（TEXT）、`status`（TEXT：`running`/`done`/`failed`/`timeout`/`cancelled`）、`exit_code`（INTEGER，默认 -1）、`files_changed`（INTEGER，默认 0）、`result_status`（TEXT：`done`/`partial`/`blocked` 或空）、`error_message`（TEXT）、`started_at`（INTEGER Unix 毫秒）、`finished_at`（INTEGER Unix 毫秒）、`elapsed_sec`（REAL）；建立索引 `idx_dispatches_workspace(workspace_path, started_at DESC)` 与 `idx_dispatches_task(task_key, started_at DESC)`。
- `internal/store/dispatch.go` 与 `internal/store/db.go`：仿照 `internal/store/session.go` 实现 `Dispatch` 结构、`DispatchRepo` 接口与 `NewDispatchRepo(db *DB)`（方法：`Create`、`Get`、`ListByWorkspace`、`LatestByTaskKey`、`ListRunningByWorkspace`、`CountRunningByWorkspace`、`Finish`），并在 `DB` 上挂 `Dispatches() DispatchRepo`；路径使用 `normalizePath` 归一化。
- `internal/api/api.go`：保持 `ProtocolVersion = 1`，新增 M2 错误码（`-32030` `ErrDispatchNotFound`、`-32031` `ErrLogWatchNotFound`）、事件主题与 RPC 方法描述符及参数/结果结构体：
  - 下发：`dispatch.submit`、`dispatch.cancel`、`dispatch.list`、`dispatch.get`；事件 `dispatch.updated`、`dispatch.finished`。`DispatchSubmitParams` 含 `Tier`、`ListID`、`SliceID`、`Project`、`Scratchpad`、`PromptFile`、`Title`、`TimeoutSec`（默认 900）；`DispatchRecord` 含前述 `dispatches` 全部字段与结果 JSON 摘要字段（`ResultJSON` 或关键字段），`DispatchFinishedEvent` 含 `RunID`、`ExitCode`、`Status`（`done`/`partial`/`blocked`）、`FilesChanged`、`LogPath`、`ResultPath`、`ElapsedSec`、`Error`、`StderrDetail`。
  - 切片清单：`slices.list`（入参 `WorkspacePath`，返回清单列表含清单编号、文件名、切片条目数组，每条含 `ID`/`Order`/`Description`/`DirStack`/`FileScope`/`Agent`/`Granularity`/`Category`/`Model`/`Coord`/`Status`/`Remark`/`DetailPath` 及叠加的 `LatestRun *DispatchRecord`）；事件 `slices.changed`（`WorkspacePath`）。
  - 日志观测：`logwatch.open`（`Path`、`Format` 可选自动识别、`Title`、`WorkspacePath`、`RunID` 可选，返回 `LogStreamMeta`）、`logwatch.close`（`StreamID`）、`logwatch.list`（`WorkspacePath` 可选）、`logwatch.tail`（`StreamID`、`AfterSeq`、`Limit`，返回 `LogLine` 列表）；事件 `logwatch.line`（`StreamID`、`Line`）、`logwatch.status`（`StreamID`、`Status`：`waiting`/`following`/`closed`/`error`、`Message`）。`LogLine` 含 `Seq`、`Timestamp`、`Level`（`info`/`warn`/`error`/`debug`/`dim`）、`Kind`（`text`/`tool`/`thinking`/`status`/`error`/`raw`）、`Summary`、`Raw`、`IsError`。
  - 检查 `StatusSnapshotResult` 的现有字段，确认已有或补充 `WIP int` 字段供状态栏展示当前工作目录或全局运行中切片数（不破坏现有字段兼容）。
- `internal/executor/schema.go` 与 `internal/executor/self.go`：按架构设计 5.1 节「超长照收」规则修改校验逻辑：`ExtractAndValidate` 不再对 `criterion`/`evidence`/`cmd`/`notes` 做 `maxLength` 失败拦截（删除或跳过 `checkMaxLength` 报错），超长字符串原文保留、不截断、不判失败；必填字段、类型、枚举、未知字段（`additionalProperties: false`）仍严格校验。`SystemPromptSuffix` 仍保留对模型字数上限的约束提示。若已有单测断言超长报错，同步调整为断言超长照收。

## 验收标准

- `go build ./...` 编译通过（验证：编译）
- `internal/store/migrations/0003_dispatches.sql`、`internal/store/dispatch.go`、`internal/api/api.go` 契约完整且无循环依赖（验证：静态核对）
- `internal/executor/schema.go` 对超长 `notes`/`evidence`/`criterion`/`cmd` 原文照收不报错，对缺字段/枚举越界/未知字段仍报错（验证：静态核对）
