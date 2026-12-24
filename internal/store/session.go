package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// 会话模式取值，与表 4-2 的 mode 约束一致。
const (
	SessionModeInteractive = "interactive"
	SessionModeExecutor    = "executor"
	SessionModeSubagent    = "subagent"
)

// 会话状态取值，与表 4-2 的 status 约束一致。
const (
	SessionStatusIdle            = "idle"
	SessionStatusRunning         = "running"
	SessionStatusWaitingApproval = "waiting_approval"
	SessionStatusWaitingInput    = "waiting_input"
	SessionStatusDone            = "done"
	SessionStatusFailed          = "failed"
	SessionStatusCancelled       = "cancelled"
)

// Session 是 state.db.sessions 的一条会话索引记录，会话正文另存于 JSONL 日志。
type Session struct {
	ID string
	// WorkspacePath 是归一化后的工作目录路径。
	WorkspacePath string
	Title         string
	// Mode 取 SessionMode* 之一。
	Mode string
	// Tier 是档位简称，对应 config.yaml 的 tiers 键名。
	Tier string
	// ModelSource 取 ModelSource* 之一，标识模型来源：aggregate、provider、official 或 tier。
	ModelSource string
	// ModelID 是模型标识，如 aggregate/deepseek-v4-1-flash、workbuddy/xxx、official:<id>/<model>。
	ModelID string
	// Reasoning 是该会话的推理强度。
	Reasoning string
	// LastRouteJSON 记录最近一轮实际命中的来源、供应商、账号与模型。
	LastRouteJSON json.RawMessage
	// Status 取 SessionStatus* 之一。
	Status string
	// ParentID 与 ForkSeq 表示该会话由父会话的某个事件序号分叉而来，非分叉会话为空串与 0。
	ParentID string
	ForkSeq  int64
	// TaskID 是创建该会话的任务身份，为空表示不属于任何任务。
	TaskID string
	// EventCount 是已写入 JSONL 的事件条数，用于列表展示，不参与消息推导。
	EventCount   int64
	InputTokens  int64
	OutputTokens int64
	// CreatedAt 与 UpdatedAt 是 Unix 毫秒。
	CreatedAt int64
	UpdatedAt int64
}

// SessionStats 是会话累计用量，由核心循环在每步结束后回写。
type SessionStats struct {
	EventCount   int64
	InputTokens  int64
	OutputTokens int64
}

// SessionRepo 管理 state.db.sessions；所有 workspacePath 入参内部都会归一化。
// 记录不存在时统一返回 ErrNotFound。
type SessionRepo interface {
	// ListByWorkspace 按 UpdatedAt 倒序返回该工作目录下的会话。
	ListByWorkspace(ctx context.Context, workspacePath string, query SessionQuery) ([]Session, error)
	Get(ctx context.Context, id string) (Session, error)
	// Create 写入一条新会话；ID 与时间戳由调用方填充，UpdatedAt 为零时取 CreatedAt。
	Create(ctx context.Context, s Session) (Session, error)
	UpdateStatus(ctx context.Context, id, status string) error
	UpdateTitle(ctx context.Context, id, title string) error
	// UpdateStats 覆盖累计用量并刷新 UpdatedAt。
	UpdateStats(ctx context.Context, id string, stats SessionStats) error
	UpdateTier(ctx context.Context, id, tier string) error
	// UpdateModel 覆盖会话的模型来源、模型标识与推理强度。
	UpdateModel(ctx context.Context, id, source, modelID, reasoning string) error
	// UpdateLastRoute 记录最近一轮实际命中的路由信息。
	UpdateLastRoute(ctx context.Context, id string, lastRoute json.RawMessage) error
	Delete(ctx context.Context, id string) error
}

// NewSessionRepo 基于已迁移的 DB 创建仓库。
func NewSessionRepo(db *DB) SessionRepo {
	return &sessionRepo{db: db.sql}
}

type sessionRepo struct {
	db *sql.DB
}

const sessionColumns = `id, workspace_path, title, mode, tier, status, parent_id, fork_seq,
	task_id, event_count, input_tokens, output_tokens, created_at, updated_at,
	model_source, model_id, reasoning, last_route_json`

type SessionQuery struct {
	PreferredID       string
	OnlyContent       bool
	SinceMS, BeforeMS int64
	BeforeID          string
	// 零值保留显式切换会话时的完整列表。
	Limit int
}

func (r *sessionRepo) ListByWorkspace(ctx context.Context, workspacePath string, q SessionQuery) ([]Session, error) {
	p, err := NormalizePath(workspacePath)
	if err != nil {
		return nil, err
	}
	query := `SELECT ` + sessionColumns + ` FROM sessions WHERE workspace_path = ? AND updated_at >= ?`
	args := []any{p, q.SinceMS}
	if q.OnlyContent {
		query += ` AND (event_count > 1 OR (trim(title) <> '' AND trim(title) <> id) OR input_tokens > 0 OR output_tokens > 0)`
	}
	if q.BeforeMS > 0 {
		query += ` AND (updated_at, id) < (?, ?)`
		args = append(args, q.BeforeMS, q.BeforeID)
	}
	query += " ORDER BY "
	if q.PreferredID != "" {
		query += "(id = ?) DESC, "
		args = append(args, q.PreferredID)
	}
	query += "updated_at DESC, id DESC"
	if q.Limit > 0 {
		query += " LIMIT ?"
		args = append(args, q.Limit)
	}
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("查询 sessions: %w", err)
	}
	defer rows.Close()
	var list []Session
	for rows.Next() {
		s, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, s)
	}
	return list, rows.Err()
}

func (r *sessionRepo) Get(ctx context.Context, id string) (Session, error) {
	row := r.db.QueryRowContext(ctx, `SELECT `+sessionColumns+` FROM sessions WHERE id = ?`, id)
	s, err := scanSession(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, fmt.Errorf("%w: 会话 %s", ErrNotFound, id)
	}
	return s, err
}

func (r *sessionRepo) Create(ctx context.Context, s Session) (Session, error) {
	p, err := NormalizePath(s.WorkspacePath)
	if err != nil {
		return Session{}, err
	}
	now := time.Now().UnixMilli()
	if s.CreatedAt == 0 {
		s.CreatedAt = now
	}
	if s.UpdatedAt == 0 {
		s.UpdatedAt = s.CreatedAt
	}
	_, err = r.db.ExecContext(ctx,
		`INSERT INTO sessions (`+sessionColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		s.ID, p, s.Title, s.Mode, s.Tier, s.Status, s.ParentID, s.ForkSeq,
		s.TaskID, s.EventCount, s.InputTokens, s.OutputTokens, s.CreatedAt, s.UpdatedAt,
		modelSourceOrTier(s.ModelSource), s.ModelID, s.Reasoning, lastRouteOrEmpty(s.LastRouteJSON))
	if err != nil {
		return Session{}, fmt.Errorf("写入 session: %w", err)
	}
	s.WorkspacePath = p
	return s, nil
}

func (r *sessionRepo) UpdateStatus(ctx context.Context, id, status string) error {
	return r.update(ctx, id, "status = ?, updated_at = ?", status, time.Now().UnixMilli())
}

func (r *sessionRepo) UpdateTitle(ctx context.Context, id, title string) error {
	return r.update(ctx, id, "title = ?, updated_at = ?", title, time.Now().UnixMilli())
}

func (r *sessionRepo) UpdateStats(ctx context.Context, id string, stats SessionStats) error {
	return r.update(ctx, id,
		"event_count = ?, input_tokens = ?, output_tokens = ?, updated_at = ?",
		stats.EventCount, stats.InputTokens, stats.OutputTokens, time.Now().UnixMilli())
}

func (r *sessionRepo) UpdateTier(ctx context.Context, id, tier string) error {
	return r.update(ctx, id, "tier = ?, updated_at = ?", tier, time.Now().UnixMilli())
}

func (r *sessionRepo) UpdateModel(ctx context.Context, id, source, modelID, reasoning string) error {
	return r.update(ctx, id,
		"model_source = ?, model_id = ?, reasoning = ?, updated_at = ?",
		modelSourceOrTier(source), modelID, reasoning, time.Now().UnixMilli())
}

func (r *sessionRepo) UpdateLastRoute(ctx context.Context, id string, lastRoute json.RawMessage) error {
	// 只写最近路由，不动 updated_at：路由记录每步都会刷新，不能让它搅动会话列表排序。
	return r.update(ctx, id, "last_route_json = ?", lastRouteOrEmpty(lastRoute))
}

func (r *sessionRepo) Delete(ctx context.Context, id string) error {
	res, err := r.db.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("删除 session: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("删除 session: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("%w: 会话 %s", ErrNotFound, id)
	}
	return nil
}

// update 执行带存在性检查的更新；没有命中记录时返回 ErrNotFound。
func (r *sessionRepo) update(ctx context.Context, id, assignment string, args ...any) error {
	res, err := r.db.ExecContext(ctx, `UPDATE sessions SET `+assignment+` WHERE id = ?`, append(args, id)...)
	if err != nil {
		return fmt.Errorf("更新 session %s: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("更新 session %s: %w", id, err)
	}
	if n == 0 {
		return fmt.Errorf("%w: 会话 %s", ErrNotFound, id)
	}
	return nil
}

func scanSession(s rowScanner) (Session, error) {
	var out Session
	var lastRoute string
	err := s.Scan(&out.ID, &out.WorkspacePath, &out.Title, &out.Mode, &out.Tier, &out.Status,
		&out.ParentID, &out.ForkSeq, &out.TaskID, &out.EventCount, &out.InputTokens, &out.OutputTokens,
		&out.CreatedAt, &out.UpdatedAt,
		&out.ModelSource, &out.ModelID, &out.Reasoning, &lastRoute)
	if err != nil {
		// sql.ErrNoRows 由调用方判定，此处不包装，避免掩盖 Get 的哨兵映射。
		if errors.Is(err, sql.ErrNoRows) {
			return Session{}, err
		}
		return Session{}, fmt.Errorf("读取 session 行: %w", err)
	}
	out.ModelSource = modelSourceOrTier(out.ModelSource)
	if strings.TrimSpace(lastRoute) != "" {
		out.LastRouteJSON = json.RawMessage(lastRoute)
	}
	return out, nil
}

// modelSourceOrTier 为空的模型来源回落为 tier，保证旧数据的取值合法。
func modelSourceOrTier(source string) string {
	switch source {
	case ModelSourceAggregate, ModelSourceProvider, ModelSourceOfficial, ModelSourceTier:
		return source
	default:
		return ModelSourceTier
	}
}

// lastRouteOrEmpty 为空的路由记录回落为 JSON 空对象。
func lastRouteOrEmpty(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return "{}"
	}
	return string(raw)
}
