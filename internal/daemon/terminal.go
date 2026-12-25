package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
	"github.com/ljx5346-pixel/L-Agent/internal/term"
)

// terminalInitialCommandDelay 是创建终端后等待 Shell 载体就绪再注入初始命令的延时。
// ConPTY 顶层进程启动到提示符可接收输入之间没有可探测的信号，取经验值 350ms：
// 过短会丢命令，过长会让用户看到明显停顿。
const terminalInitialCommandDelay = 350 * time.Millisecond

// terminalService 托管内置伪终端实例：把 term.Manager 的输出、状态与实例表变化经事件总线
// 推送给桌面端，并注册 terminal.* 全部 RPC。
type terminalService struct {
	d      *deps
	logger *slog.Logger

	mu      sync.Mutex
	mgr     *term.Manager
	stopped bool
}

// newTerminalService 创建终端服务；管理器在 Start 阶段按配置建立。
func newTerminalService(d *deps) *terminalService {
	return &terminalService{d: d, logger: d.logger.With("module", "terminal")}
}

func (*terminalService) Name() string { return "terminal" }

// Start 按配置建立终端管理器，并注入输出与状态回调。
func (s *terminalService) Start(context.Context) error {
	s.mu.Lock()
	s.mgr = s.newManager()
	s.stopped = false
	s.mu.Unlock()
	return nil
}

func (s *terminalService) newManager() *term.Manager {
	cfg := s.d.cfg.Get()
	return term.NewManager(term.ManagerConfig{
		ScrollbackBytes: cfg.Terminal.ScrollbackBytes,
		OnOutput:        s.onOutput,
		OnStatus:        s.onStatus,
	})
}

func (s *terminalService) releaseDesktopTerminals() {
	// 断连回调持有 RPC 服务锁，先隔离新窗口的终端，再异步等待旧进程树退出。
	s.mu.Lock()
	old := s.mgr
	s.mgr = s.newManager()
	s.mu.Unlock()
	go func() {
		if err := old.CloseAll(); err != nil {
			s.logger.Warn("回收桌面终端失败", "err", err)
		}
	}()
}

// closeWorkspaceTerminals 异步关闭属于该工作目录的全部终端实例并发布变动后的终端列表，
// 其他工作目录的终端不受影响；调用方可能持有 RPC 服务锁，故关闭动作放到独立协程。
func (s *terminalService) closeWorkspaceTerminals(workspacePath string) {
	ws := strings.TrimSpace(workspacePath)
	if ws == "" {
		return
	}
	mgr, err := s.manager()
	if err != nil {
		return
	}
	infos := mgr.List(ws)
	if len(infos) == 0 {
		return
	}
	go func() {
		for _, info := range infos {
			if err := mgr.Close(info.ID); err != nil {
				s.logger.Warn("回收工作区终端失败", "workspace", ws, "term", info.ID, "err", err)
			}
		}
		s.publishList(ws)
	}()
}

// Stop 关闭全部终端并终止其整棵进程树，避免服务退出后残留子进程。
func (s *terminalService) Stop(context.Context) error {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return nil
	}
	s.stopped = true
	mgr := s.mgr
	s.mu.Unlock()

	if mgr == nil {
		return nil
	}
	if err := mgr.CloseAll(); err != nil {
		return fmt.Errorf("关闭全部终端失败: %w", err)
	}
	return nil
}

// manager 返回已就绪的终端管理器。
func (s *terminalService) manager() (*term.Manager, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.mgr == nil {
		return nil, rpc.InternalError("终端服务尚未就绪")
	}
	return s.mgr, nil
}

// activeToolUsers 返回所有工作目录下、命令行命中该工具二进制名且仍在运行的终端实例描述，
// 供账号切换前的占用检查使用；忽略已退出或已关闭的实例。manager 未就绪时返回空列表。
func (s *terminalService) activeToolUsers(tool string) []string {
	mgr, err := s.manager()
	if err != nil {
		return nil
	}
	tool = strings.TrimSpace(tool)
	if tool == "" {
		return nil
	}
	var busy []string
	for _, info := range mgr.List("") {
		if info.Status == term.StatusRunning && strings.Contains(strings.ToLower(info.Command), strings.ToLower(tool)) {
			busy = append(busy, fmt.Sprintf("终端 %s（%s）", info.Title, info.WorkspacePath))
		}
	}
	return busy
}

// onOutput 在读取到终端输出时发布 terminal.output。
// 回调在单实例读协程上串行触发，因此只做一次事件发布，不做任何阻塞动作。
func (s *terminalService) onOutput(termID, workspacePath string, data []byte, seq int64) {
	s.d.bus.Publish(api.TopicTerminalOutput, api.TerminalOutputEvent{
		TermID:        termID,
		WorkspacePath: workspacePath,
		Data:          string(data),
		Seq:           seq,
	})
}

// onStatus 在终端状态变更时发布 terminal.status。
func (s *terminalService) onStatus(termID, workspacePath, status string, exitCode int, errMsg string) {
	s.d.bus.Publish(api.TopicTerminalStatus, api.TerminalStatusEvent{
		TermID:        termID,
		WorkspacePath: workspacePath,
		Status:        status,
		ExitCode:      exitCode,
		Error:         errMsg,
	})
}

// publishList 发布 terminal.list，携带该工作目录变动后的终端列表供界面直接重绘。
func (s *terminalService) publishList(workspacePath string) {
	mgr, err := s.manager()
	if err != nil {
		return
	}
	infos := mgr.List(workspacePath)
	items := make([]api.TerminalMeta, 0, len(infos))
	for _, info := range infos {
		items = append(items, toTerminalMeta(info))
	}
	s.d.bus.Publish(api.TopicTerminalList, api.TerminalListChangedEvent{
		WorkspacePath: workspacePath,
		Items:         items,
	})
}

func (s *terminalService) RegisterRPC(r *rpc.Router) {
	rpc.Register(r, api.TerminalHistory, func(ctx context.Context, _ *rpc.Conn, p api.TerminalHistoryParams) (api.TerminalHistoryResult, error) {
		return s.terminalHistory(ctx, p)
	})
	rpc.Register(r, api.TerminalList, func(_ context.Context, _ *rpc.Conn, p api.TerminalListParams) (api.TerminalListResult, error) {
		return s.list(p)
	})
	rpc.Register(r, api.TerminalCreate, func(_ context.Context, _ *rpc.Conn, p api.TerminalCreateParams) (api.TerminalMeta, error) {
		return s.create(p)
	})
	rpc.Register(r, api.TerminalWrite, func(_ context.Context, _ *rpc.Conn, p api.TerminalWriteParams) (api.Empty, error) {
		return api.Empty{}, s.write(p)
	})
	rpc.Register(r, api.TerminalResize, func(_ context.Context, _ *rpc.Conn, p api.TerminalResizeParams) (api.Empty, error) {
		return api.Empty{}, s.resize(p)
	})
	rpc.Register(r, api.TerminalClose, func(_ context.Context, _ *rpc.Conn, p api.TerminalCloseParams) (api.Empty, error) {
		return api.Empty{}, s.close(p)
	})
	rpc.Register(r, api.TerminalRestart, func(_ context.Context, _ *rpc.Conn, p api.TerminalRestartParams) (api.TerminalMeta, error) {
		return s.restart(p)
	})
	rpc.Register(r, api.TerminalPresetSave, s.saveTerminalPreset)
	rpc.Register(r, api.TerminalPresets, func(_ context.Context, _ *rpc.Conn, _ api.Empty) (api.TerminalPresetsResult, error) {
		return s.presets(), nil
	})
	rpc.Register(r, api.TerminalSnapshot, func(_ context.Context, _ *rpc.Conn, p api.TerminalSnapshotParams) (api.TerminalSnapshotResult, error) {
		return s.snapshot(p)
	})
}

// list 返回终端实例；workspacePath 为空时返回全部工作目录下的实例。
func (s *terminalService) list(p api.TerminalListParams) (api.TerminalListResult, error) {
	mgr, err := s.manager()
	if err != nil {
		return api.TerminalListResult{}, err
	}
	infos := mgr.List(p.WorkspacePath)
	res := api.TerminalListResult{Items: make([]api.TerminalMeta, 0, len(infos))}
	for _, info := range infos {
		res.Items = append(res.Items, toTerminalMeta(info))
	}
	return res, nil
}

// create 按预设或显式命令行启动一个终端实例，并发布变动后的终端列表。
func (s *terminalService) create(p api.TerminalCreateParams) (api.TerminalMeta, error) {
	mgr, err := s.manager()
	if err != nil {
		return api.TerminalMeta{}, err
	}
	opts, initialCommand, err := s.createOptions(p)
	if err != nil {
		return api.TerminalMeta{}, err
	}
	info, err := mgr.Create(opts)
	if err != nil {
		return api.TerminalMeta{}, mapTermError(err)
	}
	if initialCommand != "" {
		go s.injectInitialCommand(mgr, info.ID, initialCommand)
	}
	s.publishList(info.WorkspacePath)
	return toTerminalMeta(info), nil
}

// injectInitialCommand 等 Shell 载体就绪后把初始命令写入其标准输入并回车执行。
// 写入失败只记 warn：终端本身已创建成功，工具未启动不影响创建结果的返回。
func (s *terminalService) injectInitialCommand(mgr *term.Manager, termID, command string) {
	time.Sleep(terminalInitialCommandDelay)
	if err := mgr.Write(termID, []byte(command+"\r")); err != nil {
		s.logger.Warn("写入终端初始命令失败", "term", termID, "err", err)
	}
}

// createOptions 按预设或显式命令行拼出创建参数，并返回创建后需注入 Shell 载体的初始命令。
// 命中 tool 类预设时不把工具作为伪终端顶层进程，而是以配置中的 DefaultShell/DefaultArgs 起 Shell 载体，
// 工具命令行改由 initialCommand 写入载体执行；给出 PresetID 时取预设的环境变量与名称，否则用传入的
// Command/Args，两者都没有时退回配置中的 DefaultShell/DefaultArgs。
func (s *terminalService) createOptions(p api.TerminalCreateParams) (term.CreateOptions, string, error) {
	opts, initialCommand, err := s.baseCreateOptions(p)
	if err != nil {
		return term.CreateOptions{}, "", err
	}
	injectWorkspaceEnv(&opts)
	return opts, initialCommand, nil
}

// injectWorkspaceEnv 在工作目录非空时向终端环境注入 L_WORKSPACE_PATH（规范化路径），
// 并把 L_WORKSPACE_PATH/u 追加进 WSLENV，使 WSL 内的子进程也能继承原始 Windows 工作区路径。
// 预设已有的其他环境变量保持不变，WSLENV 以进程环境或预设值为基础追加。
func injectWorkspaceEnv(opts *term.CreateOptions) {
	if strings.TrimSpace(opts.WorkspacePath) == "" {
		return
	}
	norm, err := store.NormalizePath(opts.WorkspacePath)
	if err != nil {
		// 规范化失败时退回原始路径，避免因环境变量缺失导致终端整体创建失败。
		norm = opts.WorkspacePath
	}
	if opts.Env == nil {
		opts.Env = make(map[string]string, 2)
	}
	opts.Env["L_WORKSPACE_PATH"] = norm

	base := opts.Env["WSLENV"]
	if strings.TrimSpace(base) == "" {
		base = os.Getenv("WSLENV")
	}
	if !hasWSLEnvEntry(base, workspacePathWSLVar) {
		if strings.TrimSpace(base) == "" {
			base = workspacePathWSLVar
		} else {
			base = base + ":" + workspacePathWSLVar
		}
	}
	opts.Env["WSLENV"] = base
}

// workspacePathWSLVar 是 WSLENV 中 L_WORKSPACE_PATH 的透传条目，/u 表示仅从 Windows 侧传入。
const workspacePathWSLVar = "L_WORKSPACE_PATH/u"

// hasWSLEnvEntry 判断 WSLENV 值中是否已含指定条目（按冒号分隔逐项比较，忽略大小写）。
func hasWSLEnvEntry(wslenv, entry string) bool {
	for _, item := range strings.Split(wslenv, ":") {
		if strings.EqualFold(strings.TrimSpace(item), entry) {
			return true
		}
	}
	return false
}

// baseCreateOptions 按预设或显式命令行拼出创建参数，不做工作区环境变量注入。
func (s *terminalService) baseCreateOptions(p api.TerminalCreateParams) (term.CreateOptions, string, error) {
	cfg := s.d.cfg.Get()
	opts := term.CreateOptions{
		WorkspacePath: strings.TrimSpace(p.WorkspacePath),
		PresetID:      strings.TrimSpace(p.PresetID),
		Title:         strings.TrimSpace(p.Title),
		Cols:          p.Cols,
		Rows:          p.Rows,
	}
	initialCommand := strings.TrimSpace(p.InitialCommand)
	if p.ResumeID != "" && (opts.PresetID == "" || initialCommand != "") {
		return term.CreateOptions{}, "", rpc.InvalidParams("恢复对话需要指定工具预设，不能同时指定初始命令")
	}

	if opts.PresetID != "" {
		preset, ok := findTerminalPreset(s.launchPresets(cfg.Terminal), opts.PresetID)
		if !ok {
			return term.CreateOptions{}, "", rpc.InvalidParams(
				fmt.Sprintf("找不到终端入口 %q", p.PresetID))
		}
		opts.Env = maps.Clone(preset.Env)
		if p.ResumeID != "" {
			args, err := resumeArgs(opts.WorkspacePath, presetHistory(preset), p.ResumeID)
			if err != nil {
				return term.CreateOptions{}, "", err
			}
			if preset.Kind != store.TerminalPresetKindTool {
				return term.CreateOptions{}, "", rpc.InvalidParams("当前预设不是工具终端")
			}
			initialCommand = shellToolCommand(cfg.Terminal.DefaultShell, preset.Command, append(slices.Clone(preset.Args), args...))
		}
		if opts.Title == "" {
			opts.Title = preset.Name
		}
		// shell 预设本身即载体，直接作为顶层进程启动；tool 预设的顶层进程改为 Shell 载体。
		if preset.Kind != store.TerminalPresetKindTool {
			opts.Command = preset.Command
			opts.Args = slices.Clone(preset.Args)
			return opts, initialCommand, nil
		}
		if initialCommand == "" {
			initialCommand = shellToolCommand(cfg.Terminal.DefaultShell, preset.Command, preset.Args)
		}
		opts.Command = cfg.Terminal.DefaultShell
		opts.Args = slices.Clone(cfg.Terminal.DefaultArgs)
		return opts, initialCommand, nil
	}

	opts.Command = strings.TrimSpace(p.Command)
	opts.Args = slices.Clone(p.Args)
	if opts.Command == "" {
		opts.Command = cfg.Terminal.DefaultShell
		opts.Args = slices.Clone(cfg.Terminal.DefaultArgs)
	}
	return opts, initialCommand, nil
}

// joinToolCommandLine 把工具预设的命令与参数拼成写入 Shell 载体的单行命令行：
// 含空白或引号的参数按 Windows 命令行惯例用双引号包裹并转义内部引号，其余原样输出。
func joinToolCommandLine(command string, args []string) string {
	parts := make([]string, 0, 1+len(args))
	parts = append(parts, quoteCommandArg(strings.TrimSpace(command)))
	for _, arg := range args {
		parts = append(parts, quoteCommandArg(arg))
	}
	return strings.Join(parts, " ")
}

// quoteCommandArg 给需要转义的参数加双引号；反斜杠只在紧邻引号时需转义，
// 规则与 Windows 命令行解析一致，避免带路径的参数被 Shell 拆开。
func quoteCommandArg(arg string) string {
	if arg != "" && !strings.ContainsAny(arg, " \t\"") {
		return arg
	}
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(arg); i++ {
		switch arg[i] {
		case '\\':
			backslashes := 1
			for i+backslashes < len(arg) && arg[i+backslashes] == '\\' {
				backslashes++
			}
			i += backslashes - 1
			// 仅当反斜杠串后面紧跟结束引号时才需加倍，其余位置保持原样。
			if i+1 == len(arg) || arg[i+1] == '"' {
				b.WriteString(strings.Repeat(`\`, backslashes*2))
			} else {
				b.WriteString(strings.Repeat(`\`, backslashes))
			}
		case '"':
			b.WriteString(`\"`)
		default:
			b.WriteByte(arg[i])
		}
	}
	b.WriteByte('"')
	return b.String()
}

// findTerminalPreset 按 ID 查终端预设，ID 比较忽略大小写。
func findTerminalPreset(presets []store.TerminalPresetConfig, id string) (store.TerminalPresetConfig, bool) {
	for _, preset := range presets {
		if strings.EqualFold(strings.TrimSpace(preset.ID), id) {
			return preset, true
		}
	}
	return store.TerminalPresetConfig{}, false
}

// write 把原始输入字节写入终端输入端。
func (s *terminalService) write(p api.TerminalWriteParams) error {
	mgr, err := s.manager()
	if err != nil {
		return err
	}
	if strings.TrimSpace(p.TermID) == "" {
		return rpc.InvalidParams("termId 不能为空")
	}
	start := time.Now()
	err = mgr.Write(p.TermID, []byte(p.Data))
	// 半秒以上的按键延迟已有明显感知，只记录长度，避免泄露终端输入。
	if elapsed := time.Since(start); err != nil || elapsed >= 500*time.Millisecond || (p.QueueWaitMs >= 500 && p.Pending == 1) {
		s.logger.Warn("终端写入异常", "term", p.TermID, "bytes", len(p.Data), "elapsed", elapsed, "queue_ms", p.QueueWaitMs, "pending", p.Pending, "err", err)
	}
	return mapTermError(err)
}

// resize 调整终端伪终端的行列尺寸。
func (s *terminalService) resize(p api.TerminalResizeParams) error {
	mgr, err := s.manager()
	if err != nil {
		return err
	}
	if strings.TrimSpace(p.TermID) == "" {
		return rpc.InvalidParams("termId 不能为空")
	}
	return mapTermError(mgr.Resize(p.TermID, p.Cols, p.Rows))
}

// close 关闭指定终端并发布变动后的终端列表。
func (s *terminalService) close(p api.TerminalCloseParams) error {
	mgr, err := s.manager()
	if err != nil {
		return err
	}
	if strings.TrimSpace(p.TermID) == "" {
		return rpc.InvalidParams("termId 不能为空")
	}
	// 先取元数据再关闭：关闭后实例已从管理器移除，无法再定位所属工作目录。
	info, err := mgr.Get(p.TermID)
	if err != nil {
		return mapTermError(err)
	}
	if err := mgr.Close(p.TermID); err != nil {
		return mapTermError(err)
	}
	s.publishList(info.WorkspacePath)
	return nil
}

// restart 在同一实例 ID 下重启终端进程并发布变动后的终端列表。
func (s *terminalService) restart(p api.TerminalRestartParams) (api.TerminalMeta, error) {
	mgr, err := s.manager()
	if err != nil {
		return api.TerminalMeta{}, err
	}
	if strings.TrimSpace(p.TermID) == "" {
		return api.TerminalMeta{}, rpc.InvalidParams("termId 不能为空")
	}
	info, err := mgr.Restart(p.TermID)
	if err != nil {
		return api.TerminalMeta{}, mapTermError(err)
	}
	s.publishList(info.WorkspacePath)
	return toTerminalMeta(info), nil
}

// presets 返回终端快捷启动项与缺省命令行设置。
func (s *terminalService) presets() api.TerminalPresetsResult {
	cfg := s.d.cfg.Get()
	res := api.TerminalPresetsResult{
		Presets:         make([]api.TerminalPreset, 0, len(cfg.Terminal.Presets)),
		DefaultShell:    cfg.Terminal.DefaultShell,
		DefaultArgs:     slices.Clone(cfg.Terminal.DefaultArgs),
		ScrollbackBytes: cfg.Terminal.ScrollbackBytes,
	}
	for _, preset := range s.launchPresets(cfg.Terminal) {
		visible := preset.Kind == store.TerminalPresetKindTool
		if preset.Visible != nil {
			visible = *preset.Visible
		}
		res.Presets = append(res.Presets, api.TerminalPreset{
			Visible: visible, Icon: preset.Icon, History: preset.History,
			ID:      preset.ID,
			Name:    preset.Name,
			Command: preset.Command,
			Args:    slices.Clone(preset.Args),
			Env:     maps.Clone(preset.Env),
			Kind:    preset.Kind,
		})
	}
	return res
}

// snapshot 返回终端元数据与序号大于 AfterSeq 的历史缓冲输出。
func (s *terminalService) snapshot(p api.TerminalSnapshotParams) (api.TerminalSnapshotResult, error) {
	mgr, err := s.manager()
	if err != nil {
		return api.TerminalSnapshotResult{}, err
	}
	if strings.TrimSpace(p.TermID) == "" {
		return api.TerminalSnapshotResult{}, rpc.InvalidParams("termId 不能为空")
	}
	start := time.Now()
	snap, err := mgr.Snapshot(p.TermID, p.AfterSeq)
	if elapsed := time.Since(start); err != nil || elapsed >= 500*time.Millisecond {
		s.logger.Warn("终端补读异常", "term", p.TermID, "after", p.AfterSeq, "elapsed", elapsed, "err", err)
	}
	if err != nil {
		return api.TerminalSnapshotResult{}, mapTermError(err)
	}
	return api.TerminalSnapshotResult{
		Meta: toTerminalMeta(snap.Info),
		Data: string(snap.Data),
	}, nil
}

// mapTermError 把 term 包的哨兵错误映射为终端相关 RPC 错误码；
// 实例不存在与启动失败各有专属错误码，其余尺寸或状态错误按参数错误上报。
func mapTermError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, term.ErrNotFound):
		return rpc.NewError(api.ErrTerminalNotFound, err.Error())
	case errors.Is(err, term.ErrStartFailed):
		return rpc.NewError(api.ErrTerminalStartFailed, err.Error())
	case errors.Is(err, term.ErrInvalidSize), errors.Is(err, term.ErrClosed):
		return rpc.InvalidParams(err.Error())
	}
	return err
}

// toTerminalMeta 把终端实例的只读快照转换为对外元数据。
func toTerminalMeta(info term.Info) api.TerminalMeta {
	return api.TerminalMeta{
		TermID:        info.ID,
		WorkspacePath: info.WorkspacePath,
		Title:         info.Title,
		PresetID:      info.PresetID,
		Command:       info.Command,
		Args:          slices.Clone(info.Args),
		Cols:          info.Cols,
		Rows:          info.Rows,
		Status:        info.Status,
		ExitCode:      info.ExitCode,
		Seq:           info.Seq,
		StartedAt:     info.StartedAt,
	}
}
