// 有效样本与历史证据的查询层。
//
// 有效样本指某任务在某实际执行档位上的当前有效评价：同一任务同一档位只取最新的一条，
// 重复回报、迟到纠正与重启都不会累加样本；按截止时点查询时，版本的有效区间
// [created_at, superseded_at) 决定它在那个时点是否成立，纠正后可复算旧时点。
// 完成、验收、重试、耗时与可靠性分开统计，取消、限流、上游错误、超时、工具故障与
// 原因不明的结果只计入尝试与耗时，不计入能力。

package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// SelectionSampleQuery 是有效样本与证据查询的过滤条件；零值表示不按该维度过滤。
// AsOfMs 为 0 时取当前有效版本，大于 0 时按该截止时点复算。
type SelectionSampleQuery struct {
	WorkspacePath string
	Category      string
	Stack         string
	Version       string
	TaskID        string
	RunID         string
	// Candidate 的任一非空字段参与档位过滤，全部为空表示不按档位过滤。
	Candidate ReviewCandidate
	AsOfMs    int64
}

// SelectionSample 是一条按截止时点成立的有效评价证据，对应某任务在某档位的一次执行。
type SelectionSample struct {
	TaskID        string
	RunID         string
	ReviewID      string
	WorkspacePath string
	Category      string
	Stack         string
	Version       string
	Candidate     ReviewCandidate
	// Grade 取 ReviewGrade* 之一；CountsTowardSample 为 false 时不计入能力。
	Grade                   string
	CountsTowardSample      bool
	DeliveryStatus          string
	ExecutionStatus         string
	Responsibility          string
	Remediation             string
	RemediationRounds       int
	RemediationFilesChanged int
	RemediationElapsedSec   float64
	ReviewerKind            string
	ReviewerVersion         string
	ReviewStatus            string
	Voided                  bool
	IsUserCorrection        bool
	// Revision 是该评价在其运行内的修订版本号。
	Revision int
	// CreatedAt 与 SupersededAt 是该版本的有效区间端点，Unix 毫秒；SupersededAt 为 0 表示至今有效。
	CreatedAt    int64
	SupersededAt int64
	// ElapsedSec 是所属运行的执行耗时秒数；ExitCode 为 -1 表示未正常退出。
	ElapsedSec float64
	ExitCode   int
	// StartedAt 是所属运行的开始时刻，Unix 毫秒；缺失为 0。
	StartedAt int64
	// Reproducible 表示该运行留下了当时的策略与候选快照，可按当时输入复算；
	// 历史回填的运行只有执行坐标，取 false，检索时显式标记为不可复现。
	Reproducible bool
	// Attempt 是该任务在该档位的第几次尝试，从 1 开始，按运行开始时间排序。
	Attempt int
	// RetryCount 是该任务在该档位除首次外的重试次数。
	RetryCount int
}

// SelectionStats 是某个实际执行档位在匹配条件下的分组统计。
// 完成、验收、重试、耗时与可靠性分列，不合成单一评分；不计入能力的尝试只进尝试与耗时。
type SelectionStats struct {
	Candidate ReviewCandidate
	// Attempts 是有效评价覆盖的运行次数，含不计入能力的尝试。
	Attempts int
	// Completed 是执行终态为 done 的次数。
	Completed int
	// Reviewed 是有效评价条数（按任务与档位去重后的样本数）。
	Reviewed int
	// Passed 是首次通过（A）的样本数。
	Passed int
	// NotCounted 是不计入能力样本的评价数，如取消、限流、上游错误与原因不明。
	NotCounted int
	// Retries 是同一任务同一档位除首次外的重试次数合计。
	Retries int
	// 有效样本与比率只统计 CountsTowardSample 为 true 的评价，分母为 0 时为 0。
	EffectiveSamples int
	CompletionRate   float64
	PassRate         float64
	ReworkRate       float64
	Reliability      float64
	// AvgElapsedSec 与 AvgRemediationElapsedSec 是平均执行耗时与平均补救耗时（秒）。
	AvgElapsedSec            float64
	AvgRemediationElapsedSec float64
	// UserCorrected 是其中经用户纠正过的样本数。
	UserCorrected int
}

// SelectionHistoryRepo 读取有效样本与历史证据；只读，不写入任何评价或决策。
type SelectionHistoryRepo interface {
	// EffectiveSamples 按任务与档位去重，返回截止时点成立的每个任务及档位的最新有效证据。
	EffectiveSamples(ctx context.Context, q SelectionSampleQuery) ([]SelectionSample, error)
	// EffectiveReviewsAt 返回截止时点该运行的全部有效评价证据，不去重，供证据追溯使用。
	EffectiveReviewsAt(ctx context.Context, q SelectionSampleQuery) ([]SelectionSample, error)
	// Stats 按实际执行档位分组统计完成、验收、重试、耗时与可靠性。
	Stats(ctx context.Context, q SelectionSampleQuery) ([]SelectionStats, error)
}

// NewSelectionHistoryRepo 基于已迁移的 DB 创建有效样本查询仓库。
func NewSelectionHistoryRepo(db *DB) SelectionHistoryRepo {
	return &selectionHistoryRepo{db: db.sql}
}

type selectionHistoryRepo struct {
	db *sql.DB
}

// selectionSampleColumns 是证据查询的列清单，与 scanSelectionSample 的顺序一致。
// 最后一列判断该运行是否留有当时的策略与候选快照：历史回填的快照策略版本为空，不可复现。
const selectionSampleColumns = `rv.review_id, rv.task_id, rv.run_id, rv.workspace_path, rv.revision,
	rv.executor, rv.tier, rv.coord, rv.model_source, rv.model_id, rv.reasoning,
	rv.grade, rv.counts_toward_sample, rv.delivery_status, rv.execution_status,
	rv.responsibility, rv.remediation, rv.remediation_rounds, rv.remediation_files_changed,
	rv.remediation_elapsed_sec, rv.reviewer_kind, rv.reviewer_version, rv.review_status, rv.voided, rv.is_user_correction,
	rv.created_at, rv.superseded_at,
	COALESCE(t.category, ''), COALESCE(t.stack, ''), COALESCE(t.version, ''),
	COALESCE(ar.elapsed_sec, 0), COALESCE(ar.exit_code, -1), COALESCE(ar.started_at, 0),
	EXISTS (SELECT 1 FROM archive_decisions dc
		WHERE dc.run_id = rv.run_id AND dc.revision = 0 AND dc.policy_version <> ''
		  AND dc.policy_json NOT IN ('', '{}')
		  AND dc.sample_json NOT IN ('', '{}')
		  AND dc.chosen_json NOT IN ('', '{}', '{"value":null}'))`

// selectionSampleFrom 是证据查询固定的表连接；运行缺失时仍保留评价证据，耗时与退出码取缺省值。
const selectionSampleFrom = ` FROM task_reviews rv
	LEFT JOIN archive_tasks t ON t.task_id = rv.task_id
	LEFT JOIN archive_runs ar ON ar.run_id = rv.run_id`

// effectiveAtClause 是「在截止时点有效」的版本判定：版本已产生且尚未被替换。
// 截止时点为 0 时取当前有效位，避免依赖可能被后续修订刷新的时间戳。
const effectiveAtClause = `((? = 0 AND rv.effective = 1) OR (? > 0 AND rv.created_at <= ? AND (rv.superseded_at = 0 OR rv.superseded_at > ?)))`

// effectiveAtArgs 返回 effectiveAtClause 占位符对应的参数。
func effectiveAtArgs(asOfMs int64) []any {
	return []any{asOfMs, asOfMs, asOfMs, asOfMs}
}

// selectionSampleWhere 拼出过滤条件与参数；工作区与档位按归一化后的取值匹配。
func selectionSampleWhere(q SelectionSampleQuery) (string, []any, error) {
	where := []string{effectiveAtClause}
	args := effectiveAtArgs(q.AsOfMs)
	if strings.TrimSpace(q.WorkspacePath) != "" {
		p, err := NormalizePath(q.WorkspacePath)
		if err != nil {
			return "", nil, err
		}
		where = append(where, "rv.workspace_path = ?")
		args = append(args, p)
	}
	if q.TaskID != "" {
		where = append(where, "rv.task_id = ?")
		args = append(args, q.TaskID)
	}
	if q.RunID != "" {
		where = append(where, "rv.run_id = ?")
		args = append(args, q.RunID)
	}
	if q.Category != "" {
		where = append(where, "COALESCE(t.category, '') = ?")
		args = append(args, q.Category)
	}
	if q.Stack != "" {
		where = append(where, "COALESCE(t.stack, '') = ?")
		args = append(args, q.Stack)
	}
	if q.Version != "" {
		where = append(where, "COALESCE(t.version, '') = ?")
		args = append(args, q.Version)
	}
	for _, f := range []struct{ column, value string }{
		{"rv.executor", q.Candidate.Executor}, {"rv.tier", q.Candidate.Tier},
		{"rv.coord", q.Candidate.Coord}, {"rv.model_source", q.Candidate.ModelSource},
		{"rv.model_id", q.Candidate.ModelID}, {"rv.reasoning", q.Candidate.Reasoning},
	} {
		if f.value != "" {
			where = append(where, f.column+" = ?")
			args = append(args, f.value)
		}
	}
	return strings.Join(where, " AND "), args, nil
}

// querySelectionSamples 按过滤条件返回截止时点的全部有效评价证据，按任务与运行次序排列。
func (r *selectionHistoryRepo) querySelectionSamples(ctx context.Context, q SelectionSampleQuery) ([]SelectionSample, error) {
	clause, args, err := selectionSampleWhere(q)
	if err != nil {
		return nil, err
	}
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+selectionSampleColumns+selectionSampleFrom+` WHERE `+clause+`
		 ORDER BY rv.task_id ASC, rv.executor ASC, rv.tier ASC, rv.coord ASC,
		          COALESCE(ar.started_at, 0) ASC, rv.created_at ASC, rv.review_id ASC`, args...)
	if err != nil {
		return nil, fmt.Errorf("查询有效评价证据: %w", err)
	}
	defer rows.Close()
	var list []SelectionSample
	for rows.Next() {
		s, scanErr := scanSelectionSample(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		list = append(list, s)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return list, nil
}

// scanSelectionSample 读取一行证据；attempt 与 retryCount 由调用方按任务与档位回填。
func scanSelectionSample(s rowScanner) (SelectionSample, error) {
	var (
		out                        SelectionSample
		counts, voided, uc, reprod int
	)
	if err := s.Scan(&out.ReviewID, &out.TaskID, &out.RunID, &out.WorkspacePath, &out.Revision,
		&out.Candidate.Executor, &out.Candidate.Tier, &out.Candidate.Coord,
		&out.Candidate.ModelSource, &out.Candidate.ModelID, &out.Candidate.Reasoning,
		&out.Grade, &counts, &out.DeliveryStatus, &out.ExecutionStatus,
		&out.Responsibility, &out.Remediation, &out.RemediationRounds,
		&out.RemediationFilesChanged, &out.RemediationElapsedSec, &out.ReviewerKind,
		&out.ReviewerVersion, &out.ReviewStatus, &voided, &uc, &out.CreatedAt, &out.SupersededAt,
		&out.Category, &out.Stack, &out.Version, &out.ElapsedSec, &out.ExitCode, &out.StartedAt,
		&reprod); err != nil {
		return SelectionSample{}, fmt.Errorf("读取有效评价证据: %w", err)
	}
	out.CountsTowardSample = counts != 0
	out.Voided = voided != 0
	out.IsUserCorrection = uc != 0
	out.Reproducible = reprod != 0
	return out, nil
}

// EffectiveReviewsAt 返回截止时点的全部有效评价证据，不去重。
func (r *selectionHistoryRepo) EffectiveReviewsAt(ctx context.Context, q SelectionSampleQuery) ([]SelectionSample, error) {
	list, err := r.querySelectionSamples(ctx, q)
	if err != nil {
		return nil, err
	}
	return assignAttempts(list), nil
}

// EffectiveSamples 按任务与档位去重，每个任务及档位只保留最新的一条有效证据。
// 同一任务在同一档位上的多次运行只算一个样本，重试次数与耗时仍按全部运行累计。
func (r *selectionHistoryRepo) EffectiveSamples(ctx context.Context, q SelectionSampleQuery) ([]SelectionSample, error) {
	list, err := r.querySelectionSamples(ctx, q)
	if err != nil {
		return nil, err
	}
	assignAttempts(list)
	latest := make(map[string]int, len(list))
	order := make([]string, 0, len(list))
	for i, s := range list {
		key := s.TaskID + "\x1f" + s.Candidate.Key()
		pos, ok := latest[key]
		if !ok {
			latest[key] = i
			order = append(order, key)
			continue
		}
		// 次序已按运行开始时间升序，取后出现的一条即最新一次尝试。
		if s.CreatedAt >= list[pos].CreatedAt {
			latest[key] = i
		}
	}
	out := make([]SelectionSample, 0, len(order))
	for _, key := range order {
		out = append(out, list[latest[key]])
	}
	return out, nil
}

// assignAttempts 按任务与档位的出现次序回填尝试序号与重试次数。
// 次序由查询保证：同任务同档位按运行开始时间升序，因此首次运行序号为 1。
func assignAttempts(list []SelectionSample) []SelectionSample {
	seen := make(map[string]int, len(list))
	for i := range list {
		key := list[i].TaskID + "\x1f" + list[i].Candidate.Key()
		seen[key]++
		list[i].Attempt = seen[key]
		list[i].RetryCount = seen[key] - 1
	}
	return list
}

// Stats 按实际执行档位分组统计完成、验收、重试、耗时与可靠性。
// 样本取按任务与档位去重后的有效证据；尝试、完成与耗时按全部有效评价累计，
// 使取消与限流等不计入能力的尝试仍体现在耗时与可靠性上而不抬高通过率。
func (r *selectionHistoryRepo) Stats(ctx context.Context, q SelectionSampleQuery) ([]SelectionStats, error) {
	list, err := r.querySelectionSamples(ctx, q)
	if err != nil {
		return nil, err
	}
	assignAttempts(list)
	samples, err := r.EffectiveSamples(ctx, q)
	if err != nil {
		return nil, err
	}
	sampleByKey := make(map[string]SelectionSample, len(samples))
	for _, s := range samples {
		sampleByKey[s.TaskID+"\x1f"+s.Candidate.Key()] = s
	}

	index := make(map[string]int)
	var out []SelectionStats
	totalElapsed := make(map[string]float64)
	totalRemediation := make(map[string]float64)
	reworkCount := make(map[string]int)
	reliableCount := make(map[string]int)
	for _, s := range list {
		key := s.Candidate.Key()
		pos, ok := index[key]
		if !ok {
			pos = len(out)
			index[key] = pos
			out = append(out, SelectionStats{Candidate: s.Candidate})
		}
		st := &out[pos]
		st.Attempts++
		if s.ExecutionStatus == DispatchStatusDone {
			st.Completed++
		}
		st.Retries += s.RetryCount
		totalElapsed[key] += s.ElapsedSec
		totalRemediation[key] += s.RemediationElapsedSec
		// 只有该任务该档位的最新有效证据才计为样本，避免重复回报累加；已撤回评价不计入已评价与能力样本。
		if latest, isSample := sampleByKey[s.TaskID+"\x1f"+key]; !isSample || latest.ReviewID != s.ReviewID || s.Voided {
			continue
		}
		st.Reviewed++
		if s.IsUserCorrection {
			st.UserCorrected++
		}
		if !s.CountsTowardSample {
			st.NotCounted++
			continue
		}
		st.EffectiveSamples++
		if s.Grade == ReviewGradeA {
			st.Passed++
		}
		if s.Remediation != RemediationNone && s.Remediation != "" {
			reworkCount[key]++
		}
		if s.Grade == ReviewGradeA || s.Grade == ReviewGradeB {
			reliableCount[key]++
		}
	}
	for key, pos := range index {
		st := &out[pos]
		if st.Attempts > 0 {
			st.CompletionRate = float64(st.Completed) / float64(st.Attempts)
			st.AvgElapsedSec = totalElapsed[key] / float64(st.Attempts)
			st.AvgRemediationElapsedSec = totalRemediation[key] / float64(st.Attempts)
		}
		if st.EffectiveSamples > 0 {
			st.PassRate = float64(st.Passed) / float64(st.EffectiveSamples)
			st.ReworkRate = float64(reworkCount[key]) / float64(st.EffectiveSamples)
			st.Reliability = float64(reliableCount[key]) / float64(st.EffectiveSamples)
		}
	}
	return out, nil
}

// 编译期断言：仓储实现满足接口。
var (
	_ TaskReviewRepo       = (*taskReviewRepo)(nil)
	_ SelectionHistoryRepo = (*selectionHistoryRepo)(nil)
	_ sqlRowQuerier        = (*sql.DB)(nil)
)
