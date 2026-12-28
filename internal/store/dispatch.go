package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// 下发运行状态取值，与表 dispatches.status 的约束一致。
const (
	DispatchStatusRunning   = "running"
	DispatchStatusQueued    = "queued"
	DispatchStatusDone      = "done"
	DispatchStatusFailed    = "failed"
	DispatchStatusTimeout   = "timeout"
	DispatchStatusCancelled = "cancelled"
)

// 下发来源取值，标识任务由哪条入口受理；旧行缺省为空串。
const (
	DispatchOriginRPC       = "rpc"
	DispatchOriginTool      = "tool"
	DispatchOriginCLI       = "cli"
	DispatchOriginRecovered = "recovered"
)

// 活动运行状态集合，排队与运行中同属「已受理未终结」，用于 WIP 计数与恢复标记。
// SQL 中的 status IN (?, ?) 占位符顺序须与 dispatchActiveArgs 一致。
const dispatchActiveWhere = `status IN ('queued', 'running')`

// dispatchActiveArgs 返回 dispatchActiveWhere 占位符对应的状态参数。
func dispatchActiveArgs() []any {
	return []any{DispatchStatusQueued, DispatchStatusRunning}
}

// Dispatch 是 state.db.dispatches 的一条下发运行记录。
// 一次下发生成一行，TaskKey 为「项目名/清单编号/切片编号」；普通任务无清单时按任务标识生成。
type Dispatch struct {
	RunID   string
	TaskKey string
	// WorkspacePath 是归一化后的工作目录路径。
	WorkspacePath string
	ListID        string
	SliceID       string
	Title         string
	// Tier 是执行该切片的档位简称。
	Tier       string
	SessionID  string
	LogPath    string
	ResultPath string
	// Status 取 DispatchStatus* 之一。
	Status string
	// ExitCode 是执行器退出码，尚未结束时为 -1。
	ExitCode int
	// FilesChanged 是结果 JSON 中 files_changed 的条目数。
	FilesChanged int
	// ResultStatus 取 DispatchResult* 之一，未产出结果时为空串。
	ResultStatus string
	ErrorMessage string
	// StartedAt 与 FinishedAt 是 Unix 毫秒；FinishedAt 为 0 表示尚未结束。
	StartedAt  int64
	FinishedAt int64
	// ElapsedSec 是执行耗时秒数，保留小数。
	ElapsedSec float64
	// RequestID 是调用方提供的幂等键；未提供时为空串，该键拒绝重复。
	RequestID string
	// RequestFingerprint 是受理参数归一化后的摘要，用于同键异参判定。
	RequestFingerprint string
	// Origin 取 DispatchOrigin* 之一，标识受理入口。
	Origin string
	// Executor 是实际选择的执行器名。
	Executor string
	// Metadata 是可选业务元数据 JSON，旧行与未提供时为 "{}"。
	Metadata string
	// Seq 是受理顺序号，排队按它先到先服务；旧行为 0。
	Seq int64
	// Prompt 是受理时的提示词正文，供排队项在提升为运行时恢复执行参数。
	Prompt string
	// Coord 是受理时的执行坐标原文。
	Coord string
	// TimeoutSec 是受理时的空闲超时秒数；0 表示沿用默认值。
	TimeoutSec int
	// ResultMode 是结果模式：text、dev-pro 或 json_schema；旧行为空串。
	ResultMode string
	// ResultSchema 是 json_schema 模式下的自定义 JSON Schema 原文。
	ResultSchema string
	// ModelSource、ModelID 与 Reasoning 是受理时绑定的模型坐标；档位模式为空。
	ModelSource string
	ModelID     string
	Reasoning   string
}

// DispatchFinish 是结束一次下发时回写的字段集合。
type DispatchFinish struct {
	// Status 取 DispatchStatus* 之一。
	Status       string
	ExitCode     int
	FilesChanged int
	// ResultStatus 取 DispatchResult* 之一，无结果时留空串。
	ResultStatus string
	ErrorMessage string
	// FinishedAt 为零时取当前时间；ElapsedSec 为零时按起止时间计算。
	FinishedAt int64
	ElapsedSec float64
}

// DispatchQueue 是排队与后续推进所需的字段集合。
type DispatchQueue struct {
	// RequestID 是幂等键，空串表示不按请求键拒绝重复。
	RequestID string
	// RequestFingerprint 是受理参数摘要，仅 RequestID 非空时参与冲突判定。
	RequestFingerprint string
	// Origin 标识受理入口，取 DispatchOrigin* 之一。
	Origin string
	// Status 是初始状态：有队列上限时为 queued，否则为 running。
	Status string
}

// DispatchRepo 管理 state.db.dispatches；所有 workspacePath 入参内部都会归一化。
// 记录不存在时统一返回 ErrNotFound。
type DispatchRepo interface {
	// Create 写入一条下发记录；旧调用方不带幂等键，冲突返回包装 ErrConflict 的错误。
	Create(ctx context.Context, d Dispatch) (Dispatch, error)
	// CreateTask 写入一条带排队、幂等键与来源信息的下发记录。
	// 同工作区内 requestId 非空且已存在时：指纹一致返回已有记录且 created=false；
	// 指纹不一致返回包装 ErrConflict 的错误；两者都覆盖本次尝试的请求键。
	CreateTask(ctx context.Context, d Dispatch) (Dispatch, bool, error)
	Get(ctx context.Context, runID string) (Dispatch, error)
	// ListByWorkspace 按 StartedAt 倒序返回该工作目录下的下发记录，单次上限 500 条。
	ListByWorkspace(ctx context.Context, workspacePath string) ([]Dispatch, error)
	// LatestByTaskKey 返回该任务身份最近一次下发，用于切片清单叠加运行记录。
	LatestByTaskKey(ctx context.Context, taskKey string) (Dispatch, error)
	// LatestByTaskKeyInWorkspace 返回该工作目录下该任务身份的最近一次下发，避免不同项目同名任务串台。
	LatestByTaskKeyInWorkspace(ctx context.Context, workspacePath, taskKey string) (Dispatch, error)
	// CountRunningByWorkspace 统计该目录下仍在活动的下发数，供状态栏 WIP 展示。
	CountRunningByWorkspace(ctx context.Context, workspacePath string) (int, error)
	// Finish 回写结束状态与结果摘要；记录已结束时覆盖为最新值。
	Finish(ctx context.Context, runID string, f DispatchFinish) (Dispatch, error)
	// FinishIfActive 仅在记录仍为排队或运行中时写回终态：条件更新命中返回更新后记录与 true，
	// 否则原样返回现有记录与 false，保证终态只写一次。
	FinishIfActive(ctx context.Context, runID string, f DispatchFinish) (Dispatch, bool, error)
	// MarkActive 切回运行中（排队项启动时使用），仅条件更新命中时生效。
	MarkActive(ctx context.Context, runID, sessionID, logPath, executor, metadata string) (Dispatch, bool, error)
	// SetSessionID 在运行记录已预留后补写实际执行会话标识。
	SetSessionID(ctx context.Context, runID, sessionID string) error
	// NextQueued 返回该目录下按受理顺序最早的一条排队记录。
	NextQueued(ctx context.Context, workspacePath string) (Dispatch, error)
	// CountRunningExcluding 统计该目录下除指定 runId 外的运行中记录数，供队列上限判定。
	// 排队项不计入，否则队列会因自身占位而永远无法推进。
	CountRunningExcluding(ctx context.Context, workspacePath, excludeRunID string) (int, error)
	// ListRunningAll 返回全部工作目录下仍在活动的记录，供重启恢复使用。
	ListRunningAll(ctx context.Context) ([]Dispatch, error)
	// GetByRequestID 按工作区与请求键读取已有回执，供幂等判定与冲突核对使用。
	GetByRequestID(ctx context.Context, workspacePath, requestID string) (Dispatch, error)
	// ListByWorkspaceFiltered 按状态与请求键过滤后分页返回该工作目录下的任务，并返回过滤后的总数。
	ListByWorkspaceFiltered(ctx context.Context, workspacePath, status, requestID string, offset, limit int) ([]Dispatch, int, error)
}

// NewDispatchRepo 基于已迁移的 DB 创建仓库。
func NewDispatchRepo(db *DB) DispatchRepo {
	return &dispatchRepo{db: db.sql}
}

type dispatchRepo struct {
	db *sql.DB
}

const dispatchColumns = `run_id, task_key, workspace_path, list_id, slice_id, title, tier, session_id,
	log_path, result_path, status, exit_code, files_changed, result_status, error_message,
	started_at, finished_at, elapsed_sec`

// dispatchColumnsExtended 是带 S01 任务受理字段的列清单；全部 SELECT 与 Row 扫描都必须按此列序。
const dispatchColumnsExtended = dispatchColumns + `,
	request_id, request_fingerprint, origin, executor, metadata, seq, prompt, coord, timeout_sec,
	result_mode, result_schema, model_source, model_id, reasoning`

// dispatchDefaultMetadata 是未提供业务元数据时落库的 JSON 文本。
const dispatchDefaultMetadata = "{}"

func (r *dispatchRepo) Create(ctx context.Context, d Dispatch) (Dispatch, error) {
	rec, _, err := r.CreateTask(ctx, d)
	return rec, err
}

func (r *dispatchRepo) CreateTask(ctx context.Context, d Dispatch) (Dispatch, bool, error) {
	p, err := NormalizePath(d.WorkspacePath)
	if err != nil {
		return Dispatch{}, false, err
	}
	if d.StartedAt == 0 {
		d.StartedAt = time.Now().UnixMilli()
	}
	// 未进入终态的记录尚无退出码，统一落 -1，避免调用方漏填零值时被误读为正常退出。
	if (d.Status == DispatchStatusRunning || d.Status == DispatchStatusQueued) && d.ExitCode == 0 {
		d.ExitCode = -1
	}
	if d.Metadata == "" {
		d.Metadata = dispatchDefaultMetadata
	}
	d.WorkspacePath = p

	tx, txErr := r.db.BeginTx(ctx, nil)
	if txErr != nil {
		return Dispatch{}, false, fmt.Errorf("开启 dispatch 事务: %w", txErr)
	}
	defer tx.Rollback()

	// 请求键回执查询与写入放在同一事务内，避免进程内并发受理同键请求时取下同一个序号。
	if d.RequestID != "" {
		var existing, fp string
		scanErr := tx.QueryRowContext(ctx,
			`SELECT run_id, request_fingerprint FROM dispatches WHERE workspace_path = ? AND request_id = ?`,
			p, d.RequestID).Scan(&existing, &fp)
		switch {
		case scanErr == nil:
			if fp != d.RequestFingerprint {
				return Dispatch{}, false, fmt.Errorf("%w: 请求键 %s 已用于不同参数的下发", ErrConflict, d.RequestID)
			}
			prev, getErr := scanDispatch(tx.QueryRowContext(ctx,
				`SELECT `+dispatchColumnsExtended+` FROM dispatches WHERE run_id = ?`, existing))
			if getErr != nil {
				return Dispatch{}, false, fmt.Errorf("读取已有 dispatch: %w", getErr)
			}
			return prev, false, nil
		case !errors.Is(scanErr, sql.ErrNoRows):
			return Dispatch{}, false, fmt.Errorf("查询 dispatch 请求键: %w", scanErr)
		}
	}

	seq, seqErr := nextDispatchSeq(ctx, tx, p)
	if seqErr != nil {
		return Dispatch{}, false, seqErr
	}
	d.Seq = seq
	if insertErr := insertDispatchRow(ctx, tx, d); insertErr != nil {
		return Dispatch{}, false, insertErr
	}
	if commitErr := tx.Commit(); commitErr != nil {
		return Dispatch{}, false, fmt.Errorf("提交 dispatch 事务: %w", commitErr)
	}
	return d, true, nil
}

// nextDispatchSeq 返回该工作目录当前最大序号加一，使受理顺序单调递增。
func nextDispatchSeq(ctx context.Context, tx *sql.Tx, workspacePath string) (int64, error) {
	var maxSeq int64
	if err := tx.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(seq), 0) FROM dispatches WHERE workspace_path = ?`, workspacePath).Scan(&maxSeq); err != nil {
		return 0, fmt.Errorf("读取 dispatch 序号: %w", err)
	}
	return maxSeq + 1, nil
}

// sqlExecutor 抽象 *sql.DB 与 *sql.Tx 共用的写入接口。
type sqlExecutor interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// sqlRowQuerier 抽象 *sql.DB 与 *sql.Tx 共用的单行查询接口。
type sqlRowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// ArchiveRun 把一条下发记录投影为档案运行，挂到指定档案任务下。
// 只搬运已落库的字段，缺失的结果状态与退出码保持原值，不按成功推定。
func (d Dispatch) ArchiveRun(taskID string) ArchiveRun {
	return ArchiveRun{
		RunID: d.RunID, TaskID: taskID, RequestID: d.RequestID, RequestFingerprint: d.RequestFingerprint,
		Executor: d.Executor, Tier: d.Tier, Coord: d.Coord, ModelSource: d.ModelSource,
		ModelID: d.ModelID, Reasoning: d.Reasoning, Status: d.Status, ResultStatus: d.ResultStatus,
		ExitCode: d.ExitCode, FilesChanged: d.FilesChanged, ErrorMessage: d.ErrorMessage,
		StartedAt: d.StartedAt, FinishedAt: d.FinishedAt, ElapsedSec: d.ElapsedSec,
	}
}

// ArchiveInvocation 把下发记录投影为委派原文；没有提示词正文时 ok 为 false，表示无可归档的委派。
// 提示词是受理时快照，委派详情文档归档后仍可从这里读到原文。
func (d Dispatch) ArchiveInvocation(taskID string) (ArchiveInvocation, bool) {
	if strings.TrimSpace(d.Prompt) == "" {
		return ArchiveInvocation{}, false
	}
	return ArchiveInvocation{
		TaskID: taskID, RunID: d.RunID, RequestID: d.RequestID,
		Prompt: d.Prompt, Tier: d.Tier, Executor: d.Executor, Coord: d.Coord,
	}, true
}

// ArchiveStandaloneKey 返回独立任务的稳定归档键：优先任务编号，没有编号时用 run_id 各自成档，
// 与受理侧独立任务的归档键保持同一约定；不以标题或提示词摘要归并，避免同名任务被错误合并。
func (d Dispatch) ArchiveStandaloneKey() string {
	if no := strings.TrimSpace(d.SliceID); no != "" {
		return no
	}
	return "run-" + d.RunID
}

// insertDispatchRow 把一条任务记录写入 dispatches 表。
func insertDispatchRow(ctx context.Context, ex sqlExecutor, d Dispatch) error {
	_, err := ex.ExecContext(ctx,
		`INSERT INTO dispatches (`+dispatchColumnsExtended+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		d.RunID, d.TaskKey, d.WorkspacePath, d.ListID, d.SliceID, d.Title, d.Tier, d.SessionID,
		d.LogPath, d.ResultPath, d.Status, d.ExitCode, d.FilesChanged, d.ResultStatus,
		d.ErrorMessage, d.StartedAt, d.FinishedAt, d.ElapsedSec,
		d.RequestID, d.RequestFingerprint, d.Origin, d.Executor, d.Metadata, d.Seq,
		d.Prompt, d.Coord, d.TimeoutSec,
		d.ResultMode, d.ResultSchema, d.ModelSource, d.ModelID, d.Reasoning)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE constraint failed") {
			return fmt.Errorf("%w: 写入 dispatch: %v", ErrConflict, err)
		}
		return fmt.Errorf("写入 dispatch: %w", err)
	}
	return nil
}

func (r *dispatchRepo) Get(ctx context.Context, runID string) (Dispatch, error) {
	row := r.db.QueryRowContext(ctx, `SELECT `+dispatchColumnsExtended+` FROM dispatches WHERE run_id = ?`, runID)
	d, err := scanDispatch(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Dispatch{}, fmt.Errorf("%w: 下发记录 %s", ErrNotFound, runID)
	}
	return d, err
}

func (r *dispatchRepo) ListByWorkspace(ctx context.Context, workspacePath string) ([]Dispatch, error) {
	return r.queryByWorkspace(ctx,
		`SELECT `+dispatchColumnsExtended+` FROM dispatches WHERE workspace_path = ?
		 ORDER BY started_at DESC, run_id DESC LIMIT 500`, workspacePath)
}

func (r *dispatchRepo) LatestByTaskKey(ctx context.Context, taskKey string) (Dispatch, error) {
	row := r.db.QueryRowContext(ctx,
		`SELECT `+dispatchColumnsExtended+` FROM dispatches WHERE task_key = ?
		 ORDER BY started_at DESC, run_id DESC LIMIT 1`, taskKey)
	d, err := scanDispatch(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Dispatch{}, fmt.Errorf("%w: 任务 %s", ErrNotFound, taskKey)
	}
	return d, err
}

func (r *dispatchRepo) LatestByTaskKeyInWorkspace(ctx context.Context, workspacePath, taskKey string) (Dispatch, error) {
	p, err := NormalizePath(workspacePath)
	if err != nil {
		return Dispatch{}, err
	}
	row := r.db.QueryRowContext(ctx,
		`SELECT `+dispatchColumnsExtended+` FROM dispatches WHERE workspace_path = ? AND task_key = ?
		 ORDER BY started_at DESC, run_id DESC LIMIT 1`, p, taskKey)
	d, err := scanDispatch(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Dispatch{}, fmt.Errorf("%w: 任务 %s", ErrNotFound, taskKey)
	}
	return d, err
}

func (r *dispatchRepo) CountRunningByWorkspace(ctx context.Context, workspacePath string) (int, error) {
	p, err := NormalizePath(workspacePath)
	if err != nil {
		return 0, err
	}
	var n int
	err = r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM dispatches WHERE workspace_path = ? AND `+dispatchActiveWhere, p).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("统计活动 dispatch: %w", err)
	}
	return n, nil
}

func (r *dispatchRepo) Finish(ctx context.Context, runID string, f DispatchFinish) (Dispatch, error) {
	cur, err := r.Get(ctx, runID)
	if err != nil {
		return Dispatch{}, err
	}
	finishedAt := f.FinishedAt
	if finishedAt == 0 {
		finishedAt = time.Now().UnixMilli()
	}
	elapsed := f.ElapsedSec
	if elapsed == 0 && finishedAt > cur.StartedAt {
		elapsed = float64(finishedAt-cur.StartedAt) / 1000
	}
	res, err := r.db.ExecContext(ctx,
		`UPDATE dispatches SET status = ?, exit_code = ?, files_changed = ?, result_status = ?,
		 error_message = ?, finished_at = ?, elapsed_sec = ? WHERE run_id = ?`,
		f.Status, f.ExitCode, f.FilesChanged, f.ResultStatus, f.ErrorMessage,
		finishedAt, elapsed, runID)
	if err != nil {
		return Dispatch{}, fmt.Errorf("更新 dispatch %s: %w", runID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return Dispatch{}, fmt.Errorf("更新 dispatch %s: %w", runID, err)
	}
	if n == 0 {
		return Dispatch{}, fmt.Errorf("%w: 下发记录 %s", ErrNotFound, runID)
	}
	return r.Get(ctx, runID)
}

// finishIfActive 以状态为条件更新记录：仅 activity 中的旧状态允许写入，命中返回 true。
// 条件更新保证终态只写一次，避免多个收尾路径互相覆盖。
func (r *dispatchRepo) finishIfActive(ctx context.Context, runID string, f DispatchFinish, statuses ...string) (Dispatch, bool, error) {
	cur, err := r.Get(ctx, runID)
	if err != nil {
		return Dispatch{}, false, err
	}
	finishedAt := f.FinishedAt
	if finishedAt == 0 {
		finishedAt = time.Now().UnixMilli()
	}
	elapsed := f.ElapsedSec
	if elapsed == 0 && finishedAt > cur.StartedAt {
		elapsed = float64(finishedAt-cur.StartedAt) / 1000
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?, ", len(statuses)), ", ")
	args := []any{f.Status, f.ExitCode, f.FilesChanged, f.ResultStatus, f.ErrorMessage, finishedAt, elapsed, runID}
	for _, status := range statuses {
		args = append(args, status)
	}
	res, err := r.db.ExecContext(ctx,
		`UPDATE dispatches SET status = ?, exit_code = ?, files_changed = ?, result_status = ?,
		 error_message = ?, finished_at = ?, elapsed_sec = ? WHERE run_id = ? AND status IN (`+placeholders+`)`,
		args...)
	if err != nil {
		return Dispatch{}, false, fmt.Errorf("更新 dispatch %s: %w", runID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return Dispatch{}, false, fmt.Errorf("更新 dispatch %s: %w", runID, err)
	}
	rec, err := r.Get(ctx, runID)
	if err != nil {
		return Dispatch{}, false, err
	}
	return rec, n > 0, nil
}

func (r *dispatchRepo) FinishIfActive(ctx context.Context, runID string, f DispatchFinish) (Dispatch, bool, error) {
	return r.finishIfActive(ctx, runID, f, DispatchStatusQueued, DispatchStatusRunning)
}

func (r *dispatchRepo) MarkActive(ctx context.Context, runID, sessionID, logPath, executor, metadata string) (Dispatch, bool, error) {
	res, err := r.db.ExecContext(ctx,
		`UPDATE dispatches SET status = ?, session_id = CASE WHEN ? <> '' THEN ? ELSE session_id END,
		 log_path = CASE WHEN ? <> '' THEN ? ELSE log_path END,
		 executor = CASE WHEN ? <> '' THEN ? ELSE executor END,
		 metadata = CASE WHEN ? <> '' THEN ? ELSE metadata END
		 WHERE run_id = ? AND status = ?`,
		DispatchStatusRunning, sessionID, sessionID, logPath, logPath,
		executor, executor, metadata, metadata, runID, DispatchStatusQueued)
	if err != nil {
		return Dispatch{}, false, fmt.Errorf("更新 dispatch %s: %w", runID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return Dispatch{}, false, fmt.Errorf("更新 dispatch %s: %w", runID, err)
	}
	rec, err := r.Get(ctx, runID)
	if err != nil {
		return Dispatch{}, false, err
	}
	return rec, n > 0, nil
}

func (r *dispatchRepo) SetSessionID(ctx context.Context, runID, sessionID string) error {
	if _, err := r.db.ExecContext(ctx,
		`UPDATE dispatches SET session_id = ? WHERE run_id = ?`, sessionID, runID); err != nil {
		return fmt.Errorf("更新 dispatch %s: %w", runID, err)
	}
	return nil
}

func (r *dispatchRepo) NextQueued(ctx context.Context, workspacePath string) (Dispatch, error) {
	p, err := NormalizePath(workspacePath)
	if err != nil {
		return Dispatch{}, err
	}
	row := r.db.QueryRowContext(ctx,
		`SELECT `+dispatchColumnsExtended+` FROM dispatches WHERE workspace_path = ? AND status = ?
		 ORDER BY seq ASC, started_at ASC, run_id ASC LIMIT 1`, p, DispatchStatusQueued)
	d, err := scanDispatch(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Dispatch{}, fmt.Errorf("%w: 队列为空", ErrNotFound)
	}
	return d, err
}

func (r *dispatchRepo) CountRunningExcluding(ctx context.Context, workspacePath, excludeRunID string) (int, error) {
	p, err := NormalizePath(workspacePath)
	if err != nil {
		return 0, err
	}
	var n int
	err = r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM dispatches WHERE workspace_path = ? AND status = ? AND run_id <> ?`,
		p, DispatchStatusRunning, excludeRunID).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("统计运行中 dispatch: %w", err)
	}
	return n, nil
}

func (r *dispatchRepo) ListRunningAll(ctx context.Context) ([]Dispatch, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+dispatchColumnsExtended+` FROM dispatches WHERE `+dispatchActiveWhere)
	if err != nil {
		return nil, fmt.Errorf("查询活动 dispatches: %w", err)
	}
	defer rows.Close()
	var list []Dispatch
	for rows.Next() {
		d, err := scanDispatch(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, d)
	}
	return list, rows.Err()
}

func (r *dispatchRepo) GetByRequestID(ctx context.Context, workspacePath, requestID string) (Dispatch, error) {
	p, err := NormalizePath(workspacePath)
	if err != nil {
		return Dispatch{}, err
	}
	row := r.db.QueryRowContext(ctx,
		`SELECT `+dispatchColumnsExtended+` FROM dispatches WHERE workspace_path = ? AND request_id = ?`,
		p, requestID)
	d, err := scanDispatch(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Dispatch{}, fmt.Errorf("%w: 请求键 %s", ErrNotFound, requestID)
	}
	return d, err
}

func (r *dispatchRepo) ListByWorkspaceFiltered(ctx context.Context, workspacePath, status, requestID string, offset, limit int) ([]Dispatch, int, error) {
	p, err := NormalizePath(workspacePath)
	if err != nil {
		return nil, 0, err
	}
	where := `workspace_path = ?`
	args := []any{p}
	if status != "" {
		where += ` AND status = ?`
		args = append(args, status)
	}
	if requestID != "" {
		where += ` AND request_id = ?`
		args = append(args, requestID)
	}
	var total int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM dispatches WHERE `+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("统计 dispatch: %w", err)
	}
	pageArgs := append(append([]any{}, args...), limit, offset)
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+dispatchColumnsExtended+` FROM dispatches WHERE `+where+`
		 ORDER BY started_at DESC, run_id DESC LIMIT ? OFFSET ?`, pageArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("查询 dispatches: %w", err)
	}
	defer rows.Close()
	var list []Dispatch
	for rows.Next() {
		d, err := scanDispatch(rows)
		if err != nil {
			return nil, 0, err
		}
		list = append(list, d)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	return list, total, nil
}

// queryByWorkspace 归一化路径后按条件查询，把结果行序列化为切片。
// 查询的首个占位符固定为归一化后的路径，extra 依次填充其后各占位符。
func (r *dispatchRepo) queryByWorkspace(ctx context.Context, query, workspacePath string, extra ...any) ([]Dispatch, error) {
	p, err := NormalizePath(workspacePath)
	if err != nil {
		return nil, err
	}
	rows, err := r.db.QueryContext(ctx, query, append([]any{p}, extra...)...)
	if err != nil {
		return nil, fmt.Errorf("查询 dispatches: %w", err)
	}
	defer rows.Close()
	var list []Dispatch
	for rows.Next() {
		d, err := scanDispatch(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, d)
	}
	return list, rows.Err()
}

func scanDispatch(s rowScanner) (Dispatch, error) {
	var out Dispatch
	err := s.Scan(&out.RunID, &out.TaskKey, &out.WorkspacePath, &out.ListID, &out.SliceID, &out.Title,
		&out.Tier, &out.SessionID, &out.LogPath, &out.ResultPath, &out.Status, &out.ExitCode,
		&out.FilesChanged, &out.ResultStatus, &out.ErrorMessage, &out.StartedAt, &out.FinishedAt,
		&out.ElapsedSec, &out.RequestID, &out.RequestFingerprint, &out.Origin, &out.Executor,
		&out.Metadata, &out.Seq, &out.Prompt, &out.Coord, &out.TimeoutSec,
		&out.ResultMode, &out.ResultSchema, &out.ModelSource, &out.ModelID, &out.Reasoning)
	if err != nil {
		// sql.ErrNoRows 由调用方判定，此处不包装，避免掩盖 Get 的哨兵映射。
		if errors.Is(err, sql.ErrNoRows) {
			return Dispatch{}, err
		}
		return Dispatch{}, fmt.Errorf("读取 dispatch 行: %w", err)
	}
	return out, nil
}
