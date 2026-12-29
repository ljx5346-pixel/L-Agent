package daemon

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/migrate"
	"github.com/ljx5346-pixel/L-Agent/internal/paths"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

const (
	// migrateCLIDialTimeout 是连接命名管道并完成握手的等待上限；
	// 服务未运行时管道不会出现，短超时可避免命令行长时间无响应。
	migrateCLIDialTimeout = 2 * time.Second
	// migrateCLIRPCTimeout 是单次迁移调用的等待上限：导入历史账本可能需要数分钟。
	migrateCLIRPCTimeout = 10 * time.Minute
)

const migrateCLIUsage = `用法：myagent migrate [--preview] [--source <DSH 数据根目录>] [--contacts <通讯录文件>]
  --task-lists <项目目录>  仅补录本项目历史任务清单
  （无参数）  执行只读幂等迁移并打印中文摘要
  --preview   只读取并列出迁移来源与预计条目数，不写库
  --source    DSH 数据根目录，缺省 ~/.dsh（仅服务未运行时的离线路径生效）
  --contacts  DSH 微信通讯录文件，缺省 ~/skills/chatbot-contacts/contacts.json`

// RunMigrateCLI 处理 migrate 子命令及其后参数，返回进程退出码。
// 优先经命名管道交给 daemon 执行；daemon 未运行时直接本地打开 state.db 与凭据仓库执行。
func RunMigrateCLI(args []string) int {
	fs := flag.NewFlagSet("migrate", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.Usage = func() { fmt.Fprintln(os.Stderr, migrateCLIUsage) }
	lists := fs.String("task-lists", "", "补录本项目历史任务清单")
	preview := fs.Bool("preview", false, "只预览迁移来源与预计条目数，不写库")
	sourceDir := fs.String("source", "", "DSH 数据根目录，缺省 ~/.dsh")
	contactsFile := fs.String("contacts", "", "DSH 微信通讯录文件，缺省 ~/skills/chatbot-contacts/contacts.json")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return migrateExitDone
		}
		return migrateExitInvalid
	}

	if *lists != "" {
		if *preview || *sourceDir != "" || *contactsFile != "" || fs.NArg() != 0 {
			return migrateExitInvalid
		}
		project, err := normalizeWorkspace(*lists)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		db, err := store.Open(paths.StateDB())
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		defer db.Close()
		n, err := importTaskLists(context.Background(), db, project)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Printf("新增或补齐 %d 条任务档案\n", n)
		return 0
	}
	opts := migrate.Options{
		SourceDir:    strings.TrimSpace(*sourceDir),
		ContactsFile: strings.TrimSpace(*contactsFile),
	}

	client, err := dialMigrateCLI()
	if err != nil {
		// 服务未运行时退回离线路径：只读打开 state.db 并直接写库。
		return runMigrateOffline(opts, *preview)
	}
	defer func() { _ = client.Close() }()
	return runMigrateRPC(client, *preview)
}

// migrate 子命令退出码：0 成功，1 参数或环境错误；与 dispatch 子命令口径一致。
const (
	migrateExitDone    = 0
	migrateExitInvalid = 1
)

// dialMigrateCLI 以 CLI 身份连接服务；服务未运行时返回错误。
func dialMigrateCLI() (*rpc.Client, error) {
	ctx, cancel := context.WithTimeout(context.Background(), migrateCLIDialTimeout)
	defer cancel()
	return rpc.Dial(ctx, "", api.ClientCLI, 0)
}

// runMigrateRPC 经 daemon 执行迁移或预览并打印中文摘要。
func runMigrateRPC(c *rpc.Client, preview bool) int {
	ctx, cancel := context.WithTimeout(context.Background(), migrateCLIRPCTimeout)
	defer cancel()

	if preview {
		res, err := rpc.Call(ctx, c, api.MigratePreview, api.Empty{})
		if err != nil {
			return migrateCLIErrorf("预览迁移失败：%v", err)
		}
		printMigratePreview(res)
		return migrateExitDone
	}

	res, err := rpc.Call(ctx, c, api.MigrateRun, api.MigrateRunParams{DryRun: false})
	if err != nil {
		return migrateCLIErrorf("执行迁移失败：%v", err)
	}
	printMigrateRun(res)
	return migrateExitDone
}

// runMigrateOffline 在 daemon 未运行时直接执行迁移：只读来源文件，写入本机 state.db。
func runMigrateOffline(opts migrate.Options, preview bool) int {
	if preview {
		res, err := migrate.Preview(context.Background(), opts)
		if err != nil {
			return migrateCLIErrorf("预览迁移失败：%v", err)
		}
		printMigratePreview(toMigratePreview(res))
		return migrateExitDone
	}

	if err := paths.Ensure(); err != nil {
		return migrateCLIErrorf("初始化数据目录失败：%v", err)
	}
	db, err := store.Open(paths.StateDB())
	if err != nil {
		return migrateCLIErrorf("打开 state.db 失败：%v", err)
	}
	defer func() { _ = db.Close() }()

	creds := store.NewCredentialStore(paths.Home())
	res, err := migrate.RunWithDB(context.Background(), db, creds, opts)
	if err != nil {
		return migrateCLIErrorf("执行迁移失败：%v", err)
	}
	printMigrateRun(toMigrateRun(res))
	return migrateExitDone
}

// printMigratePreview 打印迁移来源预览。
func printMigratePreview(res api.MigratePreviewResult) {
	fmt.Println("迁移预览（只读，不写库）：")
	printMigrateSources(res.Sources)
	fmt.Printf("  渠道启停 %d 项｜账号 %d 个｜账本 %d 天｜自动化 %d 条｜通讯录 %d 条\n",
		res.Providers, res.Accounts, res.LedgerDays, res.Automations, res.Contacts)
}

// printMigrateSources 打印逐项来源及其条目数。
func printMigrateSources(sources []api.MigrateSourcePreview) {
	for _, src := range sources {
		state := "缺失"
		if src.Exists {
			state = strconv.Itoa(src.Items) + " 条"
		}
		fmt.Printf("  %-12s %s（%s）%s\n", src.Name, src.Path, state, noteSuffix(src.Note))
	}
}

// noteSuffix 把说明拼成行尾的括号注释。
func noteSuffix(note string) string {
	if strings.TrimSpace(note) == "" {
		return ""
	}
	return "｜" + note
}

// printMigrateRun 打印迁移执行摘要与逐条跳过原因。
func printMigrateRun(res api.MigrateRunResult) {
	fmt.Printf("迁移完成（%s）：渠道启停 %d 项｜账号 %d 个｜账本 %d 天｜自动化 %d 条｜通讯录 %d 条\n",
		res.Status, res.Providers, res.Accounts, res.LedgerDays, res.Automations, res.Contacts)
	if len(res.Warnings) == 0 {
		fmt.Println("  未跳过任何内容；DSH 原始文件未被修改。")
		return
	}
	fmt.Printf("  跳过或降级 %d 项：\n", len(res.Warnings))
	for _, w := range res.Warnings {
		fmt.Printf("    - %s\n", w)
	}
	fmt.Println("  DSH 原始文件未被修改。")
}

// migrateCLIErrorf 打印错误并以退出码 1 返回。
func migrateCLIErrorf(format string, a ...any) int {
	fmt.Fprintf(os.Stderr, "myagent migrate: %s\n", fmt.Sprintf(format, a...))
	return migrateExitInvalid
}
