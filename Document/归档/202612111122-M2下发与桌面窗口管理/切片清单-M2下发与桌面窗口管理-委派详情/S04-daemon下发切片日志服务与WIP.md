# S04 daemon下发切片日志服务与WIP（委派）

- **参照样例**：后台服务装配与RPC处理函数注册，首例见 T001/S04@M0工程骨架与TUI外壳（commit T001/S04），会话服务装配参照 T002/S06（commit T002/S06），要求对齐该样例的生命周期与总线转发风格。

## 差异点

设计稿位置：`Document/架构设计/MyAgent架构设计.md` 第五章 5.2 节、第七章 7.2~7.3 节。契约定义见 `internal/api/api.go`，存储层见 `internal/store/dispatch.go`，日志跟随引擎见 `internal/logwatch/`。

- `internal/daemon/session.go`：为 `dispatchService` 暴露包内协作方法（不破坏现有 RPC 行为）：
  - 允许以指定 `workspacePath`/`tier`/`title`/`taskID` 创建 `executor` 模式会话并启动 `self` 执行器运行，返回 `sessionID` 与完成通道/错误结果。
  - 在 `sessionRun` 生命周期内支持注册事件回调（每追加一条会话事件或流式增量时回调，用于重置下发空闲超时计时器与同步推送给 `logwatch`）以及按 `sessionID` 触发取消与读取最终结果文本。
- `internal/daemon/dispatch.go`：实现 `dispatchService`（实现 `Service` 接口与 `StatusSource` 接口）：
  - 注册 RPC：`dispatch.submit`、`dispatch.cancel`、`dispatch.list`、`dispatch.get`。
  - `dispatch.submit`：校验档位在配置 `tiers` 中存在、项目目录存在、prompt 文件存在且非空；未传 `Title` 时从 `<project>/Document/开发文档/切片清单-*.md` 提取对应 `listID`/`sliceID` 的描述并压成单行 ≤24 字；拼接任务身份 `taskKey = <项目名>/<listID>/<sliceID>`；在 prompt 末尾追加结构化输出契约 schema 原文（复用 `executor.DescribeSchema()`）；在 `dispatches` 表写入 `running` 记录并发布 `dispatch.updated` 与刷新状态栏 WIP。
  - 后台运行下发会话：立即通过 `logwatchService` 为该 `runID` 自动创建并绑定日志流（实时写入 `<scratchpad>/<slice>.log` 并推送 `logwatch.line`）；监听会话事件重置空闲超时计时器（默认 `api.DefaultDispatchTimeoutSec = 900` 秒，不设总时长上限）；空闲超时或收到 `dispatch.cancel` 时取消对应会话。
  - 结束后校验结果：调用 `executor.ExtractAndValidate`（超长原文照收），合格则写入 `<scratchpad>/<slice>-result.json`（退出码 0，`status` 取执行器自报 `done`/`partial`/`blocked`）；结果缺失或不合格则退出码 3；执行器异常或空闲超时/取消则退出码 2。更新 `dispatches` 表、发布 `dispatch.updated`、`dispatch.finished`（携带退出码、结果字段、错误详情）并更新状态栏 WIP。
  - `StatusSource` 实现：填充 `api.StatusSnapshotResult.WIP`（同时支持 `status.snapshot` 返回全局/工作目录运行中任务数，运行数变化时触发 `statusService.NotifyChanged()`）。
- `internal/daemon/slices.go`：实现 `sliceService`：
  - 注册 RPC：`slices.list`。扫描 `<workspace>/Document/开发文档/切片清单-*.md`，解析清单编号（`**切片清单编号：** Txxx`）和 Markdown 切片流水表（编号/执行序/切片描述/目录技术栈/文件范围/Agent/粒度/任务类别/模型/执行坐标/同类别参照/状态/备注）及「委派详情索引」表，将每条切片的 `taskKey` 关联叠加 `dispatches` 表中该任务的最新运行记录。
  - 维护已查询工作目录的轻量级文件轮询监听（检测 `Document/开发文档/` 下 `切片清单-*.md` 的修改时间/增删变化），变化时通过事件总线发布 `slices.changed`。
- `internal/daemon/logwatch.go`：实现 `logwatchService`：
  - 注册 RPC：`logwatch.open`、`logwatch.close`、`logwatch.list`、`logwatch.tail`。
  - 管理 `internal/logwatch.Follower` 实例表，支持按路径打开任意日志文件（文件尚不存在时进入 `waiting` 状态）、指定或自动识别格式、实时将新增 `Line` 与状态变化经事件总线推送 `logwatch.line` / `logwatch.status`；提供包内方法供 `dispatchService` 自动登记与直推。
  - 服务 `Stop` 时关闭全部 `Follower` 防止协程泄漏。
- `internal/daemon/daemon.go`：在 `Daemon.Run()` 中装配 `logwatchService`、`dispatchService`、`sliceService`，将 `dispatchService` 注册到 `statusService.RegisterSource(...)`，确保启停顺序合理（停止时先停 `dispatchService` 再停 `sessionService` 与 `logwatchService`）。

## 验收标准

- `go build ./...` 编译通过（验证：编译）
- `dispatch.submit`/`cancel`/`list`/`get`、`slices.list`、`logwatch.open`/`close`/`list`/`tail` 均在 `daemon` 中完成注册与服务装配（验证：静态核对）
- `dispatchService` 实现 900s 空闲超时（无总时长上限）、退出码 0/2/3 判定、`<slice>.log` 与 `<slice>-result.json` 落盘及 `StatusSource` WIP 更新（验证：静态核对）
