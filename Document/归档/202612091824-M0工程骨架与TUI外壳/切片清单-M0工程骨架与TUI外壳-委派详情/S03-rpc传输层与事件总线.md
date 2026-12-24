# S03 rpc传输层与事件总线（委派）

- **参照样例**：本类别项目级首例，无参照样例。

## 差异点

设计稿位置：`Document/架构设计/M0技术方案.md` 第五章，2.3 节「rpc」「bus」接口。契约类型在 `internal/api/`（S01 已建，只读不改）。

- `internal/bus/`：`Bus` 接口与内存实现；Publish 把 data 序列化为 `json.RawMessage` 后生成 `api.Event`，Seq 全局单调递增；每订阅者缓冲 256，满时关闭该订阅通道并标记溢出，供 rpc 层发送 `events.overflow`。
- `internal/rpc/frame.go`：NDJSON 分帧读写，单条上限 16 MiB，超限断开连接。
- `internal/rpc/server.go`：`Router`、泛型 `Register`、`Server.Serve`；按表 5-1 用 go-winio 监听管道，SDDL 按表 5-1；每连接一个读协程、请求并发处理、写入加锁串行；首个请求不是 `system.hello` 时返回 -32000 并断开；`system.hello` 由 rpc 层内置处理协议版本校验（不一致返回 -32001），通过后调用 Router 中注册的 hello 处理函数生成结果；`events.subscribe` 由 rpc 层内置实现，订阅 Bus 并以方法名 `event` 的通知推送，溢出时推送 `events.overflow` 通知；`Conn` 提供 ID、ClientInfo、Notify。处理函数返回的错误若实现了带错误码的接口则按其码回写，否则回写 -32603。
- `internal/rpc/client.go`：`Dial`、泛型 `Call`、`Events()`、`Close`；请求 id 自增，响应按 id 分发；连接断开时让全部挂起调用返回错误并关闭 Events 通道。Dial 成功后自动完成 `system.hello` 握手（client 类型与 pid 由参数传入）。
- `internal/rpc/errors.go`：带错误码的错误类型与构造函数，码值引用 `internal/api` 常量。
- 不改 go.mod/go.sum；不依赖 `internal/store`、`internal/daemon`。

## 验收标准

- `go build ./...` 与 `go vet ./internal/rpc/... ./internal/bus/...` 通过（验证：编译）
- 写一个放在 scratchpad 目录、不入库的临时 main：设置临时 MYAGENT_HOME，起 Server 注册一个回显方法，客户端握手、调用、订阅并收到一次 Publish 的事件；跑通后删除（验证：实跑）
- 管道 SDDL、16 MiB 上限、未握手拒绝与表 5-1、5-2 一致（验证：静态核对）
