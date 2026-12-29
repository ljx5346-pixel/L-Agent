package daemon

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/approval"
	"github.com/ljx5346-pixel/L-Agent/internal/buildinfo"
	"github.com/ljx5346-pixel/L-Agent/internal/core"
	"github.com/ljx5346-pixel/L-Agent/internal/executor"
	"github.com/ljx5346-pixel/L-Agent/internal/llm"
	"github.com/ljx5346-pixel/L-Agent/internal/mcp"
	"github.com/ljx5346-pixel/L-Agent/internal/providers/aggregate"
	pcore "github.com/ljx5346-pixel/L-Agent/internal/providers/core"
	"github.com/ljx5346-pixel/L-Agent/internal/providers/gateway"
	"github.com/ljx5346-pixel/L-Agent/internal/providers/ledger"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
	"github.com/ljx5346-pixel/L-Agent/internal/session"
	"github.com/ljx5346-pixel/L-Agent/internal/skills"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
	"github.com/ljx5346-pixel/L-Agent/internal/tools"
)

// baseSystemPrompt 是系统提示的基础约束段，位于用户级与项目级说明、技能索引之前。
const baseSystemPrompt = `你是 MyAgent，一个运行在本机 Windows 上的通用编程 Agent。
工作目录由会话配置给出，工具中的相对路径以该目录为基准。
工具使用约定：
- 读取文件优先用 read，搜索文件内容优先用 grep，按路径模式查找文件优先用 glob；
- 修改文件前先用 read 确认现状，优先用 edit 精确替换，避免整份覆盖；
- 构建、运行程序或组合命令用 shell，通常省略解释器参数，由工具优先选择 pwsh，耗时较长的命令先说明预期耗时；
- 需要用户决策时使用 ask_user，不要自行假定；
- 多步任务用 todo 维护进度，完成后同步更新。
硬性禁止：不得连接远程服务器、不得执行部署或发布脚本、不得改写 git 历史——这些操作只能由主 Agent 实施。`

// 会话模式的中文标签，用于系统提示与审批块标题行。
const (
	labelInteractive = "交互会话"
	labelExecutor    = "执行器"
	labelSubagent    = "子会话"
)

// statusFieldTasks 是状态栏中会话运行数量字段的键，与 M0 占位字段一致。
const statusFieldTasks = "tasks"

// pendingApproval 是一条挂起中的工具审批：请求内容供重拉与展示，通道接收用户决策。
type pendingApproval struct {
	req api.ApprovalRequest
	ch  chan string
}

// pendingQuestion 是一条挂起中的 ask_user 提问：请求内容供重拉与展示，通道接收用户回答。
type pendingQuestion struct {
	req api.QuestionRequest
	ch  chan string
}

// activitySignal 的等待状态变更只唤醒计时器，不写入日志流。
type activitySignal struct {
	WaitChanged bool
	// Event 是本次追加的会话事件；流式增量时为零值。
	Event session.Event
	// Delta 是本次流式增量文本；完整事件时为空串。
	Delta string
	// IsDelta 区分两种信号来源。
	IsDelta bool
}

// sessionRun 是一个运行中会话的运行期状态，由 sessionService 独占管理。
type sessionRun struct {
	// 只有下发服务启动的实例持有任务，手动续聊不能继承先前的取消权限。
	dispatch *dispatchRun
	// 并行工具可能同时提问和审批，按同一顺序读取挂起集合并发布状态。
	waitMu        sync.Mutex
	id            string
	workspacePath string
	// owner 是任务分流的占用持有者（任务身份），收尾释放占用时用它；
	// 非下发会话为空串，不参与分流也不释放。
	owner  string
	ctx    context.Context
	cancel context.CancelFunc
	// startedAt 是本轮 Turn 的起点，用于记录任务有效工作时长。
	startedAt time.Time
	// policy 是本次运行使用的审批策略：executor 固定 bypass，子会话继承父会话。
	policy approval.Policy

	mu        sync.Mutex
	approvals map[string]*pendingApproval
	questions map[string]*pendingQuestion
	// log 与 runner 是 Turn 执行期间的运行期引用，Turn 结束后仍可读取日志事件。
	log    *session.Log
	runner *core.Runner
	// published 是已广播为 session.event 的最大事件序号。
	published int64
	// activity 是会话活跃回调：每追加一条会话事件或收到流式增量时触发，
	// 供下发服务重置空闲超时计时器并同步推送到日志流。
	activity func(activitySignal)
}

// setActivity 登记会话活跃回调。
func (r *sessionRun) setActivity(fn func(activitySignal)) {
	r.mu.Lock()
	r.activity = fn
	r.mu.Unlock()
}

// notifyEventActivity 触发会话活跃回调，携带一条已广播的日志事件。
func (r *sessionRun) notifyEventActivity(ev session.Event) {
	r.mu.Lock()
	fn := r.activity
	r.mu.Unlock()
	if fn != nil {
		fn(activitySignal{Event: ev})
	}
}

// notifyStreamActivity 触发会话活跃回调，携带一段流式增量文本。
func (r *sessionRun) notifyStreamActivity(delta string) {
	r.mu.Lock()
	fn := r.activity
	r.mu.Unlock()
	if fn != nil {
		fn(activitySignal{Delta: delta, IsDelta: true})
	}
}

// addApproval 登记一条挂起审批；会话已结束时返回 false。
func (r *sessionRun) addApproval(item *pendingApproval) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ctx.Err() != nil {
		return false
	}
	r.approvals[item.req.RequestID] = item
	return true
}

func (r *sessionRun) removeApproval(requestID string) {
	r.mu.Lock()
	delete(r.approvals, requestID)
	r.mu.Unlock()
}

// resolveApproval 把用户决策投递给挂起通道，请求不存在或已应答时返回 false。
func (r *sessionRun) resolveApproval(requestID, decision string) bool {
	r.mu.Lock()
	item, ok := r.approvals[requestID]
	r.mu.Unlock()
	if !ok {
		return false
	}
	select {
	case item.ch <- decision:
		return true
	default:
		return false
	}
}

// addQuestion 登记一条挂起提问；会话已结束时返回 false。
func (r *sessionRun) addQuestion(item *pendingQuestion) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ctx.Err() != nil {
		return false
	}
	r.questions[item.req.RequestID] = item
	return true
}

func (r *sessionRun) removeQuestion(requestID string) {
	r.mu.Lock()
	delete(r.questions, requestID)
	r.mu.Unlock()
}

// resolveQuestion 把用户回答投递给挂起通道，请求不存在或已应答时返回 false。
func (r *sessionRun) resolveQuestion(requestID, answer string) bool {
	r.mu.Lock()
	item, ok := r.questions[requestID]
	r.mu.Unlock()
	if !ok {
		return false
	}
	select {
	case item.ch <- answer:
		return true
	default:
		return false
	}
}

// pending 返回当前挂起的审批与提问快照，按请求 ID 排序以便顺序稳定。
func (r *sessionRun) pending() ([]api.ApprovalRequest, []api.QuestionRequest) {
	r.mu.Lock()
	defer r.mu.Unlock()

	approvals := make([]api.ApprovalRequest, 0, len(r.approvals))
	for _, item := range r.approvals {
		approvals = append(approvals, item.req)
	}
	slices.SortFunc(approvals, func(a, b api.ApprovalRequest) int {
		return strings.Compare(a.RequestID, b.RequestID)
	})

	questions := make([]api.QuestionRequest, 0, len(r.questions))
	for _, item := range r.questions {
		questions = append(questions, item.req)
	}
	slices.SortFunc(questions, func(a, b api.QuestionRequest) int {
		return strings.Compare(a.RequestID, b.RequestID)
	})
	return approvals, questions
}

// wait 同批其他工具异常会撤销步骤上下文，此时不能继续等用户应答。
func (r *sessionRun) wait(ctx context.Context, ch chan string) (string, error) {
	select {
	case v := <-ch:
		return v, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (r *sessionRun) pendingStatus() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.approvals) > 0 {
		return store.SessionStatusWaitingApproval
	}
	if len(r.questions) > 0 {
		return store.SessionStatusWaitingInput
	}
	return store.SessionStatusRunning
}

func (s *sessionService) syncPendingStatus(run *sessionRun) {
	run.waitMu.Lock()
	defer run.waitMu.Unlock()
	if run.ctx.Err() != nil {
		return
	}
	run.mu.Lock()
	notify := run.activity
	run.mu.Unlock()
	if notify != nil {
		notify(activitySignal{WaitChanged: true})
	}
	s.setStatus(context.WithoutCancel(run.ctx), run.id, run.pendingStatus())
}

func (r *sessionRun) setLog(log *session.Log) {
	r.mu.Lock()
	r.log = log
	r.mu.Unlock()
}

func (r *sessionRun) currentLog() *session.Log {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.log
}

func (r *sessionRun) setRunner(runner *core.Runner) {
	r.mu.Lock()
	r.runner = runner
	r.mu.Unlock()
}

func (r *sessionRun) currentRunner() *core.Runner {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.runner
}

func (r *sessionRun) publishedSeq() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.published
}

func (r *sessionRun) markPublished(seq int64) {
	r.mu.Lock()
	if seq > r.published {
		r.published = seq
	}
	r.mu.Unlock()
}

// executorRunOptions 是包内创建 executor 会话并启动 self 执行器运行的参数，供下发服务使用。
type executorRunOptions struct {
	Dispatch      *dispatchRun
	WorkspacePath string
	Tier          string
	// ModelSource、ModelID、Reasoning 显式指定执行模型与推理强度；为空时按档位解析。
	ModelSource string
	ModelID     string
	Reasoning   string
	Title       string
	// TaskID 是任务身份「项目名/清单编号/切片编号」，写入会话索引与日志首行。
	TaskID string
	// Prompt 是本轮下发的输入文本（已含结构化输出契约）。
	Prompt string
	// Contract 是本次执行的结果契约；nil 按 dev-pro 六字段处理以兼容旧调用方。
	Contract *executor.ResultContract
	// OnActivity 还会在等待用户和恢复执行时触发，供下发服务暂停和重置空闲计时。
	OnActivity func(activitySignal)
}

// executorRun 是一次包内 executor 会话运行的句柄，供下发服务等待结束、读取结果与取消。
type executorRun struct {
	run  *sessionRun
	done chan struct{}

	mu   sync.Mutex
	text string
	err  error
	// outcome 是按结果契约校验后的输出；文本模式下 Result 为空、Text 为原文。
	outcome *executor.Outcome
}

// SessionID 返回本次运行的会话 ID；会话创建后即固定。
func (e *executorRun) SessionID() string { return e.run.id }

// Done 返回在会话运行结束时关闭的通道。
func (e *executorRun) Done() <-chan struct{} { return e.done }

// Result 返回会话最终正文与运行错误；会话尚未结束时阻塞等待其结束。
func (e *executorRun) Result() (string, error) {
	<-e.done
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.text, e.err
}

// Outcome 返回按结果契约校验后的输出与运行错误；会话尚未结束时阻塞等待其结束。
func (e *executorRun) Outcome() (*executor.Outcome, error) {
	<-e.done
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.outcome, e.err
}

// Cancel 绑定运行实例，迟到的取消不能影响同一会话的新轮次。
func (e *executorRun) Cancel() {
	e.run.cancel()
}

// prepareExecutorSession 只做 executor 会话的校验与创建（含索引与日志），不启动首轮执行；
// 下发服务据此在写运行记录之前拿到会话标识，把校验、预留和启动拆成三步。
func (s *sessionService) prepareExecutorSession(ctx context.Context, opts executorRunOptions) (store.Session, error) {
	if strings.TrimSpace(opts.Prompt) == "" {
		return store.Session{}, rpc.InvalidParams("下发 prompt 不能为空")
	}
	params := api.SessionCreateParams{
		WorkspacePath: opts.WorkspacePath,
		Tier:          opts.Tier,
		Mode:          api.SessionModeExecutor,
		Title:         opts.Title,
		ModelSource:   opts.ModelSource,
		ModelID:       opts.ModelID,
		Reasoning:     opts.Reasoning,
	}
	return s.createSessionWithTask(ctx, params, opts.TaskID)
}

// startPreparedExecutor 在已创建的 executor 会话上登记运行态并在后台启动首轮执行，
// 立即返回运行句柄；事件回调在会话每追加一条事件或收到流式增量时触发。
func (s *sessionService) startPreparedExecutor(ctx context.Context, created store.Session, opts executorRunOptions) (*executorRun, error) {
	run, err := s.beginRun(s.backgroundContext(), created, s.policyFor(created.Mode), opts.Dispatch)
	if err != nil {
		return nil, err
	}
	// 回调必须在运行开始前登记，否则首个事件可能早于登记而漏推。
	run.setActivity(opts.OnActivity)

	handle := &executorRun{run: run, done: make(chan struct{})}
	go func() {
		// 先清理运行态再关闭完成通道，等待方读到 done 时会话状态已写回索引。
		defer close(handle.done)
		defer s.endRun(run)

		outcome, runErr := s.executeContract(run, created, opts.Prompt, nil, opts.Contract)
		text := ""
		if outcome != nil {
			text = outcome.Text
		}
		handle.mu.Lock()
		handle.text = firstNonEmptyText(text, lastAssistantText(run.currentLog()))
		handle.outcome = outcome
		handle.err = runErr
		handle.mu.Unlock()
	}()
	return handle, nil
}

// startExecutorRun 创建 executor 模式会话并在后台启动 self 执行器运行，立即返回运行句柄；
// 供只拿得到提示词的调用方使用，等价于先 prepareExecutorSession 再 startPreparedExecutor。
func (s *sessionService) startExecutorRun(ctx context.Context, opts executorRunOptions) (*executorRun, error) {
	created, err := s.prepareExecutorSession(ctx, opts)
	if err != nil {
		return nil, err
	}
	return s.startPreparedExecutor(ctx, created, opts)
}

// lastAssistantText 返回会话日志中最后一条模型回复正文；
// executor 模式的执行器内部会多轮追加纠错，最终正文以日志最后一条助手消息为准。
func lastAssistantText(log *session.Log) string {
	if log == nil {
		return ""
	}
	events := log.Events(0)
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Type != session.EventAssistantMessage {
			continue
		}
		var msg session.AssistantMessage
		if err := events[i].DecodeData(&msg); err != nil {
			return ""
		}
		return msg.Content
	}
	return ""
}

// firstNonEmptyText 优先返回首选文本；两者都为空时返回空串。
func firstNonEmptyText(preferred, fallback string) string {
	if strings.TrimSpace(preferred) != "" {
		return preferred
	}
	return fallback
}

// mainAgentInjection 是 MyAgent 主Agent 会话的默认注入设置，在会话创建时确定、该会话的每轮 Turn 复用。
type mainAgentInjection struct {
	// skills 是要在系统提示中显式声明的技能名。
	skills []string
	// tools 是放行的工具名白名单；为空表示开放全部内置工具（含 dispatch）。
	tools []string
}

// sessionService 装配会话运行所需的模型路由、MCP 客户端与内置工具，
// 并注册会话与档位的全部 RPC 方法。
type sessionService struct {
	d      *deps
	logger *slog.Logger
	status *statusService
	// meter 在每轮 Turn 结束后把用量记入 Token 账本；未注入时不计账。
	meter *providerService
	// endpoints 由 daemon 注入，供 official:<id>/<model> 模型与模型清单使用。
	endpoints *endpointService
	// direct 是进程内直连客户端，供 aggregate/、<provider>/ 与 myagent 档位使用。
	direct *gateway.DirectClient
	// engine 是内置渠道聚合引擎，供直连路由落点追踪使用。
	engine *aggregate.Engine

	mu         sync.Mutex
	router     *llm.Router
	mcp        *mcp.Manager
	mcpTools   *core.Registry
	mcpReady   chan struct{}
	running    map[string]*sessionRun
	baseCtx    context.Context
	cancelBase context.CancelFunc
	stopped    bool
	// dispatch 是下发后端，非空时为主Agent 会话注册 dispatch 原生工具。
	dispatch tools.DispatchBackend
	// design 是本地设计工作台服务，非空时为会话注册绑定当前工作区与会话的内置设计工具。
	design *designService
	// schedule 是宿主级定时任务服务，仅在会话预设显式开放对应工具时装配。
	schedule *scheduleService
	// mainAgents 记录主Agent 会话的默认注入设置，键为会话 ID。
	mainAgents map[string]mainAgentInjection
	// approvals 保存各会话的“总是允许”记录。
	approvals map[string]*approval.Memory

	wg sync.WaitGroup
}

// newSessionService 创建会话服务；status 用于登记状态栏数据源与推送变化。
func newSessionService(d *deps, status *statusService) *sessionService {
	return &sessionService{
		d:          d,
		logger:     d.logger.With("module", "session"),
		status:     status,
		running:    make(map[string]*sessionRun),
		mainAgents: make(map[string]mainAgentInjection),
		approvals:  make(map[string]*approval.Memory),
	}
}

func (*sessionService) Name() string { return "session" }

// SetLedger 注入用量账本入口；daemon 在装配阶段调用一次。
func (s *sessionService) SetLedger(meter *providerService) {
	s.mu.Lock()
	s.meter = meter
	s.mu.Unlock()
}

// SetEndpoints 注入官方端点服务；daemon 在装配阶段调用一次。
func (s *sessionService) SetEndpoints(endpoints *endpointService) {
	s.mu.Lock()
	s.endpoints = endpoints
	s.mu.Unlock()
}

// SetDispatch 注入下发后端；daemon 在装配阶段调用一次，供主Agent 会话注册 dispatch 工具。
func (s *sessionService) SetDispatch(backend tools.DispatchBackend) {
	s.mu.Lock()
	s.dispatch = backend
	s.mu.Unlock()
}

// dispatchBackend 返回已注入的下发后端；未注入时返回 nil。
func (s *sessionService) dispatchBackend() tools.DispatchBackend {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dispatch
}

// providerPool 返回渠道中心的账号池实例；未就绪时返回 nil。
func (s *sessionService) providerPool() *pcore.Pool {
	s.mu.Lock()
	meter := s.meter
	s.mu.Unlock()
	if meter == nil {
		return nil
	}
	meter.mu.Lock()
	pool := meter.pool
	meter.mu.Unlock()
	return pool
}

// aggregateEngine 返回内置渠道聚合引擎实例；未就绪时返回 nil。
func (s *sessionService) aggregateEngine() *aggregate.Engine {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.engine
}

// dispatchBackendForSession 按会话模式与工具配置决定是否开放 dispatch 原生工具：
// 仅交互主会话开放，并绑定工作区与发起会话；执行器和子会话一律返回 nil，禁止递归分发。
func (s *sessionService) dispatchBackendForSession(row store.Session, allowList []string) tools.DispatchBackend {
	if row.Mode != store.SessionModeInteractive {
		return nil
	}
	if !toolAllowedByList(allowList, tools.ToolDispatch) {
		return nil
	}
	return bindSessionDispatchBackend(s.dispatchBackend(), row.WorkspacePath, row.ID)
}

// toolAllowedByList 判断工具名是否在放行名单中；名单为空表示开放全部内置工具。
func toolAllowedByList(allow []string, name string) bool {
	list := normalizeNameList(allow)
	if len(list) == 0 {
		return true
	}
	for _, item := range list {
		if strings.EqualFold(item, name) {
			return true
		}
	}
	return false
}

// SetDesign 注入本地设计工作台服务；daemon 在装配阶段调用一次。
func (s *sessionService) SetDesign(design *designService) {
	s.mu.Lock()
	s.design = design
	s.mu.Unlock()
}

// designService 返回已注入的本地设计工作台服务；未注入时返回 nil。
func (s *sessionService) designService() *designService {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.design
}

// SetSchedule 注入宿主级定时任务服务；daemon 在装配阶段调用一次。
func (s *sessionService) SetSchedule(sch *scheduleService) {
	s.mu.Lock()
	s.schedule = sch
	s.mu.Unlock()
}

// scheduleService 返回已注入的宿主级定时任务服务；未注入时返回 nil。
func (s *sessionService) scheduleService() *scheduleService {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.schedule
}

// scheduleBackendForSession 仅在会话预设显式声明 schedule_* 工具时开放对应工具子集；
// 不因通用工具白名单为空而默认对所有 Agent 开放，执行器与子会话一律不挂载。
func (s *sessionService) scheduleBackendForSession(row store.Session, allowList []string) (tools.ScheduleBackend, []string) {
	sch := s.scheduleService()
	if sch == nil || row.Mode != store.SessionModeInteractive {
		return nil, nil
	}
	var enabled []string
	for _, name := range normalizeNameList(allowList) {
		if tools.IsScheduleToolName(name) {
			enabled = append(enabled, name)
		}
	}
	if len(enabled) == 0 {
		return nil, nil
	}
	return sch, enabled
}

// registerMainAgent 记录主Agent 会话的默认注入设置；未显式给出时取配置默认值。
func (s *sessionService) registerMainAgent(sessionID string, p api.SessionCreateParams) mainAgentInjection {
	cfg := s.d.cfg.Get()
	injection := mainAgentInjection{
		skills: normalizeNameList(p.InjectSkills),
		tools:  normalizeNameList(p.AllowTools),
	}
	if len(injection.skills) == 0 {
		injection.skills = normalizeNameList(cfg.MainAgent.DefaultSkills)
	}
	if len(injection.tools) == 0 {
		injection.tools = normalizeNameList(cfg.MainAgent.DefaultTools)
	}

	s.mu.Lock()
	s.mainAgents[sessionID] = injection
	s.mu.Unlock()
	return injection
}

// mainAgentInjectionOf 返回该会话的主Agent 注入设置；非主Agent 会话返回 false。
func (s *sessionService) mainAgentInjectionOf(sessionID string) (mainAgentInjection, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	injection, ok := s.mainAgents[sessionID]
	return injection, ok
}

// normalizeNameList 去掉空白项并保留原始顺序，供技能与工具名单规整。
func normalizeNameList(names []string) []string {
	out := make([]string, 0, len(names))
	for _, name := range names {
		if trimmed := strings.TrimSpace(name); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// meterTurn 把一轮 Turn 的用量记入 Token 账本；未注入账本入口时不做任何事。
func (s *sessionService) meterTurn(row store.Session, usage llm.Usage) {
	s.mu.Lock()
	meter := s.meter
	s.mu.Unlock()
	if meter == nil {
		return
	}
	meter.meterSessionTurn(row, usage)
}

// Start 初始化模型档位路由与 MCP 管理器，并在后台连接已配置的 MCP 服务器。
func (s *sessionService) Start(context.Context) error {
	cfg := s.d.cfg.Get()
	baseCtx, cancelBase := context.WithCancel(context.Background())
	ready := make(chan struct{})
	mgr := mcp.NewManager(mcp.Options{
		Servers:       toMCPServers(cfg.MCP.Servers, s.designService() != nil),
		Logger:        s.logger,
		ClientName:    "myagent",
		ClientVersion: buildinfo.Version,
	})

	s.mu.Lock()
	s.router = llm.NewRouter(toLLMEndpoints(cfg.LLM.Endpoints), toLLMTiers(cfg.Tiers))
	if s.meter != nil {
		s.meter.mu.Lock()
		engine, ledgerSvc := s.meter.engine, s.meter.ledger
		s.meter.mu.Unlock()
		if engine != nil {
			if direct, err := gateway.NewDirectClient(gateway.DirectClientOptions{
				Engine: engine,
				Ledger: ledgerSvc,
			}); err == nil {
				s.direct = direct
				s.engine = engine
			} else {
				s.logger.Warn("创建进程内直连客户端失败", "err", err)
			}
		}
	}
	s.mcp = mgr
	s.baseCtx = baseCtx
	s.cancelBase = cancelBase
	s.mcpReady = ready
	s.mu.Unlock()

	// 状态栏的会话运行数量由本服务提供，数据源在 Start 阶段登记。
	if s.status != nil {
		s.status.RegisterSource(s)
	}

	// MCP 服务器在后台连接：单个服务失败只记日志降级，不阻塞服务启动。
	// 连接完成后把远端工具一次性适配到独立注册表，后续每轮 Turn 只克隆而不再列举远端工具。
	go func() {
		defer close(ready)
		if err := mgr.Start(baseCtx); err != nil {
			s.logger.Warn("连接 MCP 服务器失败，已降级", "err", err)
			return
		}
		remote := core.NewRegistry()
		if err := mgr.RegisterTools(remote); err != nil {
			s.logger.Warn("注册 MCP 工具失败，已降级", "err", err)
			return
		}
		s.mu.Lock()
		s.mcpTools = remote
		s.mu.Unlock()
	}()
	return nil
}

// Stop 取消全部运行中会话，等待其写回索引后再关闭 MCP 管理器。
func (s *sessionService) Stop(ctx context.Context) error {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return nil
	}
	s.stopped = true
	runs := make([]*sessionRun, 0, len(s.running))
	for _, run := range s.running {
		runs = append(runs, run)
	}
	cancelBase, mgr, ready := s.cancelBase, s.mcp, s.mcpReady
	s.mu.Unlock()

	// 先取消全部 Turn 再关闭 MCP 会话，避免收尾中的 Turn 调用已关闭的 MCP 工具。
	for _, run := range runs {
		run.cancel()
	}
	if cancelBase != nil {
		cancelBase()
	}
	s.waitRunning(ctx)
	// 后台连接协程在 baseCtx 取消后结束；等它退出再关闭管理器，避免关闭与连接交叉。
	waitReady(ctx, ready)

	if mgr != nil {
		if err := mgr.Stop(ctx); err != nil {
			return fmt.Errorf("关闭 MCP 管理器失败: %w", err)
		}
	}
	return nil
}

// waitReady 等待后台初始化完成；ctx 结束时放弃等待。
func waitReady(ctx context.Context, ready <-chan struct{}) {
	if ready == nil {
		return
	}
	select {
	case <-ready:
	case <-ctx.Done():
	}
}

// waitRunning 等待全部 Turn 退出；ctx 结束时放弃等待，由强制退出计时器兜底。
func (s *sessionService) waitRunning(ctx context.Context) {
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// Fields 实现 StatusSource，把当前运行中会话数量作为状态栏的后台任务数。
func (s *sessionService) Fields() []api.StatusField {
	s.mu.Lock()
	n := len(s.running)
	s.mu.Unlock()

	level := ""
	if n > 0 {
		level = "ok"
	}
	return []api.StatusField{{Key: statusFieldTasks, Label: "后台任务", Value: strconv.Itoa(n), Level: level}}
}

// notifyStatus 在运行中会话数量变化后发布 status.changed。
func (s *sessionService) notifyStatus() {
	if s.status != nil {
		s.status.NotifyChanged()
	}
}

func (s *sessionService) RegisterRPC(r *rpc.Router) {
	rpc.Register(r, api.SessionSuggestions, s.suggestions)
	rpc.Register(r, api.WorkspaceSetup, s.workspaceSetup)
	rpc.Register(r, api.TerminalPresetSuggest, s.suggestTerminalPreset)
	rpc.Register(r, api.SessionList, func(ctx context.Context, _ *rpc.Conn, p api.SessionListParams) (api.SessionListResult, error) {
		if strings.TrimSpace(p.WorkspacePath) == "" {
			return api.SessionListResult{}, rpc.InvalidParams("workspacePath 不能为空")
		}
		query := store.SessionQuery{}
		if p.InitialOnly {
			query.Limit, query.PreferredID = 1, p.PreferredID
		}
		items, err := s.d.sessions.ListByWorkspace(ctx, p.WorkspacePath, query)
		if err != nil {
			return api.SessionListResult{}, mapStoreError(err)
		}
		res := api.SessionListResult{Items: make([]api.SessionMeta, 0, len(items))}
		for _, item := range items {
			res.Items = append(res.Items, sessionListMeta(item))
		}
		return res, nil
	})

	rpc.Register(r, api.SessionCreate, func(ctx context.Context, _ *rpc.Conn, p api.SessionCreateParams) (api.SessionMeta, error) {
		if strings.ToLower(strings.TrimSpace(p.Mode)) == api.SessionModeSubagent {
			return api.SessionMeta{}, rpc.InvalidParams("mode 只接受 interactive 或 executor")
		}
		created, err := s.createSession(ctx, p)
		if err != nil {
			return api.SessionMeta{}, err
		}
		return toSessionMeta(created), nil
	})

	rpc.Register(r, api.SessionGet, func(ctx context.Context, _ *rpc.Conn, p api.SessionGetParams) (api.SessionGetResult, error) {
		return s.getSession(ctx, p)
	})

	rpc.Register(r, api.SessionSend, func(ctx context.Context, _ *rpc.Conn, p api.SessionSendParams) (api.Empty, error) {
		return api.Empty{}, s.send(ctx, p)
	})

	rpc.Register(r, api.SessionCancel, func(ctx context.Context, _ *rpc.Conn, p api.SessionCancelParams) (api.Empty, error) {
		row, err := s.d.sessions.Get(ctx, p.ID)
		if err != nil {
			return api.Empty{}, mapStoreError(err)
		}
		if run := s.run(row.ID); run != nil {
			// 主会话只撤销自己的等待上下文，执行会话才有对应的下发句柄。
			if task := run.dispatch; task != nil {
				rec, err := s.d.dispatches.Get(ctx, task.runID)
				if err != nil {
					return api.Empty{}, mapDispatchGetError(err, task.runID)
				}
				if rec.SessionID != row.ID || rec.Executor != dispatchExecutorSelf || !strings.EqualFold(rec.WorkspacePath, row.WorkspacePath) {
					return api.Empty{}, rpc.InvalidParams("执行会话与任务归属不一致，拒绝取消")
				}
				task.cancelHandle(dispatchReasonCancelled)
				return api.Empty{}, nil
			}
			run.cancel()
		}
		return api.Empty{}, nil
	})

	rpc.Register(r, api.SessionFork, func(ctx context.Context, _ *rpc.Conn, p api.SessionForkParams) (api.SessionMeta, error) {
		return s.forkSession(ctx, p)
	})

	rpc.Register(r, api.SessionDelete, func(ctx context.Context, _ *rpc.Conn, p api.SessionDeleteParams) (api.Empty, error) {
		return api.Empty{}, s.deleteSession(ctx, p.ID)
	})

	rpc.Register(r, api.SessionApprove, func(_ context.Context, _ *rpc.Conn, p api.SessionApproveParams) (api.Empty, error) {
		decision := strings.ToLower(strings.TrimSpace(p.Decision))
		switch decision {
		case api.ApprovalAllow, api.ApprovalAlways, api.ApprovalDeny:
		default:
			return api.Empty{}, rpc.InvalidParams(fmt.Sprintf("decision 只接受 allow、always、deny，实际为 %q", p.Decision))
		}
		run := s.run(p.ID)
		if run == nil || !run.resolveApproval(p.RequestID, decision) {
			return api.Empty{}, rpc.RequestNotFound(fmt.Sprintf("会话 %s 没有待应答的审批请求 %s", p.ID, p.RequestID))
		}
		return api.Empty{}, nil
	})

	rpc.Register(r, api.SessionAnswer, func(_ context.Context, _ *rpc.Conn, p api.SessionAnswerParams) (api.Empty, error) {
		run := s.run(p.ID)
		if run == nil || !run.resolveQuestion(p.RequestID, p.Answer) {
			return api.Empty{}, rpc.RequestNotFound(fmt.Sprintf("会话 %s 没有待回答的提问请求 %s", p.ID, p.RequestID))
		}
		return api.Empty{}, nil
	})

	rpc.Register(r, api.SessionSetTier, func(ctx context.Context, _ *rpc.Conn, p api.SessionSetTierParams) (api.Empty, error) {
		return api.Empty{}, s.setTier(ctx, p)
	})

	rpc.Register(r, api.SessionModels, func(ctx context.Context, _ *rpc.Conn, _ api.Empty) (api.SessionModelsResult, error) {
		return s.sessionModels(ctx)
	})

	rpc.Register(r, api.SessionSetModel, func(ctx context.Context, _ *rpc.Conn, p api.SessionSetModelParams) (api.Empty, error) {
		return api.Empty{}, s.setModel(ctx, p)
	})

	rpc.Register(r, api.SessionAttachmentGet, func(ctx context.Context, _ *rpc.Conn, p api.SessionAttachmentGetParams) (api.SessionAttachmentGetResult, error) {
		return s.getAttachment(ctx, p)
	})

	rpc.Register(r, api.TiersList, func(context.Context, *rpc.Conn, api.Empty) (api.TiersListResult, error) {
		return s.tiers(), nil
	})

	rpc.Register(r, api.MainAgentOptions, func(context.Context, *rpc.Conn, api.Empty) (api.MainAgentOptionsResult, error) {
		return s.mainAgentOptions(), nil
	})
}

// mainAgentOptions 返回主Agent 开局的全部候选：MyAgent 档位、默认注入的技能与工具，以及外部工具预设。
func (s *sessionService) mainAgentOptions() api.MainAgentOptionsResult {
	cfg := s.d.cfg.Get()
	tiers := s.tiers()
	res := api.MainAgentOptionsResult{
		Tiers:           tiers.Items,
		DefaultTier:     tiers.Default,
		DefaultSkills:   normalizeNameList(cfg.MainAgent.DefaultSkills),
		DefaultTools:    normalizeNameList(cfg.MainAgent.DefaultTools),
		ExternalPresets: make([]api.ExternalMainAgentPreset, 0, len(cfg.MainAgent.ExternalPresets)),
	}
	for _, preset := range cfg.MainAgent.ExternalPresets {
		res.ExternalPresets = append(res.ExternalPresets, api.ExternalMainAgentPreset{
			ID:      preset.ID,
			Name:    preset.Name,
			Tool:    preset.Tool,
			Model:   preset.Model,
			Command: preset.Command,
			Args:    slices.Clone(preset.Args),
		})
	}
	return res
}

// run 返回会话的运行期状态，未运行时返回 nil。
func (s *sessionService) run(id string) *sessionRun {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running[id]
}

// mcpRegistry 返回后台连接阶段适配好的 MCP 工具注册表；尚未就绪时返回 nil。
func (s *sessionService) mcpRegistry() *core.Registry {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mcpTools
}

func (s *sessionService) routerInstance() *llm.Router {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.router
}

func (s *sessionService) backgroundContext() context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.baseCtx == nil {
		return context.Background()
	}
	return s.baseCtx
}

// tiers 返回配置中的全部档位与默认档位，按档位名升序。
func (s *sessionService) tiers() api.TiersListResult {
	cfg := s.d.cfg.Get()
	res := api.TiersListResult{Items: make([]api.TierInfo, 0, len(cfg.Tiers)), Default: cfg.LLM.DefaultTier}
	for _, name := range slices.Sorted(maps.Keys(cfg.Tiers)) {
		t := cfg.Tiers[name]
		res.Items = append(res.Items, api.TierInfo{
			Name:          name,
			Endpoint:      t.Endpoint,
			Channel:       t.Channel,
			Model:         t.Model,
			Reasoning:     t.Reasoning,
			ContextWindow: t.ContextWindow,
		})
	}
	return res
}

// resolveTier 解析档位；未知档位或端点不可用映射为 -32022。
func (s *sessionService) resolveTier(tier string) (llm.Client, llm.ResolvedTier, error) {
	router := s.routerInstance()
	if router == nil {
		return nil, llm.ResolvedTier{}, rpc.InternalError("模型档位路由尚未初始化")
	}
	client, resolved, err := router.Resolve(strings.TrimSpace(tier))
	if err != nil {
		return nil, llm.ResolvedTier{}, mapStoreError(err)
	}
	// myagent 端点指向本机独立网关，进程内直接走直连客户端，不再经过 HTTP 回环。
	if resolved.Endpoint == store.MyAgentEndpointName {
		s.mu.Lock()
		direct := s.direct
		s.mu.Unlock()
		if direct != nil {
			client = direct
		}
	}
	return client, resolved, nil
}

// resolvedSessionModel 是会话当前模型经解析后的完整结果。
type resolvedSessionModel struct {
	client         llm.Client
	model          string
	reasoning      string
	contextWindow  int
	fallbackWindow int
	source         string
	displayName    string
	provider       string
	providerName   string
	officialID     string
}

// resolveSessionModel 按会话记录的模型来源解析客户端：
// ① official:<epID>/<model> 走官方端点动态 Key 客户端；
// ② aggregate/<model> 或 <provider>/<model> 走进程内直连客户端；
// ③ 其余回退到 resolveTier(row.Tier)，myagent 档位同样直连。
func (s *sessionService) resolveSessionModel(ctx context.Context, row store.Session) (resolvedSessionModel, error) {
	resolved, err := s.resolveSessionTarget(row)
	if err != nil {
		return resolved, err
	}
	// DeepSeek 默认思考强度为 high（参见 DeepSeek 官方 thinking_mode 文档），
	// 用户/档位均未显式指定 reasoning 时，按会话模式给一个更省的默认档，
	// 避免每次新会话都要等模型自己调用 set_reasoning 才降档，白白多耗一轮高强度思考。
	if strings.TrimSpace(row.Reasoning) == "" && isDeepSeekModelName(resolved.model) {
		resolved.reasoning = defaultDeepSeekReasoningFor(row.Mode, resolved.reasoning)
	}
	cfg := s.d.cfg.Get()
	tier, ok := cfg.Tiers[row.Tier]
	if !ok {
		tier = cfg.Tiers[cfg.LLM.DefaultTier]
	}
	resolved.fallbackWindow = tier.ContextWindow
	if resolved.source != api.ModelSourceOfficial || resolved.contextWindow <= 0 {
		resolved.contextWindow = s.sessionWindow(ctx, row)
	}
	return resolved, nil
}

// defaultDeepSeekReasoningFor 在用户未显式指定思考强度时，按会话模式给出默认档位：
// executor/subagent 属于自动化执行、无人工盯着中间过程，默认 low 可减少常规
// 读写/执行等低复杂度步骤上的思考开销；interactive 场景沿用档位配置，
// 配置也为空时同样兜底 low——比空字符串落到 DeepSeek 服务端默认 high 更省。
// 已有档位配置（configured 非空）时一律尊重配置，不强行覆盖。
func defaultDeepSeekReasoningFor(mode, configured string) string {
	if strings.TrimSpace(configured) != "" {
		return configured
	}
	return "low"
}

func (s *sessionService) resolveSessionTarget(row store.Session) (resolvedSessionModel, error) {
	modelID := strings.TrimSpace(row.ModelID)
	if modelID != "" {
		if strings.HasPrefix(modelID, "official:") {
			rest := strings.TrimPrefix(modelID, "official:")
			epID, realModel, ok := strings.Cut(rest, "/")
			if !ok || strings.TrimSpace(epID) == "" || strings.TrimSpace(realModel) == "" {
				return resolvedSessionModel{}, rpc.TierUnavailable(fmt.Sprintf(
					"模型标识 %q 不合法（错误码 %d）：official 模型须形如 official:<端点ID>/<模型>，请重新选择模型或配置官方 API 端点",
					modelID, api.ErrTierUnavailable))
			}
			s.mu.Lock()
			endpoints := s.endpoints
			s.mu.Unlock()
			if endpoints == nil {
				return resolvedSessionModel{}, rpc.TierUnavailable(fmt.Sprintf(
					"官方端点服务尚未就绪（错误码 %d），请在渠道中心配置官方 API 端点后重试", api.ErrTierUnavailable))
			}
			ep, err := endpoints.endpointByID(context.Background(), epID)
			if err != nil {
				return resolvedSessionModel{}, rpc.TierUnavailable(fmt.Sprintf(
					"官方端点 %s 不存在（错误码 %d）：请到渠道中心配置或启用官方 API 端点后再选择该模型",
					epID, api.ErrTierUnavailable))
			}
			if !ep.Enabled {
				return resolvedSessionModel{}, rpc.TierUnavailable(fmt.Sprintf(
					"官方端点 %s 已停用（错误码 %d）：请到渠道中心启用该官方 API 端点后再选择该模型",
					ep.Name, api.ErrTierUnavailable))
			}
			if !endpoints.hasKey(ep) {
				return resolvedSessionModel{}, rpc.TierUnavailable(fmt.Sprintf(
					"官方端点 %s 尚未配置 API Key（错误码 %d）：请到渠道中心填写并保存 API Key",
					ep.Name, api.ErrTierUnavailable))
			}
			reasoning := strings.TrimSpace(row.Reasoning)
			contextWindow := 0
			for _, m := range ep.Models {
				if m.ID == strings.TrimSpace(realModel) {
					if reasoning == "" {
						reasoning = m.Reasoning
					}
					contextWindow = m.ContextWindow
					break
				}
			}
			if reasoning == "" {
				reasoning = ep.DefaultReasoning
			}
			inner := &officialClient{
				svc:       endpoints,
				ledger:    endpoints.ledgerService(),
				ep:        ep,
				modelID:   strings.TrimSpace(realModel),
				taskID:    row.ID,
				taskTitle: row.Title,
			}
			return resolvedSessionModel{
				client:        inner,
				model:         strings.TrimSpace(realModel),
				reasoning:     reasoning,
				contextWindow: contextWindow,
				source:        api.ModelSourceOfficial,
				displayName:   "官方 API：" + ep.Name,
				provider:      "official:" + ep.ID,
				providerName:  ep.Name,
				officialID:    ep.ID,
			}, nil
		}

		prefix, rest, hasSlash := strings.Cut(modelID, "/")
		if hasSlash && strings.TrimSpace(prefix) != "" && strings.TrimSpace(rest) != "" {
			s.mu.Lock()
			direct := s.direct
			s.mu.Unlock()
			if direct == nil {
				return resolvedSessionModel{}, rpc.TierUnavailable(fmt.Sprintf(
					"内置渠道直连尚未就绪（错误码 %d）：请先到渠道中心登录并启用渠道账号，或配置官方 API 端点",
					api.ErrTierUnavailable))
			}
			source := api.ModelSourceProvider
			providerName := pcore.DefaultDisplayName(prefix)
			displayName := providerName
			if strings.EqualFold(prefix, aggregate.RoutePrefix) {
				source = api.ModelSourceAggregate
				displayName = "聚合通道"
				providerName = "聚合通道"
			}
			reasoning := strings.TrimSpace(row.Reasoning)
			if tier, ok := s.d.cfg.Get().Tiers[row.Tier]; ok {
				if reasoning == "" {
					reasoning = tier.Reasoning
				}
			}
			return resolvedSessionModel{
				client:       direct,
				model:        modelID,
				reasoning:    reasoning,
				source:       source,
				displayName:  displayName,
				provider:     prefix,
				providerName: providerName,
			}, nil
		}
	}

	client, resolved, err := s.resolveTier(row.Tier)
	if err != nil {
		return resolvedSessionModel{}, err
	}
	reasoning := strings.TrimSpace(row.Reasoning)
	if reasoning == "" {
		reasoning = resolved.Reasoning
	}
	return resolvedSessionModel{
		client:        client,
		model:         resolved.Model,
		reasoning:     reasoning,
		contextWindow: resolved.ContextWindow,
		source:        api.ModelSourceTier,
		displayName:   "档位：" + row.Tier,
		provider:      resolved.Endpoint,
		providerName:  resolved.Endpoint,
	}, nil
}

// sessionModelClient 包装底层模型客户端：为直连调用注入任务身份、账号绑定与路由观察者，
// 记录最近一轮命中路由，并核对实际命中身份与绑定一致，防止静默串号或错误归因。
type sessionModelClient struct {
	svc       *sessionService
	sessionID string
	taskID    string
	taskTitle string
	// owner 是任务分流的占用持有者；非下发会话为空串、不参与分流。
	owner string
	// pinnedProvider 与 pinnedAccountID 是本次受理决策显式绑定的渠道与账号；为空表示不限定。
	pinnedProvider  string
	pinnedAccountID string
	inner           llm.Client
	resolved        resolvedSessionModel
	routedWindow    atomic.Int64
}

// leaseOwnerOf 返回任务分流的占用持有者。
//
// 对照 JetHub token-ledger.ts 的 leaseOwnerOf：**按任务身份**（taskKey）而不是会话身份。
// 用会话 ID 会让同一任务的多个会话各自成为独立持有者 ⇒ 它们互相看不到对方的占用，
// 分流退化成「每个会话各自按余额最优选号」，并行下发时全部挤到同一个账号上。
// 非下发会话（TaskID 为空）不参与分流，返回空串。
func leaseOwnerOf(row store.Session) string {
	taskID := strings.TrimSpace(row.TaskID)
	if taskID == "" {
		return ""
	}
	return taskID
}

func (c *sessionModelClient) Stream(ctx context.Context, req llm.ChatRequest) (llm.Stream, error) {
	callCtx := gateway.WithRequestMeta(ctx, gateway.RequestMeta{TaskID: c.taskID, TaskTitle: c.taskTitle})
	// 会话标识供账号池做会话亲和与当日负载溢出；同一会话优先稳定落到同一账号。
	callCtx = pcore.WithSessionKey(callCtx, c.sessionID)
	if c.owner != "" {
		callCtx = aggregate.WithTaskOwner(callCtx, c.owner)
	}
	if c.pinnedProvider != "" || c.pinnedAccountID != "" {
		callCtx = pcore.WithPinnedAccount(callCtx, c.pinnedProvider, c.pinnedAccountID)
	}
	var observed *aggregate.Route
	callCtx = gateway.WithRouteObserver(callCtx, func(route *aggregate.Route) { observed = route })

	stream, err := c.inner.Stream(callCtx, req)
	if err != nil {
		return nil, c.guideError(err)
	}
	// 显式绑定渠道或账号时，核对实际执行落点，绝不把未知或异号执行结果归给指定账号。
	if c.pinnedProvider != "" || c.pinnedAccountID != "" {
		if observed == nil {
			_ = stream.Close()
			return nil, rpc.TierUnavailable("无法确认实际执行账号，已拒绝归因到指定账号，渠道不可用")
		}
		if c.pinnedProvider != "" && !strings.EqualFold(observed.Provider, c.pinnedProvider) {
			_ = stream.Close()
			return nil, rpc.TierUnavailable(fmt.Sprintf("实际执行渠道（%s）与绑定渠道（%s）不一致，已拒绝归因，渠道不可用", observed.Provider, c.pinnedProvider))
		}
		if c.pinnedAccountID != "" && observed.AccountID != c.pinnedAccountID {
			_ = stream.Close()
			return nil, rpc.TierUnavailable(fmt.Sprintf("实际执行账号（%s）与绑定账号（%s）不一致，已拒绝归因，渠道不可用", observed.AccountID, c.pinnedAccountID))
		}
	}

	route := api.SessionLastRoute{
		RequestedModel: c.resolved.model,
		Source:         c.resolved.source,
		DisplayName:    c.resolved.displayName,
		Model:          c.resolved.model,
		Provider:       c.resolved.provider,
		ProviderName:   c.resolved.providerName,
	}
	if observed != nil {
		if observed.Provider != "" {
			route.Provider = observed.Provider
			route.ProviderName = pcore.DefaultDisplayName(observed.Provider)
			if c.resolved.source == api.ModelSourceTier && c.resolved.provider == store.MyAgentEndpointName {
				route.DisplayName = "内置渠道聚合"
			}
		}
		if observed.AccountID != "" {
			route.AccountID = observed.AccountID
		}
		if observed.Model != "" {
			route.Model = observed.Model
		}
	}
	if route.Provider != "" && !strings.HasPrefix(route.Provider, "official:") {
		if route.AccountID != "" && route.AccountName == "" {
			if acc, getErr := c.svc.d.providers.GetAccount(context.Background(), route.AccountID); getErr == nil {
				route.AccountName = acc.Nickname
			}
		}
	}
	// 直连与官方端点在调用前已确定模型。聚合重试可能命中另一家渠道，不能继续沿用上一家的窗口。
	changed := false
	if observed != nil && observed.LogicalModel != "" {
		limit := observed.ContextWindow
		if limit <= 0 {
			limit = c.resolved.fallbackWindow
		}
		changed = c.routedWindow.Swap(int64(limit)) != int64(limit)
	}
	route.ContextWindow = c.ContextWindow()
	c.svc.recordLastRoute(c.sessionID, route)
	if changed {
		c.svc.publishUpdated(ctx, c.sessionID)
	}
	return stream, nil
}

// guideError 把无可用账号与无候选模型错误翻成带错误码的中文引导，绝不回退外部 DSH。
func (c *sessionModelClient) guideError(err error) error {
	if err == nil {
		return nil
	}
	if c.pinnedProvider != "" || c.pinnedAccountID != "" {
		if errors.Is(err, pcore.ErrRateLimited) || errors.Is(err, pcore.ErrAccountNotFound) ||
			errors.Is(err, pcore.ErrAuthExpired) || errors.Is(err, pcore.ErrAccountLocked) ||
			errors.Is(err, pcore.ErrPermanentLocked) {
			return wrapChannelBindingErr(err)
		}
	}
	if errors.Is(err, aggregate.ErrNoCandidate) || errors.Is(err, pcore.ErrNoAvailableAccount) ||
		errors.Is(err, pcore.ErrProviderNotFound) || errors.Is(err, aggregate.ErrModelNotFound) {
		return rpc.TierUnavailable(fmt.Sprintf(
			"所选渠道当前没有可用账号或候选模型（错误码 %d）：请到渠道中心登录并启用渠道账号，或在官方 API 端点中配置可用的官方端点后重试；原因：%v",
			api.ErrTierUnavailable, err))
	}
	return err
}

// recordLastRoute 把最近一轮实际命中的路由写回会话索引；失败只记日志。
func (s *sessionService) recordLastRoute(sessionID string, route api.SessionLastRoute) {
	raw, err := json.Marshal(route)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := s.d.sessions.UpdateLastRoute(ctx, sessionID, raw); err != nil {
		s.logger.Debug("写回会话最近路由失败", "session", sessionID, "err", err)
	}
}

// sessionModels 聚合返回内置聚合模型、已启用渠道模型、已启用官方端点模型与旧配置告警。
func (s *sessionService) sessionModels(ctx context.Context) (api.SessionModelsResult, error) {
	res := api.SessionModelsResult{
		Aggregate:           []api.SessionModelOption{},
		Providers:           []api.ProviderModels{},
		Official:            []api.OfficialEndpointModels{},
		LegacyJetHubWarning: s.d.cfg.HasLegacyExternalJetHub(),
	}

	s.mu.Lock()
	engine := s.engine
	endpoints := s.endpoints
	s.mu.Unlock()

	if engine != nil {
		snap, err := engine.Snapshot(ctx)
		if err != nil {
			s.logger.Warn("读取聚合模型目录失败", "err", err)
		} else {
			for _, m := range snap.Models {
				res.Aggregate = append(res.Aggregate, api.SessionModelOption{
					ID:            aggregate.RoutePrefix + "/" + m.ID,
					ContextWindow: m.ContextWindow("", ""),
					Name:          m.Name,
				})
			}
			for _, cat := range snap.Providers {
				if !cat.Enabled {
					continue
				}
				accounts, accErr := s.d.providers.ListAccounts(ctx, cat.Provider)
				healthy := 0
				if accErr == nil {
					for _, acc := range accounts {
						if acc.Enabled && acc.Status == store.AccountStatusOK {
							healthy++
						}
					}
				}
				models := make([]api.SessionModelOption, 0, len(cat.Models))
				for _, m := range cat.Models {
					name := m.DisplayName
					if name == "" {
						name = m.ID
					}
					models = append(models, api.SessionModelOption{
						ID:            cat.Provider + "/" + m.ID,
						Name:          name,
						ContextWindow: m.ContextWindow,
					})
				}
				res.Providers = append(res.Providers, api.ProviderModels{
					Provider:        cat.Provider,
					DisplayName:     cat.DisplayName,
					HealthyAccounts: healthy,
					Models:          models,
				})
			}
		}
	}

	if endpoints != nil {
		official, err := endpoints.enabledModelOptions(ctx)
		if err != nil {
			s.logger.Warn("读取官方端点模型失败", "err", err)
		} else {
			res.Official = official
		}
	}
	return res, nil
}

// setModel 更新会话的模型来源、模型标识与推理强度，并广播 session.updated。
func (s *sessionService) setModel(ctx context.Context, p api.SessionSetModelParams) error {
	row, err := s.d.sessions.Get(ctx, strings.TrimSpace(p.ID))
	if err != nil {
		return mapStoreError(err)
	}
	if row.Mode == store.SessionModeExecutor && row.TaskID != "" {
		return rpc.InvalidParams("下发任务的模型已由受理决策绑定")
	}
	source := strings.ToLower(strings.TrimSpace(p.ModelSource))
	modelID := strings.TrimSpace(p.ModelID)
	reasoning := strings.TrimSpace(p.Reasoning)
	switch source {
	case api.ModelSourceAggregate:
		if !strings.HasPrefix(modelID, aggregate.RoutePrefix+"/") || len(modelID) <= len(aggregate.RoutePrefix)+1 {
			return rpc.InvalidParams("aggregate 来源的 modelId 须形如 aggregate/<模型>")
		}
	case api.ModelSourceProvider:
		prefix, rest, ok := strings.Cut(modelID, "/")
		if !ok || strings.TrimSpace(prefix) == "" || strings.TrimSpace(rest) == "" {
			return rpc.InvalidParams("provider 来源的 modelId 须形如 <渠道>/<模型>")
		}
	case api.ModelSourceOfficial:
		if !strings.HasPrefix(modelID, "official:") {
			return rpc.InvalidParams("official 来源的 modelId 须形如 official:<端点ID>/<模型>")
		}
	case api.ModelSourceTier:
		// 回到档位时清空模型覆盖，由档位重新解析。
		modelID = ""
	default:
		return rpc.InvalidParams(fmt.Sprintf("modelSource 只接受 aggregate、provider、official 或 tier，实际为 %q", p.ModelSource))
	}
	if reasoning != "" {
		switch reasoning {
		case "low", "medium", "high", "max":
		default:
			return rpc.InvalidParams(fmt.Sprintf("reasoning 只接受 low、medium、high 或 max，实际为 %q", p.Reasoning))
		}
	}

	// 先按待写入的模型解析一次，确认渠道有可用账号或官方端点可用后再落库。
	probe := row
	probe.ModelSource = source
	probe.ModelID = modelID
	probe.Reasoning = reasoning
	resolved, resolveErr := s.resolveSessionModel(ctx, probe)
	if resolveErr != nil {
		return resolveErr
	}
	if err := s.d.sessions.UpdateModel(ctx, row.ID, source, modelID, reasoning); err != nil {
		return mapStoreError(err)
	}
	if run := s.run(row.ID); run != nil {
		if runner := run.currentRunner(); runner != nil {
			client := &sessionModelClient{
				svc:       s,
				sessionID: row.ID,
				taskID:    row.ID,
				taskTitle: row.Title,
				owner:     leaseOwnerOf(row),
				inner:     resolved.client,
				resolved:  resolved,
			}
			runner.SetModel(client, resolved.model, resolved.reasoning, resolved.contextWindow)
		}
	}
	s.publishUpdated(ctx, row.ID)
	return nil
}

// reloadRouter 按当前 config.yaml 重建档位路由，供 config.migrate_local 热重载。
func (s *sessionService) reloadRouter() {
	cfg := s.d.cfg.Get()
	endpoints := toLLMEndpoints(cfg.LLM.Endpoints)
	tiers := toLLMTiers(cfg.Tiers)
	s.mu.Lock()
	if s.router != nil {
		// 复用同一个路由器实例，已持有引用的调用方立即看到新档位。
		s.router.Reload(endpoints, tiers)
	} else {
		s.router = llm.NewRouter(endpoints, tiers)
	}
	s.mu.Unlock()
}

// createSession 创建 JSONL 日志与 SQLite 索引并发布 session.created。
func (s *sessionService) createSession(ctx context.Context, p api.SessionCreateParams) (store.Session, error) {
	return s.createSessionWithTask(ctx, p, "")
}

// createSessionWithTask 是 createSession 的包内版本，额外允许写入任务身份；
// 两者共用同一条创建路径，不改变对外 RPC 的行为。
func (s *sessionService) createSessionWithTask(ctx context.Context, p api.SessionCreateParams, taskID string) (store.Session, error) {
	return s.createSessionWithID(ctx, p, taskID, "")
}

// createSessionWithID 允许为定时任务预留会话标识创建会话；forcedID 为空时自动生成。
func (s *sessionService) createSessionWithID(ctx context.Context, p api.SessionCreateParams, taskID, forcedID string) (store.Session, error) {
	if strings.TrimSpace(p.WorkspacePath) == "" {
		return store.Session{}, rpc.InvalidParams("workspacePath 不能为空")
	}
	wsPath, err := store.NormalizePath(p.WorkspacePath)
	if err != nil {
		return store.Session{}, rpc.InvalidParams(err.Error())
	}
	if info, statErr := os.Stat(wsPath); statErr != nil || !info.IsDir() {
		return store.Session{}, rpc.PathNotDir(fmt.Sprintf("工作目录不存在或不是目录：%s", wsPath))
	}

	mode := strings.ToLower(strings.TrimSpace(p.Mode))
	if mode == "" {
		mode = api.SessionModeInteractive
	}
	switch mode {
	case api.SessionModeInteractive, api.SessionModeExecutor, api.SessionModeSubagent:
	default:
		return store.Session{}, rpc.InvalidParams(fmt.Sprintf("mode 只接受 interactive、executor 或 subagent，实际为 %q", p.Mode))
	}

	tier := strings.TrimSpace(p.Tier)
	modelSource := strings.ToLower(strings.TrimSpace(p.ModelSource))
	modelID := strings.TrimSpace(p.ModelID)
	reasoning := strings.TrimSpace(p.Reasoning)
	if modelSource == store.ModelSourceTier && modelID == "" {
		// 显式传回 tier 来源时按档位模式处理，不要求 modelId。
		modelSource = ""
	}
	explicitModel := modelSource != "" || modelID != ""
	if explicitModel {
		normalizedSource, normalizedID, normalizedReasoning, coordErr := normalizeModelCoordinate(modelSource, modelID, reasoning)
		if coordErr != nil {
			return store.Session{}, coordErr
		}
		modelSource, modelID, reasoning = normalizedSource, normalizedID, normalizedReasoning
		if _, resolveErr := s.resolveSessionTarget(store.Session{
			Tier:        tier,
			ModelSource: modelSource,
			ModelID:     modelID,
			Reasoning:   reasoning,
		}); resolveErr != nil {
			return store.Session{}, resolveErr
		}
		if catalogErr := s.verifyCatalogModel(modelSource, modelID); catalogErr != nil {
			return store.Session{}, catalogErr
		}
	} else {
		modelSource = store.ModelSourceTier
		if tier == "" {
			tier = s.d.cfg.Get().LLM.DefaultTier
		}
		if _, _, err := s.resolveTier(tier); err != nil {
			return store.Session{}, err
		}
	}

	var id string
	if trimmedID := strings.TrimSpace(forcedID); trimmedID != "" {
		if err := session.ValidateID(trimmedID); err != nil {
			return store.Session{}, rpc.InvalidParams(fmt.Sprintf("非法预留会话 ID: %v", err))
		}
		id = trimmedID
	} else {
		var genErr error
		id, genErr = newSessionID()
		if genErr != nil {
			return store.Session{}, rpc.InternalError(genErr.Error())
		}
	}
	title := strings.TrimSpace(p.Title)

	log, err := session.CreateInDir(session.SessionsDir(), id, session.SessionMeta{
		SessionID:     id,
		WorkspacePath: wsPath,
		Title:         title,
		Mode:          mode,
		Tier:          tier,
		TaskID:        taskID,
	})
	if err != nil {
		return store.Session{}, rpc.InternalError(err.Error())
	}
	eventCount := log.LastSeq()
	if closeErr := log.Close(); closeErr != nil {
		s.logger.Warn("关闭新建会话日志失败", "session", id, "err", closeErr)
	}

	created, err := s.d.sessions.Create(ctx, store.Session{
		ID:            id,
		WorkspacePath: wsPath,
		Title:         title,
		Mode:          mode,
		Tier:          tier,
		ModelSource:   modelSource,
		ModelID:       modelID,
		Reasoning:     reasoning,
		Status:        store.SessionStatusIdle,
		TaskID:        taskID,
		EventCount:    eventCount,
	})
	if err != nil {
		// 索引写入失败时删除已建日志，避免留下无索引的孤立文件。
		_ = os.Remove(sessionLogPath(id))
		return store.Session{}, mapStoreError(err)
	}

	// 主Agent 会话在此固定默认注入设置，后续每轮 Turn 复用同一份名单。
	if p.MainAgent {
		s.registerMainAgent(created.ID, p)
	}

	s.d.bus.Publish(api.TopicSessionCreated, api.SessionCreatedEvent{Meta: toSessionMeta(created)})
	return created, nil
}

// getSession 返回会话元数据、增量日志事件与待处理的审批与提问。
func (s *sessionService) getSession(ctx context.Context, p api.SessionGetParams) (api.SessionGetResult, error) {
	row, err := s.d.sessions.Get(ctx, p.ID)
	if err != nil {
		return api.SessionGetResult{}, mapStoreError(err)
	}

	res := api.SessionGetResult{
		Meta:      toSessionMeta(row),
		Events:    []json.RawMessage{},
		Approvals: []api.ApprovalRequest{},
		Questions: []api.QuestionRequest{},
	}

	res.Meta.ContextWindow = s.activeWindow(ctx, row)
	// 运行中的会话直接读内存中的事件，避免与追加写入争用同一文件句柄。
	if run := s.run(row.ID); run != nil {
		if log := run.currentLog(); log != nil {
			res.Events = encodeEvents(log.Events(p.AfterSeq))
			res.Approvals, res.Questions = run.pending()
			return res, nil
		}
		// Turn 尚未把日志句柄登记到运行态，退回读文件的路径，保证快照不返回空事件。
	}

	log, openErr := session.OpenInDir(session.SessionsDir(), row.ID)
	if openErr != nil {
		// 日志缺失或损坏时仍返回索引元数据，便于前端提示而不是整条会话不可见。
		s.logger.Warn("打开会话日志失败", "session", row.ID, "err", openErr)
		return res, nil
	}
	defer log.Close()
	res.Events = encodeEvents(log.Events(p.AfterSeq))
	return res, nil
}

// send 校验会话未运行与附件合法性后，落盘附件、登记运行态并异步执行一轮 Turn。
func (s *sessionService) send(ctx context.Context, p api.SessionSendParams) error {
	if strings.TrimSpace(p.Content) == "" && len(p.Attachments) == 0 {
		return rpc.InvalidParams("content 与 attachments 不能同时为空")
	}
	row, err := s.d.sessions.Get(ctx, p.ID)
	if err != nil {
		return mapStoreError(err)
	}
	if s.run(row.ID) != nil {
		return rpc.SessionRunning(fmt.Sprintf("会话 %s 正在运行", row.ID))
	}

	policy := s.policyFor(row.Mode)
	if p.ApprovalPolicy != "" && row.Mode == store.SessionModeInteractive {
		policy, err = approval.ParsePolicy(p.ApprovalPolicy)
		if err != nil {
			return rpc.InvalidParams(err.Error())
		}
	}
	attachments, err := saveSessionAttachments(row.ID, p.Attachments)
	if err != nil {
		return rpc.InvalidParams(err.Error())
	}

	if strings.TrimSpace(p.Content) == "" && len(attachments) > 0 && strings.TrimSpace(row.Title) == "" {
		title := autoAttachmentTitle(attachments)
		if title != "" {
			if updateErr := s.d.sessions.UpdateTitle(ctx, row.ID, title); updateErr != nil {
				s.logger.Warn("写入自动附件会话标题失败", "session", row.ID, "err", updateErr)
			} else {
				row.Title = title
			}
		}
	}

	run, err := s.beginRun(s.backgroundContext(), row, policy, nil)
	if err != nil {
		cleanupSavedAttachments(row.ID, attachments)
		return err
	}

	go func() {
		defer s.endRun(run)
		if _, runErr := s.execute(run, row, p.Content, attachments); runErr != nil {
			s.logger.Warn("会话运行结束但未正常完成", "session", row.ID, "err", runErr)
		}
	}()
	return nil
}

// getAttachment 严格校验会话与附件 ID 后读取附件字节、名称与真实 MIME 类型。
func (s *sessionService) getAttachment(ctx context.Context, p api.SessionAttachmentGetParams) (api.SessionAttachmentGetResult, error) {
	if err := session.ValidateID(p.SessionID); err != nil {
		return api.SessionAttachmentGetResult{}, rpc.InvalidParams(fmt.Sprintf("非法 sessionId: %v", err))
	}
	if err := session.ValidateID(p.AttachmentID); err != nil {
		return api.SessionAttachmentGetResult{}, rpc.InvalidParams(fmt.Sprintf("非法 attachmentId: %v", err))
	}

	row, err := s.d.sessions.Get(ctx, p.SessionID)
	if err != nil {
		return api.SessionAttachmentGetResult{}, mapStoreError(err)
	}

	attMeta, found := s.findAttachmentMeta(row.ID, p.AttachmentID)
	var (
		data      []byte
		mediaType string
		readErr   error
	)
	if found && strings.TrimSpace(attMeta.RelPath) != "" {
		data, mediaType, readErr = session.ReadAttachmentByRelPath(attMeta.RelPath)
	} else {
		data, mediaType, readErr = session.ReadAttachment(row.ID, p.AttachmentID)
	}
	if readErr != nil {
		if errors.Is(readErr, os.ErrNotExist) {
			return api.SessionAttachmentGetResult{}, rpc.RequestNotFound(fmt.Sprintf("会话 %s 下附件 %s 不存在", row.ID, p.AttachmentID))
		}
		if errors.Is(readErr, session.ErrInvalidAttachmentID) ||
			errors.Is(readErr, session.ErrPathTraversal) ||
			errors.Is(readErr, session.ErrUnsupportedAttachment) ||
			errors.Is(readErr, session.ErrEmptyAttachment) ||
			errors.Is(readErr, session.ErrAttachmentTooLarge) {
			return api.SessionAttachmentGetResult{}, rpc.InvalidParams(readErr.Error())
		}
		return api.SessionAttachmentGetResult{}, rpc.InternalError(readErr.Error())
	}

	name := strings.TrimSpace(attMeta.Name)
	if name == "" {
		name = p.AttachmentID
	}
	if mediaType == "" {
		mediaType = strings.TrimSpace(attMeta.MediaType)
	}
	if mediaType == "" {
		mediaType = "application/octet-stream"
	}

	return api.SessionAttachmentGetResult{
		MediaType:  mediaType,
		Name:       name,
		DataBase64: base64.StdEncoding.EncodeToString(data),
	}, nil
}

func (s *sessionService) findAttachmentMeta(sessionID, attachmentID string) (session.Attachment, bool) {
	if run := s.run(sessionID); run != nil {
		if log := run.currentLog(); log != nil {
			return findAttachmentInEvents(log.Events(0), attachmentID)
		}
	}
	log, err := session.OpenInDir(session.SessionsDir(), sessionID)
	if err != nil {
		return session.Attachment{}, false
	}
	defer log.Close()
	return findAttachmentInEvents(log.Events(0), attachmentID)
}

func findAttachmentInEvents(events []session.Event, attachmentID string) (session.Attachment, bool) {
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Type != session.EventUserMessage {
			continue
		}
		var msg session.UserMessage
		if err := events[i].DecodeData(&msg); err != nil {
			continue
		}
		for _, att := range msg.Attachments {
			if att.ID == attachmentID {
				return att, true
			}
		}
	}
	return session.Attachment{}, false
}

func saveSessionAttachments(sessionID string, inputs []api.AttachmentInput) ([]session.Attachment, error) {
	if len(inputs) == 0 {
		return nil, nil
	}
	saved := make([]session.Attachment, 0, len(inputs))
	for _, in := range inputs {
		hasB64 := strings.TrimSpace(in.DataBase64) != ""
		hasPath := strings.TrimSpace(in.Path) != ""
		var (
			att session.Attachment
			err error
		)
		switch {
		case hasB64 && hasPath:
			cleanupSavedAttachments(sessionID, saved)
			return nil, errors.New("附件只能二选一提供 dataBase64 或 path")
		case hasB64:
			att, err = session.SaveAttachmentFromBase64(sessionID, in.Name, in.MediaType, in.DataBase64)
		case hasPath:
			att, err = session.SaveAttachmentFromPath(sessionID, in.Name, in.MediaType, in.Path)
		default:
			cleanupSavedAttachments(sessionID, saved)
			return nil, errors.New("附件必须提供 dataBase64 或 path")
		}
		if err != nil {
			cleanupSavedAttachments(sessionID, saved)
			return nil, err
		}
		saved = append(saved, att)
	}
	return saved, nil
}

func cleanupSavedAttachments(sessionID string, attachments []session.Attachment) {
	for _, att := range attachments {
		if p := session.ResolveAttachmentPath(sessionID, att); p != "" {
			_ = os.Remove(p)
		}
	}
}

func autoAttachmentTitle(attachments []session.Attachment) string {
	if len(attachments) == 0 {
		return ""
	}
	first := attachments[0]
	prefix := "[附件] "
	if first.IsImage {
		prefix = "[图片] "
	}
	name := strings.TrimSpace(first.Name)
	if name == "" {
		name = first.ID
	}
	if len(attachments) > 1 {
		name = fmt.Sprintf("%s 等 %d 个文件", name, len(attachments))
	}
	title := prefix + name
	if runes := []rune(title); len(runes) > 40 {
		title = string(runes[:40]) + "…"
	}
	return title
}

// beginRun 为会话登记运行态：会话已在运行返回 -32021。
// 返回前已把索引状态置为 running，故状态写回不会晚于 Turn 结束时的写回。
// 运行计数器在此计入并交由调用方 Done，保证 Stop 的等待不会与登记交叉。
func (s *sessionService) beginRun(parent context.Context, row store.Session, policy approval.Policy, dispatch *dispatchRun) (*sessionRun, error) {
	if parent == nil {
		parent = context.Background()
	}
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return nil, rpc.InternalError("服务正在关闭，不接受新的会话运行")
	}
	if _, ok := s.running[row.ID]; ok {
		s.mu.Unlock()
		return nil, rpc.SessionRunning(fmt.Sprintf("会话 %s 正在运行", row.ID))
	}
	runCtx, cancel := context.WithCancel(parent)
	run := &sessionRun{
		workspacePath: row.WorkspacePath,
		dispatch:      dispatch,
		id:            row.ID,
		owner:         leaseOwnerOf(row),
		ctx:           runCtx,
		cancel:        cancel,
		startedAt:     time.Now(),
		policy:        policy,
		approvals:     make(map[string]*pendingApproval),
		questions:     make(map[string]*pendingQuestion),
	}
	// 计数器在登记运行的同一把锁内计入，Stop 的等待因此不会漏掉刚登记的 Turn。
	s.wg.Add(1)
	s.running[row.ID] = run
	s.mu.Unlock()

	s.setStatus(context.WithoutCancel(runCtx), row.ID, store.SessionStatusRunning)
	// 任务追踪以会话 ID 为任务身份：首轮记为开始，后续轮记为人工续跑。
	s.beginSessionTask(row)
	s.notifyStatus()
	return run, nil
}

// beginSessionTask 把本轮 Turn 的开始登记到任务追踪；未注入账本入口时不做任何事。
func (s *sessionService) beginSessionTask(row store.Session) {
	s.mu.Lock()
	meter := s.meter
	s.mu.Unlock()
	if meter == nil {
		return
	}
	meter.beginSessionTask(row.ID, row.Title)
}

// endSessionTask 把本轮 Turn 的终态与有效工作时长写回任务追踪。
func (s *sessionService) endSessionTask(run *sessionRun, status string) {
	s.mu.Lock()
	meter := s.meter
	engine := s.engine
	s.mu.Unlock()
	if meter == nil || run == nil {
		return
	}
	// 任务占用只在中断终态（出错或被取消）释放：对照 JetHub 的 turn/end 处理，
	// 「轮次正常完成不释放」，否则多轮会话每轮收尾都会把任务的候选重排一次。
	// 释放按**任务身份**（run.owner）而不是会话身份：同一任务的多个会话共用一份占用。
	if status == store.SessionStatusFailed || status == store.SessionStatusCancelled {
		if engine != nil && run.owner != "" {
			engine.ReleaseTask(run.owner)
		}
	}
	meter.endSessionTask(run.id, taskStatusFromSession(status), time.Since(run.startedAt).Milliseconds())
}

// taskStatusFromSession 把会话终态映射为任务追踪状态。
func taskStatusFromSession(status string) string {
	switch status {
	case store.SessionStatusDone:
		return ledger.TaskStatusDone
	case store.SessionStatusCancelled:
		return ledger.TaskStatusCancelled
	default:
		return ledger.TaskStatusFailed
	}
}

// endRun 清理运行态、推送状态栏变化并交回运行计数。
// 允许重复调用：仅首个调用匹配到自身运行态时才 Done，避免计数被多减。
func (s *sessionService) endRun(run *sessionRun) {
	run.cancel()
	s.mu.Lock()
	owned := false
	if cur, ok := s.running[run.id]; ok && cur == run {
		delete(s.running, run.id)
		owned = true
	}
	s.mu.Unlock()
	if !owned {
		return
	}
	s.notifyStatus()
	s.wg.Done()
	if sch := s.scheduleService(); sch != nil {
		sch.onSessionIdle(run.id)
	}
}

// approvalRoots 是免审批读取的目录：工作目录、超长输出落盘、本会话附件与全局技能。
func approvalRoots(row store.Session, loader *skills.Loader) []string {
	return []string{row.WorkspacePath, session.SpillDir(), session.AttachmentsDir(row.ID), loader.GlobalDir()}
}

// approvalMemory 返回会话级审批记忆，使“总是允许”跨轮次生效。
func (s *sessionService) approvalMemory(id string) *approval.Memory {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.approvals[id]
	if !ok {
		m = approval.NewMemory()
		s.approvals[id] = m
	}
	return m
}

// policyFor 返回会话模式对应的审批策略：executor 强制 bypass，其余取配置默认策略。
func (s *sessionService) policyFor(mode string) approval.Policy {
	if mode == store.SessionModeExecutor {
		return approval.PolicyBypass
	}
	return approval.Policy(s.d.cfg.Get().Approval.DefaultPolicy)
}

// execute 执行一轮 Turn：装配工具与 Hook、驱动核心循环、写回索引并广播事件。
// 返回会话最终正文（子会话据此取结论）；error 仅用于日志与状态判定。
func (s *sessionService) execute(run *sessionRun, row store.Session, input string, attachments []session.Attachment) (string, error) {
	outcome, err := s.executeContract(run, row, input, attachments, nil)
	if outcome != nil {
		return outcome.Text, err
	}
	return "", err
}

// executeContract 与 execute 相同，但按结果契约返回校验后的输出；contract 为 nil 时按
// executor 会话默认的 dev-pro 六字段契约处理。
func (s *sessionService) executeContract(run *sessionRun, row store.Session, input string, attachments []session.Attachment, contract *executor.ResultContract) (*executor.Outcome, error) {
	log, err := session.OpenInDir(session.SessionsDir(), row.ID)
	if err != nil {
		s.logger.Error("打开会话日志失败", "session", row.ID, "err", err)
		s.finish(run, nil, store.SessionStatusFailed)
		return nil, err
	}
	defer log.Close()
	run.setLog(log)
	// 水位先对齐到日志末尾：恢复的会话只广播本次 Turn 新增的事件，不重放历史。
	run.markPublished(log.LastSeq())

	runner, err := s.newRunner(run, row, log, input, contract)
	if err != nil {
		s.logger.Error("装配会话运行组件失败", "session", row.ID, "err", err)
		s.finish(run, log, store.SessionStatusFailed)
		return nil, err
	}

	var (
		outcome *executor.Outcome
		reason  string
		runErr  error
		usage   llm.Usage
	)
	if row.Mode == store.SessionModeExecutor {
		self, execErr := executor.New(runner, executor.DefaultMaxFixRounds)
		if execErr != nil {
			s.finish(run, log, store.SessionStatusFailed)
			return nil, execErr
		}
		if contract == nil {
			contract = executor.DevProContract()
		}
		if outcome, runErr = self.RunContract(run.ctx, input, contract); runErr != nil {
			reason = turnReason(run.ctx, runErr)
		} else {
			reason = session.TurnReasonCompleted
		}
		// 执行器内部可能多轮纠错，用量以日志中最近一条 turn.end 为准。
		usage = lastTurnUsage(log)
	} else {
		if row.Mode != store.SessionModeSubagent {
			if sch := s.scheduleService(); sch != nil {
				if notices := sch.drainInjectedNotices(row.ID); len(notices) > 0 {
					input = strings.Join(notices, "\n\n") + "\n\n" + input
				}
			}
		}
		res, turnErr := runner.RunTurn(run.ctx, input, core.WithAttachments(attachments))
		reason = res.Reason
		outcome = &executor.Outcome{Mode: executor.ResultModeText, Text: res.FinalText}
		runErr = turnErr
		usage = res.Usage
	}

	// 用量记账在写回索引之前：账本失败只记日志，不影响会话终态。
	s.meterTurn(row, usage)

	status := statusFromReason(reason)
	if runErr != nil {
		s.logger.Warn("会话 Turn 结束", "session", row.ID, "reason", reason, "status", status, "err", runErr)
	}
	s.finish(run, log, status)
	return outcome, runErr
}

// lastTurnUsage 返回会话日志中最近一条 turn.end 携带的用量；无记录时返回零值。
func lastTurnUsage(log *session.Log) llm.Usage {
	if log == nil {
		return llm.Usage{}
	}
	events := log.Events(0)
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Type != session.EventTurnEnd {
			continue
		}
		var end session.TurnEnd
		if err := events[i].DecodeData(&end); err != nil {
			return llm.Usage{}
		}
		return end.Usage
	}
	return llm.Usage{}
}

// newRunner 装配一次 Turn 需要的全部组件：系统提示、内置与 MCP 工具、审批 Hook、事件广播 Hook。
func (s *sessionService) newRunner(run *sessionRun, row store.Session, log *session.Log, input string, contract *executor.ResultContract) (*core.Runner, error) {
	cfg := s.d.cfg.Get()
	resolved, err := s.resolveSessionModel(run.ctx, row)
	if err != nil {
		return nil, err
	}
	// 创建会话与实际装配之间可能热更新路由，不能把另一个模型的执行结果记入受理档位。
	var pinnedProvider, pinnedAccountID string
	if task := run.dispatch; task != nil && task.selected != nil {
		key := *task.selected
		if !selfModelMatches(resolved, key) || resolved.reasoning != key.Reasoning {
			return nil, rpc.TierUnavailable("执行模型、渠道或推理强度与受理决策不一致")
		}
		if key.Provider != "" || key.AccountID != "" {
			if pcore.IsSupportedProvider(key.Provider) || key.AccountID != "" {
				if resolved.source == api.ModelSourceTier && resolved.provider != store.MyAgentEndpointName {
					return nil, rpc.TierUnavailable(fmt.Sprintf("静态端点 %s 不支持绑定账号 %s，渠道不可用", resolved.provider, key.AccountID))
				}
				pinnedProvider = strings.TrimSpace(key.Provider)
				pinnedAccountID = strings.TrimSpace(key.AccountID)
				if pinnedProvider == "" && pinnedAccountID != "" {
					pool := s.providerPool()
					if pool == nil {
						return nil, rpc.TierUnavailable("内置渠道账号池尚未就绪，渠道不可用")
					}
					acc, getErr := pool.GetAccount(run.ctx, pinnedAccountID)
					if getErr != nil {
						return nil, wrapChannelBindingErr(getErr)
					}
					pinnedProvider = acc.Provider
				}
				if _, bindErr := s.checkSelfChannelBinding(run.ctx, pinnedProvider, pinnedAccountID, resolved.model); bindErr != nil {
					return nil, bindErr
				}
			}
		}
	}
	client := &sessionModelClient{
		svc:             s,
		sessionID:       row.ID,
		taskID:          row.ID,
		taskTitle:       row.Title,
		owner:           leaseOwnerOf(row),
		pinnedProvider:  pinnedProvider,
		pinnedAccountID: pinnedAccountID,
		inner:           resolved.client,
		resolved:        resolved,
	}

	loader := skills.NewLoader(row.WorkspacePath, "")
	injection, isMainAgent := s.mainAgentInjectionOf(row.ID)
	basePrompt := runSystemPrompt(loader, row)
	turnPrompt, err := composerPrompt(loader, input)
	if err != nil {
		return nil, err
	}
	basePrompt += turnPrompt
	if isMainAgent {
		// 主Agent 会话把默认注入的技能清单显式写进系统提示，并引导模型按需加载正文。
		basePrompt = appendInjectedSkills(basePrompt, injection.skills)
	}
	var designTracker *designTurnTracker
	composePrompt := func(withDesign bool) string {
		prompt := basePrompt
		if withDesign && designTracker != nil {
			if section := strings.TrimSpace(designTracker.promptSection()); section != "" {
				prompt = strings.TrimRight(prompt, "\n") + "\n\n" + section
			}
		}
		if row.Mode == store.SessionModeExecutor {
			// 只给结构化模式注入一次输出要求；文本模式不追加六字段约束。
			if contract == nil {
				contract = executor.DevProContract()
			}
			prompt = executor.AppendContractSystemPrompt(prompt, contract)
		}
		return prompt
	}
	designTracker = s.newDesignTurnTracker(row, log, loader, input, injection.skills, composePrompt)
	systemPrompt := composePrompt(designTracker.isActive())

	// 按工具配置向交互主会话开放绑定工作区与发起会话的 dispatch 工具；执行器与子会话不得递归分发。
	allowed := cfg.MainAgent.DefaultTools
	if isMainAgent {
		allowed = injection.tools
	}
	dispatch := s.dispatchBackendForSession(row, allowed)
	var runID string
	if run.dispatch != nil {
		runID = run.dispatch.runID
	}
	designBackend := newSessionDesignBackend(s.designService(), designTracker, row)
	scheduleBackend, scheduleTools := s.scheduleBackendForSession(row, allowed)
	reg := core.NewRegistry()
	if err := tools.RegisterBuiltins(reg, tools.Options{
		CWD:    row.WorkspacePath,
		Skills: loader,
		// 受托 self 可沿用 ask_user；分发后端仍只给交互主会话，审批模式仍按 row.Mode 判定。
		ExecutorMode:  row.Mode == store.SessionModeExecutor && runID == "",
		SubagentMode:  row.Mode == store.SessionModeSubagent,
		SessionID:     row.ID,
		AllowTools:    injection.tools,
		Dispatch:      dispatch,
		Design:        designBackend,
		Schedule:      scheduleBackend,
		ScheduleTools: scheduleTools,
		Todo: func(_ context.Context, items []session.TodoItem) error {
			ev, appendErr := log.Append(session.EventTodoUpdated, session.TodoUpdated{Items: items})
			if appendErr != nil {
				return appendErr
			}
			s.publishEvent(row.ID, ev)
			run.markPublished(ev.Seq)
			s.notifyEventActivity(run, ev)
			return nil
		},
		Asker: func(ctx context.Context, question string, options []string) (string, error) {
			return s.askUser(ctx, run, question, options)
		},
		Subagent: func(ctx context.Context, req tools.SubagentRequest) (string, error) {
			return s.runSubagent(ctx, row, req)
		},
	}); err != nil {
		return nil, err
	}

	if reg.Has(tools.ToolScheduleCreate) || reg.Has(tools.ToolScheduleEdit) {
		basePrompt = strings.TrimRight(basePrompt, "\n") + "\n\n" + tools.ScheduleManagementAuthorization
		systemPrompt = composePrompt(designTracker.isActive())
	}

	if backend, ok := dispatch.(*dispatchBackend); ok && reg.Has(tools.ToolDispatch) {
		message := &taskMessageTool{backend: backend}
		if toolAllowedByList(allowed, message.Name()) {
			if err := reg.Register(message); err != nil {
				return nil, err
			}
		}
		answer := &taskAnswerTool{backend: backend}
		if toolAllowedByList(allowed, answer.Name()) {
			if err := reg.Register(answer); err != nil {
				return nil, err
			}
		}
	}

	// 已按推理强度计分的下发不能在执行中改档，否则验收样本将归入错误的档位。
	if isDeepSeekModelName(resolved.model) && (run.dispatch == nil || run.dispatch.selected == nil) {
		reasoningTool := &setReasoningTool{run: run}
		if toolAllowedByList(allowed, reasoningTool.Name()) {
			if err := reg.Register(reasoningTool); err != nil {
				return nil, err
			}
		}
	}

	// MCP 工具在后台连接阶段已适配到独立注册表，此处只克隆，不重复列举远端工具；
	// 与已注册内置工具或内置设计工具同名的外部工具自动跳过，避免重复暴露。
	s.waitMCPReady(run.ctx)
	if remote := s.mcpRegistry(); remote != nil {
		for _, name := range remote.Names() {
			if tools.ShouldSkipExternalTool(reg, name, designBackend != nil) {
				continue
			}
			t, ok := remote.Get(name)
			if !ok {
				continue
			}
			if err := reg.Register(t); err != nil {
				s.logger.Warn("注册 MCP 工具失败，已跳过", "session", row.ID, "tool", name, "err", err)
			}
		}
	}

	hooks := core.NewHookChain()
	designTracker.attachPreApprovalHooks(hooks)
	// PolicyBypass 会话（如 dispatch 执行器/子代理临时会话）不需要跨轮审批记忆，
	// 避免在 s.approvals 中随下发次数无限累积条目。
	var mem *approval.Memory
	if run.policy != approval.PolicyBypass {
		mem = s.approvalMemory(row.ID)
	}
	approver, err := approval.New(approval.Options{
		Policy:        run.policy,
		Mode:          row.Mode,
		Tools:         cfg.Approval.Allowlist.Tools,
		ShellPrefixes: cfg.Approval.Allowlist.ShellPrefixes,
		Slice:         approvalSlice(row),
		Roots:         approvalRoots(row, loader),
		Memory:        mem,
		Prompter: approval.PrompterFunc(func(ctx context.Context, req approval.Request) (string, error) {
			return s.promptApproval(ctx, run, log, req)
		}),
	})
	if err != nil {
		return nil, err
	}
	approver.Attach(hooks)
	designTracker.attachPostApprovalHooks(hooks)

	// 循环防护与 step/pre 自动压缩由 core.NewRunner 按 LoopLimit 与 CompactRatio 自动挂载。
	hooks.Register(core.HookLLMStream, s.streamHook(run))
	flush := s.flushHook(run, log)
	for _, point := range []core.HookPoint{core.HookTurnStart, core.HookStepPre, core.HookLLMRequest, core.HookStepPost, core.HookTurnEnd} {
		hooks.Register(point, flush)
	}

	runner, err := core.NewRunner(core.RunnerConfig{
		RunID:           runID,
		Log:             log,
		Client:          client,
		Tools:           reg,
		Hooks:           hooks,
		SystemPrompt:    systemPrompt,
		Model:           resolved.model,
		ReasoningEffort: resolved.reasoning,
		ContextWindow:   resolved.contextWindow,
		SpillBytes:      cfg.Context.SpillBytes,
		CompactRatio:    cfg.Context.CompactRatio,
		LoopLimit:       cfg.Context.LoopLimit,
	})
	if err != nil {
		return nil, err
	}
	designTracker.bindRunner(runner)
	run.setRunner(runner)
	return runner, nil
}

// waitMCPReady 等待后台连接阶段结束，取消时立即返回。
func (s *sessionService) waitMCPReady(ctx context.Context) {
	s.mu.Lock()
	ready := s.mcpReady
	s.mu.Unlock()
	waitReady(ctx, ready)
}

// streamHook 把模型流式增量转发为 session.stream 事件，并触发会话活跃回调。
func (s *sessionService) streamHook(run *sessionRun) core.HookFunc {
	sessionID := run.id
	return func(_ context.Context, ev *core.HookEvent) (core.HookResult, error) {
		if ev == nil || ev.StreamEvent == nil {
			return core.AllowResult(), nil
		}
		if ev.StreamEvent.Type == llm.EventReset {
			s.d.bus.Publish(api.TopicSessionStream, api.SessionStreamEvent{SessionID: sessionID, Kind: api.SessionStreamReset})
			return core.AllowResult(), nil
		}
		if ev.StreamEvent.Text == "" {
			return core.AllowResult(), nil
		}
		kind := ""
		switch ev.StreamEvent.Type {
		case llm.EventTextDelta:
			kind = api.SessionStreamText
		case llm.EventReasoningDelta:
			kind = api.SessionStreamReasoning
		default:
			return core.AllowResult(), nil
		}
		s.d.bus.Publish(api.TopicSessionStream, api.SessionStreamEvent{
			SessionID: sessionID,
			Kind:      kind,
			Delta:     ev.StreamEvent.Text,
		})
		// 流式增量同样视为会话活跃：长回复期间不应触发空闲超时。
		run.notifyStreamActivity(ev.StreamEvent.Text)
		return core.AllowResult(), nil
	}
}

// flushHook 把日志中尚未广播的事件按序发布为 session.event。
func (s *sessionService) flushHook(run *sessionRun, log *session.Log) core.HookFunc {
	return func(context.Context, *core.HookEvent) (core.HookResult, error) {
		s.flushEvents(run, log)
		return core.AllowResult(), nil
	}
}

// flushEvents 发布序号大于已广播水位的事件。
func (s *sessionService) flushEvents(run *sessionRun, log *session.Log) {
	for _, ev := range log.Events(run.publishedSeq()) {
		s.publishEvent(run.id, ev)
		run.markPublished(ev.Seq)
		// 事件成功广播后再触发活跃回调，下发服务据此重置空闲超时并同步日志流。
		s.notifyEventActivity(run, ev)
	}
}

// publishEvent 把单条会话日志事件发布为 session.event。
func (s *sessionService) publishEvent(sessionID string, ev session.Event) {
	raw, err := json.Marshal(ev)
	if err != nil {
		s.logger.Warn("序列化会话事件失败", "session", sessionID, "seq", ev.Seq, "err", err)
		return
	}
	s.d.bus.Publish(api.TopicSessionEvent, api.SessionEventPayload{SessionID: sessionID, Event: raw})
}

// notifyEventActivity 在事件已广播后触发会话活跃回调，携带完整事件。
func (s *sessionService) notifyEventActivity(run *sessionRun, ev session.Event) {
	run.notifyEventActivity(ev)
}

// promptApproval 实现 approval.Prompter：登记挂起审批、广播 session.approval 并等待用户决策。
func (s *sessionService) promptApproval(ctx context.Context, run *sessionRun, log *session.Log, req approval.Request) (string, error) {
	item := &pendingApproval{
		req: api.ApprovalRequest{
			RequestID: req.RequestID,
			Tool:      req.Tool,
			Slice:     req.Slice,
			Summary:   req.Summary,
			Command:   req.Command,
		},
		ch: make(chan string, 1),
	}
	if !run.addApproval(item) {
		return "", errors.New("会话已结束，审批请求被丢弃")
	}
	defer func() {
		run.removeApproval(req.RequestID)
		s.syncPendingStatus(run)
	}()

	s.syncPendingStatus(run)
	s.d.bus.Publish(api.TopicSessionApproval, api.SessionApprovalEvent{SessionID: run.id, ApprovalRequest: item.req})

	decision, err := run.wait(ctx, item.ch)
	if err != nil {
		return "", err
	}

	if _, appendErr := log.Append(session.EventApprovalDecision, session.ApprovalDecision{
		RequestID: req.RequestID,
		Tool:      req.Tool,
		Summary:   req.Summary,
		Decision:  decision,
	}); appendErr != nil {
		s.logger.Warn("写入审批裁决事件失败", "session", run.id, "err", appendErr)
	}
	return decision, nil
}

// askUser 实现 ask_user 工具回调：登记挂起提问、广播 session.question 并等待用户回答。
func (s *sessionService) askUser(ctx context.Context, run *sessionRun, question string, options []string) (string, error) {
	item := &pendingQuestion{
		req: api.QuestionRequest{
			RequestID: newQuestionRequestID(),
			Question:  question,
			Options:   options,
		},
		ch: make(chan string, 1),
	}
	if !run.addQuestion(item) {
		return "", errors.New("会话已结束，提问请求被丢弃")
	}
	defer func() {
		run.removeQuestion(item.req.RequestID)
		s.syncPendingStatus(run)
	}()

	s.syncPendingStatus(run)
	s.d.bus.Publish(api.TopicSessionQuestion, api.SessionQuestionEvent{SessionID: run.id, QuestionRequest: item.req})
	return run.wait(ctx, item.ch)
}

// runSubagent 为 subagent 工具创建子会话并同步跑完一轮，返回其最终正文。
func (s *sessionService) runSubagent(ctx context.Context, parent store.Session, req tools.SubagentRequest) (string, error) {
	tier := strings.TrimSpace(req.Tier)
	if tier == "" {
		tier = parent.Tier
	}
	child, err := s.createSession(ctx, api.SessionCreateParams{
		WorkspacePath: parent.WorkspacePath,
		Tier:          tier,
		Mode:          api.SessionModeSubagent,
		Title:         subagentTitle(req.Role),
	})
	if err != nil {
		return "", err
	}

	// 在登记运行前继承父会话策略，避免子会话挂起等待无人应答的审批。
	policy := s.policyFor(child.Mode)
	if parentRun := s.run(parent.ID); parentRun != nil {
		policy = parentRun.policy
	}
	run, err := s.beginRun(ctx, child, policy, nil)
	if err != nil {
		return "", err
	}
	defer s.endRun(run)

	input := strings.TrimSpace(req.Prompt)
	if role := strings.TrimSpace(req.Role); role != "" {
		input = "角色约束：" + role + "\n\n任务：" + input
	}
	outcome, runErr := s.executeContract(run, child, input, nil, nil)
	text := ""
	if outcome != nil {
		text = outcome.Text
	}
	if runErr != nil {
		return "", fmt.Errorf("子会话 %s 执行失败: %w", child.ID, runErr)
	}
	return text, nil
}

// forkSession 复制源会话日志到新会话并注册其索引，发布 session.created。
func (s *sessionService) forkSession(ctx context.Context, p api.SessionForkParams) (api.SessionMeta, error) {
	src, err := s.d.sessions.Get(ctx, p.ID)
	if err != nil {
		return api.SessionMeta{}, mapStoreError(err)
	}

	id, err := newSessionID()
	if err != nil {
		return api.SessionMeta{}, rpc.InternalError(err.Error())
	}
	forked, err := session.ForkInDir(session.SessionsDir(), src.ID, id, p.Seq)
	if err != nil {
		if errors.Is(err, session.ErrInvalidForkSeq) {
			return api.SessionMeta{}, rpc.InvalidParams(err.Error())
		}
		return api.SessionMeta{}, rpc.InternalError(err.Error())
	}
	meta := forked.Meta()
	eventCount := forked.LastSeq()
	if closeErr := forked.Close(); closeErr != nil {
		s.logger.Warn("关闭分叉会话日志失败", "session", id, "err", closeErr)
	}

	title := strings.TrimSpace(p.Title)
	if title == "" {
		title = src.Title
	}
	created, err := s.d.sessions.Create(ctx, store.Session{
		ID:            id,
		WorkspacePath: src.WorkspacePath,
		Title:         title,
		Mode:          src.Mode,
		Tier:          src.Tier,
		ModelSource:   src.ModelSource,
		ModelID:       src.ModelID,
		Reasoning:     src.Reasoning,
		Status:        store.SessionStatusIdle,
		ParentID:      meta.ParentID,
		ForkSeq:       meta.ForkSeq,
		TaskID:        src.TaskID,
		EventCount:    eventCount,
	})
	if err != nil {
		_ = os.Remove(sessionLogPath(id))
		return api.SessionMeta{}, mapStoreError(err)
	}

	out := toSessionMeta(created)
	s.d.bus.Publish(api.TopicSessionCreated, api.SessionCreatedEvent{Meta: out})
	return out, nil
}

// deleteSession 在会话未运行时删除索引与 JSONL 日志文件。
func (s *sessionService) deleteSession(ctx context.Context, id string) error {
	row, err := s.d.sessions.Get(ctx, id)
	if err != nil {
		return mapStoreError(err)
	}
	if s.run(row.ID) != nil {
		return rpc.SessionRunning(fmt.Sprintf("会话 %s 正在运行，请先取消", row.ID))
	}
	sch := s.scheduleService()
	if sch != nil {
		if stopErr := sch.stopSessionTasks(ctx, row.ID); stopErr != nil {
			s.logger.Warn("删除会话时停止关联定时任务失败", "session", row.ID, "err", stopErr)
		}
	}

	// 持有运行态锁执行删除，避免删除过程中 session.send 登记同一会话、日志被删后再被追加写入。
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.running[row.ID]; ok {
		return rpc.SessionRunning(fmt.Sprintf("会话 %s 正在运行，请先取消", row.ID))
	}
	if err := s.d.sessions.Delete(ctx, row.ID); err != nil {
		return mapStoreError(err)
	}
	if sch != nil {
		sch.removeSessionAgent(row.ID)
	}
	if err := os.Remove(sessionLogPath(row.ID)); err != nil && !errors.Is(err, os.ErrNotExist) {
		s.logger.Warn("删除会话日志失败", "session", row.ID, "err", err)
	}
	// 会话已删除，主Agent 注入记录随之失效，避免同一 ID 被复用时沿用旧名单。
	// 此处仍持有 s.mu，不可再次加锁。
	delete(s.mainAgents, row.ID)
	delete(s.approvals, row.ID)
	return nil
}

// setTier 校验新档位可用后更新索引，并对运行中的会话即时切换模型。
func (s *sessionService) setTier(ctx context.Context, p api.SessionSetTierParams) error {
	row, err := s.d.sessions.Get(ctx, p.ID)
	if err != nil {
		return mapStoreError(err)
	}
	if row.Mode == store.SessionModeExecutor && row.TaskID != "" {
		return rpc.InvalidParams("下发任务的模型已由受理决策绑定")
	}
	tier := strings.TrimSpace(p.Tier)
	row.Tier = tier
	row.ModelSource = store.ModelSourceTier
	row.ModelID = ""
	row.Reasoning = ""
	resolved, err := s.resolveSessionModel(ctx, row)
	if err != nil {
		return err
	}
	if err := s.d.sessions.UpdateTier(ctx, row.ID, tier); err != nil {
		return mapStoreError(err)
	}
	// 切换档位后模型来源回到档位解析，清空先前按模型来源记录的覆盖值。
	if err := s.d.sessions.UpdateModel(ctx, row.ID, store.ModelSourceTier, "", ""); err != nil {
		return mapStoreError(err)
	}
	wrapped := &sessionModelClient{
		svc:       s,
		sessionID: row.ID,
		taskID:    row.ID,
		taskTitle: row.Title,
		owner:     leaseOwnerOf(row),
		inner:     resolved.client,
		resolved:  resolved,
	}
	if run := s.run(row.ID); run != nil {
		if runner := run.currentRunner(); runner != nil {
			runner.SetModel(wrapped, resolved.model, resolved.reasoning, resolved.contextWindow)
		}
	}
	s.publishUpdated(ctx, row.ID)
	return nil
}

// finish 把 Turn 结束状态、事件计数与累计用量写回索引，并广播剩余事件与 session.updated。
func (s *sessionService) finish(run *sessionRun, log *session.Log, status string) {
	ctx := context.WithoutCancel(run.ctx)
	if log != nil {
		s.flushEvents(run, log)
		if err := s.d.sessions.UpdateStats(ctx, run.id, summarizeLog(log.Events(0))); err != nil {
			s.logger.Warn("更新会话用量失败", "session", run.id, "err", err)
		}
	}
	s.setStatus(ctx, run.id, status)
	s.endSessionTask(run, status)
}

// setStatus 更新索引中的会话状态并发布 session.updated。
func (s *sessionService) setStatus(ctx context.Context, id, status string) {
	if err := s.d.sessions.UpdateStatus(ctx, id, status); err != nil {
		s.logger.Warn("更新会话状态失败", "session", id, "status", status, "err", err)
		return
	}
	s.publishUpdated(ctx, id)
}

// publishUpdated 读取最新索引并发布 session.updated。
func (s *sessionService) publishUpdated(ctx context.Context, id string) {
	row, err := s.d.sessions.Get(ctx, id)
	if err != nil {
		s.logger.Warn("读取会话索引失败", "session", id, "err", err)
		return
	}
	meta := sessionListMeta(row)
	meta.ContextWindow = s.runningWindow(row.ID)
	s.d.bus.Publish(api.TopicSessionUpdated, api.SessionCreatedEvent{Meta: meta})
}

func sessionListMeta(row store.Session) api.SessionMeta {
	meta := toSessionMeta(row)
	// 新建会话仅有 session.meta，首轮结束后才需要为无标题记录补显示文本。
	if row.EventCount <= 1 || (strings.TrimSpace(row.Title) != "" && row.Title != row.ID) {
		return meta
	}
	// 与会话标签页的首条提问摘要保持一致，不写回索引。
	const titleLimit = 80
	title := strings.Join(strings.Fields(session.FirstInput(row.ID)), " ")
	if chars := []rune(title); len(chars) > titleLimit {
		title = string(chars[:titleLimit]) + "…"
	}
	if title != "" {
		meta.Title = title
	}
	return meta
}

// summarizeLog 汇总整份会话日志的事件条数与累计 token 用量。
func summarizeLog(events []session.Event) store.SessionStats {
	var stats store.SessionStats
	for _, ev := range events {
		if ev.Seq > stats.EventCount {
			stats.EventCount = ev.Seq
		}
		if ev.Type != session.EventAssistantMessage {
			continue
		}
		var msg session.AssistantMessage
		if err := ev.DecodeData(&msg); err != nil || msg.Usage == nil {
			continue
		}
		stats.InputTokens += int64(msg.Usage.InputTokens)
		stats.OutputTokens += int64(msg.Usage.OutputTokens)
	}
	return stats
}

// encodeEvents 把日志事件编码为对外传输的 JSON 原文列表。
func encodeEvents(events []session.Event) []json.RawMessage {
	out := make([]json.RawMessage, 0, len(events))
	for _, ev := range events {
		raw, err := json.Marshal(ev)
		if err != nil {
			continue
		}
		out = append(out, raw)
	}
	return out
}

// runSystemPrompt 按 M1 技术方案 8.1 的顺序拼装系统提示：
// 基础约束 → 用户级与项目级说明 → 技能目录索引。
func runSystemPrompt(loader *skills.Loader, row store.Session) string {
	base := baseSystemPrompt + "\n\n当前会话：模式 " + modeLabel(row.Mode) +
		"，档位 " + row.Tier + "，工作目录 " + row.WorkspacePath + "。"
	return loader.SystemPrompt(base)
}

// appendInjectedSkills 把主Agent 默认注入的技能清单追加到系统提示末尾，并说明加载方式。
// 名单为空时不改动提示，行为与普通会话一致。
func appendInjectedSkills(base string, names []string) string {
	if len(names) == 0 {
		return base
	}
	var b strings.Builder
	b.WriteString(strings.TrimRight(base, "\n"))
	b.WriteString("\n\n## 默认注入的技能\n\n本会话默认启用下列技能；需要其正文时先调用 skill 工具按名称加载，再按正文指示执行：\n")
	for _, name := range names {
		b.WriteString("- " + name + "\n")
	}
	return b.String()
}

// modeLabel 返回会话模式的中文标签。
func modeLabel(mode string) string {
	switch mode {
	case store.SessionModeExecutor:
		return labelExecutor
	case store.SessionModeSubagent:
		return labelSubagent
	default:
		return labelInteractive
	}
}

// approvalSlice 返回审批块标题行的所属切片或模式标签。
func approvalSlice(row store.Session) string {
	if task := strings.TrimSpace(row.TaskID); task != "" {
		return task
	}
	return modeLabel(row.Mode)
}

// subagentTitle 由角色说明生成子会话标题，过长时截断。
func subagentTitle(role string) string {
	role = strings.TrimSpace(role)
	if role == "" {
		return labelSubagent
	}
	if runes := []rune(role); len(runes) > 40 {
		role = string(runes[:40]) + "…"
	}
	return labelSubagent + "：" + role
}

// statusFromReason 把 Turn 结束原因映射为会话状态。
func statusFromReason(reason string) string {
	switch reason {
	case session.TurnReasonCompleted:
		return store.SessionStatusDone
	case session.TurnReasonCancelled:
		return store.SessionStatusCancelled
	default:
		return store.SessionStatusFailed
	}
}

// turnReason 从执行器返回的错误判定 Turn 结束原因。
func turnReason(ctx context.Context, err error) string {
	if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return session.TurnReasonCancelled
	}
	return session.TurnReasonError
}

// sessionLogPath 返回会话 JSONL 日志的路径。
func sessionLogPath(id string) string {
	return filepath.Join(session.SessionsDir(), id+".jsonl")
}

// toSessionMeta 把索引记录转为对外的会话元数据。
func toSessionMeta(s store.Session) api.SessionMeta {
	lastRoute := s.LastRouteJSON
	if len(lastRoute) == 0 {
		lastRoute = json.RawMessage("{}")
	}
	source := s.ModelSource
	if source == "" {
		source = store.ModelSourceTier
	}
	return api.SessionMeta{
		ID:            s.ID,
		WorkspacePath: s.WorkspacePath,
		Title:         s.Title,
		Mode:          s.Mode,
		Tier:          s.Tier,
		ModelSource:   source,
		ModelID:       s.ModelID,
		Reasoning:     s.Reasoning,
		LastRoute:     lastRoute,
		Status:        s.Status,
		ParentID:      s.ParentID,
		ForkSeq:       s.ForkSeq,
		TaskID:        s.TaskID,
		EventCount:    s.EventCount,
		InputTokens:   s.InputTokens,
		OutputTokens:  s.OutputTokens,
		CreatedAt:     s.CreatedAt,
		UpdatedAt:     s.UpdatedAt,
	}
}

// newSessionID 返回形如 20261210-163005-1a2b3c4d 的会话 ID：
// 时间前缀便于人工识别，随机后缀保证同一秒内多次创建不冲突。
func newSessionID() (string, error) {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("生成会话 ID 失败: %w", err)
	}
	return time.Now().Format("20060102-150405") + "-" + hex.EncodeToString(b[:]), nil
}

// newQuestionRequestID 生成提问请求 ID，与审批请求 ID 一样只在会话运行期内有效。
func newQuestionRequestID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "q-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	return "q-" + hex.EncodeToString(b[:])
}

// toLLMEndpoints 把配置中的模型端点转换为路由层结构。
func toLLMEndpoints(in map[string]store.EndpointConfig) map[string]llm.EndpointConfig {
	out := make(map[string]llm.EndpointConfig, len(in))
	for name, ep := range in {
		out[name] = llm.EndpointConfig{
			Protocol:   ep.Protocol,
			BaseURL:    ep.BaseURL,
			APIKey:     ep.APIKey,
			APIKeyFile: ep.APIKeyFile,
		}
	}
	return out
}

// toLLMTiers 把配置中的档位转换为路由层结构。
func toLLMTiers(in map[string]store.TierConfig) map[string]llm.TierConfig {
	out := make(map[string]llm.TierConfig, len(in))
	for name, t := range in {
		out[name] = llm.TierConfig{
			Endpoint:      t.Endpoint,
			Channel:       t.Channel,
			Model:         t.Model,
			Reasoning:     t.Reasoning,
			ContextWindow: t.ContextWindow,
		}
	}
	return out
}

// toMCPServers 把配置中的 MCP 服务器转换为客户端管理器结构；
// 当内置设计工作台已装配时，自动排除指向本机自身的 `L mcp` 自回环配置。
func toMCPServers(in map[string]store.MCPServerConfig, skipSelfDesign bool) map[string]mcp.ServerConfig {
	out := make(map[string]mcp.ServerConfig, len(in))
	for name, srv := range in {
		if skipSelfDesign && isSelfMCPServer(srv) {
			continue
		}
		out[name] = mcp.ServerConfig{
			Type:    srv.Type,
			URL:     srv.URL,
			Command: srv.Command,
			Args:    srv.Args,
		}
	}
	return out
}
