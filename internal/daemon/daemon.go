package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/windows"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/bus"
	"github.com/ljx5346-pixel/L-Agent/internal/logx"
	"github.com/ljx5346-pixel/L-Agent/internal/paths"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

const (
	// forceExitTimeout 是从开始关闭到强制退出进程的上限（M0 技术方案第六章）。
	forceExitTimeout = 10 * time.Second
	// stoppingFlushDelay 给 daemon.stopping 事件与 system.shutdown 的响应留出推送时间，
	// 之后才关闭监听与连接；否则连接被先行关闭，订阅者收不到事件。
	stoppingFlushDelay = 100 * time.Millisecond
)

// Service 是服务进程中的一个功能模块。
// 按注册顺序 Start，按逆序 Stop；RegisterRPC 在全部 Start 成功后、监听管道前调用。
type Service interface {
	Name() string
	Start(ctx context.Context) error
	Stop(ctx context.Context) error
	RegisterRPC(r *rpc.Router)
}

// deps 是各服务共享的运行时依赖，装配后只读。
type deps struct {
	logger *slog.Logger
	bus    bus.Bus
	cfg    *store.ConfigFile
	// db 是已迁移的 state.db 句柄，供需要跨仓库事务的服务（如迁移）直接使用。
	db         *store.DB
	workspaces store.WorkspaceRepo
	layouts    store.LayoutRepo
	sessions   store.SessionRepo
	// dispatches 是下发运行记录仓库，供下发服务与切片清单叠加使用。
	dispatches store.DispatchRepo
	// providers 是渠道配置、账号、聚合路由与续期日志仓库，供渠道中心服务使用。
	providers store.ProviderRepo
	// ledger 是 Token 用量账本仓库，供渠道中心服务写入与汇总。
	ledger store.LedgerRepo
	// schedule 是定时任务与投递历史仓库，供定时任务服务使用。
	schedule store.ScheduleRepo
	// executors 是下发器模板与评分仓库，是执行器配置的唯一真相源。
	executors store.ExecutorRepo
	// cliAccounts 是 claude/codex 登录账号快照仓库，供账号切换服务使用。
	cliAccounts store.CLIAccountRepo
	startedAt time.Time
	// shutdown 触发服务关闭，可重复调用，立即返回。
	shutdown func()
}

// Daemon 装配并运行全部服务，一个进程只应存在一个实例。
type Daemon struct {
	stopOnce sync.Once
	stopReq  chan struct{}
}

// NewDaemon 创建尚未启动的服务进程装配器。
func NewDaemon() *Daemon {
	return &Daemon{stopReq: make(chan struct{})}
}

// RequestShutdown 请求关闭服务，可重复调用，立即返回。
func (d *Daemon) RequestShutdown() {
	d.stopOnce.Do(func() { close(d.stopReq) })
}

// Run 以前台方式运行服务直到被要求关闭，返回进程退出码。
func (d *Daemon) Run() int {
	if err := paths.Ensure(); err != nil {
		fmt.Fprintln(os.Stderr, "初始化数据目录失败：", err)
		return 1
	}

	release, err := acquireSingleInstance()
	if errors.Is(err, errAlreadyRunning) {
		fmt.Println("服务已在运行")
		return 1
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "获取单实例互斥量失败：", err)
		return 1
	}
	defer release()

	// 日志级别取自 config.yaml，因此配置先于日志加载；加载失败只能写 stderr。
	cfg, err := store.LoadConfig(paths.ConfigFile())
	if err != nil {
		fmt.Fprintln(os.Stderr, "加载 config.yaml 失败：", err)
		return 1
	}
	logger, logCloser, err := logx.New(logx.Options{
		Dir:    paths.LogsDir(),
		Prefix: "daemon",
		Level:  logx.ParseLevel(cfg.Get().Log.Level),
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "初始化日志失败：", err)
		return 1
	}
	defer logCloser.Close()

	db, err := store.Open(paths.StateDB())
	if err != nil {
		logger.Error("打开 state.db 失败", "err", err)
		fmt.Fprintln(os.Stderr, "打开 state.db 失败：", err)
		return 1
	}
	// 正常关闭路径会显式关闭一次；sql.DB 重复 Close 无副作用，此处兜底早退分支。
	defer db.Close()

	b := bus.New()
	dp := &deps{
		logger:     logger,
		bus:        b,
		cfg:        cfg,
		db:         db,
		workspaces: store.NewWorkspaceRepo(db),
		layouts:    store.NewLayoutRepo(db),
		sessions:   db.Sessions(),
		dispatches: db.Dispatches(),
		providers:  db.Providers(),
		ledger:     db.Ledger(),
		schedule:   db.Schedule(),
		executors:  store.NewExecutorRepo(db),
		cliAccounts: store.NewCLIAccountRepo(db),
		startedAt:  time.Now(),
		shutdown:   func() { go d.RequestShutdown() },
	}
	status := newStatusService(dp)
	logs := newLogwatchService(dp)
	designs := newDesignService(dp)
	sessions := newSessionService(dp, status)
	providers := newProviderService(dp, status)
	endpoints := newEndpointService(dp)
	// 会话服务在 Turn 结束时把用量写入账本，账本归属渠道中心服务。
	sessions.SetLedger(providers)
	endpoints.SetProviders(providers)
	providers.endpoints = endpoints
	endpoints.SetSessions(sessions)
	sessions.SetEndpoints(endpoints)
	sessions.SetDesign(designs)
	schedules := newScheduleService(dp, sessions)
	sessions.SetSchedule(schedules)
	weixinSvc := newWeixinService(dp, status, sessions)
	dispatches := newDispatchService(dp, status, sessions, logs)
	// 主Agent 会话经 dispatch 原生工具下发时复用同一条下发链路，后端在装配阶段注入。
	sessions.SetDispatch(newDispatchBackend(dispatches))
	terminals := newTerminalService(dp)
	windowRegistry := newWindowService(dp)
	// 账号切换服务复用终端服务做占用检查，须在其之后构造。
	cliAccounts := newCLIAccountService(dp, terminals)
	services := []Service{
		newSystemService(dp),
		newWorkspaceService(dp),
		designs,
		newConfigService(dp),
		status,
		// 渠道中心在会话服务之前启动：会话运行依赖其账本与渠道池已就绪。
		providers,
		// 官方端点管理只依赖数据库与 DPAPI 凭据库，排在会话服务之前。
		endpoints,
		// 会话服务依赖状态服务的数据源登记，故排在 status 之后。
		sessions,
		// 下发器管理服务复用会话服务的模型路由器，故排在 sessions 之后；
		// 选型策略、任务档案与验收评价相关 RPC 由该服务一并注册。
		newExecutorService(dp, sessions, newSelectionService(dp, dispatches, windowRegistry)),
		// 账号切换服务依赖下发运行记录与终端服务，排在它们注册之后即可。
		cliAccounts,
		// 定时任务服务依赖会话服务执行投递与恢复，停止时须先停定时任务再停会话。
		schedules,
		// 微信渠道服务依赖会话服务与状态服务，停止时须先停微信轮询再停会话。
		weixinSvc,
		// 下发服务经由日志服务自动登记跟随流，故日志服务排在它之前。
		// 停止按逆序进行：先停 dispatch（取消全部下发会话），再停 slices、logwatch 与 session，
		// 保证下发收尾时日志流仍然可用。
		terminals,
		logs,
		newSliceService(dp),
		dispatches,
		windowRegistry,
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	started := 0
	stopStarted := func() {
		ctx, cancel := context.WithTimeout(context.Background(), forceExitTimeout)
		defer cancel()
		for i := started - 1; i >= 0; i-- {
			if err := services[i].Stop(ctx); err != nil {
				logger.Warn("停止服务失败", "service", services[i].Name(), "err", err)
			}
		}
	}

	startCtx := context.Background()
	for _, s := range services {
		if err := s.Start(startCtx); err != nil {
			logger.Error("启动服务失败", "service", s.Name(), "err", err)
			fmt.Fprintf(os.Stderr, "启动服务 %s 失败：%v\n", s.Name(), err)
			stopStarted()
			return 1
		}
		started++
	}

	router := rpc.NewRouter()
	for _, s := range services {
		s.RegisterRPC(router)
	}

	ln, err := rpc.ListenPipe("")
	if err != nil {
		logger.Error("监听命名管道失败", "pipe", paths.PipeName(), "err", err)
		fmt.Fprintln(os.Stderr, "监听命名管道失败：", err)
		stopStarted()
		return 1
	}

	serveCtx, serveCancel := context.WithCancel(context.Background())
	defer serveCancel()
	server := rpc.NewServer(router, b, logger.With("module", "rpc"))
	rpc.Register(router, api.WindowExitTasks, func(_ context.Context, c *rpc.Conn, _ api.Empty) (api.WindowExitTasksResult, error) {
		// 最后一个桌面断开后服务可能随空闲退出，需提示其他工作区仍在执行的任务。
		if !server.HasOtherClient(c) {
			return dispatches.exitTasks(""), nil
		}
		windowRegistry.mu.Lock()
		ws := windowRegistry.byConn[c].workspacePath
		windowRegistry.mu.Unlock()
		if ws == "" {
			return api.WindowExitTasksResult{}, nil
		}
		return dispatches.exitTasks(ws), nil
	})
	// 三个回调由服务端在同一把锁内串行调用。单独启动的服务不随 CLI 探活退出，
	// 桌面退出时仍有其他窗口或命令行任务则等最后一个连接结束。
	desktopDisconnected := false
	// 单连接断连只回收该连接占用工作区的终端，不影响其他在线桌面窗口的终端。
	server.OnDisconnect = func(c *rpc.Conn) {
		if ws := windowRegistry.releaseConn(c); ws != "" {
			terminals.closeWorkspaceTerminals(ws)
		}
	}
	server.OnLastDisconnect = func(info rpc.ClientInfo) {
		if info.Client == api.ClientDesktop {
			desktopDisconnected = true
			// 终端子进程自身也可能保持 MCP 连接，等所有连接空闲再清理会形成循环等待。
			terminals.releaseDesktopTerminals()
		}
	}
	server.OnIdle = func() {
		if desktopDisconnected {
			d.RequestShutdown()
		}
	}
	serveDone := make(chan error, 1)
	go func() { serveDone <- server.Serve(serveCtx, ln) }()

	logger.Info("服务已就绪", "pid", os.Getpid(), "pipe", paths.PipeName(), "home", paths.Home())
	fmt.Println("服务已就绪，pid", os.Getpid())

	exitCode := 0
	select {
	case sig := <-sigCh:
		logger.Info("收到退出信号", "signal", sig.String())
	case <-d.stopReq:
		logger.Info("收到服务退出请求")
	case err := <-serveDone:
		// 监听器异常退出，服务已无法对外提供能力。
		logger.Error("RPC 服务异常退出", "err", err)
		exitCode = 1
		serveDone = nil
	}

	// 强制退出计时器覆盖整条关闭路径；正常完成后随进程退出，无需取消。
	time.AfterFunc(forceExitTimeout, func() {
		logger.Error("关闭超时，强制退出")
		os.Exit(1)
	})

	b.Publish(api.TopicDaemonStopping, nil)
	time.Sleep(stoppingFlushDelay)
	serveCancel()
	if serveDone != nil {
		<-serveDone
	}
	stopStarted()
	if err := db.Close(); err != nil {
		logger.Warn("关闭 state.db 失败", "err", err)
	}
	logger.Info("服务已退出")
	return exitCode
}

var errAlreadyRunning = errors.New("服务已在运行")

// acquireSingleInstance 创建命名互斥量；已被其他进程持有时返回 errAlreadyRunning。
// 返回的函数释放互斥量，进程退出时系统也会自动释放。
func acquireSingleInstance() (func(), error) {
	name, err := windows.UTF16PtrFromString(paths.MutexName())
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateMutex(nil, false, name)
	// 互斥量已存在时 CreateMutex 仍返回有效句柄，同时 err 为 ERROR_ALREADY_EXISTS。
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		if h != 0 {
			_ = windows.CloseHandle(h)
		}
		return nil, errAlreadyRunning
	}
	if err != nil {
		return nil, err
	}
	return func() { _ = windows.CloseHandle(h) }, nil
}
