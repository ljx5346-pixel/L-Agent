package daemon

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/executor"
	"github.com/ljx5346-pixel/L-Agent/internal/logwatch"
	"github.com/ljx5346-pixel/L-Agent/internal/paths"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
	"github.com/ljx5346-pixel/L-Agent/internal/session"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// statusFieldWIP 是状态栏 WIP 字段的键，接管 M0 占位数据源的同名字段。
const statusFieldWIP = "wip"

// 下发取消原因：区分空闲超时、用户取消与服务关闭，决定终态写回的状态。
const (
	dispatchReasonTimeout   = "timeout"
	dispatchReasonCancelled = "cancelled"
	dispatchReasonStopping  = "stopping"
)

// 下发退出码，与架构设计表 5-3 一致。
const (
	// dispatchExitDone 表示执行器正常结束且结果通过 schema 校验。
	dispatchExitDone = 0
	// dispatchExitAbnormal 表示执行器异常结束、空闲超时或被取消。
	dispatchExitAbnormal = 2
	// dispatchExitBadResult 表示执行器结束但结果缺失或不符合 schema。
	dispatchExitBadResult = 3
)

// dispatchSchemaNotice 追加在 prompt 末尾，说明结构化输出契约的来源。
const dispatchSchemaNotice = "结束时必须在回复末尾给出符合下列 schema 的 JSON 对象，不得增删字段、不得自拟字段名："

// codedError 是带自定义 RPC 错误码的业务错误，供下发记录与日志跟随流的 not found 使用。
type codedError struct {
	code int
	msg  string
}

func (e codedError) Error() string { return e.msg }

func (e codedError) RPCCode() int { return e.code }

// dispatchNotFound 返回 -32030：下发记录不存在。
func dispatchNotFound(runID string) error {
	return codedError{code: api.ErrDispatchNotFound, msg: fmt.Sprintf("下发记录 %s 不存在", runID)}
}

// mapDispatchGetError 把仓储读取错误映射为下发记录不存在；其余错误按原样返回。
func mapDispatchGetError(err error, runID string) error {
	if errors.Is(err, store.ErrNotFound) {
		return dispatchNotFound(runID)
	}
	return mapStoreError(err)
}

// logwatchNotFound 返回 -32031：日志跟随流不存在。
func logwatchNotFound(streamID string) error {
	return codedError{code: api.ErrLogWatchNotFound, msg: fmt.Sprintf("日志跟随流 %s 不存在", streamID)}
}

// dispatchExecutorSelf 是内置执行器的模板名，也是 executor 字段为空时的缺省取值。
const dispatchExecutorSelf = "self"

// dispatchSchemaFile 是写入 scratchpad 的结果 schema 文件名，供声明 require_schema 的外部模板使用。
const dispatchSchemaFile = "codex-result.schema.json"

// resultSchemaJSON 是结构化结果 schema 的原文，与 codex-result.schema.json 一致；
// 外部执行器模板以 --json-schema / --output-schema 参数引用它，因此需要落地为真实文件。
const resultSchemaJSON = `{
  "type": "object",
  "required": ["status", "files_changed", "acceptance", "verify_commands", "self_fix_rounds", "notes"],
  "additionalProperties": false,
  "properties": {
    "status": { "type": "string", "enum": ["done", "partial", "blocked"] },
    "files_changed": { "type": "array", "items": { "type": "string" } },
    "acceptance": {
      "type": "array",
      "items": {
        "type": "object",
        "required": ["criterion", "passed", "evidence"],
        "additionalProperties": false,
        "properties": {
          "criterion": { "type": "string", "maxLength": 100 },
          "passed": { "type": "boolean" },
          "evidence": { "type": "string", "maxLength": 200 }
        }
      }
    },
    "verify_commands": {
      "type": "array",
      "items": {
        "type": "object",
        "required": ["cmd", "exit_code"],
        "additionalProperties": false,
        "properties": {
          "cmd": { "type": "string", "maxLength": 200 },
          "exit_code": { "type": "integer" }
        }
      }
    },
    "self_fix_rounds": { "type": "integer" },
    "notes": { "type": "string", "maxLength": 200 }
  }
}`

// dispatchRequest 保留调用方的原始正文或文件名，避免幂等重试依赖文件仍然存在。
type dispatchRequest struct {
	// 省略空指派，升级前提交的请求重试时仍使用原指纹。
	UserAssignment  *api.UserAssignment  `json:"userAssignment,omitempty"`
	AgentAssignment *api.AgentAssignment `json:"agentAssignment,omitempty"`

	TaskID, TaskUID, TaskKind, ParentRunID string
	Facts                                  *api.TaskFacts
	Delegation                             *api.DelegationSnapshot
	PromptFile                             string
	// 仅由绑定窗口的独立确认入口填入，不参与请求解码。
	manual       *desktopChoice
	legacyPrompt bool
	Tier         string
	Executor     string
	Coord        string
	ListID       string
	SliceID      string
	// Project 是项目根绝对路径，同时作为任务的工作目录。
	Project string
	// Scratchpad 是日志与结果落盘目录；包内调用留空时取缺省目录。
	Scratchpad string
	Prompt     string
	Title      string
	TimeoutSec int
	// RequestID 是重试受理用的幂等键；为空时不参与冲突判定。
	RequestID string
	// Origin 是受理入口，取 store.DispatchOrigin* 之一；为空按工具入口处理。
	Origin string
	// SourceSessionID 是服务端绑定的发起会话标识；仅由服务端上下文写入，不接受请求体伪造。
	SourceSessionID string
	// Metadata 是可选业务元数据 JSON；为空落 "{}"。
	Metadata string
	// ResultMode 是结果模式：text（默认）、dev-pro 或 json_schema。
	ResultMode string
	// ResultSchema 是 json_schema 模式下的自定义 JSON Schema 原文。
	ResultSchema json.RawMessage
	// 保留旧协议字段以明确拒绝自动入口传入坐标。
	ModelSource string
	ModelID     string
	Reasoning   string
}

// normalizeOrigin 返回受理入口标识；内部调用默认归为工具入口。
func (r dispatchRequest) normalizeOrigin() string {
	switch origin := strings.TrimSpace(r.Origin); origin {
	case "":
		return store.DispatchOriginTool
	default:
		return origin
	}
}

// dispatchRun 是一条下发任务的运行期状态，由 dispatchService 独占管理。
type dispatchRun struct {
	runID         string
	workspacePath string
	// 首轮可能在启动函数返回前就开始解析模型，登记后只读。旧运行没有选型快照。
	selected   *api.ModelCandidateKey
	timeout    time.Duration
	logPath    string
	resultPath string

	// mu 保护以下可变字段：取消原因、日志句柄、流标识、运行句柄与活性探针状态都可被并发访问。
	mu       sync.Mutex
	streamID string
	handle   *executorRun
	// cancel 是外部执行器的取消函数，self 执行器为 nil。
	cancel func()
	// external 与 externalErr 是外部执行器返回的运行结果与启动错误。
	external    *executor.ExternalOutcome
	externalErr error
	logFile     *os.File
	reason      string
	// done 在运行收尾时关闭，供等待结果的调用方阻塞。
	done chan struct{}
	// 活性探针字段：供 task.wait 在任务静默期间复核运行状态与进程 CPU。
	startedAt      time.Time
	lastActivityAt time.Time
	lastLogSnippet string
	externalProbe  func(ctx context.Context) executor.ProcessProbeResult
	nextProbeAt    time.Time
}

// setReason 记录本次下发的取消原因；只保留首次写入的原因。
func (r *dispatchRun) setReason(reason string) {
	r.mu.Lock()
	if r.reason == "" {
		r.reason = reason
	}
	r.mu.Unlock()
}

func (r *dispatchRun) cancelReason() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reason
}

// attach 登记流标识与运行句柄；若登记前已收到取消原因，立即取消该运行。
func (r *dispatchRun) attach(streamID string, handle *executorRun) {
	r.mu.Lock()
	r.streamID = streamID
	r.handle = handle
	pending := r.reason != ""
	r.mu.Unlock()
	if pending && handle != nil {
		handle.Cancel()
	}
}

// attachCancel 登记外部执行器的取消函数；登记前已有取消原因时立即取消。
func (r *dispatchRun) attachCancel(cancel func()) {
	r.mu.Lock()
	r.cancel = cancel
	pending := r.reason != ""
	r.mu.Unlock()
	if pending && cancel != nil {
		cancel()
	}
}

// setExternal 记录外部执行器的运行结果或启动错误。
func (r *dispatchRun) setExternal(outcome *executor.ExternalOutcome, err error) {
	r.mu.Lock()
	r.external = outcome
	r.externalErr = err
	r.mu.Unlock()
}

// externalResult 返回外部执行器的运行结果与启动错误。
func (r *dispatchRun) externalResult() (*executor.ExternalOutcome, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.external, r.externalErr
}

// setStreamID 登记日志跟随流标识。
func (r *dispatchRun) setStreamID(streamID string) {
	r.mu.Lock()
	r.streamID = streamID
	r.mu.Unlock()
}

// currentStreamID 返回日志跟随流标识，未登记时为空串。
func (r *dispatchRun) currentStreamID() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.streamID
}

// cancelHandle 取消关联的会话运行或外部执行器进程树；
// 尚无句柄时只记下取消原因，由 attach/attachCancel 补发取消。
func (r *dispatchRun) cancelHandle(reason string) {
	r.setReason(reason)
	r.mu.Lock()
	handle := r.handle
	cancel := r.cancel
	r.mu.Unlock()
	if handle != nil {
		handle.Cancel()
	}
	if cancel != nil {
		cancel()
	}
}

// closeLog 关闭下发日志文件句柄；可重复调用。
func (r *dispatchRun) closeLog() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.logFile != nil {
		_ = r.logFile.Close()
		r.logFile = nil
	}
}

// touchActivity 刷新运行态最后活跃时间，并可选记录最近一行非空日志摘要。
func (r *dispatchRun) touchActivity(snippet string) {
	now := time.Now()
	trimmed := strings.TrimSpace(snippet)
	if trimmed != "" {
		trimmed = strings.Join(strings.Fields(trimmed), " ")
		if runes := []rune(trimmed); len(runes) > 160 {
			trimmed = string(runes[:159]) + "…"
		}
	}
	r.mu.Lock()
	r.lastActivityAt = now
	if trimmed != "" {
		r.lastLogSnippet = trimmed
	}
	// 有新输出后清除已推迟的下一次 CPU 复核窗口。
	r.nextProbeAt = time.Time{}
	r.mu.Unlock()
}

func (r *dispatchRun) setExternalProbe(probe func(ctx context.Context) executor.ProcessProbeResult) {
	r.mu.Lock()
	r.externalProbe = probe
	r.mu.Unlock()
}

func (r *dispatchRun) activitySnapshot() (lastActivity time.Time, snippet string, handle *executorRun, probe func(ctx context.Context) executor.ProcessProbeResult, nextProbe time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	last := r.lastActivityAt
	if last.IsZero() {
		last = r.startedAt
	}
	return last, r.lastLogSnippet, r.handle, r.externalProbe, r.nextProbeAt
}

func (r *dispatchRun) deferNextProbe(until time.Time) {
	r.mu.Lock()
	r.nextProbeAt = until
	r.mu.Unlock()
}

// dispatchService 承接切片下发：创建 executor 会话、实时落盘日志、校验结构化结果，
// 并维护状态栏 WIP 计数。
type dispatchService struct {
	d        *deps
	logger   *slog.Logger
	status   *statusService
	sessions *sessionService
	logs     *logwatchService

	mu               sync.Mutex
	runs             map[string]*dispatchRun
	takeoverInFlight map[string]struct{}
	stopped          bool
	stopCh           chan struct{}

	// waitMu 保护按 runId 索引的等待监听表，终态写回后统一唤醒。
	waitMu  sync.Mutex
	waiters map[string]map[*taskWaiter]struct{}

	// persistMu 串行化受理与队列推进：幂等键回执判定、序号分配、队列上限判定与运行记录写入
	// 都在锁内完成，保证并发提交同键只产生一个 runId、排队按先后顺序。
	persistMu   sync.Mutex
	selectionDB *sql.DB

	wg         sync.WaitGroup
	takeoverWG sync.WaitGroup
}

// newDispatchService 创建下发服务；会话与日志服务由 daemon 装配后注入，避免循环依赖。
func newDispatchService(d *deps, status *statusService, sessions *sessionService, logs *logwatchService) *dispatchService {
	return &dispatchService{
		d:                d,
		logger:           d.logger.With("module", "dispatch"),
		status:           status,
		sessions:         sessions,
		logs:             logs,
		runs:             make(map[string]*dispatchRun),
		takeoverInFlight: make(map[string]struct{}),
		stopCh:           make(chan struct{}),
		waiters:          make(map[string]map[*taskWaiter]struct{}),
	}
}

func (*dispatchService) Name() string { return "dispatch" }

// Start 把本服务登记为状态栏的数据源，WIP 项由运行中下发数填充；
// 启动时先执行一次重启恢复，把无句柄遗留运行标为中断并推进队列。
func (s *dispatchService) Start(ctx context.Context) error {
	// 正常受理在同一连接原子写入下发、档案和决策。
	// 父运行校验可能先读后写，提前取得写锁，避免并发评价提交导致 WAL 读事务无法升级。
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(paths.StateDB())+"?mode=rw&_pragma=busy_timeout(5000)&_txlock=immediate")
	if err != nil {
		return err
	}
	db.SetMaxOpenConns(1)
	s.selectionDB = db
	if err := s.syncArchiveStatus(ctx, ""); err != nil {
		s.logger.Warn("启动时补齐任务状态失败", "err", err)
	}
	if s.status != nil {
		s.status.RegisterSource(s)
	}
	s.recoverInterrupted()
	return nil
}

// Stop 取消全部运行中的下发并等待其收尾；终态仍写回 dispatches 表。
func (s *dispatchService) Stop(ctx context.Context) error {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return nil
	}
	s.stopped = true
	close(s.stopCh)
	runs := make([]*dispatchRun, 0, len(s.runs))
	for _, run := range s.runs {
		runs = append(runs, run)
	}
	s.mu.Unlock()

	// 运行中的下发统一置为服务关闭原因并取消，终态由各自 watch 收尾写回。
	for _, run := range runs {
		run.cancelHandle(dispatchReasonStopping)
	}
	s.waitRuns(ctx)
	if s.selectionDB != nil {
		return s.selectionDB.Close()
	}
	return nil
}

// waitRuns 等待全部已登记的下发运行与在途自动接管退出；ctx 结束时放弃等待。
func (s *dispatchService) waitRuns(ctx context.Context) {
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		s.takeoverWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// exitTasks 以空目录表示全局范围。分别读取两张运行表，避免嵌套持有下发锁和会话锁。
func (s *dispatchService) exitTasks(workspace string) api.WindowExitTasksResult {
	var result api.WindowExitTasksResult
	s.mu.Lock()
	for _, run := range s.runs {
		if workspace == "" || strings.EqualFold(run.workspacePath, workspace) {
			result.Dispatches++
		}
	}
	s.mu.Unlock()
	s.sessions.mu.Lock()
	for _, run := range s.sessions.running {
		if workspace == "" || strings.EqualFold(run.workspacePath, workspace) {
			result.Sessions++
		}
	}
	s.sessions.mu.Unlock()
	return result
}

// WIP 实现 WIPSource，返回本进程当前运行中的下发任务数。
func (s *dispatchService) WIP() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.runs)
}

// Fields 实现 StatusSource，把运行中下发数填入状态栏 WIP 项。
func (s *dispatchService) Fields() []api.StatusField {
	n := s.WIP()
	level := ""
	if n > 0 {
		level = "ok"
	}
	return []api.StatusField{{Key: statusFieldWIP, Label: "WIP", Value: strconv.Itoa(n), Level: level}}
}

// notifyStatus 在下发运行数变化后发布 status.changed。
func (s *dispatchService) notifyStatus() {
	if s.status != nil {
		s.status.NotifyChanged()
	}
}

func (s *dispatchService) RegisterRPC(r *rpc.Router) {
	rpc.Register(r, api.TaskPlan, func(ctx context.Context, _ *rpc.Conn, p api.TaskPlanParams) (api.TaskPlanResult, error) {
		return s.planTasks(ctx, p)
	})
	rpc.Register(r, api.DispatchSubmit, func(ctx context.Context, _ *rpc.Conn, p api.DispatchSubmitParams) (api.DispatchRecord, error) {
		return s.submit(ctx, p)
	})
	rpc.Register(r, api.DispatchCancel, func(ctx context.Context, _ *rpc.Conn, p api.DispatchCancelParams) (api.DispatchRecord, error) {
		return s.cancel(ctx, p)
	})
	rpc.Register(r, api.DispatchList, func(ctx context.Context, _ *rpc.Conn, p api.DispatchListParams) (api.DispatchListResult, error) {
		return s.list(ctx, p)
	})
	rpc.Register(r, api.DispatchGet, func(ctx context.Context, _ *rpc.Conn, p api.DispatchGetParams) (api.DispatchRecord, error) {
		return s.get(ctx, p)
	})
	// 通用任务入口与旧 dispatch 入口共用同一受理与生命周期实现，runId 贯穿全部入口。
	rpc.Register(r, api.TaskSubmit, func(ctx context.Context, _ *rpc.Conn, p api.TaskSubmitParams) (api.TaskRecord, error) {
		return s.taskSubmit(ctx, p)
	})
	rpc.Register(r, api.TaskGet, func(ctx context.Context, _ *rpc.Conn, p api.TaskGetParams) (api.TaskRecord, error) {
		return s.taskGet(ctx, p)
	})
	rpc.Register(r, api.TaskList, func(ctx context.Context, _ *rpc.Conn, p api.TaskListParams) (api.TaskListResult, error) {
		return s.taskList(ctx, p)
	})
	rpc.Register(r, api.TaskCancel, func(ctx context.Context, _ *rpc.Conn, p api.TaskCancelParams) (api.TaskRecord, error) {
		return s.taskCancel(ctx, p)
	})
	rpc.Register(r, api.TaskWait, func(ctx context.Context, _ *rpc.Conn, p api.TaskWaitParams) (api.TaskWaitResult, error) {
		return s.taskWait(ctx, p)
	})
	rpc.Register(r, api.TaskMessage, func(ctx context.Context, _ *rpc.Conn, p api.TaskMessageParams) (api.TaskMessageResult, error) {
		return s.taskMessage(ctx, p, "")
	})
	rpc.Register(r, api.TaskAnswer, func(ctx context.Context, _ *rpc.Conn, p api.TaskAnswerParams) (api.TaskAnswerResult, error) {
		return s.taskAnswer(ctx, p, "")
	})
	rpc.Register(r, api.TaskCatalog, func(ctx context.Context, _ *rpc.Conn, _ api.Empty) (api.TaskCatalogResult, error) {
		return s.taskCatalog(ctx)
	})
}

// submit 保留旧清单入口的正文契约，选型与排队统一交给受理流程。
func (s *dispatchService) submit(ctx context.Context, p api.DispatchSubmitParams) (api.DispatchRecord, error) {
	if strings.TrimSpace(p.PromptFile) == "" {
		return api.DispatchRecord{}, rpc.InvalidParams("promptFile 不能为空")
	}
	if strings.TrimSpace(p.ListID) == "" && strings.TrimSpace(p.RequestID) == "" {
		return api.DispatchRecord{}, rpc.InvalidParams("请提供清单编号与任务编号，独立任务请提供 requestId")
	}
	rec, _, err := s.submitRequest(ctx, dispatchRequest{
		RequestID:      p.RequestID,
		Tier:           p.Tier,
		Executor:       p.Executor,
		Coord:          p.Coord,
		ListID:         p.ListID,
		SliceID:        p.SliceID,
		Project:        p.Project,
		Scratchpad:     p.Scratchpad,
		legacyPrompt:   true,
		PromptFile:     p.PromptFile,
		TaskID:         p.TaskID,
		TaskUID:        p.TaskUID,
		TaskKind:       p.TaskKind,
		UserAssignment: p.UserAssignment, AgentAssignment: p.AgentAssignment,
		Facts:      p.Facts,
		Delegation: p.Delegation,
		Title:      p.Title,
		TimeoutSec: p.TimeoutSec,
		Origin:     store.DispatchOriginRPC,
		// 旧 CLI 沿用 dev-pro 六字段结果契约，格式错误退出码保持为 3。
		ResultMode: executor.ResultModeDevPro,
	})
	return rec, err
}

// normalizeTaskIDs 规范化清单与切片标识：普通任务（两者皆空）与切片任务（两者齐全）之外一律拒绝；
// 旧工具入口用 adhoc 占位表示「无清单与切片」，这里视为未提供，不参与切片视图关联。
func normalizeTaskIDs(listID, sliceID string) (string, string, error) {
	list := strings.TrimSpace(listID)
	slice := strings.TrimSpace(sliceID)
	if strings.EqualFold(list, "adhoc") {
		list = ""
	}
	if strings.EqualFold(slice, "adhoc") {
		slice = ""
	}
	if (list == "") != (slice == "") {
		return "", "", rpc.InvalidParams("listId 与 sliceId 须同时提供或同时省略")
	}
	return list, slice, nil
}

// dispatchPlan 是校验通过的受理参数；预留与启动阶段只读它，不再重复解析请求。
type dispatchPlan struct {
	planning        bool
	assignment      *api.UserAssignment
	agentAssignment *api.AgentAssignment
	desktopAssigned bool
	unavailableTier string
	selection       *taskSelection
	project         string
	tier            string
	modelSource     string
	modelID         string
	reasoning       string
	title           string
	listID          string
	sliceID         string
	prompt          string
	executor        string
	origin          string
	coord           string
	metadata        string
	template        executor.Template
	logFormat       logwatch.Format
	timeout         time.Duration
	timeoutSet      bool
	contract        *executor.ResultContract
	resultMode      string
	resultSchema    string
}

// submitRequest 在读取可变的清单、文件和选型依据之前查重。排队与立即执行共享一次受理。
func (s *dispatchService) submitRequest(ctx context.Context, req dispatchRequest) (api.DispatchRecord, bool, error) {
	req.RequestID = strings.TrimSpace(req.RequestID)
	if req.RequestID != "" {
		if err := validateRequestID(req.RequestID); err != nil {
			return api.DispatchRecord{}, false, err
		}
	}
	project, err := store.NormalizePath(strings.TrimSpace(req.Project))
	if err != nil || strings.TrimSpace(req.Project) == "" {
		return api.DispatchRecord{}, false, rpc.InvalidParams("工作区路径无效")
	}
	req.Project = project
	req.Origin = req.normalizeOrigin()
	req.Metadata, err = normalizeTaskMetadata(req.Metadata)
	if err != nil {
		return api.DispatchRecord{}, false, err
	}
	fingerprint, err := requestFingerprint(req)
	if err != nil {
		return api.DispatchRecord{}, false, rpc.InvalidParams(err.Error())
	}
	// 直至事务提交都持有受理锁，避免同键并发时重复求值或超出队列上限。
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	if req.RequestID != "" {
		prev, err := s.findByRequestKey(ctx, project, req.RequestID)
		if err == nil {
			return s.replayDispatch(ctx, prev, fingerprint)
		}
		if !errors.Is(err, store.ErrNotFound) {
			return api.DispatchRecord{}, false, mapStoreError(err)
		}
	}
	plan, err := s.validateRequest(ctx, req)
	if err != nil {
		return api.DispatchRecord{}, false, err
	}
	return s.reserveAndStart(ctx, plan, req, fingerprint)
}

func (s *dispatchService) replayDispatch(ctx context.Context, prev store.Dispatch, fingerprint string) (api.DispatchRecord, bool, error) {
	if prev.RequestFingerprint != fingerprint {
		return api.DispatchRecord{}, false, rpc.Conflict(fmt.Sprintf("请求键 %s 已用于不同参数的下发", prev.RequestID))
	}
	out, err := s.dispatchWithDecision(ctx, prev)
	return out, false, err
}

func (s *dispatchService) validateRequest(ctx context.Context, req dispatchRequest) (dispatchPlan, error) {
	s.mu.Lock()
	stopped := s.stopped
	s.mu.Unlock()
	if stopped {
		return dispatchPlan{}, rpc.InternalError("服务正在关闭，不接受新的下发")
	}
	if err := validateSelectionRequest(req); err != nil {
		return dispatchPlan{}, err
	}
	project, err := normalizeWorkspace(req.Project)
	if err != nil {
		return dispatchPlan{}, err
	}
	if id := strings.TrimSpace(req.TaskID); id != "" {
		if old := strings.TrimSpace(req.SliceID); old != "" && old != id {
			return dispatchPlan{}, rpc.InvalidParams("taskId 与 sliceId 不一致")
		}
		req.SliceID = id
	}
	prompt := req.Prompt
	if req.legacyPrompt {
		prompt, err = composePrompt(project, req.PromptFile)
		if err != nil {
			return dispatchPlan{}, err
		}
	} else if req.PromptFile != "" || strings.TrimSpace(prompt) == "" {
		prompt, err = resolveTaskPrompt(project, prompt, req.PromptFile)
		if err != nil {
			return dispatchPlan{}, err
		}
	}
	if utf8.RuneCountInString(prompt) > api.TaskMaxPromptLen {
		return dispatchPlan{}, rpc.InvalidParams(fmt.Sprintf("prompt 超过 %d 字上限", api.TaskMaxPromptLen))
	}
	contract, contractErr := normalizeResultContract(req.ResultMode, req.ResultSchema)
	if contractErr != nil {
		return dispatchPlan{}, contractErr
	}

	listID, sliceID, idsErr := normalizeTaskIDs(req.ListID, req.SliceID)
	if idsErr != nil {
		return dispatchPlan{}, idsErr
	}

	title := strings.TrimSpace(req.Title)
	if utf8.RuneCountInString(title) > api.TaskMaxTitleLen {
		return dispatchPlan{}, rpc.InvalidParams(fmt.Sprintf("title 超过 %d 字上限", api.TaskMaxTitleLen))
	}
	if req.TimeoutSec < 0 || req.TimeoutSec > api.TaskMaxTimeoutSec {
		return dispatchPlan{}, rpc.InvalidParams(fmt.Sprintf("timeoutSec 须在 0..%d 之间，实际为 %d", api.TaskMaxTimeoutSec, req.TimeoutSec))
	}
	timeout := time.Duration(api.DefaultDispatchTimeoutSec) * time.Second
	timeoutExplicit := req.TimeoutSec > 0
	if timeoutExplicit {
		timeout = time.Duration(req.TimeoutSec) * time.Second
	}

	metadata, err := attachSourceSessionMetadata(req.Metadata, req.SourceSessionID)
	if err != nil {
		return dispatchPlan{}, err
	}

	// 显式路径在受理前校验合法性；缺省路径依赖运行标识，留到预留阶段再解析。
	if strings.TrimSpace(req.Scratchpad) != "" {
		if _, dirErr := store.NormalizePath(req.Scratchpad); dirErr != nil {
			return dispatchPlan{}, rpc.InvalidParams(dirErr.Error())
		}
	}

	plan := dispatchPlan{
		project: project, title: title, listID: listID, sliceID: sliceID, prompt: prompt,
		origin: req.Origin, metadata: metadata,
		assignment: req.UserAssignment, agentAssignment: req.AgentAssignment,
		timeout:      timeout,
		timeoutSet:   timeoutExplicit,
		contract:     contract,
		resultMode:   contract.Mode(),
		resultSchema: contractResultSchema(contract),
	}
	if err := s.selectTask(ctx, &plan, req); err != nil {
		return dispatchPlan{}, err
	}
	return plan, nil
}

// defaultTaskTitle 由提示词首行生成普通任务的缺省标题，超长截断。
func defaultTaskTitle(prompt string) string {
	first := strings.TrimSpace(prompt)
	if idx := strings.IndexAny(first, "\r\n"); idx >= 0 {
		first = first[:idx]
	}
	first = strings.Join(strings.Fields(first), " ")
	if first == "" {
		return "普通任务"
	}
	if runes := []rune(first); len(runes) > sliceTitleLimit {
		return string(runes[:sliceTitleLimit-1]) + "…"
	}
	return first
}

// normalizeTaskMetadata 校验业务元数据 JSON 并归一化为紧凑文本；空值落 "{}"。
// 拒绝包含服务端保留字段（发起会话、来源、工作区），防止请求体伪造来源。
func normalizeTaskMetadata(raw string) (string, error) {
	text := strings.TrimSpace(raw)
	if text == "" || text == "null" {
		return "{}", nil
	}
	if len(text) > api.TaskMaxMetadataBytes {
		return "", rpc.InvalidParams(fmt.Sprintf("metadata 超过 %d 字节上限", api.TaskMaxMetadataBytes))
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, []byte(text)); err != nil {
		return "", rpc.InvalidParams("metadata 必须是合法 JSON")
	}
	if buf.Len() == 0 || buf.String()[0] != '{' {
		return "", rpc.InvalidParams("metadata 必须是 JSON 对象")
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(buf.Bytes(), &obj); err != nil {
		return "", rpc.InvalidParams("metadata 必须是 JSON 对象")
	}
	if err := rejectSelectionMetadata([]byte(text)); err != nil {
		return "", err
	}
	for k := range obj {
		if isReservedTaskMetadataKey(k) {
			return "", rpc.InvalidParams(fmt.Sprintf("metadata 不允许包含受保护字段 %q", k))
		}
	}
	return buf.String(), nil
}

// reserveAndStart 由持有 persistMu 的受理入口调用，事务提交后才能创建执行句柄。
func (s *dispatchService) reserveAndStart(ctx context.Context, plan dispatchPlan, req dispatchRequest, fingerprint string) (api.DispatchRecord, bool, error) {
	requestID := req.RequestID
	// 队列上限只约束已受理未终结的运行；未配置上限时不排队，直接进入运行态。
	maxConcurrent := s.d.cfg.Get().Dispatch.MaxConcurrent
	initialStatus := store.DispatchStatusRunning
	if maxConcurrent > 0 {
		active, countErr := s.d.dispatches.CountRunningExcluding(ctx, plan.project, "")
		if countErr != nil {
			return api.DispatchRecord{}, false, mapStoreError(countErr)
		}
		// 队列上限的判定与写入都在 persistMu 内完成，并发提交按先后顺序排队。
		if active >= maxConcurrent {
			initialStatus = store.DispatchStatusQueued
		}
	}

	runID, err := newDispatchRunID()
	if err != nil {
		return api.DispatchRecord{}, false, rpc.InternalError(err.Error())
	}
	taskKey := dispatchTaskKey(plan.project, plan.listID, plan.sliceID)
	scratchDir, dirErr := resolveScratchpad(plan.project, req.Scratchpad, plan.listID, plan.sliceID, runID)
	if dirErr != nil {
		return api.DispatchRecord{}, false, dirErr
	}
	if err := os.MkdirAll(scratchDir, 0o700); err != nil {
		return api.DispatchRecord{}, false, rpc.InternalError(fmt.Sprintf("创建下发目录失败：%v", err))
	}
	stem := dispatchFileStem(plan.sliceID, runID)
	logPath := filepath.Join(scratchDir, stem+".log")
	resultPath := filepath.Join(scratchDir, stem+"-result.json")

	timeoutSec := 0
	if plan.timeoutSet {
		timeoutSec = int(plan.timeout / time.Second)
	}
	rec := store.Dispatch{
		RunID:              runID,
		TaskKey:            taskKey,
		WorkspacePath:      plan.project,
		ListID:             plan.listID,
		SliceID:            plan.sliceID,
		Title:              plan.title,
		Tier:               plan.tier,
		LogPath:            logPath,
		ResultPath:         resultPath,
		Status:             initialStatus,
		ExitCode:           -1,
		StartedAt:          time.Now().UnixMilli(),
		RequestID:          requestID,
		RequestFingerprint: fingerprint,
		Origin:             plan.origin,
		Executor:           plan.executor,
		Metadata:           plan.metadata,
		Prompt:             plan.prompt,
		Coord:              plan.coord,
		TimeoutSec:         timeoutSec,
		ResultMode:         plan.resultMode,
		ResultSchema:       plan.resultSchema,
		ModelSource:        plan.modelSource,
		ModelID:            plan.modelID,
		Reasoning:          plan.reasoning,
	}
	if err := s.persistSelection(ctx, &rec, plan.selection); err != nil {
		if errors.Is(err, errChildRunExists) && plan.selection != nil && plan.selection.frozen.ParentRunID != "" {
			if childRec, _, exists, findErr := s.findExistingChildRun(ctx, plan.selection.frozen.ParentRunID); findErr == nil && exists {
				out, decErr := s.dispatchWithDecision(ctx, childRec)
				return out, false, decErr
			}
		}
		if requestID != "" {
			if prev, findErr := s.findByRequestKey(ctx, plan.project, requestID); findErr == nil {
				return s.replayDispatch(ctx, prev, fingerprint)
			}
		}
		return api.DispatchRecord{}, false, mapStoreError(err)
	}
	out := toDispatchRecord(rec, nil)
	plan.selection.frozen.attach(&out)
	s.publishTaskUpdated(rec)
	if rec.Status == store.DispatchStatusQueued {
		// 排队项不创建执行，只计数并等待前序运行回收后推进。
		s.notifyStatus()
		return out, true, nil
	}

	startErr := s.startReservedRun(ctx, rec, plan, false)
	if startErr != nil {
		return api.DispatchRecord{}, true, startErr
	}
	s.notifyStatus()
	return out, true, nil
}

// validateRequestID 按协议校验请求键：只接受约定字符集，拒绝重复参数绕过与非法值。
func validateRequestID(requestID string) error {
	if len([]rune(requestID)) > api.TaskMaxRequestIDLen {
		return rpc.InvalidParams(fmt.Sprintf("requestId 超过 %d 字上限", api.TaskMaxRequestIDLen))
	}
	if ok, _ := regexp.MatchString(api.TaskRequestIDPattern, requestID); !ok {
		return rpc.InvalidParams("requestId 须以字母或数字开头，只含字母数字与 . _ - :")
	}
	return nil
}

// findByRequestKey 按工作区与请求键读取已有回执。
func (s *dispatchService) findByRequestKey(ctx context.Context, workspacePath, requestID string) (store.Dispatch, error) {
	return s.d.dispatches.GetByRequestID(ctx, workspacePath, requestID)
}

// requestFingerprint 只使用提交时的输入。目录、文件内容和服务端推导值可能在重试前改变。
func requestFingerprint(req dispatchRequest) (string, error) {
	req.Project = strings.ToLower(req.Project)
	raw, err := json.Marshal(struct {
		dispatchRequest
		Manual *desktopChoice
	}{req, req.manual})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// dispatchFileStem 返回日志与结果文件的词干：切片任务沿用切片编号，普通任务带运行短标识避免同名覆盖。
func dispatchFileStem(sliceID, runID string) string {
	if strings.TrimSpace(sliceID) != "" {
		return safeFileStem(sliceID)
	}
	return safeFileStem(runID)
}

// dispatchStartParams 是启动一次下发的内部参数集合，供 startRun 分流到 self 或外部执行器。
type dispatchStartParams struct {
	taskKey     string
	project     string
	tier        string
	modelSource string
	modelID     string
	reasoning   string
	title       string
	listID      string
	sliceID     string
	prompt      string
	executor    string
	coord       string
	metadata    string
	template    executor.Template
	logPath     string
	resultPath  string
	logFormat   logwatch.Format
	// timeoutExplicit 表示调用方显式指定了超时，此时优先于模板的 idle_timeout_sec。
	timeoutExplicit bool
	// contract 是本次执行的结果契约；nil 时按记录中的结果模式恢复。
	contract *executor.ResultContract
}

// startReservedRun 在运行记录已持久化后创建实际执行：先登记运行态，再按执行器类型启动。
func (s *dispatchService) startReservedRun(ctx context.Context, rec store.Dispatch, plan dispatchPlan, allowTakeover bool) error {
	now := time.Now()
	run := &dispatchRun{
		runID:          rec.RunID,
		workspacePath:  rec.WorkspacePath,
		timeout:        plan.timeout,
		logPath:        rec.LogPath,
		resultPath:     rec.ResultPath,
		done:           make(chan struct{}),
		startedAt:      now,
		lastActivityAt: now,
	}
	// 外部执行器由 RunExternal 自己打开日志文件并逐行追加，此处只给 self 路径预建句柄，
	// 避免两个句柄同时写同一文件造成内容交错。
	if plan.executor == dispatchExecutorSelf {
		if plan.selection != nil {
			run.selected = plan.selection.frozen.Selected
			tier, err := selfTierName(plan.tier, plan.coord)
			if err != nil {
				return s.failReserved(rec, err, allowTakeover)
			}
			plan.tier = tier
		}
		logFile, openErr := os.OpenFile(rec.LogPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if openErr != nil {
			return s.failReserved(rec, rpc.InternalError(fmt.Sprintf("创建下发日志失败：%v", openErr)), allowTakeover)
		}
		run.logFile = logFile
	}

	// 先登记运行态再创建会话：启动窗口内的 dispatch.cancel 能找到本次运行，
	// 取消原因由 attach 在运行句柄就绪后补发，不会丢失。
	if err := s.registerRun(run); err != nil {
		run.closeLog()
		return s.failReserved(rec, err, allowTakeover)
	}
	fail := func(cause error) error {
		defer s.releaseRun(rec.RunID)
		s.logs.closeStream(run.currentStreamID())
		run.closeLog()
		close(run.done)
		return s.failReserved(rec, cause, allowTakeover)
	}

	_, startErr := s.startRun(ctx, run, dispatchStartParams{
		project:         plan.project,
		taskKey:         rec.TaskKey,
		tier:            plan.tier,
		modelSource:     plan.modelSource,
		modelID:         plan.modelID,
		reasoning:       plan.reasoning,
		title:           plan.title,
		listID:          plan.listID,
		sliceID:         plan.sliceID,
		prompt:          plan.prompt,
		executor:        plan.executor,
		coord:           plan.coord,
		metadata:        plan.metadata,
		template:        plan.template,
		logPath:         rec.LogPath,
		resultPath:      rec.ResultPath,
		logFormat:       plan.logFormat,
		timeoutExplicit: plan.timeoutSet,
		contract:        plan.contract,
	})
	if startErr != nil {
		return fail(startErr)
	}
	s.publishUpdated(rec.RunID)
	return nil
}

// startQueuedRun 把一条排队记录提升为运行态并创建实际执行；取消过的排队项不会走到这里。
func (s *dispatchService) startQueuedRun(ctx context.Context, rec store.Dispatch) error {
	activated, ok, err := s.d.dispatches.MarkActive(ctx, rec.RunID, "", "", rec.Executor, rec.Metadata)
	if err != nil {
		return mapStoreError(err)
	}
	if !ok {
		// 条件更新未命中：排队项已被取消或已被其他路径提升，不再启动执行。
		return nil
	}
	plan := dispatchPlan{
		project:      activated.WorkspacePath,
		tier:         activated.Tier,
		modelSource:  activated.ModelSource,
		modelID:      activated.ModelID,
		reasoning:    activated.Reasoning,
		title:        activated.Title,
		listID:       activated.ListID,
		sliceID:      activated.SliceID,
		prompt:       activated.Prompt,
		executor:     activated.Executor,
		origin:       activated.Origin,
		coord:        activated.Coord,
		metadata:     activated.Metadata,
		resultMode:   activated.ResultMode,
		resultSchema: activated.ResultSchema,
	}
	plan.contract, err = taskExecutorContract(activated)
	if err != nil {
		return s.failReserved(activated, err, true)
	}
	plan.timeout = time.Duration(api.DefaultDispatchTimeoutSec) * time.Second
	plan.timeoutSet = activated.TimeoutSec > 0
	if plan.timeoutSet {
		plan.timeout = time.Duration(activated.TimeoutSec) * time.Second
	}
	frozen := s.optionalSelection(ctx, activated.RunID)
	if key := frozen.Selected; key != nil {
		if key.Executor != plan.executor || key.TierName != plan.tier || key.Coord != plan.coord ||
			key.ModelID != plan.modelID || key.Reasoning != plan.reasoning {
			return s.failReserved(activated, rpc.InternalError("排队记录与受理决策不一致"), true)
		}
		plan.selection = &taskSelection{frozen: frozen}
	} else if plan.executor == "" {
		// 兼容未记录执行器名称的旧排队项。
		plan.executor = dispatchExecutorSelf
	}
	if plan.executor != dispatchExecutorSelf {
		tpl, found, err := executor.LookupTemplate(ctx, s.d.executors, plan.executor)
		if err != nil || !found {
			return s.failReserved(activated, rpc.TierUnavailable("排队任务的执行器模板不可用："+plan.executor), true)
		}
		if frozen.TemplateHash != "" && frozen.TemplateHash != externalTemplateHash(tpl) {
			return s.failReserved(activated, rpc.TierUnavailable("排队任务的执行器模板已变更："+plan.executor), true)
		}
		plan.template = tpl
	}
	plan.logFormat = logFormatOf(plan.template, plan.executor != dispatchExecutorSelf)
	if err := s.syncArchiveStatus(ctx, activated.RunID); err != nil {
		s.logger.Warn("同步排队任务档案失败", "run", activated.RunID, "err", err)
	}
	s.publishTaskUpdated(activated)
	if err := s.startReservedRun(ctx, activated, plan, true); err != nil {
		return err
	}
	s.notifyStatus()
	return nil
}

// startRun 按执行器类型启动后台运行并写入下发记录：
// self 走会话执行器（首例行为不变），外部执行器经统一模板框架启动子进程。
func (s *dispatchService) startRun(ctx context.Context, run *dispatchRun, p dispatchStartParams) (store.Dispatch, error) {
	startCtx := context.WithoutCancel(ctx)
	if p.executor != dispatchExecutorSelf {
		return s.startExternalRun(startCtx, run, p)
	}
	return s.startSelfRun(startCtx, run, p)
}

// startSelfRun 用 MyAgent 会话执行器跑一次已预留记录的下发：会话与执行上下文归 daemon，
// 运行记录在受理阶段已写入，这里只补写会话标识并登记取消句柄（属于 runId）。
func (s *dispatchService) startSelfRun(ctx context.Context, run *dispatchRun, p dispatchStartParams) (store.Dispatch, error) {
	// 日志流先于会话登记：会话的首个事件即可直推给日志窗口。
	if streamID, streamErr := s.logs.openPush(pushStreamParams{
		Path:          run.logPath,
		Title:         p.title,
		WorkspacePath: p.project,
		RunID:         run.runID,
		Format:        logwatch.FormatMyAgent,
	}); streamErr != nil {
		s.logger.Warn("登记下发日志流失败，仅写日志文件", "run", run.runID, "err", streamErr)
	} else {
		run.setStreamID(streamID)
	}

	// 相邻活动信号只保留一个，等待状态由 watch 从会话实时读取。
	activity := make(chan struct{}, 1)
	opts := executorRunOptions{
		Dispatch:      run,
		WorkspacePath: p.project,
		Tier:          p.tier,
		ModelSource:   p.modelSource,
		ModelID:       p.modelID,
		Reasoning:     p.reasoning,
		Title:         p.title,
		TaskID:        p.taskKey,
		Prompt:        p.prompt,
		Contract:      p.contract,
		OnActivity: func(sig activitySignal) {
			snippet := ""
			if sig.IsDelta {
				snippet = sig.Delta
			} else if !sig.WaitChanged {
				snippet = sig.Event.Type
			}
			run.touchActivity(snippet)
			select {
			case activity <- struct{}{}:
			default:
			}
			// 流式增量只用于重置空闲计时器：完整正文随 message.assistant 事件成行落盘，
			// 日志流只推送真正写入日志文件的行，避免窗口出现与文件不一致的内容。
			if !sig.IsDelta && !sig.WaitChanged {
				s.appendEvent(run, sig.Event)
			}
		},
	}
	created, prepErr := s.sessions.prepareTaskSelfSession(ctx, opts)
	if prepErr != nil {
		return store.Dispatch{}, prepErr
	}
	// 会话标识在启动首轮前写回运行记录，重连查询即可看到该运行归属的会话。
	if err := s.d.dispatches.SetSessionID(ctx, run.runID, created.ID); err != nil {
		return store.Dispatch{}, mapStoreError(err)
	}
	handle, startErr := s.sessions.startPreparedExecutor(ctx, created, opts)
	if startErr != nil {
		return store.Dispatch{}, startErr
	}
	run.attach(run.currentStreamID(), handle)
	rec, err := s.d.dispatches.Get(ctx, run.runID)
	if err != nil {
		handle.Cancel()
		return store.Dispatch{}, mapStoreError(err)
	}

	go func() {
		// 计数与登记表由 releaseRun 统一交回，可重复调用：
		// finalize 已在终态收尾时提前撤销登记，此处不会再减计数。
		defer s.releaseRun(run.runID)
		defer close(run.done)
		s.watch(run, handle, activity)
	}()
	return rec, nil
}

// startExternalRun 用 executor_templates 表的模板启动外部执行器子进程，
// 复用进程树、空闲计时与 logwatch.Follower 直推，并按任务结果契约决定是否注入 schema。
func (s *dispatchService) startExternalRun(ctx context.Context, run *dispatchRun, p dispatchStartParams) (store.Dispatch, error) {
	// 未显式指定超时且模板声明了 idle_timeout_sec 时按模板取值，与 RunExternal 的缺省一致。
	if !p.timeoutExplicit {
		if tplTimeout := externalIdleTimeout(p.template); tplTimeout > 0 {
			run.timeout = tplTimeout
		}
	}
	schemaPath, preparedPrompt, err := prepareExternalExecution(run.logPath, p.template, p.prompt, p.contract)
	if err != nil {
		return store.Dispatch{}, err
	}

	// 日志流先于子进程登记：执行器输出即可直推给日志窗口。
	if streamID, streamErr := s.logs.openPush(pushStreamParams{
		Path:          run.logPath,
		Title:         p.title,
		WorkspacePath: p.project,
		RunID:         run.runID,
		Format:        p.logFormat,
	}); streamErr != nil {
		s.logger.Warn("登记下发日志流失败，仅写日志文件", "run", run.runID, "err", streamErr)
	} else {
		run.setStreamID(streamID)
	}

	rec, err := s.d.dispatches.Get(ctx, run.runID)
	if err != nil {
		return store.Dispatch{}, mapStoreError(err)
	}

	runState, cancel := context.WithCancel(ctx)
	run.attachCancel(cancel)

	// 外部执行器输出逐行由 RunExternal 落盘，并经 Follower 直推给日志窗口；
	// 直推用的跟随器取自已登记的日志流，未登记时留空（窗口改走 logwatch.tail 读文件）。
	var follower *logwatch.Follower
	if f, ok := s.logs.followerOf(run.currentStreamID()); ok {
		follower = f
	}

	go func() {
		// 计数与登记表由 releaseRun 统一交回，可重复调用。
		defer s.releaseRun(run.runID)
		defer close(run.done)
		defer cancel()
		outcome, runErr := executor.RunExternal(runState, executor.ExternalRequest{
			Kind: executor.ExternalKind(p.executor),
			// 使用准备提示词与结果契约时已核对的模板，仓库仍供 WSL 查找内层程序。
			Template:     (*store.ExecutorTemplateConfig)(&p.template),
			Templates:    s.d.executors,
			Coord:        externalArguments(p.executor, p.coord),
			ProjectDir:   p.project,
			Prompt:       preparedPrompt,
			SchemaPath:   schemaPath,
			Slice:        p.sliceID,
			LogPath:      run.logPath,
			ResultPath:   run.resultPath,
			IdleTimeout:  run.timeout,
			OnLine:       func(line string) { run.touchActivity(line) },
			Follower:     follower,
			Contract:     p.contract,
			OnProbeReady: func(probe func(ctx context.Context) executor.ProcessProbeResult) { run.setExternalProbe(probe) },
		})
		run.setExternalProbe(nil)
		run.setExternal(outcome, runErr)
		s.finalizeExternal(run, outcome, runErr)
	}()
	return rec, nil
}

// finalizeExternal 判定外部执行器的终态、按 S02 统一结果策略落盘并写回 dispatches 表，
// 区分命令启动失败（exit 2）、进程异常退出/超时/取消（exit 2）与结果缺失/格式校验失败（exit 3）。
func (s *dispatchService) finalizeExternal(run *dispatchRun, outcome *executor.ExternalOutcome, runErr error) {
	finish := store.DispatchFinish{FinishedAt: time.Now().UnixMilli()}

	switch reason := run.cancelReason(); {
	case reason == dispatchReasonTimeout:
		finish.Status = store.DispatchStatusTimeout
		finish.ExitCode = dispatchExitAbnormal
		finish.ErrorMessage = fmt.Sprintf("空闲超时：%s 内无执行器输出", run.timeout.String())
	case reason != "":
		finish.Status = store.DispatchStatusCancelled
		finish.ExitCode = dispatchExitAbnormal
		finish.ErrorMessage = "下发被取消"
	case runErr != nil:
		finish.Status = store.DispatchStatusFailed
		finish.ExitCode = dispatchExitAbnormal
		finish.ErrorMessage = runErr.Error()
	case outcome == nil:
		finish.Status = store.DispatchStatusFailed
		finish.ExitCode = dispatchExitAbnormal
		finish.ErrorMessage = "外部执行器未返回结果"
	case outcome.TimedOut:
		finish.Status = store.DispatchStatusTimeout
		finish.ExitCode = dispatchExitAbnormal
		finish.ErrorMessage = outcome.Err.Error()
	case outcome.Cancelled:
		finish.Status = store.DispatchStatusCancelled
		finish.ExitCode = dispatchExitAbnormal
		finish.ErrorMessage = "下发被取消"
	case outcome.Err != nil:
		finish.Status = store.DispatchStatusFailed
		if isResultRejection(outcome.Err) {
			finish.ExitCode = dispatchExitBadResult
		} else {
			finish.ExitCode = dispatchExitAbnormal
		}
		finish.ErrorMessage = outcome.Err.Error()
	default:
		s.finalizeResult(run, outcome.Outcome, &finish)
	}

	// 结果与终态先持久化，再通知并回收 WIP；写回失败不发布成功事件。
	s.finishRun(run, finish, externalStderrDetail(outcome, runErr))
}

// externalIdleTimeout 返回模板声明的空闲超时；未声明时返回 0 表示沿用下发的超时设置。
func externalIdleTimeout(tpl executor.Template) time.Duration {
	if tpl.IdleTimeoutSec > 0 {
		return time.Duration(tpl.IdleTimeoutSec) * time.Second
	}
	return 0
}

// logFormatOf 返回本次下发日志流使用的解析格式：self 路径固定为 myagent，
// 外部执行器按模板 log_format 映射，映射失败时退回 auto 并记一条告警。
func logFormatOf(tpl executor.Template, external bool) logwatch.Format {
	if !external {
		return logwatch.FormatMyAgent
	}
	format, err := executor.LogFormatOf(tpl)
	if err != nil {
		return logwatch.FormatAuto
	}
	return format
}

// ensureResultSchema 把结果 schema 落到 scratchpad，返回其路径供模板的 {schema} 占位符使用。
// 已存在且内容一致时直接复用，避免并发下发互相覆盖。
func ensureResultSchema(dir string) (string, error) {
	path := filepath.Join(dir, dispatchSchemaFile)
	if raw, err := os.ReadFile(path); err == nil && string(raw) == resultSchemaJSON {
		return path, nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("创建结果 schema 目录失败：%v", err)
	}
	if err := os.WriteFile(path, []byte(resultSchemaJSON), 0o600); err != nil {
		return "", fmt.Errorf("写入结果 schema 失败：%v", err)
	}
	return path, nil
}

// resolveScratchpad 归一化下发目录；为空时按「数据根目录/scratchpad/清单-切片」补齐，
// 使 dispatch 原生工具不必要求调用方指定落盘位置。
// 旧 CLI 显式路径照旧原样归一化；缺省路径按「工作区键/任务键/运行标识」隔离，
// 不再只依赖项目末级目录或 adhoc 占位，避免不同工作区同名任务共用日志与结果。
func resolveScratchpad(project, raw, listID, sliceID, runID string) (string, error) {
	value := strings.TrimSpace(raw)
	if value != "" {
		dir, err := store.NormalizePath(value)
		if err != nil {
			return "", rpc.InvalidParams(err.Error())
		}
		return dir, nil
	}
	wsKey, err := workspaceScratchKey(project)
	if err != nil {
		return "", err
	}
	taskKey := taskScratchKey(listID, sliceID)
	dir, err := store.NormalizePath(filepath.Join(paths.Home(), "scratchpad", wsKey, taskKey, safeFileStem(runID)))
	if err != nil {
		return "", rpc.InvalidParams(err.Error())
	}
	return dir, nil
}

// workspaceScratchKey 把工作目录映射为可读且唯一的缺省目录名：末级目录加短哈希，
// 避免仅凭末级目录导致不同路径下的同名工作区串台。
func workspaceScratchKey(project string) (string, error) {
	norm, err := store.NormalizePath(project)
	if err != nil {
		return "", rpc.InvalidParams(err.Error())
	}
	base := safeFileStem(filepath.Base(norm))
	sum := sha1.Sum([]byte(strings.ToLower(norm)))
	return base + "-" + hex.EncodeToString(sum[:4]), nil
}

// taskScratchKey 返回任务键的目录名；普通任务（无清单与切片）使用 general 目录。
func taskScratchKey(listID, sliceID string) string {
	list := strings.TrimSpace(listID)
	slice := strings.TrimSpace(sliceID)
	if list == "" && slice == "" {
		return "general"
	}
	if list == "" {
		list = "general"
	}
	if slice == "" {
		slice = "general"
	}
	return safeFileStem(list) + "-" + safeFileStem(slice)
}

// dispatchStatusResult 是 dispatch 原生工具 status 动作的返回摘要。
type dispatchStatusResult struct {
	Record api.DispatchRecord
	// Final 表示该运行已进入终态（记录不是 running）。
	Final bool
}

// cancelRun 取消一条运行中的下发并返回其当前记录，供 dispatch 原生工具的 cancel 动作用。
func (s *dispatchService) cancelRun(ctx context.Context, runID string) (api.DispatchRecord, error) {
	return s.cancel(ctx, api.DispatchCancelParams{RunID: runID})
}

// submitExternalOrSelf 提交一次下发（prompt 已就绪），供 dispatch 原生工具的后端适配使用。
func (s *dispatchService) submitExternalOrSelf(ctx context.Context, req dispatchRequest) (api.DispatchRecord, error) {
	req.manual = nil
	rec, _, err := s.submitRequest(ctx, req)
	return rec, err
}

// registerRun 登记一条下发运行态并计入等待计数；
// 登记与计数在同一把锁内完成，Stop 的等待因此不会漏掉刚登记的下发。
func (s *dispatchService) registerRun(run *dispatchRun) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return rpc.InternalError("服务正在关闭，不接受新的下发")
	}
	s.runs[run.runID] = run
	s.wg.Add(1)
	return nil
}

// releaseRun 撤销一条下发运行态的登记并交回运行计数，可重复调用：
// 仅首次调用真正减计数，避免终态收尾与启动失败路径重复 Done 导致计数为负。
func (s *dispatchService) releaseRun(runID string) bool {
	s.mu.Lock()
	_, ok := s.runs[runID]
	delete(s.runs, runID)
	s.mu.Unlock()
	if !ok {
		return false
	}
	s.wg.Done()
	return true
}

// cancel 取消一条运行中的下发；终态由 dispatch.finished 事件通知。
func (s *dispatchService) cancel(ctx context.Context, p api.DispatchCancelParams) (api.DispatchRecord, error) {
	runID := strings.TrimSpace(p.RunID)
	if runID == "" {
		return api.DispatchRecord{}, rpc.InvalidParams("runId 不能为空")
	}
	// 从排队转为运行到句柄登记之间不能按排队项取消，否则已终结的任务仍会启动。
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	s.mu.Lock()
	run := s.runs[runID]
	s.mu.Unlock()

	// 排队项没有执行句柄：条件更新为取消，后续队列推进不会再启动它。
	if run == nil {
		rec, getErr := s.d.dispatches.Get(ctx, runID)
		if getErr != nil {
			return api.DispatchRecord{}, mapDispatchGetError(getErr, runID)
		}
		if rec.Status == store.DispatchStatusQueued {
			cancelled, ok, cancelErr := s.d.dispatches.FinishIfActive(ctx, runID, store.DispatchFinish{
				Status:       store.DispatchStatusCancelled,
				ExitCode:     dispatchExitAbnormal,
				ErrorMessage: "排队任务被取消",
				FinishedAt:   time.Now().UnixMilli(),
			})
			if cancelErr != nil {
				return api.DispatchRecord{}, mapStoreError(cancelErr)
			}
			if ok {
				s.publishTaskUpdated(cancelled)
				s.d.bus.Publish(api.TopicDispatchUpdated, toDispatchRecord(cancelled, readResultJSON(cancelled.ResultPath)))
				s.publishTaskFinished(cancelled, store.DispatchFinish{
					Status:       cancelled.ResultStatus,
					ExitCode:     cancelled.ExitCode,
					ErrorMessage: cancelled.ErrorMessage,
				})
				s.notifyStatus()
			}
			return s.dispatchWithDecision(ctx, cancelled)
		}
		return s.dispatchWithDecision(ctx, rec)
	}

	run.cancelHandle(dispatchReasonCancelled)
	rec, err := s.d.dispatches.Get(ctx, runID)
	if err != nil {
		return api.DispatchRecord{}, mapDispatchGetError(err, runID)
	}
	return s.dispatchWithDecision(ctx, rec)
}

// list 按工作目录倒序返回下发记录。
func (s *dispatchService) list(ctx context.Context, p api.DispatchListParams) (api.DispatchListResult, error) {
	if strings.TrimSpace(p.WorkspacePath) == "" {
		return api.DispatchListResult{}, rpc.InvalidParams("workspacePath 不能为空")
	}
	wsPath, err := store.NormalizePath(p.WorkspacePath)
	if err != nil {
		return api.DispatchListResult{}, rpc.InvalidParams(err.Error())
	}
	items, err := s.d.dispatches.ListByWorkspace(ctx, wsPath)
	if err != nil {
		return api.DispatchListResult{}, mapStoreError(err)
	}
	res := api.DispatchListResult{Items: make([]api.DispatchRecord, 0, len(items))}
	for _, item := range items {
		res.Items = append(res.Items, toDispatchRecord(item, nil))
	}
	return res, nil
}

// get 返回单条下发记录，并附上结果文件原文与最新有效评价。
func (s *dispatchService) get(ctx context.Context, p api.DispatchGetParams) (api.DispatchRecord, error) {
	runID := strings.TrimSpace(p.RunID)
	if runID == "" {
		return api.DispatchRecord{}, rpc.InvalidParams("runId 不能为空")
	}
	rec, err := s.d.dispatches.Get(ctx, runID)
	if err != nil {
		return api.DispatchRecord{}, mapDispatchGetError(err, runID)
	}
	out, err := s.dispatchWithDecision(ctx, rec)
	if err != nil {
		return api.DispatchRecord{}, err
	}
	s.attachDispatchReview(ctx, &out)
	return out, nil
}

// appendEvent 把一条会话事件写入下发日志并直推给日志跟随流。
func (s *dispatchService) appendEvent(run *dispatchRun, ev session.Event) {
	raw, err := json.Marshal(ev)
	if err != nil {
		s.logger.Warn("编码下发日志行失败", "run", run.runID, "seq", ev.Seq, "err", err)
		return
	}

	run.mu.Lock()
	streamID := run.streamID
	if run.logFile != nil {
		if _, writeErr := run.logFile.Write(append(raw, '\n')); writeErr != nil {
			s.logger.Warn("写入下发日志失败", "run", run.runID, "err", writeErr)
		}
	}
	run.mu.Unlock()

	if streamID != "" {
		s.logs.pushLine(streamID, string(raw))
	}
}

// watch 等待会话结束，同时按会话活动重置空闲超时计时器；不设总时长上限。
func (s *dispatchService) watch(run *dispatchRun, handle *executorRun, activity <-chan struct{}) {
	timer := time.NewTimer(run.timeout)
	defer timer.Stop()
	stopC := s.stopCh

	for {
		select {
		case <-handle.Done():
			s.finalize(run, handle)
			return
		case <-activity:
			// 信号允许合并，每次读取全部挂起项，最后一个应答才恢复空闲计时。
			if handle.run.pendingStatus() != store.SessionStatusRunning || handle.run.ctx.Err() != nil {
				timer.Stop()
			} else {
				timer.Reset(run.timeout)
			}
		case <-timer.C:
			// 定时器与用户等待可能同时就绪，不能用旧的到期信号取消新恢复的执行。
			if handle.run.pendingStatus() != store.SessionStatusRunning || handle.run.ctx.Err() != nil {
				continue
			}
			select {
			case <-activity:
				timer.Reset(run.timeout)
				continue
			default:
			}
			run.setReason(dispatchReasonTimeout)
			s.logger.Warn("下发空闲超时，取消会话", "run", run.runID, "timeout", run.timeout.String())
			handle.Cancel()
		case <-stopC:
			// 服务关闭只走一次取消，之后等会话收尾。
			stopC = nil
			run.setReason(dispatchReasonStopping)
			handle.Cancel()
		}
	}
}

// finalize 判定退出码、落盘结果文件、写回 dispatches 表并广播终态事件。
func (s *dispatchService) finalize(run *dispatchRun, handle *executorRun) {
	outcome, runErr := handle.Outcome()
	finish := store.DispatchFinish{FinishedAt: time.Now().UnixMilli()}

	switch reason := run.cancelReason(); {
	case reason == dispatchReasonTimeout:
		finish.Status = store.DispatchStatusTimeout
		finish.ExitCode = dispatchExitAbnormal
		finish.ErrorMessage = fmt.Sprintf("空闲超时：%s 内无会话事件", run.timeout.String())
	case reason != "":
		finish.Status = store.DispatchStatusCancelled
		finish.ExitCode = dispatchExitAbnormal
		finish.ErrorMessage = "下发被取消"
	case runErr != nil:
		finish.Status = store.DispatchStatusFailed
		finish.ErrorMessage = runErr.Error()
		if isResultRejection(runErr) {
			finish.ExitCode = dispatchExitBadResult
		} else {
			finish.ExitCode = dispatchExitAbnormal
		}
	default:
		s.finalizeResult(run, outcome, &finish)
	}

	// 结果与终态先持久化，再通知并回收 WIP；写回失败不发布成功事件。
	s.finishRun(run, finish, stderrDetail(runErr))
}

// finishRun 是两类执行器共用的收尾：条件更新终态、回收 WIP 只释放一次、再广播事件并推进队列。
// 持久化失败时保留运行登记等待恢复流程，不把未落库的结果当作成功事件发布。
func (s *dispatchService) finishRun(run *dispatchRun, finish store.DispatchFinish, stderr string) {
	rec, updated, err := s.d.dispatches.FinishIfActive(context.Background(), run.runID, finish)
	if err != nil {
		// 终态写库失败：释放执行资源与 WIP，保留原 runId，唤醒等待者防止 task.wait 死等，不发布成功事件。
		s.logger.Warn("写回下发终态失败，不发布终态事件", "run", run.runID, "err", err)
		run.closeLog()
		s.releaseRun(run.runID)
		s.notifyWaiters(run.runID)
		s.triggerQueued(run.workspacePath)
		s.notifyStatus()
		return
	}
	run.closeLog()
	if !updated {
		// 记录已由其他路径终结（取消或恢复），只回收运行登记，不重复发布终态。
		s.releaseRun(run.runID)
		s.notifyWaiters(run.runID)
		s.triggerQueued(rec.WorkspacePath)
		s.notifyStatus()
		return
	}
	// 先同步任务档案终态，再登记待接管标记，保证原事务完成后才触发自动接管且等待方不会提前返回。
	s.archiveFinished(rec.RunID)
	shouldTakeover := s.prepareTerminalTakeover(context.Background(), rec, retryTriggerAutoTerminal)
	if shouldTakeover {
		if refreshed, getErr := s.d.dispatches.Get(context.Background(), rec.RunID); getErr == nil {
			rec = refreshed
		}
	}
	s.publishTaskUpdated(rec)
	// 标记托管日志流已完成，纳入有限容量 LRU/TTL 回收池：客户端短期仍可回看，显式关闭或超限时立即释放。
	if s.logs != nil {
		s.logs.markRunFinished(rec.RunID)
	}
	// 登记表在终态事件广播前撤销：WIP 计数与状态栏随之立刻回落。
	s.releaseRun(run.runID)

	s.d.bus.Publish(api.TopicDispatchUpdated, toDispatchRecord(rec, readResultJSON(run.resultPath)))
	s.d.bus.Publish(api.TopicDispatchFinished, api.DispatchFinishedEvent{
		RunID:        rec.RunID,
		ExitCode:     finish.ExitCode,
		Status:       finish.ResultStatus,
		FilesChanged: finish.FilesChanged,
		LogPath:      run.logPath,
		ResultPath:   run.resultPath,
		ElapsedSec:   rec.ElapsedSec,
		Error:        finish.ErrorMessage,
		StderrDetail: stderr,
	})
	s.publishTaskFinished(rec, finish)
	if shouldTakeover {
		s.launchAutoTakeover(taskRetryRequest{
			WorkspacePath: rec.WorkspacePath,
			ParentRunID:   rec.RunID,
			trigger:       retryTriggerAutoTerminal,
		})
	}
	s.triggerQueued(rec.WorkspacePath)
	s.notifyStatus()
}

// publishTaskFinished 发布 task.finished，供通用任务入口按 runId 跟踪终态，同时唤醒挂起等待者。
func (s *dispatchService) publishTaskFinished(rec store.Dispatch, finish store.DispatchFinish) {
	s.d.bus.Publish(api.TopicTaskFinished, api.TaskFinishedEvent{
		DispatchFinishedEvent: api.DispatchFinishedEvent{
			RunID:        rec.RunID,
			ExitCode:     finish.ExitCode,
			Status:       finish.ResultStatus,
			FilesChanged: finish.FilesChanged,
			LogPath:      rec.LogPath,
			ResultPath:   rec.ResultPath,
			ElapsedSec:   rec.ElapsedSec,
			Error:        finish.ErrorMessage,
		},
		RequestID:   rec.RequestID,
		StatusFinal: rec.Status,
	})
	s.notifyWaiters(rec.RunID)
}

// publishTaskUpdated 发布 task.updated，携带最新任务记录。
func (s *dispatchService) publishTaskUpdated(rec store.Dispatch) {
	if !api.TaskStatusActive(rec.Status) {
		s.archiveFinished(rec.RunID)
	}
	s.d.bus.Publish(api.TopicTaskUpdated, api.TaskUpdatedEvent{
		Record: toTaskRecord(rec, nil, false),
	})
}

// triggerQueued 在前序运行回收后按先后顺序推进排队项；没有排队项时立即返回。
func (s *dispatchService) triggerQueued(workspacePath string) {
	if strings.TrimSpace(workspacePath) == "" {
		return
	}
	go s.advanceQueue(workspacePath)
}

// stderrDetail 把执行器错误压成可展示的一行详情；无错误时为空串。
// self 执行器不产生子进程 stderr，此处以运行错误的文本作为等价详情。
func stderrDetail(err error) string {
	if err == nil {
		return ""
	}
	text := strings.Join(strings.Fields(err.Error()), " ")
	const limit = 300
	if runes := []rune(text); len(runes) > limit {
		return string(runes[:limit]) + "…"
	}
	return text
}

// finalizeResult 把文本或校验后的结果对象交给结果持久化路径：
// 文本模式写入最终正文并视为执行成功；结构化模式写入校验后的对象，
// 执行成功（done）与业务完成（ResultStatus 为 done/partial/blocked）分开记录。
func (s *dispatchService) finalizeResult(run *dispatchRun, outcome *executor.Outcome, finish *store.DispatchFinish) {
	if outcome == nil {
		finish.Status = store.DispatchStatusFailed
		finish.ExitCode = dispatchExitBadResult
		finish.ErrorMessage = "结果缺失或不符合 schema"
		return
	}
	var (
		raw []byte
		err error
	)
	if outcome.Mode == executor.ResultModeText {
		raw, err = json.Marshal(outcome.Text)
	} else {
		raw, err = json.MarshalIndent(outcome.Raw, "", "  ")
	}
	if err != nil {
		finish.Status = store.DispatchStatusFailed
		finish.ExitCode = dispatchExitBadResult
		finish.ErrorMessage = fmt.Sprintf("编码结果失败：%v", err)
		return
	}
	raw = append(raw, '\n')
	if err := writeRawResultFile(run.resultPath, raw); err != nil {
		finish.Status = store.DispatchStatusFailed
		finish.ExitCode = dispatchExitAbnormal
		finish.ErrorMessage = fmt.Sprintf("写入结果文件失败：%v", err)
		return
	}
	finish.Status = store.DispatchStatusDone
	finish.ExitCode = dispatchExitDone
	if outcome.Mode != executor.ResultModeText {
		status, filesChanged := executor.BusinessSummary(outcome)
		finish.ResultStatus = status
		finish.FilesChanged = filesChanged
	}
}

// publishUpdated 读取最新记录并发布 dispatch.updated。
func (s *dispatchService) publishUpdated(runID string) {
	rec, err := s.d.dispatches.Get(context.Background(), runID)
	if err != nil {
		s.logger.Warn("读取下发记录失败", "run", runID, "err", err)
		return
	}
	s.d.bus.Publish(api.TopicDispatchUpdated, toDispatchRecord(rec, readResultJSON(rec.ResultPath)))
}

// isResultRejection 判断错误是否来自结果缺失或结构化结果校验失败，用于区分退出码 3 与 2。
func isResultRejection(err error) bool {
	return errors.Is(err, executor.ErrInvalidResult) ||
		errors.Is(err, executor.ErrNoJSONObject) ||
		errors.Is(err, executor.ErrMissingResult)
}

// composePrompt 读取 prompt 文件并在末尾追加结构化输出契约。
func composePrompt(project, promptFile string) (string, error) {
	path := strings.TrimSpace(promptFile)
	if path == "" {
		return "", rpc.InvalidParams("promptFile 不能为空")
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(project, path)
	}
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return "", rpc.InvalidParams(fmt.Sprintf("prompt 文件不存在：%s", path))
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", rpc.InternalError(fmt.Sprintf("读取 prompt 文件失败：%v", err))
	}
	body := strings.TrimSpace(string(raw))
	if body == "" {
		return "", rpc.InvalidParams(fmt.Sprintf("prompt 文件为空：%s", path))
	}
	return body + "\n\n" + dispatchSchemaNotice + "\n" + executor.DescribeSchema() + "\n", nil
}

// writeRawResultFile 把结果原文写入结果文件，先写临时文件再改名覆盖。
func writeRawResultFile(path string, raw []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

// readResultJSON 读取结果文件原文；文件不存在或读取失败时返回 nil。
func readResultJSON(path string) json.RawMessage {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil || !json.Valid(raw) {
		return nil
	}
	return json.RawMessage(raw)
}

// dispatchTaskKey 返回任务身份「项目名/清单编号/切片编号」。
// 清单与切片齐全时沿用旧格式以保持切片视图关联；普通任务（无完整清单与切片标识）
// 以工作区短哈希加任务标题摘要生成，避免不同项目或不同普通任务共用同一身份。
func dispatchTaskKey(project, listID, sliceID string) string {
	list := strings.TrimSpace(listID)
	slice := strings.TrimSpace(sliceID)
	if list != "" && slice != "" {
		return filepath.Base(project) + "/" + list + "/" + slice
	}
	return ordinaryTaskKey(project, list, slice)
}

// ordinaryTaskKey 为无完整清单与切片标识的任务生成工作区内唯一的任务身份：
// 取工作区路径摘要，不含项目末级目录名，避免不同路径下的同名工作区撞车。
func ordinaryTaskKey(project, listID, sliceID string) string {
	norm := strings.ToLower(strings.TrimSpace(project))
	if resolved, err := store.NormalizePath(project); err == nil {
		norm = strings.ToLower(resolved)
	}
	sum := sha1.Sum([]byte(norm))
	key := "task-" + hex.EncodeToString(sum[:4])
	if listID != "" || sliceID != "" {
		key += "/" + safeFileStem(listID) + "/" + safeFileStem(sliceID)
	}
	return key
}

// safeFileStem 把切片编号规整为可用作文件名的词干，去掉路径分隔符与保留字符。
func safeFileStem(id string) string {
	replacer := strings.NewReplacer(`\`, "_", "/", "_", ":", "_", "*", "_", "?", "_", `"`, "_", "<", "_", ">", "_", "|", "_")
	stem := strings.TrimSpace(replacer.Replace(id))
	stem = strings.ReplaceAll(stem, "..", "_")
	if stem == "" || stem == "." {
		return "slice"
	}
	return stem
}

// toDispatchRecord 把索引记录转换为对外结构；resultJSON 非空时填入结果原文。
func toDispatchRecord(d store.Dispatch, resultJSON json.RawMessage) api.DispatchRecord {
	rec := api.DispatchRecord{
		RunID:         d.RunID,
		TaskKey:       d.TaskKey,
		WorkspacePath: d.WorkspacePath,
		ListID:        d.ListID,
		SliceID:       d.SliceID,
		Title:         d.Title,
		Tier:          d.Tier,
		SessionID:     d.SessionID,
		LogPath:       d.LogPath,
		ResultPath:    d.ResultPath,
		Status:        d.Status,
		ExitCode:      d.ExitCode,
		FilesChanged:  d.FilesChanged,
		ResultStatus:  d.ResultStatus,
		ErrorMessage:  d.ErrorMessage,
		StartedAt:     d.StartedAt,
		FinishedAt:    d.FinishedAt,
		ElapsedSec:    d.ElapsedSec,
		ResultJSON:    resultJSON,
		RequestID:     d.RequestID,
		Origin:        d.Origin,
		Executor:      d.Executor,
		Seq:           d.Seq,
	}
	if meta := strings.TrimSpace(d.Metadata); meta != "" && meta != "{}" && json.Valid([]byte(meta)) {
		rec.Metadata = json.RawMessage(meta)
	}
	return rec
}

// toTaskRecord 把索引记录转换为通用任务对外结构；reused 表示命中已有请求键回执。
func toTaskRecord(d store.Dispatch, resultJSON json.RawMessage, reused bool) api.TaskRecord {
	rec := api.TaskRecord{
		RunID:              d.RunID,
		TaskKey:            d.TaskKey,
		WorkspacePath:      d.WorkspacePath,
		ListID:             d.ListID,
		SliceID:            d.SliceID,
		Title:              d.Title,
		Tier:               d.Tier,
		SessionID:          d.SessionID,
		LogPath:            d.LogPath,
		ResultPath:         d.ResultPath,
		Status:             d.Status,
		ExitCode:           d.ExitCode,
		FilesChanged:       d.FilesChanged,
		ResultStatus:       d.ResultStatus,
		ErrorMessage:       d.ErrorMessage,
		StartedAt:          d.StartedAt,
		FinishedAt:         d.FinishedAt,
		ElapsedSec:         d.ElapsedSec,
		ResultJSON:         resultJSON,
		RequestID:          d.RequestID,
		RequestFingerprint: d.RequestFingerprint,
		Origin:             d.Origin,
		Executor:           d.Executor,
		Seq:                d.Seq,
		Reused:             reused,
	}
	if meta := strings.TrimSpace(d.Metadata); meta != "" && meta != "{}" && json.Valid([]byte(meta)) {
		rec.Metadata = json.RawMessage(meta)
	}
	return rec
}

// newDispatchRunID 返回形如 20261211-101500-1a2b3c4d 的下发标识。
func newDispatchRunID() (string, error) {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("生成下发 ID 失败: %w", err)
	}
	return time.Now().Format("20060102-150405") + "-" + hex.EncodeToString(b[:]), nil
}
