// 用户级任务档案的持久化层。
//
// 档案落在用户级 state.db，跨项目保留每次任务执行：任务身份按工作区、清单编号与
// 任务编号归组，独立任务按归档键各自成档；每次下发按 run_id 挂到所属任务，
// 各次委派原文与执行档位单独追加，选型快照按运行与修订版本留存。
// 历史数据的空值保持为空，不做推定补值，缺失的编号不会按标题合并。

package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// 档案任务种类：清单任务按清单编号归组，独立任务各自成档。
const (
	ArchiveTaskList       = "list"
	ArchiveTaskStandalone = "standalone"
)

// archiveTaskColumns 是任务表的列清单，SELECT 与扫描顺序必须一致，kind 由 standalone 推导。
const archiveTaskColumns = `task_id, workspace_path, list_id, task_no, title, standalone,
	category, stack, version, created_at, updated_at, listed_model, listed_status, list_path`

// archiveRunColumns 是运行表的列清单。
const archiveRunColumns = `run_id, task_id, request_id, request_fingerprint, executor, tier, coord,
	model_source, model_id, reasoning, status, result_status, exit_code, files_changed,
	error_message, started_at, finished_at, elapsed_sec, recorded_at, updated_at`

// archiveInvocationColumns 是委派原文表的列清单。
const archiveInvocationColumns = `id, task_id, run_id, request_id, source_path, prompt,
	tier, executor, coord, recorded_at`

// archiveDecisionColumns 是决策快照表的列清单。
const archiveDecisionColumns = `id, task_id, run_id, revision, policy_version, policy_json,
	candidates_json, sample_json, chosen_json, cost_json, manual_override, reason, decided_at, recorded_at`

// 快照列的默认文本：未提供对象类快照落 archiveEmptyJSON，列表类落 archiveEmptyArray；
// archiveEnvelopeJSON 是「有记录但该项内容缺失」的包裹文本，与「没有记录」区分开。
const (
	archiveEmptyJSON    = "{}"
	archiveEmptyArray   = "[]"
	archiveEnvelopeJSON = `{"value":null}`
)

// ArchiveTask 是一条任务档案记录，对应 archive_tasks 的一行。
// 任务身份按工作区隔离：不同工作区的同名清单与任务号各自成档，不跨项目合并。
type ArchiveTask struct {
	// 列表投影只读真实运行，清单标记不参与计算。
	LatestStatus, LatestTier            string
	ListedModel, ListedStatus, ListPath string
	// 仅导入时有值，独立下发的原始任务身份保持不变。
	ListedRunIDs []string
	TaskID       string
	// WorkspacePath 是归一化后的工作目录路径。
	WorkspacePath string
	// ListID 与 TaskNo 是清单编号与任务编号；独立任务的 ListID 为空。
	ListID string
	// TaskNo 是任务编号；清单任务为清单内的任务号，独立任务为生成后固定的归档键。
	TaskNo string
	// Title 是任务标题，缺失时为空串。
	Title string
	// Kind 取 ArchiveTask* 之一。
	Kind string
	// Category、Stack 与 Version 是任务特征；缺失时为空串，不按标题或编号推测。
	Category string
	Stack    string
	Version  string
	// CreatedAt 与 UpdatedAt 是 Unix 毫秒。
	CreatedAt int64
	UpdatedAt int64
}

// Standalone 返回该任务是否为独立任务。
func (t ArchiveTask) Standalone() bool { return t.Kind == ArchiveTaskStandalone }

// ArchiveRun 是一次任务执行在档案中的投影，对应 archive_runs 的一行。
// 同一 RunID 只落一行，重复入库不覆盖既有结果；换档执行会生成新运行，仍归原任务。
type ArchiveRun struct {
	RunID string
	// TaskID 是所属任务档案标识；历史关联缺失时为空串，留待按 run_id 回填。
	TaskID string
	// RequestID 是受理幂等键，未提供时为空串；同任务内非空键唯一。
	RequestID          string
	RequestFingerprint string
	Executor           string
	Tier               string
	Coord              string
	ModelSource        string
	ModelID            string
	Reasoning          string
	// Status 是下发终态，未终结或缺失时为空串。
	Status string
	// ResultStatus 取 done、partial、blocked 或空串；空串表示尚未有结果，不做通过推定。
	ResultStatus string
	// ExitCode 在执行未结束时为 -1；历史缺失同样为 -1。
	ExitCode     int
	FilesChanged int
	ErrorMessage string
	// StartedAt、FinishedAt、RecordedAt 与 UpdatedAt 是 Unix 毫秒；FinishedAt 为 0 表示尚未结束。
	StartedAt  int64
	FinishedAt int64
	ElapsedSec float64
	RecordedAt int64
	UpdatedAt  int64
}

// ArchiveInvocation 是一次委派的原文与执行档位，对应 archive_invocations 的一行。
// 同一运行的重复关联不覆盖首次记录；委派详情文档归档后仍可从这里读取原文。
type ArchiveInvocation struct {
	ID     int64
	TaskID string
	// RunID 为空串时表示尚未关联到具体运行的委派。
	RunID      string
	RequestID  string
	SourcePath string
	// Prompt 是下发的提示词正文，缺失时为空串。
	Prompt string
	// Tier、Executor 与 Coord 是执行档位与坐标原文。
	Tier       string
	Executor   string
	Coord      string
	RecordedAt int64
}

// ArchiveDecision 是一次选型的决策快照，对应 archive_decisions 的一行。
// 快照记录当时采用的策略版本、候选、样本、成本与人工例外，后续策略变更不回写历史。
// 修订版本 Revision 为 S07 的评价修订留位，同一运行可有多个版本，有效版本由 S07 切换。
type ArchiveDecision struct {
	ID     int64
	TaskID string
	RunID  string
	// Revision 是决策修订版本号，首次记录为 0。
	Revision      int
	PolicyVersion string
	// PolicyJSON、CandidatesJSON、SampleJSON、ChosenJSON 与 CostJSON 是快照 JSON；
	// 未提供时落默认空文本，原值无法识别的 JSON 会以信封包裹后原样保留。
	PolicyJSON     string
	CandidatesJSON string
	SampleJSON     string
	ChosenJSON     string
	CostJSON       string
	// ManualOverride 为 true 表示该次决策是用户手动指定档位，与自动选型区分留痕。
	ManualOverride bool
	Reason         string
	// DecidedAt 是决策时刻，Unix 毫秒；缺失为 0。
	DecidedAt  int64
	RecordedAt int64
}

// ArchiveBackfillResult 是按 run_id 回填档案后的结果计数。
// Skipped 是档案中不存在该 run 的情况数，用于核对派发记录与档案的差异。
type ArchiveBackfillResult struct {
	Runs        int
	Invocations int
	Decided     int
	Skipped     int
}

// ArchiveFilter 是任务档案分页查询的过滤条件；零值表示不按该维度过滤。
type ArchiveFilter struct {
	ListOnly      bool
	WorkspacePath string
	Category      string
	Stack         string
	Version       string
	// ListID 为空表示不按清单过滤；等于 ArchiveTaskStandalone 时只取独立任务。
	ListID string
	// CreatedAfter 与 CreatedBefore 按任务建档时间过滤，Unix 毫秒；0 表示不限。
	CreatedAfter  int64
	CreatedBefore int64
	Offset        int
	Limit         int
}

// ArchiveRepo 管理用户级任务档案的四张表：任务、运行、委派原文与决策快照。
// 记录不存在时统一返回 ErrNotFound；入参工作区路径内部归一化。
type ArchiveRepo interface {
	// UpsertTask 按工作区与任务身份新增或更新档案任务，返回归档后的任务记录。
	UpsertTask(ctx context.Context, t ArchiveTask) (ArchiveTask, error)
	GetTask(ctx context.Context, taskID string) (ArchiveTask, error)
	// RecordRun 追加一次执行记录，run_id 已存在时原样返回既有记录且 created=false。
	RecordRun(ctx context.Context, r ArchiveRun) (ArchiveRun, bool, error)
	// AppendInvocation 追加一条委派原文，同运行已有委派时不覆盖并返回首条记录。
	AppendInvocation(ctx context.Context, inv ArchiveInvocation) (ArchiveInvocation, bool, error)
	// SaveDecision 写入一个决策修订版本，同运行同修订已存在时原样返回既有记录。
	SaveDecision(ctx context.Context, d ArchiveDecision) (ArchiveDecision, bool, error)
	// BackfillFromDispatches 在同一事务内按 run_id 幂等回填既有下发的档案运行、委派与快照。
	BackfillFromDispatches(ctx context.Context, workspacePath string) (ArchiveBackfillResult, error)
	// ListTasks 按过滤条件以稳定次序（created_at 倒序、task_id 倒序）分页返回任务与过滤后总数。
	ListTasks(ctx context.Context, f ArchiveFilter) ([]ArchiveTask, int, error)
	ListRuns(ctx context.Context, taskID string) ([]ArchiveRun, error)
	ListInvocations(ctx context.Context, runID string) ([]ArchiveInvocation, error)
	ListDecisions(ctx context.Context, runID string) ([]ArchiveDecision, error)
	ListTasksByRun(ctx context.Context, runID string) ([]ArchiveTask, error)
}

// NewArchiveRepo 基于已迁移的 DB 创建档案仓库。
func NewArchiveRepo(db *DB) ArchiveRepo {
	return &archiveRepo{db: db.sql}
}

type archiveRepo struct {
	db *sql.DB
}

// archiveTaskID 生成任务档案标识；身份由工作区、清单编号与任务编号构成，并区分独立任务。
func archiveTaskID(workspacePath, listID, taskNo, kind string) string {
	tag := "list"
	if kind == ArchiveTaskStandalone {
		tag = "task"
	}
	sum := sha256.Sum256([]byte(tag + "\n" + workspacePath + "\n" + listID + "\n" + taskNo))
	return "tk-" + hex.EncodeToString(sum[:12])
}

// archiveValueJSON 把可选快照 JSON 编码为列文本：未提供落 emptyDefault，
// 已是合法 JSON 的原样保留，否则包成 {"value": 原文} 以免写坏 JSON 列。
func archiveValueJSON(raw []byte, emptyDefault string) string {
	text := strings.TrimSpace(string(raw))
	if text == "" {
		return emptyDefault
	}
	if json.Valid([]byte(text)) {
		return text
	}
	return archiveJSONObject(map[string]any{"value": text})
}

// archiveJSONObject 序列化内部拼出的快照对象；序列化失败时回落为空对象文本。
func archiveJSONObject(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return archiveEmptyJSON
	}
	return string(raw)
}

// upsertArchiveTaskTx 按工作区与任务身份新增或更新档案任务，并返回归档后的记录标识。
// 已存在的任务只刷新传入的非空特征与标题，缺失字段保持原值，不随时间被清空。
func upsertArchiveTaskTx(ctx context.Context, tx *sql.Tx, t ArchiveTask) (ArchiveTask, error) {
	p, err := NormalizePath(t.WorkspacePath)
	if err != nil {
		return ArchiveTask{}, err
	}
	kind := t.Kind
	if kind == "" {
		kind = ArchiveTaskList
	}
	switch kind {
	case ArchiveTaskList, ArchiveTaskStandalone:
	default:
		return ArchiveTask{}, fmt.Errorf("%w: 档案任务种类只接受 list 或 standalone，实际为 %q", ErrInvalidConfig, kind)
	}
	listID := strings.TrimSpace(t.ListID)
	taskNo := strings.TrimSpace(t.TaskNo)
	if taskNo == "" {
		return ArchiveTask{}, fmt.Errorf("%w: 档案任务缺少任务编号", ErrInvalidConfig)
	}
	if kind == ArchiveTaskList && listID == "" {
		return ArchiveTask{}, fmt.Errorf("%w: 清单任务缺少清单编号", ErrInvalidConfig)
	}
	if kind == ArchiveTaskStandalone {
		listID = ""
	}
	now := time.Now().UnixMilli()
	createdAt := t.CreatedAt
	if createdAt == 0 {
		createdAt = now
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO archive_tasks (`+archiveTaskColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT DO NOTHING`,
		archiveTaskID(p, listID, taskNo, kind), p, listID, taskNo, t.Title, boolInt(kind == ArchiveTaskStandalone),
		t.Category, t.Stack, t.Version, createdAt, now, t.ListedModel, t.ListedStatus, t.ListPath); err != nil {
		return ArchiveTask{}, fmt.Errorf("写入 archive_tasks %s: %w", archiveTaskID(p, listID, taskNo, kind), err)
	}
	// 冲突时归档标识不变，按身份定位既有行再刷新可变字段。
	if _, err := tx.ExecContext(ctx,
		`UPDATE archive_tasks SET title = CASE WHEN ? <> '' THEN ? ELSE title END,
		 category = CASE WHEN ? <> '' THEN ? ELSE category END,
		 stack = CASE WHEN ? <> '' THEN ? ELSE stack END,
		 version = CASE WHEN ? <> '' THEN ? ELSE version END,
		 updated_at = ?
		 WHERE workspace_path = ? AND list_id = ? AND task_no = ? AND standalone = ?`,
		t.Title, t.Title, t.Category, t.Category, t.Stack, t.Stack, t.Version, t.Version,
		now, p, listID, taskNo, boolInt(kind == ArchiveTaskStandalone)); err != nil {
		return ArchiveTask{}, fmt.Errorf("更新 archive_tasks %s: %w", taskNo, err)
	}
	row := tx.QueryRowContext(ctx,
		`SELECT `+archiveTaskColumns+` FROM archive_tasks
		 WHERE workspace_path = ? AND list_id = ? AND task_no = ? AND standalone = ?`,
		p, listID, taskNo, boolInt(kind == ArchiveTaskStandalone))
	return scanArchiveTask(row)
}

// UpsertTask 按工作区与任务身份新增或更新档案任务。
func (r *archiveRepo) UpsertTask(ctx context.Context, t ArchiveTask) (ArchiveTask, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return ArchiveTask{}, fmt.Errorf("开启档案任务事务: %w", err)
	}
	defer tx.Rollback()
	task, err := upsertArchiveTaskTx(ctx, tx, t)
	if err != nil {
		return ArchiveTask{}, err
	}
	if err := tx.Commit(); err != nil {
		return ArchiveTask{}, fmt.Errorf("提交档案任务事务: %w", err)
	}
	return task, nil
}

func (r *archiveRepo) GetTask(ctx context.Context, taskID string) (ArchiveTask, error) {
	row := r.db.QueryRowContext(ctx,
		`SELECT `+archiveTaskColumns+` FROM archive_tasks WHERE task_id = ?`, taskID)
	t, err := scanArchiveTask(row)
	if errors.Is(err, sql.ErrNoRows) {
		return ArchiveTask{}, fmt.Errorf("%w: 档案任务 %s", ErrNotFound, taskID)
	}
	return t, err
}

// RecordRun 追加一次执行记录，run_id 已存在时原样返回既有记录。
func (r *archiveRepo) RecordRun(ctx context.Context, run ArchiveRun) (ArchiveRun, bool, error) {
	if strings.TrimSpace(run.RunID) == "" || strings.TrimSpace(run.TaskID) == "" {
		return ArchiveRun{}, false, fmt.Errorf("%w: 档案运行缺少运行标识或任务标识", ErrInvalidConfig)
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return ArchiveRun{}, false, fmt.Errorf("开启档案运行事务: %w", err)
	}
	defer tx.Rollback()
	created, err := insertArchiveRunTx(ctx, tx, run)
	if err != nil {
		return ArchiveRun{}, false, err
	}
	rec, err := getArchiveRunTx(ctx, tx, run.RunID)
	if err != nil {
		return ArchiveRun{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return ArchiveRun{}, false, fmt.Errorf("提交档案运行事务: %w", err)
	}
	return rec, created, nil
}

// insertArchiveRunTx 写入档案运行；同 run_id 已存在时不覆盖并返回 created=false。
func insertArchiveRunTx(ctx context.Context, ex sqlExecutor, run ArchiveRun) (bool, error) {
	now := time.Now().UnixMilli()
	recordedAt := run.RecordedAt
	if recordedAt == 0 {
		recordedAt = now
	}
	res, err := ex.ExecContext(ctx,
		`INSERT INTO archive_runs (`+archiveRunColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(run_id) DO NOTHING`,
		run.RunID, run.TaskID, run.RequestID, run.RequestFingerprint, run.Executor, run.Tier, run.Coord,
		run.ModelSource, run.ModelID, run.Reasoning, run.Status, run.ResultStatus, run.ExitCode,
		run.FilesChanged, run.ErrorMessage, run.StartedAt, run.FinishedAt, run.ElapsedSec,
		recordedAt, now)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE constraint failed") {
			return false, fmt.Errorf("%w: 档案运行 %s", ErrConflict, run.RunID)
		}
		return false, fmt.Errorf("写入 archive_runs %s: %w", run.RunID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("写入 archive_runs %s: %w", run.RunID, err)
	}
	return n > 0, nil
}

func getArchiveRunTx(ctx context.Context, q sqlRowQuerier, runID string) (ArchiveRun, error) {
	run, err := scanArchiveRun(q.QueryRowContext(ctx,
		`SELECT `+archiveRunColumns+` FROM archive_runs WHERE run_id = ?`, runID))
	if errors.Is(err, sql.ErrNoRows) {
		return ArchiveRun{}, fmt.Errorf("%w: 档案运行 %s", ErrNotFound, runID)
	}
	return run, err
}

// AppendInvocation 追加一条委派原文；同任务同运行已有委派时不覆盖并返回首条记录。
func (r *archiveRepo) AppendInvocation(ctx context.Context, inv ArchiveInvocation) (ArchiveInvocation, bool, error) {
	if strings.TrimSpace(inv.TaskID) == "" {
		return ArchiveInvocation{}, false, fmt.Errorf("%w: 档案委派缺少任务标识", ErrInvalidConfig)
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return ArchiveInvocation{}, false, fmt.Errorf("开启档案委派事务: %w", err)
	}
	defer tx.Rollback()
	created, err := insertInvocationTx(ctx, tx, inv)
	if err != nil {
		return ArchiveInvocation{}, false, err
	}
	rec, err := firstInvocationTx(ctx, tx, inv.TaskID, inv.RunID)
	if err != nil {
		return ArchiveInvocation{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return ArchiveInvocation{}, false, fmt.Errorf("提交档案委派事务: %w", err)
	}
	return rec, created, nil
}

// insertInvocationTx 写入委派原文；同任务同运行已有记录时返回 created=false。
func insertInvocationTx(ctx context.Context, ex sqlExecutor, inv ArchiveInvocation) (bool, error) {
	recordedAt := inv.RecordedAt
	if recordedAt == 0 {
		recordedAt = time.Now().UnixMilli()
	}
	res, err := ex.ExecContext(ctx,
		`INSERT INTO archive_invocations (task_id, run_id, request_id, source_path, prompt, tier, executor, coord, recorded_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT DO NOTHING`,
		inv.TaskID, inv.RunID, inv.RequestID, inv.SourcePath, inv.Prompt, inv.Tier,
		inv.Executor, inv.Coord, recordedAt)
	if err != nil {
		return false, fmt.Errorf("写入 archive_invocations %s: %w", inv.TaskID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("写入 archive_invocations %s: %w", inv.TaskID, err)
	}
	return n > 0, nil
}

// firstInvocationTx 返回该任务首次记录的委派；RunID 为空时取该任务最早的一条。
func firstInvocationTx(ctx context.Context, tx *sql.Tx, taskID, runID string) (ArchiveInvocation, error) {
	var row *sql.Row
	if runID == "" {
		row = tx.QueryRowContext(ctx,
			`SELECT `+archiveInvocationColumns+` FROM archive_invocations
			 WHERE task_id = ? AND run_id = '' ORDER BY id ASC LIMIT 1`, taskID)
	} else {
		row = tx.QueryRowContext(ctx,
			`SELECT `+archiveInvocationColumns+` FROM archive_invocations
			 WHERE task_id = ? AND run_id = ? ORDER BY id ASC LIMIT 1`, taskID, runID)
	}
	inv, err := scanArchiveInvocation(row)
	if errors.Is(err, sql.ErrNoRows) {
		return ArchiveInvocation{}, fmt.Errorf("%w: 档案委派 %s", ErrNotFound, taskID)
	}
	return inv, err
}

// SaveDecision 写入一个决策修订版本；同运行同修订已存在时原样返回既有记录。
func (r *archiveRepo) SaveDecision(ctx context.Context, d ArchiveDecision) (ArchiveDecision, bool, error) {
	if strings.TrimSpace(d.TaskID) == "" || strings.TrimSpace(d.RunID) == "" {
		return ArchiveDecision{}, false, fmt.Errorf("%w: 决策快照缺少任务或运行标识", ErrInvalidConfig)
	}
	if d.Revision < 0 {
		return ArchiveDecision{}, false, fmt.Errorf("%w: 决策修订版本不能为负", ErrInvalidConfig)
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return ArchiveDecision{}, false, fmt.Errorf("开启决策快照事务: %w", err)
	}
	defer tx.Rollback()
	created, err := insertDecisionTx(ctx, tx, d)
	if err != nil {
		return ArchiveDecision{}, false, err
	}
	rec, err := decisionByVersionTx(ctx, tx, d.RunID, d.Revision)
	if err != nil {
		return ArchiveDecision{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return ArchiveDecision{}, false, fmt.Errorf("提交决策快照事务: %w", err)
	}
	return rec, created, nil
}

// insertDecisionTx 写入决策快照；同运行同修订已存在时不覆盖。
func insertDecisionTx(ctx context.Context, ex sqlExecutor, d ArchiveDecision) (bool, error) {
	recordedAt := d.RecordedAt
	if recordedAt == 0 {
		recordedAt = time.Now().UnixMilli()
	}
	res, err := ex.ExecContext(ctx,
		`INSERT INTO archive_decisions (task_id, run_id, revision, policy_version, policy_json,
		 candidates_json, sample_json, chosen_json, cost_json, manual_override, reason, decided_at, recorded_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT DO NOTHING`,
		d.TaskID, d.RunID, d.Revision, d.PolicyVersion, archiveValueJSON([]byte(d.PolicyJSON), archiveEmptyJSON),
		archiveValueJSON([]byte(d.CandidatesJSON), archiveEmptyArray),
		archiveValueJSON([]byte(d.SampleJSON), archiveEmptyJSON),
		archiveValueJSON([]byte(d.ChosenJSON), archiveEnvelopeJSON),
		archiveValueJSON([]byte(d.CostJSON), archiveEnvelopeJSON),
		boolInt(d.ManualOverride), d.Reason, d.DecidedAt, recordedAt)
	if err != nil {
		return false, fmt.Errorf("写入 archive_decisions %s: %w", d.RunID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("写入 archive_decisions %s: %w", d.RunID, err)
	}
	return n > 0, nil
}

// decisionByVersionTx 返回该运行指定修订版本的决策快照。
func decisionByVersionTx(ctx context.Context, tx *sql.Tx, runID string, revision int) (ArchiveDecision, error) {
	row := tx.QueryRowContext(ctx,
		`SELECT `+archiveDecisionColumns+` FROM archive_decisions WHERE run_id = ? AND revision = ?`, runID, revision)
	d, err := scanArchiveDecision(row)
	if errors.Is(err, sql.ErrNoRows) {
		return ArchiveDecision{}, fmt.Errorf("%w: 决策快照 %s/%d", ErrNotFound, runID, revision)
	}
	return d, err
}

// archiveBackfillReason 是历史回填快照的原因标记：旧下发只留下执行坐标，没有当时的策略与候选输入，
// 检索时按此显式标记为不可复现，不按今天的策略回填成「当时的选择」。
const archiveBackfillReason = "历史回填：仅有执行坐标，缺少当时的策略与候选快照，不可复现"

// BackfillFromDispatches 按 run_id 幂等回填既有下发的档案关联。
// 工作区为空时回填全部工作区；已存在的运行、委派与快照不覆盖，只补齐缺失的关联，
// 没有待补的下发时直接返回零计数，避免每次打开都全量重写。
func (r *archiveRepo) BackfillFromDispatches(ctx context.Context, workspacePath string) (ArchiveBackfillResult, error) {
	var out ArchiveBackfillResult
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return out, fmt.Errorf("开启档案回填事务: %w", err)
	}
	defer tx.Rollback()
	ws := strings.TrimSpace(workspacePath)
	if ws != "" {
		p, err := NormalizePath(ws)
		if err != nil {
			return out, err
		}
		ws = p
	}
	pending, err := archiveBackfillPendingTx(ctx, tx, ws)
	if err != nil {
		return out, err
	}
	if !pending {
		return out, nil
	}
	query := `SELECT ` + dispatchColumnsExtended + ` FROM dispatches`
	var args []any
	if ws != "" {
		query += ` WHERE workspace_path = ?`
		args = append(args, ws)
	}
	query += ` ORDER BY started_at ASC, run_id ASC`
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return out, fmt.Errorf("查询 dispatches 回填档案: %w", err)
	}
	var dispatches []Dispatch
	for rows.Next() {
		d, scanErr := scanDispatch(rows)
		if scanErr != nil {
			rows.Close()
			return out, scanErr
		}
		dispatches = append(dispatches, d)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return out, err
	}
	rows.Close()

	for _, d := range dispatches {
		existing, getErr := scanArchiveRunSQL(ctx, tx, d.RunID)
		if getErr != nil && !errors.Is(getErr, ErrNotFound) {
			return out, getErr
		}
		// 已有归属的运行沿用原任务，不按清单编号重新归组，也不改写既有运行字段。
		taskID := ""
		if getErr == nil && existing.TaskID != "" {
			out.Skipped++
			taskID = existing.TaskID
		}
		if taskID == "" {
			task, taskErr := resolveDispatchArchiveTaskTx(ctx, tx, d)
			if taskErr != nil {
				return out, taskErr
			}
			taskID = task.TaskID
			if getErr == nil {
				// 历史遗留的未关联运行补上归属，其余字段保持原值。
				if _, linkErr := tx.ExecContext(ctx,
					`UPDATE archive_runs SET task_id = ?, updated_at = ? WHERE run_id = ? AND task_id = ''`,
					taskID, time.Now().UnixMilli(), d.RunID); linkErr != nil {
					return out, fmt.Errorf("补关联 archive_runs %s: %w", d.RunID, linkErr)
				}
			} else {
				created, insErr := insertArchiveRunTx(ctx, tx, d.ArchiveRun(taskID))
				if insErr != nil {
					return out, insErr
				}
				if created {
					out.Runs++
				}
			}
		}
		// 委派原文与选型快照按唯一键去重，只补缺失项，已有记录（含真实修订）保持原样。
		if inv, ok := d.ArchiveInvocation(taskID); ok {
			invCreated, invErr := insertInvocationTx(ctx, tx, inv)
			if invErr != nil {
				return out, invErr
			}
			if invCreated {
				out.Invocations++
			}
		}
		if d.Coord != "" || d.ModelID != "" {
			decCreated, decErr := insertDecisionTx(ctx, tx, ArchiveDecision{
				TaskID: taskID, RunID: d.RunID, Revision: 0,
				// 策略版本与候选快照留空，只搬运执行坐标，原因显式标记为不可复现。
				ChosenJSON: archiveJSONObject(map[string]string{
					"coord": d.Coord, "executor": d.Executor, "tier": d.Tier,
					"modelSource": d.ModelSource, "modelId": d.ModelID, "reasoning": d.Reasoning,
				}),
				Reason:    archiveBackfillReason,
				DecidedAt: d.StartedAt,
			})
			if decErr != nil {
				return out, decErr
			}
			if decCreated {
				out.Decided++
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return out, fmt.Errorf("提交档案回填事务: %w", err)
	}
	return out, nil
}

// archiveBackfillPendingTx 判断该范围内是否还有待补齐的下发：档案缺少该运行、运行尚未关联任务，
// 或提示词、执行坐标尚未落成委派与快照。没有待补项时调用方直接返回，避免每次打开全量重写。
func archiveBackfillPendingTx(ctx context.Context, tx *sql.Tx, workspacePath string) (bool, error) {
	query := `SELECT EXISTS (
		SELECT 1 FROM dispatches d
		LEFT JOIN archive_runs ar ON ar.run_id = d.run_id
		WHERE (? = '' OR d.workspace_path = ?) AND (
			ar.run_id IS NULL OR ar.task_id = ''
			OR (TRIM(d.prompt) <> '' AND NOT EXISTS (
				SELECT 1 FROM archive_invocations i WHERE i.run_id = d.run_id))
			OR ((d.coord <> '' OR d.model_id <> '') AND NOT EXISTS (
				SELECT 1 FROM archive_decisions c WHERE c.run_id = d.run_id AND c.revision = 0))))`
	var pending bool
	if err := tx.QueryRowContext(ctx, query, workspacePath, workspacePath).Scan(&pending); err != nil {
		return false, fmt.Errorf("检查待回填的下发: %w", err)
	}
	return pending, nil
}

// scanArchiveRunSQL 按 run_id 读取单条档案运行，不存在时返回包装 ErrNotFound 的错误。
func scanArchiveRunSQL(ctx context.Context, tx *sql.Tx, runID string) (ArchiveRun, error) {
	return getArchiveRunTx(ctx, tx, runID)
}

// resolveDispatchArchiveTaskTx 找到下发归属的档案任务，没有对应档案时按任务身份建档。
// 清单与任务编号齐全的按清单任务归组，缺任一编号的按工作区独立成档，不按标题与其他编号合并。
func resolveDispatchArchiveTaskTx(ctx context.Context, tx *sql.Tx, d Dispatch) (ArchiveTask, error) {
	listID := strings.TrimSpace(d.ListID)
	taskNo := strings.TrimSpace(d.SliceID)
	if listID != "" && taskNo != "" {
		return upsertArchiveTaskTx(ctx, tx, ArchiveTask{
			WorkspacePath: d.WorkspacePath, ListID: listID, TaskNo: taskNo,
			Title: d.Title, Kind: ArchiveTaskList, CreatedAt: d.StartedAt,
		})
	}
	// 缺清单编号或任务编号时不按标题与其他编号合并，改为按工作区独立成档；
	// 独立档的归档键取任务编号、受理请求键或 run_id，均为稳定标识，与正文和标题无关。
	return upsertArchiveTaskTx(ctx, tx, ArchiveTask{
		WorkspacePath: d.WorkspacePath, TaskNo: d.ArchiveStandaloneKey(), Title: d.Title,
		Kind: ArchiveTaskStandalone, CreatedAt: d.StartedAt,
	})
}

// ListTasks 按过滤条件分页返回任务，次序固定为 created_at 倒序、task_id 倒序。
func (r *archiveRepo) ListTasks(ctx context.Context, f ArchiveFilter) ([]ArchiveTask, int, error) {
	where := []string{"1 = 1"}
	var args []any
	if strings.TrimSpace(f.WorkspacePath) != "" {
		p, err := NormalizePath(f.WorkspacePath)
		if err != nil {
			return nil, 0, err
		}
		where = append(where, "workspace_path = ?")
		args = append(args, p)
	}
	if f.Category != "" {
		where = append(where, "category = ?")
		args = append(args, f.Category)
	}
	if f.Stack != "" {
		where = append(where, "stack = ?")
		args = append(args, f.Stack)
	}
	if f.Version != "" {
		where = append(where, "version = ?")
		args = append(args, f.Version)
	}
	if f.ListOnly {
		where = append(where, "standalone = 0")
	}
	if f.ListID != "" {
		if f.ListID == ArchiveTaskStandalone {
			where = append(where, "standalone = 1")
		} else {
			where = append(where, "list_id = ?")
			args = append(args, f.ListID)
		}
	}
	if f.CreatedAfter > 0 {
		where = append(where, "created_at >= ?")
		args = append(args, f.CreatedAfter)
	}
	if f.CreatedBefore > 0 {
		where = append(where, "created_at <= ?")
		args = append(args, f.CreatedBefore)
	}
	clause := strings.Join(where, " AND ")
	var total int
	if err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM archive_tasks WHERE `+clause, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("统计 archive_tasks: %w", err)
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	pageArgs := append(append([]any{}, args...), limit, f.Offset)
	rows, err := r.db.QueryContext(ctx,
		`WITH page AS (SELECT `+archiveTaskColumns+` FROM archive_tasks WHERE `+clause+`
 ORDER BY created_at DESC, list_id, task_no, task_id LIMIT ? OFFSET ?)
 SELECT page.*,coalesce(last.status,''),coalesce(last.tier,'') FROM page
 LEFT JOIN archive_runs last ON last.run_id=(
 SELECT r.run_id FROM archive_runs r WHERE r.task_id=page.task_id
 OR r.run_id IN (SELECT run_id FROM archive_list_links WHERE task_id=page.task_id)
 ORDER BY r.started_at DESC,r.run_id DESC LIMIT 1)
 ORDER BY page.created_at DESC,page.list_id,page.task_no,page.task_id`, pageArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("查询 archive_tasks: %w", err)
	}
	defer rows.Close()
	var list []ArchiveTask
	for rows.Next() {
		t, scanErr := readArchiveTask(rows, true)
		if scanErr != nil {
			return nil, 0, scanErr
		}
		list = append(list, t)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	return list, total, nil
}

func (r *archiveRepo) ListRuns(ctx context.Context, taskID string) ([]ArchiveRun, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+archiveRunColumns+` FROM archive_runs WHERE task_id = ? OR run_id IN (SELECT run_id FROM archive_list_links WHERE task_id=?)
		 ORDER BY started_at ASC, run_id ASC`, taskID, taskID)
	if err != nil {
		return nil, fmt.Errorf("查询 archive_runs %s: %w", taskID, err)
	}
	defer rows.Close()
	var list []ArchiveRun
	for rows.Next() {
		run, scanErr := scanArchiveRun(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		list = append(list, run)
	}
	return list, rows.Err()
}

func (r *archiveRepo) ListInvocations(ctx context.Context, runID string) ([]ArchiveInvocation, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+archiveInvocationColumns+` FROM archive_invocations WHERE run_id = ?
		 ORDER BY id ASC`, runID)
	if err != nil {
		return nil, fmt.Errorf("查询 archive_invocations %s: %w", runID, err)
	}
	defer rows.Close()
	var list []ArchiveInvocation
	for rows.Next() {
		inv, scanErr := scanArchiveInvocation(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		list = append(list, inv)
	}
	return list, rows.Err()
}

func (r *archiveRepo) ListDecisions(ctx context.Context, runID string) ([]ArchiveDecision, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+archiveDecisionColumns+` FROM archive_decisions WHERE run_id = ?
		 ORDER BY revision ASC, id ASC`, runID)
	if err != nil {
		return nil, fmt.Errorf("查询 archive_decisions %s: %w", runID, err)
	}
	defer rows.Close()
	var list []ArchiveDecision
	for rows.Next() {
		d, scanErr := scanArchiveDecision(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		list = append(list, d)
	}
	return list, rows.Err()
}

// ListTasksByRun 按运行标识返回所属任务，供跨项目按 run_id 反查。
func (r *archiveRepo) ListTasksByRun(ctx context.Context, runID string) ([]ArchiveTask, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+archiveTaskColumns+` FROM archive_tasks
		 WHERE task_id = (SELECT task_id FROM archive_runs WHERE run_id = ?)
		 LIMIT 1`, runID)
	if err != nil {
		return nil, fmt.Errorf("按运行查询 archive_tasks %s: %w", runID, err)
	}
	defer rows.Close()
	var list []ArchiveTask
	for rows.Next() {
		t, scanErr := scanArchiveTask(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		list = append(list, t)
	}
	return list, rows.Err()
}

func scanArchiveTask(s rowScanner) (ArchiveTask, error) { return readArchiveTask(s, false) }

func readArchiveTask(s rowScanner, withLatest bool) (ArchiveTask, error) {
	var (
		out        ArchiveTask
		standalone int
	)
	fields := []any{&out.TaskID, &out.WorkspacePath, &out.ListID, &out.TaskNo, &out.Title,
		&standalone, &out.Category, &out.Stack, &out.Version, &out.CreatedAt, &out.UpdatedAt, &out.ListedModel, &out.ListedStatus, &out.ListPath}
	if withLatest {
		fields = append(fields, &out.LatestStatus, &out.LatestTier)
	}
	if err := s.Scan(fields...); err != nil {
		return ArchiveTask{}, fmt.Errorf("读取 archive_tasks 行: %w", err)
	}
	if standalone != 0 {
		out.Kind = ArchiveTaskStandalone
	} else {
		out.Kind = ArchiveTaskList
	}
	return out, nil
}

func scanArchiveRun(s rowScanner) (ArchiveRun, error) {
	var out ArchiveRun
	if err := s.Scan(&out.RunID, &out.TaskID, &out.RequestID, &out.RequestFingerprint, &out.Executor,
		&out.Tier, &out.Coord, &out.ModelSource, &out.ModelID, &out.Reasoning, &out.Status,
		&out.ResultStatus, &out.ExitCode, &out.FilesChanged, &out.ErrorMessage, &out.StartedAt,
		&out.FinishedAt, &out.ElapsedSec, &out.RecordedAt, &out.UpdatedAt); err != nil {
		return ArchiveRun{}, fmt.Errorf("读取 archive_runs 行: %w", err)
	}
	return out, nil
}

func scanArchiveInvocation(s rowScanner) (ArchiveInvocation, error) {
	var out ArchiveInvocation
	if err := s.Scan(&out.ID, &out.TaskID, &out.RunID, &out.RequestID, &out.SourcePath, &out.Prompt,
		&out.Tier, &out.Executor, &out.Coord, &out.RecordedAt); err != nil {
		return ArchiveInvocation{}, fmt.Errorf("读取 archive_invocations 行: %w", err)
	}
	return out, nil
}

func scanArchiveDecision(s rowScanner) (ArchiveDecision, error) {
	var (
		out    ArchiveDecision
		manual int
	)
	if err := s.Scan(&out.ID, &out.TaskID, &out.RunID, &out.Revision, &out.PolicyVersion,
		&out.PolicyJSON, &out.CandidatesJSON, &out.SampleJSON, &out.ChosenJSON, &out.CostJSON,
		&manual, &out.Reason, &out.DecidedAt, &out.RecordedAt); err != nil {
		return ArchiveDecision{}, fmt.Errorf("读取 archive_decisions 行: %w", err)
	}
	out.ManualOverride = manual != 0
	return out, nil
}

// ImportTaskList 每份清单独立提交，避免批量扫描占用写锁。实际下发的字段优先于清单。
func (db *DB) ImportTaskList(ctx context.Context, tasks []ArchiveTask) (int64, error) {
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var count int64
	for _, t := range tasks {
		res, err := tx.ExecContext(ctx, `INSERT INTO archive_tasks
 (task_id,workspace_path,list_id,task_no,title,category,stack,created_at,updated_at,listed_model,listed_status,list_path)
 VALUES(?,?,?,?,?,?,?,?,?,?,?,?)
 ON CONFLICT(workspace_path,list_id,task_no) WHERE standalone=0 DO UPDATE SET
 listed_model=excluded.listed_model,listed_status=excluded.listed_status,list_path=excluded.list_path,
 (title,category,stack)=(SELECT
 CASE WHEN live AND title<>'' THEN title ELSE excluded.title END,
 CASE WHEN live AND category<>'' THEN category ELSE excluded.category END,
 CASE WHEN live AND stack<>'' THEN stack ELSE excluded.stack END
 FROM (SELECT EXISTS(SELECT 1 FROM archive_runs r WHERE r.task_id=archive_tasks.task_id) AS live))
 WHERE (listed_model,listed_status,list_path)<>(excluded.listed_model,excluded.listed_status,excluded.list_path)
 OR (title,category,stack)<>(excluded.title,excluded.category,excluded.stack)
 AND NOT EXISTS(SELECT 1 FROM archive_runs r WHERE r.task_id=archive_tasks.task_id)
 OR category='' AND excluded.category<>'' OR stack='' AND excluded.stack<>'' OR title='' AND excluded.title<>'' `,
			archiveTaskID(t.WorkspacePath, t.ListID, t.TaskNo, ArchiveTaskList), t.WorkspacePath, t.ListID, t.TaskNo, t.Title, t.Category, t.Stack, t.CreatedAt, t.CreatedAt, t.ListedModel, t.ListedStatus, t.ListPath)
		if err != nil {
			return 0, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, err
		}
		count += n
		// 仅关联同一工作区内的独立下发，普通清单任务直接按归档键读取。

		var id string
		if err := tx.QueryRowContext(ctx, "SELECT task_id FROM archive_tasks WHERE workspace_path=? AND list_id=? AND task_no=? AND standalone=0", t.WorkspacePath, t.ListID, t.TaskNo).Scan(&id); err != nil {
			return 0, err
		}
		raw, err := json.Marshal(t.ListedRunIDs)
		if err != nil {
			return 0, err
		}
		// 清单修订后只移除失效的展示关联，原运行及评价不变。
		if _, err := tx.ExecContext(ctx, `DELETE FROM archive_list_links WHERE task_id=? AND NOT EXISTS(SELECT 1 FROM json_each(?) WHERE value=run_id)`, id, string(raw)); err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO archive_list_links(task_id,run_id)
 SELECT ?,r.run_id FROM archive_runs r JOIN archive_tasks a ON r.task_id=a.task_id
 WHERE r.run_id IN (SELECT value FROM json_each(?)) AND a.workspace_path=? AND a.standalone=1`, id, string(raw), t.WorkspacePath); err != nil {
			return 0, err
		}
	}
	return count, tx.Commit()
}
