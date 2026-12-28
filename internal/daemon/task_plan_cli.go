package daemon

import (
	"context"
	"database/sql"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/llm"
	"github.com/ljx5346-pixel/L-Agent/internal/paths"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// CLI 复用服务端规划入口，仅装配本地目录与数据库，不启动调度、队列恢复或模型调用。
func runTaskPlanCLI(args []string) int {
	fs := flag.NewFlagSet("dispatch plan", flag.ContinueOnError)
	project := fs.String("project", "", "工作区根目录")
	input := fs.String("input", "-", "含 listId 与 tasks 的 JSON 文件，默认从标准输入读取")
	if fs.Parse(args) != nil || fs.NArg() != 0 {
		return dispatchExitInvalid
	}
	if err := planFromFile(*project, *input); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return dispatchExitInvalid
	}
	return dispatchExitDone
}

func planFromFile(project, input string) error {
	var in io.Reader = os.Stdin
	if input != "-" {
		f, err := os.Open(input)
		if err != nil {
			return err
		}
		defer f.Close()
		in = f
	}
	var p api.TaskPlanParams
	dec := json.NewDecoder(in)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return err
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return fmt.Errorf("输入须为单个任务规划对象")
	}
	p.WorkspacePath = project
	if _, err := normalizeWorkspace(project); err != nil {
		return err
	}
	cfg, err := store.LoadConfig(paths.ConfigFile())
	if err != nil {
		return err
	}
	db, err := store.Open(paths.StateDB())
	if err != nil {
		return err
	}
	defer db.Close()
	conn, err := sql.Open("sqlite", "file:"+filepath.ToSlash(paths.StateDB())+"?mode=rw&_pragma=busy_timeout(5000)&_txlock=immediate")
	if err != nil {
		return err
	}
	defer conn.Close()
	conf := cfg.Get()
	d := &deps{db: db, cfg: cfg, executors: store.NewExecutorRepo(db)}
	sessions := &sessionService{d: d, router: llm.NewRouter(toLLMEndpoints(conf.LLM.Endpoints), toLLMTiers(conf.Tiers))}
	svc := dispatchService{d: d, sessions: sessions, selectionDB: conn}
	out, err := svc.planTasks(context.Background(), p)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(out)
}
