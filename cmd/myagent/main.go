// Command myagent 是 MyAgent 的唯一入口，按第一个参数分派 daemon、dispatch、migrate、version 与桌面客户端。
package main

// Windows 资源管理器从 PE 资源读取图标，替换 app.ico 后需重新生成并提交对应架构的资源文件。
//go:generate go run github.com/akavel/rsrc@v0.10.2 -arch amd64 -ico ../../internal/desktop/app.ico -o icon_windows_amd64.syso

import (
	"flag"
	"fmt"
	"os"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/buildinfo"
	"github.com/ljx5346-pixel/L-Agent/internal/daemon"
	"github.com/ljx5346-pixel/L-Agent/internal/designmcp"
	"github.com/ljx5346-pixel/L-Agent/internal/desktop"
	"github.com/ljx5346-pixel/L-Agent/internal/dispatchmcp"
	"github.com/ljx5346-pixel/L-Agent/internal/mcpbridge"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

// run 按首个参数分派。以 -H=windowsgui 编译后进程不拥有控制台，
// 故仅在需要向终端输出文字的分支（CLI 子命令、参数解析失败打印帮助）接回父控制台。
func run(args []string) int {
	if len(args) > 0 {
		switch args[0] {
		case "workspace":
			attachParentConsole()
			return daemon.RunWorkspaceCLI(args[1:])
		case "mcp":
			if len(args) != 1 {
				fmt.Fprintln(os.Stderr, "用法：L mcp（设计与任务工具已合并，请通过项目初始化更新旧配置）")
				return 2
			}
			if err := mcpbridge.RunStdio(api.MCPName, designmcp.RegisterTools, dispatchmcp.RegisterTools); err != nil {
				fmt.Fprintln(os.Stderr, "L mcp:", err)
				return 1
			}
			return 0
		case "daemon":
			attachParentConsole()
			return daemon.RunCLI(args[1:])
		case "dispatch":
			attachParentConsole()
			return daemon.RunDispatchCLI(args[1:])
		case "im":
			attachParentConsole()
			return daemon.RunIMCLI(args[1:])
		case "migrate":
			attachParentConsole()
			return daemon.RunMigrateCLI(args[1:])
		case "version":
			attachParentConsole()
			fmt.Printf("myagent %s\ncommit: %s\nbuilt: %s\n", buildinfo.Version, buildinfo.Commit, buildinfo.BuildTime)
			return 0
		}
	}

	fs := flag.NewFlagSet("myagent", flag.ContinueOnError)
	gallery := fs.Bool("gallery", false, "启动后直接打开组件样例页")
	devURL := fs.String("dev-url", "", "前端开发服务器地址（如 http://127.0.0.1:5173），留空则加载内嵌构建产物")
	if err := fs.Parse(args); err != nil {
		// flag 已把解析错误与用法写入 stderr，此处先接回父终端，保证错误信息可见。
		attachParentConsole()
		return 2
	}
	err := desktop.Run(desktop.Options{
		InitialPath: fs.Arg(0),
		Gallery:     *gallery,
		DevURL:      *devURL,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "myagent: %v\n", err)
		return 1
	}
	return 0
}
