# S04 入口切换、构建集成与清理旧TUI（委派）

- **参照样例**：后台服务装配与RPC处理函数注册，首例见 T001/S04@M0工程骨架与TUI外壳（commit T001/S04），要求保持 `cmd/myagent/main.go` 简洁子命令分派与 `build.ps1` 干净构建流程。

## 差异点

设计稿位置：`Document/架构设计/桌面端技术方案.md` 第 5 节。

- `cmd/myagent/main.go`：将默认入口（`myagent [路径]` 与 `myagent --gallery`）由 `app.Run` 切换为 `desktop.Run(desktop.Options{InitialPath, Gallery, DevURL})`，新增可选 `--dev-url` 标志供前端开发联调；不再 import `internal/tui/*`。
- 删除 `internal/tui/` 整个目录，并执行 `go mod tidy` 清除 `go.mod` 与 `go.sum` 中的 `charm.land/bubbletea/v2`、`charm.land/bubbles/v2`、`charm.land/lipgloss/v2` 及其仅被 TUI 使用的间接依赖。
- `build.ps1`：`Invoke-Build` 中在 `go build` 之前增加前端构建与同步步骤：
  1. 若 `web/node_modules` 不存在，执行 `pnpm --dir web install`；
  2. 执行 `pnpm --dir web build`；
  3. 清空 `internal/desktop/dist` 中除 `.gitkeep` 外的旧文件，将 `web/dist/*` 复制到 `internal/desktop/dist/`；
  4. 执行原有 `go build -trimpath -ldflags $ldflags -o dist/myagent.exe ./cmd/myagent`。
- `.gitignore`（如需）：确认 `internal/desktop/dist/*` 不把海量打包产物误入版本库（保留 `internal/desktop/dist/index.html` 占位或让 `.gitignore` 忽略 `internal/desktop/dist/assets/` 仅留极简占位 `index.html` 以便裸 `go build` 也能通过）。
- 不编写单元测试文件。

## 验收标准

- 执行 `pwsh -NoProfile -File .\build.ps1 build` 自动完成前端构建、同步产物并编译出单文件 `dist/myagent.exe`，且 `go vet ./...` 退出码为 0（验证：编译）
- `internal/tui/` 已完全删除，`go.mod` 不再包含 `bubbletea`/`bubbles`/`lipgloss`，`cmd/myagent/main.go` 已切到 `desktop.Run`（验证：静态核对）
