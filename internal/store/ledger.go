package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
)

// LedgerUsage 是一次或一组请求的 Token 用量；Requests 为请求条数，其余为 token 数。
type LedgerUsage struct {
	Requests         int64
	InputTokens      int64
	OutputTokens     int64
	CacheReadTokens  int64
	CacheWriteTokens int64
}

// Add 累加另一组用量，便于把按日、按渠道、按模型的结果再合并。
func (u LedgerUsage) Add(v LedgerUsage) LedgerUsage {
	return LedgerUsage{
		Requests:         u.Requests + v.Requests,
		InputTokens:      u.InputTokens + v.InputTokens,
		OutputTokens:     u.OutputTokens + v.OutputTokens,
		CacheReadTokens:  u.CacheReadTokens + v.CacheReadTokens,
		CacheWriteTokens: u.CacheWriteTokens + v.CacheWriteTokens,
	}
}

// UsageInput 是一次用量记账的输入。
type UsageInput struct {
	// Day 是记账日期，格式 YYYY-MM-DD；为空时取 ts 所在本地日期。
	Day      string
	Provider string
	Model    string
	// TaskID 非空时同时累加 token_ledger_tasks；Title 是该任务的展示标题。
	TaskID string
	Title  string
	Usage  LedgerUsage
	// Ts 是记账时间，Unix 毫秒；为零时取当前时间。
	Ts int64
}

// DailyUsage 是 token_ledger_daily 按 (day, provider, model) 聚合的一行。
type DailyUsage struct {
	Day      string
	Provider string
	Model    string
	LedgerUsage
	// UpdatedAt 是 Unix 毫秒。
	UpdatedAt int64
}

// DailyPoint 是一天的用量汇总，Day 格式 YYYY-MM-DD。
type DailyPoint struct {
	Day string
	LedgerUsage
}

// ProviderUsage 是按渠道汇总的用量。
type ProviderUsage struct {
	Provider string
	LedgerUsage
}

// ModelUsage 是按模型汇总的用量。
type ModelUsage struct {
	Provider string
	Model    string
	LedgerUsage
}

// TaskUsage 是按任务身份汇总的用量。
type TaskUsage struct {
	TaskID string
	Title  string
	// Provider 与 Model 仅在该任务只用一个渠道一个模型时非空，否则为空串。
	Provider string
	Model    string
	LedgerUsage
	// FirstTs 与 LastTs 是该任务首末次记账时间，Unix 毫秒。
	FirstTs int64
	LastTs  int64
}

// TaskRun 是 task_runs 表的一行：任务级生命周期与累计统计。
type TaskRun struct {
	ListID           string
	SliceID          string
	Tier             string
	TaskKey          string
	Routes           string
	TaskID           string
	Title            string
	Description      string
	Source           string
	Status           string
	ManualStatus     string
	ResumeCount      int64
	WorkMs           int64
	Requests         int64
	Errors           int64
	InputTokens      int64
	OutputTokens     int64
	CacheReadTokens  int64
	CacheWriteTokens int64
	ReasoningTokens  int64
	EstimatedCredits float64
	// UsedCredits 与 ExpiredCredits 是逐包余额对账得出的真实消耗与到期作废；
	// Reconciled 为假表示没采到余额快照，这两个值保持 0，界面继续展示估算值。
	UsedCredits    float64
	ExpiredCredits float64
	Reconciled     bool
	StartedAt      int64
	EndedAt        int64
	UpdatedAt      int64
}

// TaskRunBreakdown 是 task_run_breakdowns 表的一行：任务在单个渠道/账号/模型上的分项。
type TaskRunBreakdown struct {
	TaskID           string
	Provider         string
	Model            string
	AccountID        string
	AccountNickname  string
	Requests         int64
	Errors           int64
	InputTokens      int64
	OutputTokens     int64
	CacheReadTokens  int64
	CacheWriteTokens int64
	ReasoningTokens  int64
	DurationMs       int64
	EstimatedCredits float64
	UpdatedAt        int64
}

// TaskRunFilter 是任务列表的筛选条件；FromTs 与 ToTs 按 updated_at 过滤，ToTs 为 0 表示不限终点。
type TaskRunFilter struct {
	FromTs int64
	ToTs   int64
	Query  string
	Limit  int
}

// TaskProviderTotal 是一个渠道在时间范围内的估算消耗汇总。
type TaskProviderTotal struct {
	Provider         string
	EstimatedCredits float64
	Requests         int64
	Errors           int64
	InputTokens      int64
	OutputTokens     int64
}

// TaskStartInput 是开始或续跑任务的输入。
type TaskStartInput struct {
	TaskID      string
	Title       string
	Description string
	Source      string
	Ts          int64
}

// TaskEndInput 是结束任务一轮的输入；WorkMs 是本轮有效工作时长增量。
type TaskEndInput struct {
	TaskID string
	Status string
	WorkMs int64
	Ts     int64
}

// TaskCommInput 是单次模型通信对任务级统计与分项明细的累加输入。
type TaskCommInput struct {
	TaskID           string
	Title            string
	Description      string
	Source           string
	Provider         string
	Model            string
	AccountID        string
	AccountNickname  string
	Failed           bool
	InputTokens      int64
	OutputTokens     int64
	CacheReadTokens  int64
	CacheWriteTokens int64
	ReasoningTokens  int64
	DurationMs       int64
	EstimatedCredits float64
	Ts               int64
}

// LedgerZone 是账本切日统一使用的时区：UTC+8。
//
// 各渠道的每日额度都按 UTC+8 结算，因此日账本不能跟随本机时区——
// 出差或改系统时区会把同一笔请求记到相邻的一天。
var LedgerZone = time.FixedZone("CST", 8*3600)

// LedgerRetentionDays 是日明细聚合的保留天数；更早的日键在写入与启动时被淘汰。
const LedgerRetentionDays = 90

// DayString 把 Unix 毫秒时间戳格式化为账本使用的日期（YYYY-MM-DD），日界固定为 UTC+8。
func DayString(tsMillis int64) string {
	return time.UnixMilli(tsMillis).In(LedgerZone).Format(time.DateOnly)
}

// LedgerCutoffDay 返回保留期内最早仍需保留的日期（YYYY-MM-DD）；早于它的日明细应被淘汰。
func LedgerCutoffDay(now time.Time) string {
	return now.In(LedgerZone).AddDate(0, 0, -(LedgerRetentionDays - 1)).Format(time.DateOnly)
}

// 稀疏对数直方图参数：每八分之一倍频程一个桶，样本落桶后按累计样本数估算分位数。
const (
	histogramStepsPerOctave = 8.0
	// tpsHistogramMin 与 tpsHistogramBins 覆盖约 0.1 ~ 150 万 tok/s。
	tpsHistogramMin  = 0.1
	tpsHistogramBins = 192
	// ttftHistogramMin 与 ttftHistogramBins 覆盖 1 毫秒 ~ 约 20 小时。
	ttftHistogramMin  = 1.0
	ttftHistogramBins = 216
)

// LedgerHistogram 是稀疏对数直方图：桶号（十进制字符串）→ 样本数。
// 落库形态是 JSON 对象；空直方图序列化为 "{}"。
type LedgerHistogram map[string]int64

// histogramBin 把样本值映射到桶号；低于下界的值并入首桶，超出上界的值并入末桶。
func histogramBin(value, min float64, bins int) int {
	if math.IsNaN(value) || math.IsInf(value, 0) || value < min {
		value = min
	}
	bin := int(math.Floor(math.Log2(value/min) * histogramStepsPerOctave))
	if bin < 0 {
		bin = 0
	}
	if bin > bins-1 {
		bin = bins - 1
	}
	return bin
}

// histogramRepresentative 返回桶的中点代表值，保留一位小数。
func histogramRepresentative(bin int, min float64) float64 {
	value := min * math.Pow(2, (float64(bin)+0.5)/histogramStepsPerOctave)
	return math.Round(value*10) / 10
}

// AddTpsSample 把一个输出速率样本并入直方图，返回新直方图（不原地修改入参）。
func AddTpsSample(h LedgerHistogram, value float64) LedgerHistogram {
	return addSample(h, value, tpsHistogramMin, tpsHistogramBins)
}

// AddTtftSample 把一个首字延迟样本（毫秒）并入直方图，返回新直方图。
func AddTtftSample(h LedgerHistogram, value float64) LedgerHistogram {
	return addSample(h, value, ttftHistogramMin, ttftHistogramBins)
}

func addSample(h LedgerHistogram, value, min float64, bins int) LedgerHistogram {
	out := make(LedgerHistogram, len(h)+1)
	for k, v := range h {
		out[k] = v
	}
	if value <= 0 || math.IsNaN(value) || math.IsInf(value, 0) {
		return out
	}
	key := strconv.Itoa(histogramBin(value, min, bins))
	out[key]++
	return out
}

// MergeHistograms 合并两个直方图（样本数相加），任一为空时返回另一方的副本。
func MergeHistograms(a, b LedgerHistogram) LedgerHistogram {
	out := make(LedgerHistogram, len(a)+len(b))
	for k, v := range a {
		out[k] += v
	}
	for k, v := range b {
		out[k] += v
	}
	return out
}

// HistogramSamples 返回直方图的样本总数。
func HistogramSamples(h LedgerHistogram) int64 {
	var total int64
	for _, v := range h {
		total += v
	}
	return total
}

// TpsQuantile 按直方图估算输出速率的分位数；无样本时第二个返回值为 false。
func TpsQuantile(h LedgerHistogram, q float64) (float64, bool) {
	return histogramQuantile(h, q, tpsHistogramMin, tpsHistogramBins)
}

// TtftQuantile 按直方图估算首字延迟（毫秒）的分位数；无样本时第二个返回值为 false。
func TtftQuantile(h LedgerHistogram, q float64) (float64, bool) {
	return histogramQuantile(h, q, ttftHistogramMin, ttftHistogramBins)
}

// histogramQuantile 按累计样本数取分位桶的代表值。
func histogramQuantile(h LedgerHistogram, q float64, min float64, bins int) (float64, bool) {
	type bucket struct {
		bin   int
		count int64
	}
	rows := make([]bucket, 0, len(h))
	var total int64
	for key, count := range h {
		if count <= 0 {
			continue
		}
		bin, err := strconv.Atoi(key)
		if err != nil || bin < 0 || bin >= bins {
			continue
		}
		rows = append(rows, bucket{bin: bin, count: count})
		total += count
	}
	if total == 0 {
		return 0, false
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].bin < rows[j].bin })
	target := int64(math.Ceil(float64(total) * q))
	if target < 1 {
		target = 1
	}
	var seen int64
	for _, row := range rows {
		seen += row.count
		if seen >= target {
			return histogramRepresentative(row.bin, min), true
		}
	}
	return histogramRepresentative(rows[len(rows)-1].bin, min), true
}

// MarshalHistogram 把直方图序列化为落库用的 JSON 文本；nil 序列化为 "{}"。
func MarshalHistogram(h LedgerHistogram) string {
	if len(h) == 0 {
		return "{}"
	}
	raw, err := json.Marshal(map[string]int64(h))
	if err != nil {
		return "{}"
	}
	return string(raw)
}

// UnmarshalHistogram 解析落库的直方图；非法 JSON、数组或脏桶一律回落到空直方图。
func UnmarshalHistogram(text string) LedgerHistogram {
	out := LedgerHistogram{}
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || trimmed == "{}" {
		return out
	}
	var raw map[string]int64
	if err := json.Unmarshal([]byte(trimmed), &raw); err != nil {
		return out
	}
	for key, count := range raw {
		if count <= 0 {
			continue
		}
		bin, err := strconv.Atoi(key)
		if err != nil || bin < 0 {
			continue
		}
		out[key] = count
	}
	return out
}

// DailyTreeInput 是累加一条日明细聚合记录的输入；失败请求同样记 1 次请求。
type DailyTreeInput struct {
	// Day 为空时按 Ts 的 UTC+8 日界推导。
	Day      string
	Source   string
	Provider string
	// AccountID 为空串表示未归属到具体账号。
	AccountID        string
	Model            string
	Failed           bool
	InputTokens      int64
	OutputTokens     int64
	CacheReadTokens  int64
	CacheWriteTokens int64
	ReasoningTokens  int64
	// TTFTMs 与 TokPerSec 是本次请求的性能样本；非正数表示不可测，不计入均值与直方图。
	TTFTMs    int64
	TokPerSec float64
	// Ts 是记账时间，Unix 毫秒；为零时取当前时间。
	Ts int64
}

// DailyTreeRow 是 token_ledger_daily_tree 按 (day, source, provider, account_id, model) 的一行累计值。
// 均值由读取方按 Σ/份数 计算，分位数由直方图估算，均不在落盘时除。
type DailyTreeRow struct {
	Day       string
	Source    string
	Provider  string
	AccountID string
	Model     string
	Requests  int64
	Errors    int64
	LedgerUsage
	ReasoningTokens int64
	TTFTSumMs       int64
	TTFTCount       int64
	TpsSum          float64
	TpsCount        int64
	TTFTHistogram   LedgerHistogram
	TpsHistogram    LedgerHistogram
	// UpdatedAt 是 Unix 毫秒。
	UpdatedAt int64
}

// LedgerRepo 管理 token_ledger_daily、token_ledger_tasks 与 task_runs 系列表。
// 日期一律按 YYYY-MM-DD 字符串比较，避免时区换算引入边界误差。
type LedgerRepo interface {
	// RecordUsage 在单个事务内累加按日账本与可选的任务账本。
	RecordUsage(ctx context.Context, in UsageInput) error
	// DailyRange 返回 from 至 to（含两端）每天一行的按日序列，无数据的日期补零。
	DailyRange(ctx context.Context, from, to string) ([]DailyPoint, error)
	// SumRange 返回 from 至 to（含两端）的总用量。
	SumRange(ctx context.Context, from, to string) (LedgerUsage, error)
	// ByProvider 返回 from 至 to 按渠道汇总的用量，用量倒序。
	ByProvider(ctx context.Context, from, to string) ([]ProviderUsage, error)
	// ByModel 返回 from 至 to 按渠道与模型汇总的用量，用量倒序。
	ByModel(ctx context.Context, from, to string) ([]ModelUsage, error)
	// Tasks 返回 last_ts 不早于 from 的任务汇总，最近使用倒序。
	Tasks(ctx context.Context, from string, limit int) ([]TaskUsage, error)
	// Today 返回 day 当天的总用量。
	Today(ctx context.Context, day string) (LedgerUsage, error)
	// StartTaskRun 新建任务运行记录；已存在时刷新标题与来源并置为 running。
	StartTaskRun(ctx context.Context, in TaskStartInput) error
	// ResumeTaskRun 与 StartTaskRun 相同，但额外累加 resume_count。
	ResumeTaskRun(ctx context.Context, in TaskStartInput) error
	// EndTaskRun 把任务置为终态并累加本轮工作时长。
	EndTaskRun(ctx context.Context, in TaskEndInput) error
	// MarkTaskStatus 手动覆写任务展示状态；manual_status 非空时优先生效。
	MarkTaskStatus(ctx context.Context, taskID, status string) error
	// RecordTaskComm 把单次模型通信累加到 task_runs 与 task_run_breakdowns。
	RecordTaskComm(ctx context.Context, in TaskCommInput) error
	// ListTaskRuns 按时间范围与关键字列出任务，最近活动倒序。
	ListTaskRuns(ctx context.Context, f TaskRunFilter) ([]TaskRun, error)
	// TaskRunBreakdowns 返回单任务按渠道/账号/模型的分项明细。
	TaskRunBreakdowns(ctx context.Context, taskID string) ([]TaskRunBreakdown, error)
	// TaskProviderTotals 汇总时间范围内各渠道的估算消耗。
	TaskProviderTotals(ctx context.Context, fromTs, toTs int64) ([]TaskProviderTotal, error)
	// GetTaskRun 读取单个任务运行记录；不存在时返回 ErrNotFound。
	GetTaskRun(ctx context.Context, taskID string) (TaskRun, error)
	// RecordDailyTree 累加一条日明细聚合记录，并顺带淘汰超过保留期的历史日明细。
	RecordDailyTree(ctx context.Context, in DailyTreeInput) error
	// DailyTreeRows 返回 day 当天按 (source, provider, account_id, model) 的全部累计行。
	DailyTreeRows(ctx context.Context, day string) ([]DailyTreeRow, error)
	// DailyTreeDays 返回 from 至 to（含两端）内每个有数据的日期，按日期升序。
	DailyTreeDays(ctx context.Context, from, to string) ([]string, error)
	// DeleteDailyTreeDay 删除 day 当天全部历史聚合记录，返回实际删除的行数。
	DeleteDailyTreeDay(ctx context.Context, day string) (int64, error)
	// PruneDailyTree 淘汰早于 cutoff（不含）的日明细，返回实际删除的行数。
	PruneDailyTree(ctx context.Context, cutoff string) (int64, error)
	// SetTaskCredits 写入任务的真实对账结果；reconciled 为假时保留估算值只清零对账字段。
	SetTaskCredits(ctx context.Context, taskID string, used, expired float64, reconciled bool) error
}

// NewLedgerRepo 基于已迁移的 DB 创建仓库。
func NewLedgerRepo(db *DB) LedgerRepo {
	return &ledgerRepo{db: db.sql}
}

type ledgerRepo struct {
	db *sql.DB
}

// defaultLedgerTaskLimit 是任务列表的缺省条数上限。
const defaultLedgerTaskLimit = 100

func (r *ledgerRepo) RecordUsage(ctx context.Context, in UsageInput) error {
	if in.Provider == "" || in.Model == "" {
		return fmt.Errorf("%w: provider 与 model 不能为空", ErrInvalidConfig)
	}
	if in.Ts == 0 {
		in.Ts = time.Now().UnixMilli()
	}
	day := in.Day
	if day == "" {
		day = DayString(in.Ts)
	}
	u := in.Usage

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("记录用量开启事务: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx,
		`INSERT INTO token_ledger_daily (day, provider, model, requests, input_tokens, output_tokens,
			cache_read_tokens, cache_write_tokens, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(day, provider, model) DO UPDATE SET
			requests = token_ledger_daily.requests + excluded.requests,
			input_tokens = token_ledger_daily.input_tokens + excluded.input_tokens,
			output_tokens = token_ledger_daily.output_tokens + excluded.output_tokens,
			cache_read_tokens = token_ledger_daily.cache_read_tokens + excluded.cache_read_tokens,
			cache_write_tokens = token_ledger_daily.cache_write_tokens + excluded.cache_write_tokens,
			updated_at = excluded.updated_at`,
		day, in.Provider, in.Model, u.Requests, u.InputTokens, u.OutputTokens,
		u.CacheReadTokens, u.CacheWriteTokens, in.Ts); err != nil {
		return fmt.Errorf("累加按日用量: %w", err)
	}

	if in.TaskID != "" {
		// first_ts 只在首次插入时写入；last_ts 与标题随最新一次记账刷新。
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO token_ledger_tasks (task_id, title, provider, model, requests, input_tokens,
				output_tokens, cache_read_tokens, cache_write_tokens, first_ts, last_ts)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT(task_id, provider, model) DO UPDATE SET
				title = CASE WHEN excluded.title <> '' THEN excluded.title ELSE token_ledger_tasks.title END,
				requests = token_ledger_tasks.requests + excluded.requests,
				input_tokens = token_ledger_tasks.input_tokens + excluded.input_tokens,
				output_tokens = token_ledger_tasks.output_tokens + excluded.output_tokens,
				cache_read_tokens = token_ledger_tasks.cache_read_tokens + excluded.cache_read_tokens,
				cache_write_tokens = token_ledger_tasks.cache_write_tokens + excluded.cache_write_tokens,
				last_ts = excluded.last_ts`,
			in.TaskID, in.Title, in.Provider, in.Model, u.Requests, u.InputTokens, u.OutputTokens,
			u.CacheReadTokens, u.CacheWriteTokens, in.Ts, in.Ts); err != nil {
			return fmt.Errorf("累加任务用量: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("记录用量提交失败: %w", err)
	}
	return nil
}

func (r *ledgerRepo) DailyRange(ctx context.Context, from, to string) ([]DailyPoint, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT day, SUM(requests), SUM(input_tokens), SUM(output_tokens),
			SUM(cache_read_tokens), SUM(cache_write_tokens)
		 FROM token_ledger_daily WHERE day BETWEEN ? AND ? GROUP BY day ORDER BY day`, from, to)
	if err != nil {
		return nil, fmt.Errorf("查询按日用量: %w", err)
	}
	defer rows.Close()
	byDay := make(map[string]LedgerUsage)
	for rows.Next() {
		var (
			day string
			u   LedgerUsage
		)
		if err := rows.Scan(&day, &u.Requests, &u.InputTokens, &u.OutputTokens,
			&u.CacheReadTokens, &u.CacheWriteTokens); err != nil {
			return nil, fmt.Errorf("读取按日用量行: %w", err)
		}
		byDay[day] = u
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return fillDailyPoints(from, to, byDay), nil
}

// fillDailyPoints 把有数据的日期摊平成含零填充的连续序列，供折线图直接使用。
func fillDailyPoints(from, to string, byDay map[string]LedgerUsage) []DailyPoint {
	start, err := time.Parse(time.DateOnly, from)
	if err != nil {
		return nil
	}
	end, err := time.Parse(time.DateOnly, to)
	if err != nil || end.Before(start) {
		return nil
	}
	points := make([]DailyPoint, 0, int(end.Sub(start).Hours()/24)+1)
	for d := start; !d.After(end); d = d.AddDate(0, 0, 1) {
		key := d.Format(time.DateOnly)
		points = append(points, DailyPoint{Day: key, LedgerUsage: byDay[key]})
	}
	return points
}

func (r *ledgerRepo) SumRange(ctx context.Context, from, to string) (LedgerUsage, error) {
	var u LedgerUsage
	err := r.db.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(requests), 0), COALESCE(SUM(input_tokens), 0),
			COALESCE(SUM(output_tokens), 0), COALESCE(SUM(cache_read_tokens), 0),
			COALESCE(SUM(cache_write_tokens), 0)
		 FROM token_ledger_daily WHERE day BETWEEN ? AND ?`, from, to).
		Scan(&u.Requests, &u.InputTokens, &u.OutputTokens, &u.CacheReadTokens, &u.CacheWriteTokens)
	if err != nil {
		return LedgerUsage{}, fmt.Errorf("汇总用量: %w", err)
	}
	return u, nil
}

func (r *ledgerRepo) ByProvider(ctx context.Context, from, to string) ([]ProviderUsage, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT provider, SUM(requests), SUM(input_tokens), SUM(output_tokens),
			SUM(cache_read_tokens), SUM(cache_write_tokens)
		 FROM token_ledger_daily WHERE day BETWEEN ? AND ? AND provider <> ?
		 GROUP BY provider ORDER BY SUM(requests) DESC, provider`,
		// aggregate 是聚合路由失败时的占位 provider，不是真实渠道，不计入“按渠道”用量看板。
		from, to, ModelSourceAggregate)
	if err != nil {
		return nil, fmt.Errorf("按渠道汇总用量: %w", err)
	}
	defer rows.Close()
	list := make([]ProviderUsage, 0, 8)
	for rows.Next() {
		var p ProviderUsage
		if err := rows.Scan(&p.Provider, &p.Requests, &p.InputTokens, &p.OutputTokens,
			&p.CacheReadTokens, &p.CacheWriteTokens); err != nil {
			return nil, fmt.Errorf("读取按渠道用量行: %w", err)
		}
		list = append(list, p)
	}
	return list, rows.Err()
}

func (r *ledgerRepo) ByModel(ctx context.Context, from, to string) ([]ModelUsage, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT provider, model, SUM(requests), SUM(input_tokens), SUM(output_tokens),
			SUM(cache_read_tokens), SUM(cache_write_tokens)
		 FROM token_ledger_daily WHERE day BETWEEN ? AND ? AND provider <> ?
		 GROUP BY provider, model ORDER BY SUM(requests) DESC, provider, model`,
		// 同上：aggregate 占位 provider 不代表真实渠道，按模型视角也应排除，避免展示一行“provider=aggregate”的噪声。
		from, to, ModelSourceAggregate)
	if err != nil {
		return nil, fmt.Errorf("按模型汇总用量: %w", err)
	}
	defer rows.Close()
	list := make([]ModelUsage, 0, 16)
	for rows.Next() {
		var m ModelUsage
		if err := rows.Scan(&m.Provider, &m.Model, &m.Requests, &m.InputTokens, &m.OutputTokens,
			&m.CacheReadTokens, &m.CacheWriteTokens); err != nil {
			return nil, fmt.Errorf("读取按模型用量行: %w", err)
		}
		list = append(list, m)
	}
	return list, rows.Err()
}

// Tasks 按任务聚合 token_ledger_tasks：Provider 与 Model 仅在该任务只用一个渠道一个模型时非空。
func (r *ledgerRepo) Tasks(ctx context.Context, from string, limit int) ([]TaskUsage, error) {
	if limit <= 0 {
		limit = defaultLedgerTaskLimit
	}
	rows, err := r.db.QueryContext(ctx,
		`SELECT task_id,
			MAX(title),
			CASE WHEN COUNT(DISTINCT provider) = 1 THEN MAX(provider) ELSE '' END,
			CASE WHEN COUNT(DISTINCT model) = 1 THEN MAX(model) ELSE '' END,
			SUM(requests), SUM(input_tokens), SUM(output_tokens),
			SUM(cache_read_tokens), SUM(cache_write_tokens),
			MIN(first_ts), MAX(last_ts)
		 FROM token_ledger_tasks WHERE last_ts >= ?
		 GROUP BY task_id ORDER BY MAX(last_ts) DESC LIMIT ?`, fromTsOf(from), limit)
	if err != nil {
		return nil, fmt.Errorf("按任务汇总用量: %w", err)
	}
	defer rows.Close()
	list := make([]TaskUsage, 0, 8)
	for rows.Next() {
		var t TaskUsage
		if err := rows.Scan(&t.TaskID, &t.Title, &t.Provider, &t.Model, &t.Requests, &t.InputTokens,
			&t.OutputTokens, &t.CacheReadTokens, &t.CacheWriteTokens, &t.FirstTs, &t.LastTs); err != nil {
			return nil, fmt.Errorf("读取按任务用量行: %w", err)
		}
		list = append(list, t)
	}
	return list, rows.Err()
}

// fromTsOf 把 YYYY-MM-DD 起点换算为 Unix 毫秒；空串或格式非法时返回 0（不限起点）。
func fromTsOf(day string) int64 {
	if day == "" {
		return 0
	}
	d, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return 0
	}
	return d.UnixMilli()
}

func (r *ledgerRepo) Today(ctx context.Context, day string) (LedgerUsage, error) {
	if day == "" {
		day = DayString(time.Now().UnixMilli())
	}
	var u LedgerUsage
	// 聚合查询恒返回一行，无数据时由 COALESCE 补零。
	err := r.db.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(requests), 0), COALESCE(SUM(input_tokens), 0),
			COALESCE(SUM(output_tokens), 0), COALESCE(SUM(cache_read_tokens), 0),
			COALESCE(SUM(cache_write_tokens), 0)
		 FROM token_ledger_daily WHERE day = ?`, day).
		Scan(&u.Requests, &u.InputTokens, &u.OutputTokens, &u.CacheReadTokens, &u.CacheWriteTokens)
	if err != nil {
		return LedgerUsage{}, fmt.Errorf("统计今日用量: %w", err)
	}
	return u, nil
}

// defaultTaskRunLimit 是任务列表的缺省条数上限。
const defaultTaskRunLimit = 200

// 账本以会话 ID 记账，展示时关联委派记录，历史任务无需回写。按会话取最近一次委派，避免续跑重复计数。
const taskRunQuery = `SELECT task_id, title, description, source, status, manual_status, resume_count,
	work_ms, requests, errors, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens,
	reasoning_tokens, estimated_credits, used_credits, expired_credits, reconciled,
	started_at, ended_at, updated_at,
	coalesce(list_id,''), coalesce(slice_id,''), coalesce(tier,''), coalesce(task_key,''),
	coalesce((SELECT group_concat(DISTINCT provider || ' · ' || coalesce(nullif(account_nickname,''),substr(account_id,-8)) || ' · ' || model)
		FROM task_run_breakdowns b WHERE b.task_id = task_runs.task_id), '')
	FROM task_runs LEFT JOIN (
		SELECT session_id, list_id, slice_id, tier, task_key, row_number() OVER
			(PARTITION BY session_id ORDER BY started_at DESC, run_id DESC) AS position
		FROM dispatches WHERE session_id <> ''
	) d ON d.session_id = task_runs.task_id AND d.position = 1`

// scanTaskRun 按 taskRunQuery 的列顺序扫描一行 task_runs。
func scanTaskRun(s rowScanner) (TaskRun, error) {
	var (
		t          TaskRun
		reconciled int
	)
	if err := s.Scan(&t.TaskID, &t.Title, &t.Description, &t.Source, &t.Status, &t.ManualStatus,
		&t.ResumeCount, &t.WorkMs, &t.Requests, &t.Errors, &t.InputTokens, &t.OutputTokens,
		&t.CacheReadTokens, &t.CacheWriteTokens, &t.ReasoningTokens, &t.EstimatedCredits,
		&t.UsedCredits, &t.ExpiredCredits, &reconciled,
		&t.StartedAt, &t.EndedAt, &t.UpdatedAt, &t.ListID, &t.SliceID, &t.Tier, &t.TaskKey, &t.Routes); err != nil {
		return TaskRun{}, err
	}
	t.Reconciled = reconciled != 0
	return t, nil
}

func (r *ledgerRepo) StartTaskRun(ctx context.Context, in TaskStartInput) error {
	return r.startTaskRun(ctx, in, false)
}

func (r *ledgerRepo) ResumeTaskRun(ctx context.Context, in TaskStartInput) error {
	return r.startTaskRun(ctx, in, true)
}

// startTaskRun 是开始与续跑共用的 upsert；resume 为 true 时额外累加 resume_count，新行记为 1。
func (r *ledgerRepo) startTaskRun(ctx context.Context, in TaskStartInput, resume bool) error {
	taskID := strings.TrimSpace(in.TaskID)
	if taskID == "" {
		return fmt.Errorf("%w: task_id 不能为空", ErrInvalidConfig)
	}
	if in.Ts == 0 {
		in.Ts = time.Now().UnixMilli()
	}
	source := strings.TrimSpace(in.Source)
	if source == "" {
		source = "session"
	}
	resumeInc := 0
	if resume {
		resumeInc = 1
	}
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO task_runs (task_id, title, description, source, status, resume_count,
			started_at, updated_at)
		 VALUES (?, ?, ?, ?, 'running', ?, ?, ?)
		 ON CONFLICT(task_id) DO UPDATE SET
			title = CASE WHEN excluded.title <> '' THEN excluded.title ELSE task_runs.title END,
			description = CASE WHEN excluded.description <> '' THEN excluded.description ELSE task_runs.description END,
			source = excluded.source,
			status = 'running',
			resume_count = task_runs.resume_count + excluded.resume_count,
			started_at = CASE WHEN task_runs.started_at = 0 THEN excluded.started_at ELSE task_runs.started_at END,
			ended_at = 0,
			updated_at = excluded.updated_at`,
		taskID, in.Title, in.Description, source, resumeInc, in.Ts, in.Ts)
	if err != nil {
		return fmt.Errorf("写入 task_runs: %w", err)
	}
	return nil
}

func (r *ledgerRepo) EndTaskRun(ctx context.Context, in TaskEndInput) error {
	taskID := strings.TrimSpace(in.TaskID)
	if taskID == "" {
		return fmt.Errorf("%w: task_id 不能为空", ErrInvalidConfig)
	}
	if in.Ts == 0 {
		in.Ts = time.Now().UnixMilli()
	}
	if in.WorkMs < 0 {
		in.WorkMs = 0
	}
	res, err := r.db.ExecContext(ctx,
		`UPDATE task_runs SET status = ?, work_ms = work_ms + ?, ended_at = ?, updated_at = ?
		 WHERE task_id = ?`, in.Status, in.WorkMs, in.Ts, in.Ts, taskID)
	if err != nil {
		return fmt.Errorf("更新 task_runs 终态: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("更新 task_runs 终态: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("%w: 任务 %s", ErrNotFound, taskID)
	}
	return nil
}

func (r *ledgerRepo) MarkTaskStatus(ctx context.Context, taskID, status string) error {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return fmt.Errorf("%w: task_id 不能为空", ErrInvalidConfig)
	}
	res, err := r.db.ExecContext(ctx,
		`UPDATE task_runs SET manual_status = ?, updated_at = ? WHERE task_id = ?`,
		status, time.Now().UnixMilli(), taskID)
	if err != nil {
		return fmt.Errorf("手动覆写任务状态: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("手动覆写任务状态: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("%w: 任务 %s", ErrNotFound, taskID)
	}
	return nil
}

func (r *ledgerRepo) RecordTaskComm(ctx context.Context, in TaskCommInput) error {
	in.TaskID = strings.TrimSpace(in.TaskID)
	if in.TaskID == "" {
		return fmt.Errorf("%w: task_id 不能为空", ErrInvalidConfig)
	}
	if in.Ts == 0 {
		in.Ts = time.Now().UnixMilli()
	}
	if in.DurationMs < 0 {
		in.DurationMs = 0
	}
	errorsInc := 0
	if in.Failed {
		errorsInc = 1
	}
	source := strings.TrimSpace(in.Source)
	if source == "" {
		source = "session"
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("记录任务通信开启事务: %w", err)
	}
	defer tx.Rollback()

	// 没有生命周期记录的通信（如外部网关请求）在这一步自动建行；有记录的行只累加统计，不改状态与起止时间。
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO task_runs (task_id, title, description, source, status, requests, errors,
			input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, reasoning_tokens,
			estimated_credits, started_at, ended_at, updated_at)
		 VALUES (?, ?, ?, ?, 'done', 1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(task_id) DO UPDATE SET
			title = CASE WHEN excluded.title <> '' THEN excluded.title ELSE task_runs.title END,
			description = CASE WHEN excluded.description <> '' THEN excluded.description ELSE task_runs.description END,
			requests = task_runs.requests + excluded.requests,
			errors = task_runs.errors + excluded.errors,
			input_tokens = task_runs.input_tokens + excluded.input_tokens,
			output_tokens = task_runs.output_tokens + excluded.output_tokens,
			cache_read_tokens = task_runs.cache_read_tokens + excluded.cache_read_tokens,
			cache_write_tokens = task_runs.cache_write_tokens + excluded.cache_write_tokens,
			reasoning_tokens = task_runs.reasoning_tokens + excluded.reasoning_tokens,
			estimated_credits = task_runs.estimated_credits + excluded.estimated_credits,
			updated_at = excluded.updated_at`,
		in.TaskID, in.Title, in.Description, source, errorsInc,
		in.InputTokens, in.OutputTokens, in.CacheReadTokens, in.CacheWriteTokens, in.ReasoningTokens,
		in.EstimatedCredits, in.Ts, in.Ts, in.Ts); err != nil {
		return fmt.Errorf("累加 task_runs: %w", err)
	}

	if _, err := tx.ExecContext(ctx,
		`INSERT INTO task_run_breakdowns (task_id, provider, model, account_id, account_nickname,
			requests, errors, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens,
			reasoning_tokens, duration_ms, estimated_credits, updated_at)
		 VALUES (?, ?, ?, ?, ?, 1, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(task_id, provider, model, account_id) DO UPDATE SET
			account_nickname = CASE WHEN excluded.account_nickname <> '' THEN excluded.account_nickname
				ELSE task_run_breakdowns.account_nickname END,
			requests = task_run_breakdowns.requests + excluded.requests,
			errors = task_run_breakdowns.errors + excluded.errors,
			input_tokens = task_run_breakdowns.input_tokens + excluded.input_tokens,
			output_tokens = task_run_breakdowns.output_tokens + excluded.output_tokens,
			cache_read_tokens = task_run_breakdowns.cache_read_tokens + excluded.cache_read_tokens,
			cache_write_tokens = task_run_breakdowns.cache_write_tokens + excluded.cache_write_tokens,
			reasoning_tokens = task_run_breakdowns.reasoning_tokens + excluded.reasoning_tokens,
			duration_ms = task_run_breakdowns.duration_ms + excluded.duration_ms,
			estimated_credits = task_run_breakdowns.estimated_credits + excluded.estimated_credits,
			updated_at = excluded.updated_at`,
		in.TaskID, in.Provider, in.Model, in.AccountID, in.AccountNickname, errorsInc,
		in.InputTokens, in.OutputTokens, in.CacheReadTokens, in.CacheWriteTokens, in.ReasoningTokens,
		in.DurationMs, in.EstimatedCredits, in.Ts); err != nil {
		return fmt.Errorf("累加 task_run_breakdowns: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("记录任务通信提交失败: %w", err)
	}
	return nil
}

func (r *ledgerRepo) GetTaskRun(ctx context.Context, taskID string) (TaskRun, error) {
	row := r.db.QueryRowContext(ctx,
		taskRunQuery+` WHERE task_id = ?`, strings.TrimSpace(taskID))
	t, err := scanTaskRun(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return TaskRun{}, fmt.Errorf("%w: 任务 %s", ErrNotFound, taskID)
		}
		return TaskRun{}, fmt.Errorf("读取 task_runs: %w", err)
	}
	return t, nil
}

func (r *ledgerRepo) ListTaskRuns(ctx context.Context, f TaskRunFilter) ([]TaskRun, error) {
	where := make([]string, 0, 3)
	args := make([]any, 0, 6)
	if f.FromTs > 0 {
		where = append(where, "updated_at >= ?")
		args = append(args, f.FromTs)
	}
	if f.ToTs > 0 {
		where = append(where, "updated_at <= ?")
		args = append(args, f.ToTs)
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		where = append(where,
			`(instr(lower(title), lower(?)) > 0 OR instr(lower(task_id), lower(?)) > 0
			  OR instr(lower(description), lower(?)) > 0 OR instr(lower(task_key), lower(?)) > 0
			  OR instr(lower(list_id || ' ' || slice_id), lower(?)) > 0
			  OR instr(lower(list_id || ' / ' || slice_id), lower(?)) > 0)`)
		args = append(args, q, q, q, q, q, q)
	}
	query := taskRunQuery
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	limit := f.Limit
	if limit <= 0 {
		limit = defaultTaskRunLimit
	}
	query += " ORDER BY updated_at DESC, task_id ASC LIMIT ?"
	args = append(args, limit)

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("查询 task_runs: %w", err)
	}
	defer rows.Close()
	list := make([]TaskRun, 0, 16)
	for rows.Next() {
		t, err := scanTaskRun(rows)
		if err != nil {
			return nil, fmt.Errorf("读取 task_runs 行: %w", err)
		}
		list = append(list, t)
	}
	return list, rows.Err()
}

func (r *ledgerRepo) TaskRunBreakdowns(ctx context.Context, taskID string) ([]TaskRunBreakdown, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT task_id, provider, model, account_id, account_nickname, requests, errors,
			input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, reasoning_tokens,
			duration_ms, estimated_credits, updated_at
		 FROM task_run_breakdowns WHERE task_id = ?
		 ORDER BY estimated_credits DESC, requests DESC, provider, model, account_id`,
		strings.TrimSpace(taskID))
	if err != nil {
		return nil, fmt.Errorf("查询 task_run_breakdowns: %w", err)
	}
	defer rows.Close()
	list := make([]TaskRunBreakdown, 0, 8)
	for rows.Next() {
		var b TaskRunBreakdown
		if err := rows.Scan(&b.TaskID, &b.Provider, &b.Model, &b.AccountID, &b.AccountNickname,
			&b.Requests, &b.Errors, &b.InputTokens, &b.OutputTokens, &b.CacheReadTokens,
			&b.CacheWriteTokens, &b.ReasoningTokens, &b.DurationMs, &b.EstimatedCredits,
			&b.UpdatedAt); err != nil {
			return nil, fmt.Errorf("读取 task_run_breakdowns 行: %w", err)
		}
		list = append(list, b)
	}
	return list, rows.Err()
}

func (r *ledgerRepo) TaskProviderTotals(ctx context.Context, fromTs, toTs int64) ([]TaskProviderTotal, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT provider, COALESCE(SUM(estimated_credits), 0), COALESCE(SUM(requests), 0),
			COALESCE(SUM(errors), 0), COALESCE(SUM(input_tokens), 0), COALESCE(SUM(output_tokens), 0)
		 FROM task_run_breakdowns WHERE updated_at >= ? AND (? = 0 OR updated_at <= ?) AND provider <> ?
		 GROUP BY provider ORDER BY COALESCE(SUM(estimated_credits), 0) DESC, provider`,
		// aggregate 是聚合路由失败时的占位 provider（网关 recordComm 兜底写入，见 gateway/handlers.go），
		// 不是真实渠道，不能计入“各渠道消耗积分”汇总，否则会多出一个不存在的渠道。
		fromTs, toTs, toTs, ModelSourceAggregate)
	if err != nil {
		return nil, fmt.Errorf("汇总渠道估算消耗: %w", err)
	}
	defer rows.Close()
	list := make([]TaskProviderTotal, 0, 8)
	for rows.Next() {
		var t TaskProviderTotal
		if err := rows.Scan(&t.Provider, &t.EstimatedCredits, &t.Requests, &t.Errors,
			&t.InputTokens, &t.OutputTokens); err != nil {
			return nil, fmt.Errorf("读取渠道估算消耗行: %w", err)
		}
		list = append(list, t)
	}
	return list, rows.Err()
}

// SetTaskCredits 写入任务的真实对账结果：used 与 expired 非负，reconciled 标记是否采到余额快照。
// 任务不存在时返回 ErrNotFound；reconciled 为假时只清零对账字段，不动估算值。
func (r *ledgerRepo) SetTaskCredits(ctx context.Context, taskID string, used, expired float64, reconciled bool) error {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return fmt.Errorf("%w: task_id 不能为空", ErrInvalidConfig)
	}
	if used < 0 {
		used = 0
	}
	if expired < 0 {
		expired = 0
	}
	flag := 0
	if reconciled {
		flag = 1
	}
	res, err := r.db.ExecContext(ctx,
		`UPDATE task_runs SET used_credits = ?, expired_credits = ?, reconciled = ?, updated_at = ?
		 WHERE task_id = ?`, used, expired, flag, time.Now().UnixMilli(), taskID)
	if err != nil {
		return fmt.Errorf("写入任务真实对账结果: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("写入任务真实对账结果: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("%w: 任务 %s", ErrNotFound, taskID)
	}
	return nil
}

// RecordDailyTree 在单个事务内累加一条日明细聚合记录，并淘汰早于保留期的历史日明细。
// 直方图先读后写：SQL 无法在 upsert 里合并 JSON 对象，故在事务内串行读改写。
func (r *ledgerRepo) RecordDailyTree(ctx context.Context, in DailyTreeInput) error {
	if in.Ts == 0 {
		in.Ts = time.Now().UnixMilli()
	}
	day := strings.TrimSpace(in.Day)
	if day == "" {
		day = DayString(in.Ts)
	}
	source := strings.TrimSpace(in.Source)
	if source == "" {
		source = "direct"
	}
	errorsInc := int64(0)
	if in.Failed {
		errorsInc = 1
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("记录日明细开启事务: %w", err)
	}
	defer tx.Rollback()

	var (
		ttftHist, tpsHist string
	)
	if err := tx.QueryRowContext(ctx,
		`SELECT ttft_histogram, tps_histogram FROM token_ledger_daily_tree
		 WHERE day = ? AND source = ? AND provider = ? AND account_id = ? AND model = ?`,
		day, source, in.Provider, in.AccountID, in.Model).Scan(&ttftHist, &tpsHist); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("读取日明细直方图: %w", err)
	}
	// 只收有实测值的样本：不可测与 0 是两回事，混进去等于用「没测到」摊薄「测到的」。
	ttft := UnmarshalHistogram(ttftHist)
	tps := UnmarshalHistogram(tpsHist)
	ttftSample := int64(0)
	var ttftSum int64
	if in.TTFTMs > 0 {
		ttftSample = 1
		ttftSum = in.TTFTMs
		ttft = AddTtftSample(ttft, float64(in.TTFTMs))
	}
	tpsSample := int64(0)
	var tpsSum float64
	if in.TokPerSec > 0 {
		tpsSample = 1
		tpsSum = in.TokPerSec
		tps = AddTpsSample(tps, in.TokPerSec)
	}

	if _, err := tx.ExecContext(ctx,
		`INSERT INTO token_ledger_daily_tree (day, source, provider, account_id, model,
			requests, errors, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens,
			reasoning_tokens, ttft_sum_ms, ttft_count, tps_sum, tps_count,
			ttft_histogram, tps_histogram, updated_at)
		 VALUES (?, ?, ?, ?, ?, 1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(day, source, provider, account_id, model) DO UPDATE SET
			requests = token_ledger_daily_tree.requests + excluded.requests,
			errors = token_ledger_daily_tree.errors + excluded.errors,
			input_tokens = token_ledger_daily_tree.input_tokens + excluded.input_tokens,
			output_tokens = token_ledger_daily_tree.output_tokens + excluded.output_tokens,
			cache_read_tokens = token_ledger_daily_tree.cache_read_tokens + excluded.cache_read_tokens,
			cache_write_tokens = token_ledger_daily_tree.cache_write_tokens + excluded.cache_write_tokens,
			reasoning_tokens = token_ledger_daily_tree.reasoning_tokens + excluded.reasoning_tokens,
			ttft_sum_ms = token_ledger_daily_tree.ttft_sum_ms + excluded.ttft_sum_ms,
			ttft_count = token_ledger_daily_tree.ttft_count + excluded.ttft_count,
			tps_sum = token_ledger_daily_tree.tps_sum + excluded.tps_sum,
			tps_count = token_ledger_daily_tree.tps_count + excluded.tps_count,
			ttft_histogram = excluded.ttft_histogram,
			tps_histogram = excluded.tps_histogram,
			updated_at = excluded.updated_at`,
		day, source, in.Provider, in.AccountID, in.Model,
		errorsInc, in.InputTokens, in.OutputTokens, in.CacheReadTokens, in.CacheWriteTokens,
		in.ReasoningTokens, ttftSum, ttftSample, tpsSum, tpsSample,
		MarshalHistogram(ttft), MarshalHistogram(tps), in.Ts); err != nil {
		return fmt.Errorf("累加日明细: %w", err)
	}

	// 写入即淘汰：日明细只保留 90 天，更早的日键在这里清掉，不依赖界面查询。
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM token_ledger_daily_tree WHERE day < ?`, LedgerCutoffDay(time.Now())); err != nil {
		return fmt.Errorf("淘汰超期日明细: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("记录日明细提交失败: %w", err)
	}
	return nil
}

// dailyTreeColumns 是 token_ledger_daily_tree 的全部列，供扫描与查询复用。
const dailyTreeColumns = `day, source, provider, account_id, model, requests, errors,
	input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, reasoning_tokens,
	ttft_sum_ms, ttft_count, tps_sum, tps_count, ttft_histogram, tps_histogram, updated_at`

// DailyTreeRows 返回 day 当天的全部累计行，按 (source, provider, account_id, model) 升序。
func (r *ledgerRepo) DailyTreeRows(ctx context.Context, day string) ([]DailyTreeRow, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+dailyTreeColumns+` FROM token_ledger_daily_tree WHERE day = ?
		 ORDER BY source, provider, account_id, model`, strings.TrimSpace(day))
	if err != nil {
		return nil, fmt.Errorf("查询日明细: %w", err)
	}
	defer rows.Close()
	list := make([]DailyTreeRow, 0, 16)
	for rows.Next() {
		var (
			row                    DailyTreeRow
			ttftHist, tpsHistogram string
		)
		if err := rows.Scan(&row.Day, &row.Source, &row.Provider, &row.AccountID, &row.Model,
			&row.Requests, &row.Errors, &row.InputTokens, &row.OutputTokens,
			&row.CacheReadTokens, &row.CacheWriteTokens, &row.ReasoningTokens,
			&row.TTFTSumMs, &row.TTFTCount, &row.TpsSum, &row.TpsCount,
			&ttftHist, &tpsHistogram, &row.UpdatedAt); err != nil {
			return nil, fmt.Errorf("读取日明细行: %w", err)
		}
		row.TTFTHistogram = UnmarshalHistogram(ttftHist)
		row.TpsHistogram = UnmarshalHistogram(tpsHistogram)
		list = append(list, row)
	}
	return list, rows.Err()
}

// DailyTreeDays 返回 from 至 to（含两端）内每个有数据的日期，按日期升序。
func (r *ledgerRepo) DailyTreeDays(ctx context.Context, from, to string) ([]string, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT DISTINCT day FROM token_ledger_daily_tree WHERE day BETWEEN ? AND ? ORDER BY day`,
		strings.TrimSpace(from), strings.TrimSpace(to))
	if err != nil {
		return nil, fmt.Errorf("查询日明细日期: %w", err)
	}
	defer rows.Close()
	list := make([]string, 0, 16)
	for rows.Next() {
		var day string
		if err := rows.Scan(&day); err != nil {
			return nil, fmt.Errorf("读取日明细日期: %w", err)
		}
		list = append(list, day)
	}
	return list, rows.Err()
}

// DeleteDailyTreeDay 删除 day 当天全部历史聚合记录，返回实际删除的行数。
func (r *ledgerRepo) DeleteDailyTreeDay(ctx context.Context, day string) (int64, error) {
	res, err := r.db.ExecContext(ctx,
		`DELETE FROM token_ledger_daily_tree WHERE day = ?`, strings.TrimSpace(day))
	if err != nil {
		return 0, fmt.Errorf("删除日明细: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("删除日明细: %w", err)
	}
	return n, nil
}

// PruneDailyTree 淘汰早于 cutoff（不含）的日明细，返回实际删除的行数。
func (r *ledgerRepo) PruneDailyTree(ctx context.Context, cutoff string) (int64, error) {
	res, err := r.db.ExecContext(ctx,
		`DELETE FROM token_ledger_daily_tree WHERE day < ?`, strings.TrimSpace(cutoff))
	if err != nil {
		return 0, fmt.Errorf("淘汰超期日明细: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("淘汰超期日明细: %w", err)
	}
	return n, nil
}
