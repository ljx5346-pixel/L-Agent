// Token 用量账本服务：把每次模型请求的用量写入按日与按任务账本，并按范围汇总成看板数据。
//
// 翻译/借鉴自 JetHub（MIT License, Copyright (c) 2026 Jet）的 token-ledger.ts 与
// token-ledger-store.ts。本包只依赖 internal/llm 与 internal/store。
package ledger

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/llm"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// 汇总范围取值，对应 providers.ledger.summary 的 range 参数。
const (
	RangeToday = "today"
	Range7d    = "7d"
	Range30d   = "30d"
	RangeAll   = "all"
)

// defaultTaskLimit 是按任务汇总的条数上限，与仓储缺省值一致。
const defaultTaskLimit = 100

// defaultCreditSampleInterval 是任务运行中的余额采样间隔：采样越密，逐包对账越准，
// 但每次采样都要打上游余额接口，故取与 JetHub 一致的 2 分钟。
const defaultCreditSampleInterval = 2 * time.Minute

// creditSnapshotBudget 是单次余额快照的时间预算；超时只让本次采样缺席，不影响任务本身。
const creditSnapshotBudget = 8 * time.Second

// creditWriteBudget 是收尾对账结果写库的时间预算；收尾采样可能超过调用方自身的短超时，
// 写库必须脱离调用方 ctx 的取消信号独立计时，否则采到了余额却写不进 task_runs。
const creditWriteBudget = 5 * time.Second

// creditExpiryMargin 是包到期前后补采的提前量与推后量（对照 JetHub 的
// DISPATCH_CREDIT_EXPIRY_MARGIN_MS）：采样间隔是 2 分钟，到期前后各补采一次才能
// 把「到期前最后一笔余额」与「到期后余额」分到两次采样上。
const creditExpiryMargin = 30 * time.Second

// epochDay 是 all 范围的起点；仓储按 YYYY-MM-DD 字符串比较，该值小于任何真实记账日期。
const epochDay = "1970-01-01"

// UsageRecord 是一次请求的记账输入。
type UsageRecord struct {
	// Provider 与 Model 是实际服务本笔请求的渠道与模型；渠道为聚合时写实际落点渠道。
	Provider string
	Model    string
	// TaskID 非空时同时累加任务账本；Title 是该任务的展示标题。
	TaskID string
	Title  string
	// Usage 是本次请求的 Token 用量。
	Usage llm.Usage
	// Ts 是记账时间，Unix 毫秒；为零时取当前时间。
	Ts int64
}

// Usage 是一组请求的 Token 用量汇总，字段与 RPC 契约的用量结构一一对应。
type Usage struct {
	Requests         int64 `json:"requests"`
	InputTokens      int64 `json:"inputTokens"`
	OutputTokens     int64 `json:"outputTokens"`
	CacheReadTokens  int64 `json:"cacheReadTokens"`
	CacheWriteTokens int64 `json:"cacheWriteTokens"`
}

// TotalTokens 返回总处理量：输入、输出与缓存命中之和；缓存写入不重复计入。
func (u Usage) TotalTokens() int64 {
	return u.InputTokens + u.OutputTokens + u.CacheReadTokens
}

// DailyPoint 是按日序列的一个点，Day 格式 YYYY-MM-DD。
type DailyPoint struct {
	Day string `json:"day"`
	Usage
}

// ProviderRow 是按渠道汇总的一行。
type ProviderRow struct {
	Provider string `json:"provider"`
	Usage
}

// ModelRow 是按模型汇总的一行。
type ModelRow struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Usage
}

// TaskRow 是按任务身份汇总的一行；Provider 与 Model 仅在该任务只用一个渠道一个模型时非空。
type TaskRow struct {
	TaskID   string `json:"taskId"`
	Title    string `json:"title"`
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Usage
	FirstTs int64 `json:"firstTs"`
	LastTs  int64 `json:"lastTs"`
}

// Summary 是按范围汇总的用量看板数据。
type Summary struct {
	// Range 是实际生效的范围取值。
	Range string `json:"range"`
	// From 与 To 是生效的日期区间，格式 YYYY-MM-DD。
	From string `json:"from"`
	To   string `json:"to"`
	// Total 是区间总用量。
	Total Usage `json:"total"`
	// Daily 是按日序列，无数据的日期补零。
	Daily []DailyPoint `json:"daily"`
	// ByProvider 是按渠道汇总，用量倒序。
	ByProvider []ProviderRow `json:"byProvider"`
	// ByModel 是按模型汇总，用量倒序。
	ByModel []ModelRow `json:"byModel"`
	// ByTask 是按任务汇总，最近使用倒序。
	ByTask []TaskRow `json:"byTask"`
}

// Update 是一次记账完成后的通知载荷。
type Update struct {
	// Record 是刚落库的那笔记录。
	Record UsageRecord
	// Day 是记账日期，格式 YYYY-MM-DD。
	Day string
	// Today 是记账后的今日累计用量，供状态栏直接刷新。
	Today Usage
}

// Options 配置账本服务。
type Options struct {
	// Repo 是账本仓储，必填。
	Repo store.LedgerRepo
	// OnUpdated 在每次记账成功后被调用，用于推送 ledger.updated 与刷新状态栏今日用量。
	// 回调在记账锁之外执行，异常由调用方自行兜底；服务不因回调失败回滚已落库的数据。
	OnUpdated func(Update)
	// OnComm 在每次通信流水入缓冲后被调用，用于推送 ledger.comm 实时事件。
	OnComm func(CommEntry)
	// AccountName 按账号 ID 解析账号昵称；为空串表示不解析。调用发生在记账路径上，实现须自身容错。
	AccountName func(ctx context.Context, accountID string) string
	// TaskLimit 是按任务汇总的条数上限，非正数时取 defaultTaskLimit。
	TaskLimit int
	// Now 可注入时钟，缺省 time.Now。
	Now func() time.Time
	// CreditSnapshot 取一批渠道全部账号的当前余额，用于任务的真实积分对账；
	// 为空时不做对账，任务继续展示估算值并标 reconciled=false。
	CreditSnapshot CreditSnapshotFunc
	// CreditProviders 返回一次运行需要盯哪些渠道：聚合渠道运行时才知道转发到谁，
	// 故由上层按本次运行实际用过的渠道给出；为空时按任务分项里出现过的渠道。
	CreditProviders func(taskID string) []string
	// CreditSampleInterval 是任务运行中的余额采样间隔，非正数时取 defaultCreditSampleInterval。
	CreditSampleInterval time.Duration
	// OnWarn 在对账等旁路能力失败时记一条告警；为空时静默忽略。
	OnWarn func(msg string, args ...any)
}

// Service 是线程安全的 Token 用量账本服务。
type Service struct {
	repo      store.LedgerRepo
	onUpdated func(Update)
	onComm    func(CommEntry)
	acctName  func(ctx context.Context, accountID string) string
	taskLimit int
	now       func() time.Time

	creditSnapshot CreditSnapshotFunc
	creditProvider func(taskID string) []string
	creditInterval time.Duration
	onWarn         func(msg string, args ...any)

	mu        sync.Mutex
	commBuf   []CommEntry
	commSeq   int64
	commLimit int
	// creditRuns 是进行中的任务对账器：任务 ID → 对账运行态。任务结束时取结果并删除。
	creditRuns map[string]*creditRun
}

// creditRun 保存单次任务运行中的对账器与基线完成信号（对照 JetHub session-credits.ts 的 round.before）。
type creditRun struct {
	rec          *Reconciler
	baselineDone chan struct{}
	stopCh       chan struct{}
	stopOnce     sync.Once
}

func (r *creditRun) stop() {
	if r == nil || r.stopCh == nil {
		return
	}
	r.stopOnce.Do(func() {
		close(r.stopCh)
	})
}

// Close 停止所有进行中的后台积分采样协程，避免服务退出或重载时协程滞留。
func (s *Service) Close() {
	s.mu.Lock()
	runs := make([]*creditRun, 0, len(s.creditRuns))
	for id, run := range s.creditRuns {
		runs = append(runs, run)
		delete(s.creditRuns, id)
	}
	s.mu.Unlock()
	for _, run := range runs {
		run.stop()
	}
}

// New 创建账本服务；Repo 必填。
func New(opts Options) (*Service, error) {
	if opts.Repo == nil {
		return nil, errors.New("账本服务需要账本仓储")
	}
	limit := opts.TaskLimit
	if limit <= 0 {
		limit = defaultTaskLimit
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	interval := opts.CreditSampleInterval
	if interval <= 0 {
		interval = defaultCreditSampleInterval
	}
	return &Service{
		repo:           opts.Repo,
		onUpdated:      opts.OnUpdated,
		onComm:         opts.OnComm,
		acctName:       opts.AccountName,
		taskLimit:      limit,
		now:            nowFn,
		creditSnapshot: opts.CreditSnapshot,
		creditProvider: opts.CreditProviders,
		creditInterval: interval,
		onWarn:         opts.OnWarn,
		commLimit:      defaultCommLimit,
		creditRuns:     make(map[string]*creditRun),
	}, nil
}

// logger 返回告警回调；未注入时返回静默实现，旁路失败不影响主流程。
func (s *Service) logger() warnLogger {
	if s.onWarn != nil {
		return warnLogger{s.onWarn}
	}
	return warnLogger{func(string, ...any) {}}
}

// warnLogger 把可选的告警回调包成统一调用点。
type warnLogger struct{ fn func(msg string, args ...any) }

func (w warnLogger) Warn(msg string, args ...any) { w.fn(msg, args...) }

// PruneDailyTree 淘汰超过 90 天保留期的历史日明细，返回实际删除的行数。
// 服务启动时调用一次，保证长期不写入的库也不会无限增长。
func (s *Service) PruneDailyTree(ctx context.Context) (int64, error) {
	return s.repo.PruneDailyTree(ctx, store.LedgerCutoffDay(s.now()))
}

// defaultCommLimit 是内存实时通信流水环形缓冲的保留条数。
const defaultCommLimit = 500

// 通信来源取值。
const (
	CommSourceDirect   = "direct"
	CommSourceGateway  = "gateway"
	CommSourceOfficial = "official"
)

// 任务状态取值，与 task_runs.status 约束一致。
const (
	TaskStatusRunning   = "running"
	TaskStatusDone      = "done"
	TaskStatusPartial   = "partial"
	TaskStatusBlocked   = "blocked"
	TaskStatusFailed    = "failed"
	TaskStatusTimeout   = "timeout"
	TaskStatusCancelled = "cancelled"
)

// 任务来源取值。
const (
	TaskSourceSession  = "session"
	TaskSourceDispatch = "dispatch"
	TaskSourceGateway  = "gateway"
)

// CommEntry 是一条实时通信流水，字段与 RPC 契约的流水条目一一对应。
type CommEntry struct {
	ID               int64   `json:"id"`
	Ts               int64   `json:"ts"`
	Source           string  `json:"source"`
	Provider         string  `json:"provider"`
	AccountID        string  `json:"account_id"`
	AccountNickname  string  `json:"account_nickname"`
	Model            string  `json:"model"`
	TaskID           string  `json:"task_id"`
	TaskTitle        string  `json:"task_title"`
	Status           string  `json:"status"`
	ErrorMsg         string  `json:"error_msg"`
	TTFTMs           int64   `json:"ttft_ms"`
	DurationMs       int64   `json:"duration_ms"`
	InputTokens      int64   `json:"input_tokens"`
	OutputTokens     int64   `json:"output_tokens"`
	CacheReadTokens  int64   `json:"cache_read_tokens"`
	CacheWriteTokens int64   `json:"cache_write_tokens"`
	ReasoningTokens  int64   `json:"reasoning_tokens"`
	TokPerSec        float64 `json:"tok_per_sec"`
}

// CommRecord 是记录一次模型通信的输入；成功与失败均记录。
type CommRecord struct {
	// Source 取 direct、gateway 或 official。
	Source string
	// Provider、Model 是实际服务本笔请求的渠道与模型。
	Provider string
	Model    string
	// AccountID 与 AccountNickname 是实际命中的账号；Nickname 为空时由服务按 AccountID 解析。
	AccountID       string
	AccountNickname string
	// TaskID 与 TaskTitle 是任务身份；TaskSource 指定新任务行的来源，为空时按 Source 推导。
	TaskID     string
	TaskTitle  string
	TaskSource string
	// ErrorMsg 非空表示本次请求失败。
	ErrorMsg        string
	TTFTMs          int64
	DurationMs      int64
	Usage           llm.Usage
	ReasoningTokens int64
	// Ts 是通信时间，Unix 毫秒；为零时取当前时间。
	Ts int64
}

// CommFilter 是实时通信流水的筛选条件。
type CommFilter struct {
	Source   string
	Provider string
	Query    string
	Limit    int
}

// TaskStart 是开始或续跑任务一轮的输入。
type TaskStart struct {
	TaskID      string
	Title       string
	Description string
	Source      string
}

// TaskEnd 是结束任务一轮的输入；Status 取 TaskStatus* 之一。
type TaskEnd struct {
	TaskID string
	Status string
	WorkMs int64
}

// TaskListQuery 是任务列表的查询条件。
type TaskListQuery struct {
	Range    string
	DateFrom string
	DateTo   string
	Query    string
}

// TaskRunRow 是任务列表的一张任务卡片。
type TaskRunRow struct {
	ListID           string  `json:"list_id,omitempty"`
	SliceID          string  `json:"slice_id,omitempty"`
	Tier             string  `json:"tier,omitempty"`
	TaskKey          string  `json:"task_key,omitempty"`
	Routes           string  `json:"routes,omitempty"`
	TaskID           string  `json:"task_id"`
	Title            string  `json:"title"`
	Description      string  `json:"description"`
	Source           string  `json:"source"`
	Status           string  `json:"status"`
	ManualStatus     string  `json:"manual_status"`
	ResumeCount      int64   `json:"resume_count"`
	WorkMs           int64   `json:"work_ms"`
	Requests         int64   `json:"requests"`
	Errors           int64   `json:"errors"`
	InputTokens      int64   `json:"input_tokens"`
	OutputTokens     int64   `json:"output_tokens"`
	CacheReadTokens  int64   `json:"cache_read_tokens"`
	CacheWriteTokens int64   `json:"cache_write_tokens"`
	ReasoningTokens  int64   `json:"reasoning_tokens"`
	EstimatedCredits float64 `json:"estimated_credits"`
	// UsedCredits 与 ExpiredCredits 是逐包余额对账得出的真实消耗与到期作废。
	UsedCredits float64 `json:"used_credits"`
	// ExpiredCredits 是采样区间内到期作废的额度，不计入真实消耗。
	ExpiredCredits float64 `json:"expired_credits"`
	// Reconciled 为假表示没采到余额快照，界面继续展示 estimated_credits 的估算值。
	Reconciled bool  `json:"reconciled"`
	StartedAt  int64 `json:"started_at"`
	EndedAt    int64 `json:"ended_at"`
	UpdatedAt  int64 `json:"updated_at"`
}

// TaskProviderTotal 是一个渠道在查询范围内的估算消耗汇总。
type TaskProviderTotal struct {
	Provider         string  `json:"provider"`
	EstimatedCredits float64 `json:"estimated_credits"`
	Requests         int64   `json:"requests"`
	Errors           int64   `json:"errors"`
	InputTokens      int64   `json:"input_tokens"`
	OutputTokens     int64   `json:"output_tokens"`
}

// TaskListResult 是任务列表查询结果。
type TaskListResult struct {
	Range          string
	From           string
	To             string
	Tasks          []TaskRunRow
	ProviderTotals []TaskProviderTotal
}

// TaskBreakdown 是单任务在某个渠道/账号/模型上的分项明细。
type TaskBreakdown struct {
	Provider         string  `json:"provider"`
	Model            string  `json:"model"`
	AccountID        string  `json:"account_id"`
	AccountNickname  string  `json:"account_nickname"`
	Requests         int64   `json:"requests"`
	Errors           int64   `json:"errors"`
	InputTokens      int64   `json:"input_tokens"`
	OutputTokens     int64   `json:"output_tokens"`
	CacheReadTokens  int64   `json:"cache_read_tokens"`
	CacheWriteTokens int64   `json:"cache_write_tokens"`
	ReasoningTokens  int64   `json:"reasoning_tokens"`
	DurationMs       int64   `json:"duration_ms"`
	EstimatedCredits float64 `json:"estimated_credits"`
	UpdatedAt        int64   `json:"updated_at"`
}

// Record 记录单次请求的用量并触发可选回调。
// 渠道或模型为空时返回错误：账本按 (day, provider, model) 聚合，缺任一维度都无法归账。
func (s *Service) Record(ctx context.Context, rec UsageRecord) error {
	provider := strings.TrimSpace(rec.Provider)
	model := strings.TrimSpace(rec.Model)
	if provider == "" || model == "" {
		return fmt.Errorf("%w: 记账的渠道与模型不能为空", store.ErrInvalidConfig)
	}
	ts := rec.Ts
	if ts <= 0 {
		ts = s.now().UnixMilli()
	}
	day := store.DayString(ts)

	in := store.UsageInput{
		Day:      day,
		Provider: provider,
		Model:    model,
		TaskID:   strings.TrimSpace(rec.TaskID),
		Title:    rec.Title,
		Usage: store.LedgerUsage{
			Requests:         1,
			InputTokens:      int64(rec.Usage.InputTokens),
			OutputTokens:     int64(rec.Usage.OutputTokens),
			CacheReadTokens:  int64(rec.Usage.CacheReadTokens),
			CacheWriteTokens: int64(rec.Usage.CacheWriteTokens),
		},
		Ts: ts,
	}

	// 串行化记账：同一进程内的并发请求按到达顺序落库，回调看到的今日用量不会因交错而回退。
	s.mu.Lock()
	err := s.repo.RecordUsage(ctx, in)
	s.mu.Unlock()
	if err != nil {
		return err
	}

	if s.onUpdated == nil {
		return nil
	}
	today, todayErr := s.repo.Today(ctx, day)
	if todayErr != nil {
		// 回调拿不到今日用量时仍要通知：界面据此重读总览，而不是静默停在旧值上。
		s.onUpdated(Update{Record: rec, Day: day})
		return nil
	}
	s.onUpdated(Update{Record: rec, Day: day, Today: toUsage(today)})
	return nil
}

// Summary 按范围返回按日序列、按渠道、按模型与按任务汇总；未知范围按 today 处理。
func (s *Service) Summary(ctx context.Context, rangeKey string) (Summary, error) {
	rng := normalizeRange(rangeKey)
	// 日界统一按 UTC+8：写入侧用 store.DayString，读取侧必须用同一时区，
	// 否则本机时区与 UTC+8 不同时，今天的账会被读成昨天或明天。
	today := s.now().In(store.LedgerZone)
	to := today.Format(time.DateOnly)
	from := rangeStart(rng, today)

	total, err := s.repo.SumRange(ctx, from, to)
	if err != nil {
		return Summary{}, err
	}
	daily, err := s.repo.DailyRange(ctx, from, to)
	if err != nil {
		return Summary{}, err
	}
	byProvider, err := s.repo.ByProvider(ctx, from, to)
	if err != nil {
		return Summary{}, err
	}
	byModel, err := s.repo.ByModel(ctx, from, to)
	if err != nil {
		return Summary{}, err
	}
	tasks, err := s.repo.Tasks(ctx, from, s.taskLimit)
	if err != nil {
		return Summary{}, err
	}

	points := make([]DailyPoint, 0, len(daily))
	for _, p := range daily {
		points = append(points, DailyPoint{Day: p.Day, Usage: toUsage(p.LedgerUsage)})
	}
	// all 范围的起点是纪元日，补零会把几十年的空日期一起下发；
	// 这里裁到首个有数据的日期，既保留区间内的连续补零，又不让空段撑爆载荷。
	if rng == RangeAll {
		points = trimLeadingEmpty(points)
	}

	providers := make([]ProviderRow, 0, len(byProvider))
	for _, p := range byProvider {
		providers = append(providers, ProviderRow{Provider: p.Provider, Usage: toUsage(p.LedgerUsage)})
	}
	models := make([]ModelRow, 0, len(byModel))
	for _, m := range byModel {
		models = append(models, ModelRow{Provider: m.Provider, Model: m.Model, Usage: toUsage(m.LedgerUsage)})
	}
	taskRows := make([]TaskRow, 0, len(tasks))
	for _, t := range tasks {
		taskRows = append(taskRows, TaskRow{
			TaskID:   t.TaskID,
			Title:    t.Title,
			Provider: t.Provider,
			Model:    t.Model,
			Usage:    toUsage(t.LedgerUsage),
			FirstTs:  t.FirstTs,
			LastTs:   t.LastTs,
		})
	}

	return Summary{
		Range:      rng,
		From:       from,
		To:         to,
		Total:      toUsage(total),
		Daily:      points,
		ByProvider: providers,
		ByModel:    models,
		ByTask:     taskRows,
	}, nil
}

// TodayTotal 返回今日累计总 Token 与请求数，供状态栏展示。
func (s *Service) TodayTotal(ctx context.Context) (Usage, error) {
	usage, err := s.repo.Today(ctx, s.now().In(store.LedgerZone).Format(time.DateOnly))
	if err != nil {
		return Usage{}, err
	}
	return toUsage(usage), nil
}

// 估算积分口径：按每百万 token 折算的简化基准倍率，仅用于任务中心排序与展示估算，不是上游账单。
// 未命中输入 1、缓存命中 0.1、缓存写入 1.25、输出 2 倍；思考 token 已含在输出内，不重复计。
// OpenAI/DeepSeek 及各账号池渠道的 InputTokens 均已包含缓存命中部分，估算前先扣除缓存 token，
// 避免缓存命中被同时按 1.0 与 0.1 重复计费。
const (
	creditInputRate      = 1.0
	creditCacheReadRate  = 0.1
	creditCacheWriteRate = 1.25
	creditOutputRate     = 2.0
	creditTokenUnit      = 1_000_000.0
)

// estimateCredits 按固定基准倍率估算一次请求的积分消耗。
func estimateCredits(u llm.Usage) float64 {
	uncachedInput := max(0, u.InputTokens-u.CacheReadTokens-u.CacheWriteTokens)
	total := float64(uncachedInput)*creditInputRate +
		float64(u.CacheReadTokens)*creditCacheReadRate +
		float64(u.CacheWriteTokens)*creditCacheWriteRate +
		float64(u.OutputTokens)*creditOutputRate
	if total <= 0 {
		return 0
	}
	return total / creditTokenUnit
}

// StartTask 记录任务开始；任务已存在时按续跑处理并累加 resume_count。
func (s *Service) StartTask(ctx context.Context, in TaskStart) error {
	return s.beginTask(ctx, in, false)
}

// ResumeTask 记录人工续跑的一轮；任务不存在时退回普通开始。
func (s *Service) ResumeTask(ctx context.Context, in TaskStart) error {
	return s.beginTask(ctx, in, true)
}

// HasTask 判断任务是否已有 task_runs 记录。
func (s *Service) HasTask(ctx context.Context, taskID string) (bool, error) {
	_, err := s.repo.GetTaskRun(ctx, strings.TrimSpace(taskID))
	if err == nil {
		return true, nil
	}
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	return false, err
}

func (s *Service) beginTask(ctx context.Context, in TaskStart, resume bool) error {
	taskID := strings.TrimSpace(in.TaskID)
	if taskID == "" {
		return fmt.Errorf("%w: task_id 不能为空", store.ErrInvalidConfig)
	}
	source := strings.TrimSpace(in.Source)
	if source == "" {
		source = TaskSourceSession
	}
	ts := s.now().UnixMilli()
	input := store.TaskStartInput{
		TaskID:      taskID,
		Title:       in.Title,
		Description: in.Description,
		Source:      source,
		Ts:          ts,
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.repo.GetTaskRun(ctx, taskID)
	exists := err == nil
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	if resume && exists {
		err = s.repo.ResumeTaskRun(ctx, input)
	} else {
		err = s.repo.StartTaskRun(ctx, input)
	}
	if err != nil {
		return err
	}
	// 新的一轮开跑前采一次余额基线：没有基线就只剩收尾快照，对账无从做起。
	// 锁内只登记对账器，实际采样在后台异步执行，不拖住会话开跑。
	s.registerCreditReconcile(taskID)
	return nil
}

// registerCreditReconcile 为任务建立对账器并启动运行中的定时采样。
// 未注入余额取数函数时直接返回，任务继续走估算值。
func (s *Service) registerCreditReconcile(taskID string) {
	if s.creditSnapshot == nil {
		return
	}
	if _, running := s.creditRuns[taskID]; running {
		return
	}
	run := &creditRun{
		rec:          NewReconciler(s.now),
		baselineDone: make(chan struct{}),
		stopCh:       make(chan struct{}),
	}
	s.creditRuns[taskID] = run
	go func() {
		defer close(run.baselineDone)
		s.sampleCredits(taskID, run.rec, s.creditProvidersOf(taskID))
	}()
	go s.sampleCreditsLoop(taskID, run)
}

// sampleCreditsLoop 按采样间隔在任务运行中持续喂快照，直到任务结束摘掉对账器。
//
// 采样时机有三种（对照 JetHub task-dispatch.ts 的积分采样）：
//  1. 固定间隔；
//  2. 下一个包到期时刻**之前**补一次（把「到期前最后一笔余额」单独落在一个区间里）；
//  3. 到期时刻**之后**补一次（与上一次配对，把作废与消耗分到两个区间）。
//
// 不补这两次，作废与消耗会落在同一个 2 分钟区间里无法区分（旧口径会把作废算成消耗）。
func (s *Service) sampleCreditsLoop(taskID string, run *creditRun) {
	rec := run.rec
	// 等待基线采样落地后再开始定时/到期采样，避免与基线并发乱序。
	select {
	case <-run.baselineDone:
	case <-run.stopCh:
		return
	}

	ticker := time.NewTicker(s.creditInterval)
	defer ticker.Stop()
	// 到期补采用独立定时器，按「下一个到期时刻」重设，不是固定间隔。
	expiryTimer := time.NewTimer(time.Hour)
	if !expiryTimer.Stop() {
		select {
		case <-expiryTimer.C:
		default:
		}
	}
	defer expiryTimer.Stop()

	// awaitingAfter 表示已采过「到期前」那一次、正等「到期后」那一次。
	awaitingAfter := false
	// armExpiryTimer 按对账器已知的下一个到期时刻重设定时器；没有已知到期时不再触发。
	armExpiryTimer := func() {
		at, ok := rec.NextExpiryAt(s.activeCreditProviders(taskID))
		if !ok {
			return
		}
		// 到期前补采：提前 creditExpiryMargin 触发，保证落在到期之前。
		wait := time.Until(time.UnixMilli(at - creditExpiryMargin.Milliseconds()))
		if wait < 0 {
			wait = 0
		}
		expiryTimer.Reset(wait)
	}
	armExpiryTimer()

	running := func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		_, ok := s.creditRuns[taskID]
		return ok
	}

	for {
		select {
		case <-run.stopCh:
			return
		case <-ticker.C:
			if !running() {
				return
			}
			s.sampleCredits(taskID, rec, s.activeCreditProviders(taskID))
			if !awaitingAfter {
				armExpiryTimer()
			}
		case <-expiryTimer.C:
			if !running() {
				return
			}
			s.sampleCredits(taskID, rec, s.activeCreditProviders(taskID))
			if !awaitingAfter {
				// 已采到「到期前」那一次：把定时器推到「到期 + 推后量」，再采配对的这一次。
				awaitingAfter = true
				expiryTimer.Reset(2 * creditExpiryMargin)
				continue
			}
			// 配对完成，重新按下一个到期时刻武装。
			awaitingAfter = false
			armExpiryTimer()
		}
	}
}

// sampleCredits 取一次余额快照喂给对账器；取数失败只让本次采样缺席，绝不反噬任务本身。
func (s *Service) sampleCredits(taskID string, rec *Reconciler, providers []string) {
	if len(providers) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), creditSnapshotBudget)
	defer cancel()
	snapshot, err := s.creditSnapshot(ctx, providers)
	if err != nil || len(snapshot) == 0 {
		return
	}
	rec.Sample(snapshot)
}

// usedCreditProviders 返回任务分项表里实际用过的真实渠道集合。
func (s *Service) usedCreditProviders(taskID string) []string {
	ctx, cancel := context.WithTimeout(context.Background(), creditSnapshotBudget)
	defer cancel()
	rows, err := s.repo.TaskRunBreakdowns(ctx, taskID)
	if err != nil {
		return nil
	}
	seen := make(map[string]struct{}, len(rows))
	out := make([]string, 0, len(rows))
	for _, row := range rows {
		provider := strings.TrimSpace(row.Provider)
		if provider == "" || provider == store.ModelSourceAggregate {
			continue
		}
		if _, dup := seen[provider]; dup {
			continue
		}
		seen[provider] = struct{}{}
		out = append(out, provider)
	}
	return out
}

// activeCreditProviders 返回运行中/收尾时应采样的渠道：已记录到实际用过的渠道时收窄到它们
// （对照 JetHub session-credits.ts 的 usedProviders），否则退回启动时的候选清单。
func (s *Service) activeCreditProviders(taskID string) []string {
	if used := s.usedCreditProviders(taskID); len(used) > 0 {
		return used
	}
	return s.creditProvidersOf(taskID)
}

// creditProvidersOf 返回这次运行启动时要盯哪些渠道：上层注入的优先，否则按任务分项里出现过的渠道。
//
// ⚠️ **分项是运行后才写入的**：任务刚启动时 task_run_breakdowns 还是空的，此时
// 回落到它会让**基线采样一个账号都采不到** ⇒ 对账器只剩收尾快照 ⇒ 首尾求差失真
// （到账把消耗抵成负数、包作废被算成消耗），任务全程标 reconciled=false。
// 故上层注入的清单必须覆盖「启动时就能确定」的渠道（聚合渠道按候选清单展开），
// 只有注入缺失时才退到分项。
func (s *Service) creditProvidersOf(taskID string) []string {
	if s.creditProvider != nil {
		if providers := s.creditProvider(taskID); len(providers) > 0 {
			return providers
		}
	}
	return s.usedCreditProviders(taskID)
}

// finishCreditReconcile 收尾采样并把对账结果写入 task_runs；从未采到快照时只标 reconciled=false。
func (s *Service) finishCreditReconcile(ctx context.Context, taskID string) {
	if s.creditSnapshot == nil {
		return
	}
	s.mu.Lock()
	run := s.creditRuns[taskID]
	delete(s.creditRuns, taskID)
	s.mu.Unlock()
	if run == nil {
		return
	}
	run.stop()
	// 等基线采样落地后再采收尾快照（对照 JetHub session-credits.ts 的 await round.before）。
	<-run.baselineDone
	usedProviders := s.usedCreditProviders(taskID)
	sampleProviders := usedProviders
	if len(sampleProviders) == 0 {
		sampleProviders = s.creditProvidersOf(taskID)
	}
	s.sampleCredits(taskID, run.rec, sampleProviders)
	used, expired, matched := run.rec.TotalsFor(usedProviders)
	// 对账器一个账号都没采到时结果为空：保留估算值，只把 reconciled 落成 false。
	reconciled := matched > 0
	// sampleCredits 自身有 8s 预算，可能长于调用方（如 endSessionTask 的 2s）超时；
	// 这里脱离调用方取消信号单独计时，避免采样刚完成、写库却因外层 ctx 过期失败。
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), creditWriteBudget)
	defer cancel()
	if err := s.repo.SetTaskCredits(writeCtx, taskID, used, expired, reconciled); err != nil {
		s.logger().Warn("写入任务真实对账结果失败", "task", taskID, "err", err)
	}
}

// EndTask 记录任务一轮结束的状态与本轮有效工作时长。
func (s *Service) EndTask(ctx context.Context, in TaskEnd) error {
	status := normalizeTaskStatus(in.Status)
	if status == "" {
		status = TaskStatusFailed
	}
	workMs := in.WorkMs
	if workMs < 0 {
		workMs = 0
	}
	taskID := strings.TrimSpace(in.TaskID)
	s.mu.Lock()
	err := s.repo.EndTaskRun(ctx, store.TaskEndInput{
		TaskID: taskID,
		Status: status,
		WorkMs: workMs,
		Ts:     s.now().UnixMilli(),
	})
	s.mu.Unlock()
	if err != nil {
		return err
	}
	// 收尾采样与落库在记账锁之外执行：余额接口可能慢，不能拖住会话收尾。
	s.finishCreditReconcile(ctx, taskID)
	return nil
}

// normalizeTaskStatus 把外部传入的状态规整为 task_runs.status 取值；非法值返回空串。
func normalizeTaskStatus(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case TaskStatusRunning:
		return TaskStatusRunning
	case TaskStatusDone:
		return TaskStatusDone
	case TaskStatusPartial:
		return TaskStatusPartial
	case TaskStatusBlocked:
		return TaskStatusBlocked
	case TaskStatusFailed:
		return TaskStatusFailed
	case TaskStatusTimeout:
		return TaskStatusTimeout
	case TaskStatusCancelled:
		return TaskStatusCancelled
	default:
		return ""
	}
}

func normalizeCommSource(source string) string {
	switch strings.ToLower(strings.TrimSpace(source)) {
	case CommSourceGateway:
		return CommSourceGateway
	case CommSourceOfficial:
		return CommSourceOfficial
	default:
		return CommSourceDirect
	}
}

// RecordComm 记录一次模型通信：写入内存实时流水、累加任务统计与分项、兼容日汇总，并推送实时事件。
// 成功与失败均记录；任何落库失败只返回错误给调用方记日志，不反噬已完成的上游响应。
func (s *Service) RecordComm(ctx context.Context, rec CommRecord) error {
	source := normalizeCommSource(rec.Source)
	provider := strings.TrimSpace(rec.Provider)
	model := strings.TrimSpace(rec.Model)
	accountID := strings.TrimSpace(rec.AccountID)
	taskID := strings.TrimSpace(rec.TaskID)
	ts := rec.Ts
	if ts <= 0 {
		ts = s.now().UnixMilli()
	}
	errorMsg := strings.TrimSpace(rec.ErrorMsg)
	status := "ok"
	if errorMsg != "" {
		status = "error"
	}
	ttft := rec.TTFTMs
	if ttft < 0 {
		ttft = 0
	}
	duration := rec.DurationMs
	if duration < 0 {
		duration = 0
	}
	nickname := strings.TrimSpace(rec.AccountNickname)
	if nickname == "" && accountID != "" && s.acctName != nil {
		nickname = strings.TrimSpace(s.acctName(ctx, accountID))
	}
	usage := rec.Usage
	outputTokens := int64(usage.OutputTokens)
	tokPerSec := 0.0
	if outputTokens > 0 && duration > 0 {
		// 速率按首字之后的有效解码时长算；分母过短时直接给 0，避免出现脱离实际的高值。
		decodeMs := duration - ttft
		if decodeMs < 100 {
			decodeMs = duration
		}
		if decodeMs > 0 {
			tokPerSec = float64(outputTokens) / (float64(decodeMs) / 1000)
			tokPerSec = float64(int(tokPerSec*10+0.5)) / 10
		}
	}
	credits := estimateCredits(usage)

	s.mu.Lock()
	s.commSeq++
	entry := CommEntry{
		ID:               s.commSeq,
		Ts:               ts,
		Source:           source,
		Provider:         provider,
		AccountID:        accountID,
		AccountNickname:  nickname,
		Model:            model,
		TaskID:           taskID,
		TaskTitle:        rec.TaskTitle,
		Status:           status,
		ErrorMsg:         errorMsg,
		TTFTMs:           ttft,
		DurationMs:       duration,
		InputTokens:      int64(usage.InputTokens),
		OutputTokens:     outputTokens,
		CacheReadTokens:  int64(usage.CacheReadTokens),
		CacheWriteTokens: int64(usage.CacheWriteTokens),
		ReasoningTokens:  rec.ReasoningTokens,
		TokPerSec:        tokPerSec,
	}
	// 最新在前；超过上限时裁剪尾部，保留最近 defaultCommLimit 条。
	s.commBuf = append([]CommEntry{entry}, s.commBuf...)
	if len(s.commBuf) > s.commLimit {
		s.commBuf = s.commBuf[:s.commLimit]
	}
	var taskErr error
	if taskID != "" {
		taskSource := strings.TrimSpace(rec.TaskSource)
		if taskSource == "" {
			switch source {
			case CommSourceGateway:
				taskSource = TaskSourceGateway
			default:
				taskSource = TaskSourceSession
			}
		}
		taskErr = s.repo.RecordTaskComm(ctx, store.TaskCommInput{
			TaskID:           taskID,
			Title:            rec.TaskTitle,
			Source:           taskSource,
			Provider:         provider,
			Model:            model,
			AccountID:        accountID,
			AccountNickname:  nickname,
			Failed:           errorMsg != "",
			InputTokens:      int64(usage.InputTokens),
			OutputTokens:     outputTokens,
			CacheReadTokens:  int64(usage.CacheReadTokens),
			CacheWriteTokens: int64(usage.CacheWriteTokens),
			ReasoningTokens:  rec.ReasoningTokens,
			DurationMs:       duration,
			EstimatedCredits: credits,
			Ts:               ts,
		})
	}
	s.mu.Unlock()

	// 兼容既有日汇总 token_ledger_daily：失败请求同样记 1 次请求，用量为 0。
	var dailyErr error
	if provider != "" && model != "" {
		dailyErr = s.repo.RecordUsage(ctx, store.UsageInput{
			Day:      store.DayString(ts),
			Provider: provider,
			Model:    model,
			TaskID:   taskID,
			Title:    rec.TaskTitle,
			Usage: store.LedgerUsage{
				Requests:         1,
				InputTokens:      int64(usage.InputTokens),
				OutputTokens:     outputTokens,
				CacheReadTokens:  int64(usage.CacheReadTokens),
				CacheWriteTokens: int64(usage.CacheWriteTokens),
			},
			Ts: ts,
		})
	}

	// 同步累加 UTC+8 日明细聚合树：热力图、下钻与 P50/P90 都从这张表读。
	// 失败只记告警，不影响已完成的响应。
	if err := s.repo.RecordDailyTree(ctx, store.DailyTreeInput{
		Day:              store.DayString(ts),
		Source:           source,
		Provider:         provider,
		AccountID:        accountID,
		Model:            model,
		Failed:           errorMsg != "",
		InputTokens:      int64(usage.InputTokens),
		OutputTokens:     outputTokens,
		CacheReadTokens:  int64(usage.CacheReadTokens),
		CacheWriteTokens: int64(usage.CacheWriteTokens),
		ReasoningTokens:  rec.ReasoningTokens,
		TTFTMs:           ttft,
		TokPerSec:        tokPerSec,
		Ts:               ts,
	}); err != nil {
		s.logger().Warn("累加日明细失败", "provider", provider, "model", model, "err", err)
	}

	if s.onComm != nil {
		s.onComm(entry)
	}
	if s.onUpdated != nil && dailyErr == nil && provider != "" && model != "" {
		day := store.DayString(ts)
		today, todayErr := s.repo.Today(ctx, day)
		if todayErr != nil {
			s.onUpdated(Update{Record: UsageRecord{Provider: provider, Model: model, TaskID: taskID, Title: rec.TaskTitle}, Day: day})
		} else {
			s.onUpdated(Update{Record: UsageRecord{Provider: provider, Model: model, TaskID: taskID, Title: rec.TaskTitle}, Day: day, Today: toUsage(today)})
		}
	}
	if taskErr != nil {
		return taskErr
	}
	return dailyErr
}

// ListComm 返回内存实时通信流水的过滤结果，按时间倒序。
func (s *Service) ListComm(filter CommFilter) []CommEntry {
	source := strings.ToLower(strings.TrimSpace(filter.Source))
	provider := strings.TrimSpace(filter.Provider)
	query := strings.ToLower(strings.TrimSpace(filter.Query))
	limit := filter.Limit
	if limit <= 0 || limit > s.commLimit {
		limit = s.commLimit
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]CommEntry, 0, min(limit, len(s.commBuf)))
	for _, e := range s.commBuf {
		if source != "" && e.Source != source {
			continue
		}
		if provider != "" && e.Provider != provider {
			continue
		}
		if query != "" && !matchesCommQuery(e, query) {
			continue
		}
		out = append(out, e)
		if len(out) >= limit {
			break
		}
	}
	return out
}

func matchesCommQuery(e CommEntry, query string) bool {
	haystack := strings.ToLower(strings.Join([]string{e.Provider, e.Model, e.AccountID, e.AccountNickname, e.TaskID, e.TaskTitle, e.ErrorMsg, e.Source}, "\n"))
	return strings.Contains(haystack, query)
}

// commCSVHeader 是导出 CSV 的标准表头。
var commCSVHeader = []string{
	"id", "ts", "source", "provider", "account_id", "account_nickname", "model",
	"task_id", "task_title", "status", "error_msg", "ttft_ms", "duration_ms",
	"input_tokens", "output_tokens", "cache_read_tokens", "cache_write_tokens",
	"reasoning_tokens", "tok_per_sec",
}

// ExportCommCSV 把过滤后的实时通信流水导出为带 UTF-8 BOM 的 CSV 文本。
func (s *Service) ExportCommCSV(filter CommFilter) string {
	entries := s.ListComm(filter)
	var b strings.Builder
	// UTF-8 BOM 让 Excel 直接识别中文编码。
	b.WriteString("\ufeff")
	w := csv.NewWriter(&b)
	_ = w.Write(commCSVHeader)
	for _, e := range entries {
		_ = w.Write([]string{
			strconv.FormatInt(e.ID, 10),
			strconv.FormatInt(e.Ts, 10),
			e.Source,
			e.Provider,
			e.AccountID,
			e.AccountNickname,
			e.Model,
			e.TaskID,
			e.TaskTitle,
			e.Status,
			e.ErrorMsg,
			strconv.FormatInt(e.TTFTMs, 10),
			strconv.FormatInt(e.DurationMs, 10),
			strconv.FormatInt(e.InputTokens, 10),
			strconv.FormatInt(e.OutputTokens, 10),
			strconv.FormatInt(e.CacheReadTokens, 10),
			strconv.FormatInt(e.CacheWriteTokens, 10),
			strconv.FormatInt(e.ReasoningTokens, 10),
			strconv.FormatFloat(e.TokPerSec, 'f', 1, 64),
		})
	}
	w.Flush()
	return b.String()
}

// TaskList 按时间范围与关键字列出任务卡片，并汇总各渠道估算消耗。
func (s *Service) TaskList(ctx context.Context, q TaskListQuery) (TaskListResult, error) {
	// 任务卡片按 UTC+8 日界筛选，与日账本的切日口径保持一致。
	now := s.now().In(store.LedgerZone)
	from, to, rng := resolveTaskRange(q.Range, q.DateFrom, q.DateTo, now)
	fromTs := dayStartMs(from, false)
	toTs := dayStartMs(to, true)
	runs, err := s.repo.ListTaskRuns(ctx, store.TaskRunFilter{
		FromTs: fromTs,
		ToTs:   toTs,
		Query:  q.Query,
	})
	if err != nil {
		return TaskListResult{}, err
	}
	totals, err := s.repo.TaskProviderTotals(ctx, fromTs, toTs)
	if err != nil {
		return TaskListResult{}, err
	}
	res := TaskListResult{
		Range:          rng,
		From:           from,
		To:             to,
		Tasks:          make([]TaskRunRow, 0, len(runs)),
		ProviderTotals: make([]TaskProviderTotal, 0, len(totals)),
	}
	for _, r := range runs {
		res.Tasks = append(res.Tasks, toTaskRunRow(r))
	}
	for _, t := range totals {
		res.ProviderTotals = append(res.ProviderTotals, TaskProviderTotal{
			Provider:         t.Provider,
			EstimatedCredits: t.EstimatedCredits,
			Requests:         t.Requests,
			Errors:           t.Errors,
			InputTokens:      t.InputTokens,
			OutputTokens:     t.OutputTokens,
		})
	}
	return res, nil
}

// toTaskRow 把仓储行转为任务卡片；手动覆写状态非空时优先作为展示状态。
func toTaskRunRow(r store.TaskRun) TaskRunRow {
	status := r.Status
	if r.ManualStatus != "" {
		status = r.ManualStatus
	}
	return TaskRunRow{
		ListID:           r.ListID,
		SliceID:          r.SliceID,
		Tier:             r.Tier,
		TaskKey:          r.TaskKey,
		Routes:           r.Routes,
		TaskID:           r.TaskID,
		Title:            r.Title,
		Description:      r.Description,
		Source:           r.Source,
		Status:           status,
		ManualStatus:     r.ManualStatus,
		ResumeCount:      r.ResumeCount,
		WorkMs:           r.WorkMs,
		Requests:         r.Requests,
		Errors:           r.Errors,
		InputTokens:      r.InputTokens,
		OutputTokens:     r.OutputTokens,
		CacheReadTokens:  r.CacheReadTokens,
		CacheWriteTokens: r.CacheWriteTokens,
		ReasoningTokens:  r.ReasoningTokens,
		EstimatedCredits: r.EstimatedCredits,
		UsedCredits:      r.UsedCredits,
		ExpiredCredits:   r.ExpiredCredits,
		Reconciled:       r.Reconciled,
		StartedAt:        r.StartedAt,
		EndedAt:          r.EndedAt,
		UpdatedAt:        r.UpdatedAt,
	}
}

// TaskDetail 返回单任务按渠道/账号/模型的分项明细。
func (s *Service) TaskDetail(ctx context.Context, taskID string) ([]TaskBreakdown, error) {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return nil, fmt.Errorf("%w: task_id 不能为空", store.ErrInvalidConfig)
	}
	if _, err := s.repo.GetTaskRun(ctx, taskID); err != nil {
		return nil, err
	}
	rows, err := s.repo.TaskRunBreakdowns(ctx, taskID)
	if err != nil {
		return nil, err
	}
	out := make([]TaskBreakdown, 0, len(rows))
	for _, b := range rows {
		out = append(out, TaskBreakdown{
			Provider:         b.Provider,
			Model:            b.Model,
			AccountID:        b.AccountID,
			AccountNickname:  b.AccountNickname,
			Requests:         b.Requests,
			Errors:           b.Errors,
			InputTokens:      b.InputTokens,
			OutputTokens:     b.OutputTokens,
			CacheReadTokens:  b.CacheReadTokens,
			CacheWriteTokens: b.CacheWriteTokens,
			ReasoningTokens:  b.ReasoningTokens,
			DurationMs:       b.DurationMs,
			EstimatedCredits: b.EstimatedCredits,
			UpdatedAt:        b.UpdatedAt,
		})
	}
	return out, nil
}

// MarkTaskStatus 手动覆写任务展示状态，用于标记已无响应的僵尸任务。
func (s *Service) MarkTaskStatus(ctx context.Context, taskID, status string) error {
	normalized := normalizeTaskStatus(status)
	if normalized == "" || normalized == TaskStatusRunning {
		return fmt.Errorf("%w: status 只接受 done、partial、blocked、failed、timeout 或 cancelled", store.ErrInvalidConfig)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.repo.MarkTaskStatus(ctx, strings.TrimSpace(taskID), normalized)
}

// resolveTaskRange 解析任务列表的时间范围；支持 today、yesterday、7d、all 与自定义 from..to。
func resolveTaskRange(rangeKey, dateFrom, dateTo string, now time.Time) (string, string, string) {
	rng := strings.ToLower(strings.TrimSpace(rangeKey))
	from, to := strings.TrimSpace(dateFrom), strings.TrimSpace(dateTo)
	if from != "" || to != "" || rng == "custom" {
		if to == "" {
			to = now.Format(time.DateOnly)
		}
		if from == "" {
			from = epochDay
		}
		if _, err := time.Parse(time.DateOnly, from); err != nil {
			from = epochDay
		}
		if _, err := time.Parse(time.DateOnly, to); err != nil {
			to = now.Format(time.DateOnly)
		}
		return from, to, "custom"
	}
	today := now.Format(time.DateOnly)
	switch rng {
	case "yesterday":
		y := now.AddDate(0, 0, -1).Format(time.DateOnly)
		return y, y, "yesterday"
	case Range7d:
		return now.AddDate(0, 0, -6).Format(time.DateOnly), today, Range7d
	case RangeAll:
		return epochDay, today, RangeAll
	default:
		return today, today, RangeToday
	}
}

// dayStartMs 把 YYYY-MM-DD 转为 UTC+8 当日零点（含）或次日零点（不含）的 Unix 毫秒。
func dayStartMs(day string, endExclusive bool) int64 {
	d, err := time.ParseInLocation(time.DateOnly, day, store.LedgerZone)
	if err != nil {
		return 0
	}
	if endExclusive {
		d = d.AddDate(0, 0, 1)
		return d.UnixMilli() - 1
	}
	return d.UnixMilli()
}

func toUsage(u store.LedgerUsage) Usage {
	return Usage{
		Requests:         u.Requests,
		InputTokens:      u.InputTokens,
		OutputTokens:     u.OutputTokens,
		CacheReadTokens:  u.CacheReadTokens,
		CacheWriteTokens: u.CacheWriteTokens,
	}
}

func normalizeRange(rangeKey string) string {
	switch strings.ToLower(strings.TrimSpace(rangeKey)) {
	case Range7d:
		return Range7d
	case Range30d:
		return Range30d
	case RangeAll:
		return RangeAll
	default:
		return RangeToday
	}
}

// rangeStart 返回范围的起始日期（含）；today 与 7d、30d 都以今天为终点向前推算。
func rangeStart(rng string, today time.Time) string {
	switch rng {
	case Range7d:
		return today.AddDate(0, 0, -6).Format(time.DateOnly)
	case Range30d:
		return today.AddDate(0, 0, -29).Format(time.DateOnly)
	case RangeAll:
		return epochDay
	default:
		return today.Format(time.DateOnly)
	}
}

// trimLeadingEmpty 裁掉序列开头没有任何用量的日期。
func trimLeadingEmpty(points []DailyPoint) []DailyPoint {
	for i, p := range points {
		if p.Requests > 0 || p.TotalTokens() > 0 || p.CacheWriteTokens > 0 {
			return points[i:]
		}
	}
	return points[:0]
}

// PerfStats 是性能分布的均值与分位数；无样本的字段为 nil，界面显示「—」而不是 0。
type PerfStats struct {
	AvgTTFTMs *float64 `json:"avg_ttft_ms"`
	P50TTFTMs *float64 `json:"p50_ttft_ms"`
	P90TTFTMs *float64 `json:"p90_ttft_ms"`
	AvgTps    *float64 `json:"avg_tps"`
	P50Tps    *float64 `json:"p50_tps"`
	P90Tps    *float64 `json:"p90_tps"`
}

// DailyTreeNode 是「来源 → 供应商 → 账号 → 模型」层级树的一个节点。
// 子节点为 nil 表示该层已是叶子（模型行）；Totals 恒为本层小计。
type DailyTreeNode struct {
	Key             string          `json:"key"`
	Label           string          `json:"label"`
	Requests        int64           `json:"requests"`
	Errors          int64           `json:"errors"`
	Usage           Usage           `json:"usage"`
	ReasoningTokens int64           `json:"reasoning_tokens"`
	Perf            PerfStats       `json:"perf"`
	Children        []DailyTreeNode `json:"children,omitempty"`
}

// DailyDetail 是某一天的层级聚合树与性能分布。
type DailyDetail struct {
	Day     string          `json:"day"`
	Sources []DailyTreeNode `json:"sources"`
	Totals  DailyTreeNode   `json:"totals"`
	HasData bool            `json:"has_data"`
}

// DailyHeatmapDay 是热力图里的一天：每日总请求、总 Token 与性能分布。
type DailyHeatmapDay struct {
	Day             string    `json:"day"`
	Requests        int64     `json:"requests"`
	Errors          int64     `json:"errors"`
	Usage           Usage     `json:"usage"`
	ReasoningTokens int64     `json:"reasoning_tokens"`
	Perf            PerfStats `json:"perf"`
}

// DailyHeatmap 是最近 90 天的每日汇总，From 与 To 是实际生效的日期区间。
type DailyHeatmap struct {
	From  string            `json:"from"`
	To    string            `json:"to"`
	Days  []DailyHeatmapDay `json:"days"`
	Total DailyHeatmapDay   `json:"total"`
}

// perfAccumulator 是性能统计的累加器：均值攒 Σ/份数，分位数由直方图估算。
type perfAccumulator struct {
	ttftSum   int64
	ttftCount int64
	tpsSum    float64
	tpsCount  int64
	ttftHist  store.LedgerHistogram
	tpsHist   store.LedgerHistogram
}

// add 把一行日明细的性能样本并入累加器。
func (a *perfAccumulator) add(row store.DailyTreeRow) {
	a.ttftSum += row.TTFTSumMs
	a.ttftCount += row.TTFTCount
	a.tpsSum += row.TpsSum
	a.tpsCount += row.TpsCount
	a.ttftHist = store.MergeHistograms(a.ttftHist, row.TTFTHistogram)
	a.tpsHist = store.MergeHistograms(a.tpsHist, row.TpsHistogram)
}

// stats 收尾成可下发的均值与分位数；无样本的字段保持 nil。
func (a *perfAccumulator) stats() PerfStats {
	var out PerfStats
	if a.ttftCount > 0 {
		avg := float64(int64(float64(a.ttftSum)/float64(a.ttftCount)*10+0.5)) / 10
		out.AvgTTFTMs = &avg
	}
	if a.tpsCount > 0 {
		avg := float64(int64(a.tpsSum/float64(a.tpsCount)*10+0.5)) / 10
		out.AvgTps = &avg
	}
	// 分位数只在直方图覆盖全部样本时才公布：直方图只累计升级后的样本，
	// 样本数不等时把不完整的分布冒充完整统计会有系统性偏差。
	if store.HistogramSamples(a.ttftHist) == a.ttftCount && a.ttftCount > 0 {
		if v, ok := store.TtftQuantile(a.ttftHist, 0.5); ok {
			out.P50TTFTMs = &v
		}
		if v, ok := store.TtftQuantile(a.ttftHist, 0.9); ok {
			out.P90TTFTMs = &v
		}
	}
	if store.HistogramSamples(a.tpsHist) == a.tpsCount && a.tpsCount > 0 {
		if v, ok := store.TpsQuantile(a.tpsHist, 0.5); ok {
			out.P50Tps = &v
		}
		if v, ok := store.TpsQuantile(a.tpsHist, 0.9); ok {
			out.P90Tps = &v
		}
	}
	return out
}

// nodeAccumulator 是一个层级树节点的累计值。
type nodeAccumulator struct {
	requests  int64
	errors    int64
	usage     store.LedgerUsage
	reasoning int64
	perf      perfAccumulator
}

func (a *nodeAccumulator) add(row store.DailyTreeRow) {
	a.requests += row.Requests
	a.errors += row.Errors
	a.usage = a.usage.Add(row.LedgerUsage)
	a.reasoning += row.ReasoningTokens
	a.perf.add(row)
}

func (a *nodeAccumulator) node(key, label string) DailyTreeNode {
	return DailyTreeNode{
		Key:             key,
		Label:           label,
		Requests:        a.requests,
		Errors:          a.errors,
		Usage:           toUsage(a.usage),
		ReasoningTokens: a.reasoning,
		Perf:            a.perf.stats(),
	}
}

// DailyHeatmap 返回最近 90 天每日总请求、总 Token 与性能分布；无数据的日期补零。
func (s *Service) DailyHeatmap(ctx context.Context) (DailyHeatmap, error) {
	now := s.now().In(store.LedgerZone)
	to := now.Format(time.DateOnly)
	from := store.LedgerCutoffDay(now)
	days, err := s.repo.DailyTreeDays(ctx, from, to)
	if err != nil {
		return DailyHeatmap{}, err
	}
	byDay := make(map[string]nodeAccumulator, len(days))
	var total nodeAccumulator
	for _, day := range days {
		rows, err := s.repo.DailyTreeRows(ctx, day)
		if err != nil {
			return DailyHeatmap{}, err
		}
		var acc nodeAccumulator
		for _, row := range rows {
			acc.add(row)
		}
		byDay[day] = acc
		total.requests += acc.requests
		total.errors += acc.errors
		total.usage = total.usage.Add(acc.usage)
		total.reasoning += acc.reasoning
		total.perf.ttftSum += acc.perf.ttftSum
		total.perf.ttftCount += acc.perf.ttftCount
		total.perf.tpsSum += acc.perf.tpsSum
		total.perf.tpsCount += acc.perf.tpsCount
		total.perf.ttftHist = store.MergeHistograms(total.perf.ttftHist, acc.perf.ttftHist)
		total.perf.tpsHist = store.MergeHistograms(total.perf.tpsHist, acc.perf.tpsHist)
	}

	start, err := time.ParseInLocation(time.DateOnly, from, store.LedgerZone)
	if err != nil {
		return DailyHeatmap{}, fmt.Errorf("%w: 日账本起始日期 %s 非法", store.ErrInvalidConfig, from)
	}
	end, err := time.ParseInLocation(time.DateOnly, to, store.LedgerZone)
	if err != nil {
		return DailyHeatmap{}, fmt.Errorf("%w: 日账本结束日期 %s 非法", store.ErrInvalidConfig, to)
	}
	out := DailyHeatmap{
		From:  from,
		To:    to,
		Days:  make([]DailyHeatmapDay, 0, store.LedgerRetentionDays),
		Total: toHeatmapDay(to, total),
	}
	for d := start; !d.After(end); d = d.AddDate(0, 0, 1) {
		key := d.Format(time.DateOnly)
		out.Days = append(out.Days, toHeatmapDay(key, byDay[key]))
	}
	return out, nil
}

func toHeatmapDay(day string, acc nodeAccumulator) DailyHeatmapDay {
	return DailyHeatmapDay{
		Day:             day,
		Requests:        acc.requests,
		Errors:          acc.errors,
		Usage:           toUsage(acc.usage),
		ReasoningTokens: acc.reasoning,
		Perf:            acc.perf.stats(),
	}
}

// DailyDetail 返回某一天按「来源 → 供应商 → 账号 → 模型」层级聚合的树与性能分布。
func (s *Service) DailyDetail(ctx context.Context, day string) (DailyDetail, error) {
	day = strings.TrimSpace(day)
	if !isValidDayKey(day) {
		return DailyDetail{}, fmt.Errorf("%w: day 须为 YYYY-MM-DD 格式的真实日期", store.ErrInvalidConfig)
	}
	rows, err := s.repo.DailyTreeRows(ctx, day)
	if err != nil {
		return DailyDetail{}, err
	}
	type modelKey struct{ source, provider, account, model string }
	models := make(map[modelKey]*nodeAccumulator)
	order := make([]modelKey, 0, len(rows))
	for _, row := range rows {
		key := modelKey{source: row.Source, provider: row.Provider, account: row.AccountID, model: row.Model}
		acc, ok := models[key]
		if !ok {
			acc = &nodeAccumulator{}
			models[key] = acc
			order = append(order, key)
		}
		acc.add(row)
	}

	accounts := make(map[levelKey]*nodeAccumulator)
	accountOrder := make([]levelKey, 0, len(order))
	providers := make(map[levelKey]*nodeAccumulator)
	providerOrder := make([]levelKey, 0, len(order))
	sources := make(map[string]*nodeAccumulator)
	sourceOrder := make([]string, 0, len(order))
	var total nodeAccumulator

	for _, key := range order {
		acc := models[key]
		mergeInto(accounts, &accountOrder, levelKey{source: key.source, provider: key.provider, account: key.account}, acc)
		mergeInto(providers, &providerOrder, levelKey{source: key.source, provider: key.provider}, acc)
		src, ok := sources[key.source]
		if !ok {
			src = &nodeAccumulator{}
			sources[key.source] = src
			sourceOrder = append(sourceOrder, key.source)
		}
		mergeAcc(src, acc)
		mergeAcc(&total, acc)
	}

	sortedSources := append([]string{}, sourceOrder...)
	sort.Slice(sortedSources, func(i, j int) bool { return sourceRank(sortedSources[i]) < sourceRank(sortedSources[j]) })

	out := DailyDetail{
		Day:     day,
		Sources: make([]DailyTreeNode, 0, len(sortedSources)),
		HasData: len(rows) > 0,
		Totals:  total.node(day, day),
	}
	for _, source := range sortedSources {
		srcAcc := sources[source]
		srcNode := srcAcc.node(source, source)
		for _, provKey := range providerOrder {
			if provKey.source != source {
				continue
			}
			provNode := providers[provKey].node(provKey.provider, provKey.provider)
			for _, accKey := range accountOrder {
				if accKey.source != source || accKey.provider != provKey.provider {
					continue
				}
				accNode := accounts[accKey].node(accKey.account, accountLabel(accKey.account))
				for _, key := range order {
					if key.source != source || key.provider != provKey.provider || key.account != accKey.account {
						continue
					}
					accNode.Children = append(accNode.Children, models[key].node(key.model, key.model))
				}
				sortNodes(accNode.Children)
				provNode.Children = append(provNode.Children, accNode)
			}
			sortNodes(provNode.Children)
			srcNode.Children = append(srcNode.Children, provNode)
		}
		sortNodes(srcNode.Children)
		out.Sources = append(out.Sources, srcNode)
	}
	return out, nil
}

// levelKey 是层级树中「账号」与「供应商」两层的复合键。
type levelKey struct{ source, provider, account string }

// mergeInto 把一个模型行并入层级累加器；首次出现时登记顺序。
func mergeInto(m map[levelKey]*nodeAccumulator, order *[]levelKey, key levelKey, acc *nodeAccumulator) {
	target, ok := m[key]
	if !ok {
		target = &nodeAccumulator{}
		m[key] = target
		*order = append(*order, key)
	}
	mergeAcc(target, acc)
}

// mergeAcc 把来源累加器的全部计数与性能样本并入目标累加器。
func mergeAcc(dst, src *nodeAccumulator) {
	dst.requests += src.requests
	dst.errors += src.errors
	dst.usage = dst.usage.Add(src.usage)
	dst.reasoning += src.reasoning
	dst.perf.ttftSum += src.perf.ttftSum
	dst.perf.ttftCount += src.perf.ttftCount
	dst.perf.tpsSum += src.perf.tpsSum
	dst.perf.tpsCount += src.perf.tpsCount
	dst.perf.ttftHist = store.MergeHistograms(dst.perf.ttftHist, src.perf.ttftHist)
	dst.perf.tpsHist = store.MergeHistograms(dst.perf.tpsHist, src.perf.tpsHist)
}

// sortNodes 按总处理量降序排列同级节点，键兜底保证顺序稳定。
func sortNodes(nodes []DailyTreeNode) {
	sort.SliceStable(nodes, func(i, j int) bool {
		a, b := nodes[i], nodes[j]
		if a.Usage.TotalTokens() != b.Usage.TotalTokens() {
			return a.Usage.TotalTokens() > b.Usage.TotalTokens()
		}
		return a.Key < b.Key
	})
}

// accountLabel 是账号节点的展示名：未归属到账号的请求归入「未归属」而不是伪造一个空 id。
func accountLabel(accountID string) string {
	if strings.TrimSpace(accountID) == "" {
		return "未归属"
	}
	return accountID
}

// sourceRank 让 direct 排在 gateway 之前，与账本读取层的既有约定一致。
func sourceRank(source string) int {
	switch source {
	case CommSourceDirect:
		return 0
	case CommSourceGateway:
		return 1
	case CommSourceOfficial:
		return 2
	default:
		return 3
	}
}

// isValidDayKey 判断 day 是否为真实日历日期（YYYY-MM-DD）。
func isValidDayKey(day string) bool {
	if len(day) != len(time.DateOnly) {
		return false
	}
	parsed, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return false
	}
	return parsed.Format(time.DateOnly) == day
}

// DeleteDaily 删除指定日期的全部历史聚合记录，返回实际删除的行数。
func (s *Service) DeleteDaily(ctx context.Context, day string) (int64, error) {
	day = strings.TrimSpace(day)
	if !isValidDayKey(day) {
		return 0, fmt.Errorf("%w: day 须为 YYYY-MM-DD 格式的真实日期", store.ErrInvalidConfig)
	}
	return s.repo.DeleteDailyTreeDay(ctx, day)
}

// dailyCSVHeader 是日汇总导出 CSV 的表头。
var dailyCSVHeader = []string{
	"day", "requests", "errors", "input_tokens", "output_tokens", "cache_read_tokens",
	"cache_write_tokens", "reasoning_tokens", "total_tokens",
	"avg_ttft_ms", "p50_ttft_ms", "p90_ttft_ms", "avg_tps", "p50_tps", "p90_tps",
}

// ExportDailyCSV 把最近 90 天的每日汇总导出为带 UTF-8 BOM 的 CSV 文本，并给出建议文件名。
func (s *Service) ExportDailyCSV(ctx context.Context) (string, string, error) {
	heatmap, err := s.DailyHeatmap(ctx)
	if err != nil {
		return "", "", err
	}
	var b strings.Builder
	// UTF-8 BOM 让 Excel 直接识别中文编码。
	b.WriteString("\ufeff")
	w := csv.NewWriter(&b)
	_ = w.Write(dailyCSVHeader)
	for _, day := range heatmap.Days {
		_ = w.Write([]string{
			day.Day,
			strconv.FormatInt(day.Requests, 10),
			strconv.FormatInt(day.Errors, 10),
			strconv.FormatInt(day.Usage.InputTokens, 10),
			strconv.FormatInt(day.Usage.OutputTokens, 10),
			strconv.FormatInt(day.Usage.CacheReadTokens, 10),
			strconv.FormatInt(day.Usage.CacheWriteTokens, 10),
			strconv.FormatInt(day.ReasoningTokens, 10),
			strconv.FormatInt(day.Usage.TotalTokens(), 10),
			formatOptional(day.Perf.AvgTTFTMs),
			formatOptional(day.Perf.P50TTFTMs),
			formatOptional(day.Perf.P90TTFTMs),
			formatOptional(day.Perf.AvgTps),
			formatOptional(day.Perf.P50Tps),
			formatOptional(day.Perf.P90Tps),
		})
	}
	w.Flush()
	filename := "ledger-daily-" + heatmap.From + "_" + heatmap.To + ".csv"
	return filename, b.String(), nil
}

// formatOptional 把可空的统计值写成 CSV 单元格：无样本留空，界面与表格都显示「不可测」。
func formatOptional(v *float64) string {
	if v == nil {
		return ""
	}
	return strconv.FormatFloat(*v, 'f', 1, 64)
}
