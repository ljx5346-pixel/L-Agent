# S02 终端载体与CLI工具分层（委派）

- **参照样例**：后台服务装配与RPC处理函数注册，首例见 T001/S04@M0工程骨架与TUI外壳（commit T001/S04），要求对齐该样例的实现风格/质量水准

## 差异点

- 核心原则：终端（Shell，如 `pwsh` / `cmd`）是载体，`claude` / `agy` / `codex` 是在终端载体里运行的 CLI 程序，二者是载体与程序的包含关系而非平级关系。
- `internal/store/config.go`：
  - 新增常量 `TerminalPresetKindShell = "shell"` 与 `TerminalPresetKindTool = "tool"`。
  - `TerminalPresetConfig` 增加 `Kind string`（`yaml:"kind,omitempty"`）；缺省配置（`defaultConfigText` 与 `defaultConfig()`）中：`pwsh` 标记为 `kind: shell`，新增可选 `cmd`（名称 `CMD`，命令 `cmd.exe`，`kind: shell`）；`claude`、`agy`、`codex` 均标记为 `kind: tool`。
  - 兼容旧 `config.yaml`：加载/归一化时若某条 preset 的 `Kind` 为空，按 `Command` 是否为常见 shell（`pwsh`、`powershell`、`cmd`、`cmd.exe`、`bash`、`wsl`、`wsl.exe`，不区分大小写与 `.exe` 后缀）自动推导为 `shell`，其余归为 `tool`；`validate()` 校验非空 `Kind` 只允许 `shell` 或 `tool`；`applyToDoc` 同步持久化 `kind` 字段。
- `internal/api/api.go`：
  - `TerminalPreset` 增加 `Kind string`（`json:"kind"`）。
  - `TerminalCreateParams` 增加 `InitialCommand string`（`json:"initialCommand,omitempty"`），表示在 Shell 终端启动后向其 stdin 自动写入并回车执行的初始命令。
- `internal/daemon/terminal.go`：
  - `presets()` 把 `preset.Kind` 填入 `api.TerminalPreset.Kind`。
  - `createOptions()` 与 `create()` 改造：
    - 当 `PresetID` 命中 `kind == "tool"` 的预设时，不再把工具直接作为 ConPTY 顶层进程启动，而是以配置中的 `DefaultShell` + `DefaultArgs` 启动 Shell 载体（若 `Title` 为空取预设 `Name`，保留预设 `Env`），并把该工具的命令行（`preset.Command` + `preset.Args` 经适当引号拼接）生成为 `initialCommand`；若请求还传了 `p.InitialCommand` 则优先使用 `p.InitialCommand`。
    - 当请求不传 `PresetID` 但传了 `InitialCommand` 时，同样以 `Command/Args`（空则回退 `DefaultShell/DefaultArgs`）启动 Shell 载体。
    - `mgr.Create(opts)` 成功后，若 `initialCommand` 非空，在后台 goroutine 短暂等待 Shell 就绪（例如 350ms）后调用 `mgr.Write(info.ID, []byte(initialCommand+"\r"))` 注入命令并回车执行（写入失败仅打 warn 日志，不影响创建返回）。这样工具继承完整 Shell 环境，退出后自动留在 Shell 提示符。

## 验收标准

- 执行 `go build ./...` 退出码 0（验证：编译）
- 确认 `internal/store/config.go` 对旧配置无 `kind` 字段可自动推导且不报校验错误（验证：静态核对）
- 确认 `internal/daemon/terminal.go` 对 `kind == "tool"` 预设和 `initialCommand` 参数均以 Shell 载体启动并自动写入命令（验证：静态核对）
- 严禁运行 `go test` 或任何自动化测试脚本（用户明确禁令）
