# S01 Go WebView2宿主与本地桥接（委派）

- **参照样例**：净新类别（桌面宿主与本地协议桥接，本轮首例），要求对齐仓库既有 Go 风格与 `internal/tui/app/conn.go` 中的连接/自动拉起 `daemon`/断线每 2 秒重连逻辑。

## 差异点

设计稿位置：`Document/架构设计/桌面端技术方案.md` 第 2 节、第 3 节。

- `go.mod`、`go.sum`：引入纯 Go 零 CGO 的 `github.com/jchv/go-webview2`（如对 API 存疑请用 context7 查文档或查源码，确保在无 gcc 的 Windows 环境下 `go build` 直接通过）。
- 新建 `internal/desktop/` 包（只允许依赖 `internal/api`、`internal/rpc`、`internal/paths`、`internal/logx`、`golang.org/x/sys/windows` 与 `go-webview2`，严禁 import `store`/`daemon`/`bus`/`core`/`llm`/`tui`）：
  - `embed.go` + `dist/index.html`：使用 `//go:embed all:dist` 嵌入前端静态资源；先放一个极简占位 `dist/index.html`（后续由 S04 构建同步替换）确保独立可编译。
  - `bridge.go`：启动只监听 `127.0.0.1:0` 的 `net/http` 服务，每次进程生成 32 字节随机 hex `token`：
    - `GET /api/bootstrap`：返回 `{initialPath, gallery, connected, token}`（允许同源或 dev-url CORS 访问）
    - `POST /api/rpc`：校验 `X-MyAgent-Token`，接收 `{"method": string, "params": json.RawMessage}`，通过 `rpc.Client` 通用调用（如 `rpc.Client` 尚无裸 method 透传方法，可查看 `internal/rpc/client.go` 复用其现有公开 API 或在 `bridge.go` 按 `api` 方法表路由，不修改 `internal/rpc`），返回 `{"result": ...}` 或 `{"error": {"code": int, "message": string}}`
    - `GET /api/events?token=...`：SSE（`text/event-stream`）长连接，转发 `rpc.Client.Events()` 收到的全部事件，并在连接断开/重连成功时推送 `bridge.disconnected` / `bridge.reconnected` 事件
    - `POST /api/window/title`：校验 token 后调用窗口 `SetTitle` 更新原生标题
    - `/` 与其他路径：静态托管 `dist`（SPA 回退 `index.html`）
  - `conn.go`：参照 `internal/tui/app/conn.go` 实现命名管道连接、未运行时自动 `myagent daemon start`、`system.hello` 握手、订阅全部 M0+M1 事件主题（`config.changed`、`workspace.changed`、`status.changed`、`daemon.stopping`、`session.created`、`session.updated`、`session.stream`、`session.event`、`session.approval`、`session.question`），以及断线每 2 秒自动重连与重订阅。
  - `console_windows.go`：通过 Win32 `GetConsoleProcessList` 判断当前进程是否独占控制台（双击启动产生黑框），若是则调用 `FreeConsole()` 隐藏黑框。
  - `run.go`：暴露 `Options{InitialPath string, Gallery bool, DevURL string}` 与 `Run(opts Options) error`：启动 bridge、打开 1280×820（最小尺寸 960×640）原生 WebView2 窗口，加载本地 bridge URL（若指定 `DevURL` 则加载 `DevURL` 并把 bridge 基址与 token 通过 query 参数传给前端，方便前端开发联调），窗口关闭时优雅退出。
- 不编写单元测试文件。

## 验收标准

- 执行 `go build ./internal/desktop/...` 与 `go vet ./internal/desktop/...` 均无报错（验证：编译）
- `internal/desktop` 严禁依赖 `store`/`daemon`/`bus`/`core`/`llm`/`tui`；零 CGO 可编译；5 个桥接端点、token 校验、自动拉起 daemon、断线重连与 `FreeConsole` 全部落地（验证：静态核对）
