// 运行验收评价与修订版本的持久化层。
//
// 一次运行按修订版本追加多行评价：同一运行同一时刻只有一行有效版本，修订与撤回都在
// 事务内切换有效版本，被替换的版本保留 superseded_at 形成有效区间，使纠正后仍能按旧
// 截止时点复算。等级 A–E 与 N 由交付状态、补救量与责任归因推导，缺省落 N 且不计入
// 能力样本，不推定通过；取消、限流、上游错误、工具故障与原因不明的结果一律不计入能力。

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

// 评价等级取值；N 表示不计入模型能力样本。
const (
	ReviewGradeA = "A"
	ReviewGradeB = "B"
	ReviewGradeC = "C"
	ReviewGradeD = "D"
	ReviewGradeE = "E"
	ReviewGradeN = "N"
)

// 评价状态取值；unreviewed 与 voided 都不得与通过混淆。
const (
	ReviewStatusUnreviewed = "unreviewed"
	ReviewStatusReviewed   = "reviewed"
	ReviewStatusCorrected  = "corrected"
	ReviewStatusVoided     = "voided"
)

// 评价者类别取值。
const (
	ReviewerKindMainAgent = "main_agent"
	ReviewerKindUser      = "user"
	ReviewerKindSystem    = "system"
	ReviewerKindAutomated = "automated"
)

// 责任归因取值；空串表示未发现归责任何一方。
const (
	AttributionNone      = ""
	AttributionUnknown   = "unknown"
	AttributionModel     = "model"
	AttributionSpec      = "spec"
	AttributionRateLimit = "rate_limit"
	AttributionUpstream  = "upstream"
	AttributionCancelled = "cancelled"
	AttributionTimeout   = "timeout"
	AttributionTooling   = "tooling"
)

// 补救动作取值；none 表示首次即通过，无需补救。
const (
	RemediationNone           = "none"
	RemediationReworkSameTier = "rework_same_tier"
	RemediationSwitchChannel  = "switch_channel"
	RemediationEscalateTier   = "escalate_tier"
	RemediationReturnSpec     = "return_spec"
	RemediationManualTakeover = "manual_takeover"
	RemediationAbort          = "abort"
)

// 交付状态取值，与下发终态及评价状态相互独立。
const (
	DeliveryStatusUnknown = ""
	DeliveryStatusDone    = "done"
	DeliveryStatusPartial = "partial"
	DeliveryStatusBlocked = "blocked"
	DeliveryStatusFailed  = "failed"
)

// 主 Agent 补救量的判定阈值：超过轻修上限记 C，达到大量补救阈值记 D。
const (
	ReviewLightFixMaxRounds      = 1
	ReviewLightFixMaxFiles       = 5
	ReviewLargeRemediationRounds = 3
	ReviewLargeRemediationFiles  = 10
)

// taskReviewColumns 是评价表的列清单，所有 SELECT 与行扫描必须按此列序。
const taskReviewColumns = `review_id, task_id, run_id, workspace_path, revision, previous_review_id,
	idempotency_key, executor, tier, coord, model_source, model_id, reasoning, execution_status,
	delivery_status, review_status, grade, counts_toward_sample, responsibility, remediation,
	remediation_rounds, remediation_files_changed, remediation_elapsed_sec, reviewer_kind,
	reviewer_id, reviewer_version, is_user_correction, voided, void_reason, criteria_json,
	evidence_json, summary, notes, created_at, updated_at, superseded_at, effective`

// taskReviewInsertPlaceholders 与 taskReviewColumns 的列数一致。
const taskReviewInsertPlaceholders = `?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?`

// 证据 JSON 列的默认文本：无评价证据时落 null，与「有记录但内容为空」区分。
const reviewEvidenceJSONNull = "null"

// ReviewCriterion 是一条验收项的判定结果；Passed 为 nil 表示未评价或未验证，与 false 不同。
type ReviewCriterion struct {
	Criterion string `json:"criterion"`
	Passed    *bool  `json:"passed,omitempty"`
	Evidence  string `json:"evidence,omitempty"`
	Note      string `json:"note,omitempty"`
}

// VerifyCommandRecord 是一条实际执行过的验证命令及其退出码。
type VerifyCommandRecord struct {
	Cmd      string `json:"cmd"`
	ExitCode *int   `json:"exitCode,omitempty"`
	Summary  string `json:"summary,omitempty"`
}

// ReviewEvidence 是一次运行关联的客观验收证据；缺项保持 nil，不推定通过。
type ReviewEvidence struct {
	BuildPassed    *bool                 `json:"buildPassed,omitempty"`
	TestsPassed    *bool                 `json:"testsPassed,omitempty"`
	VerifyCommands []VerifyCommandRecord `json:"verifyCommands,omitempty"`
	FilesChanged   []string              `json:"filesChanged,omitempty"`
	ExitCode       *int                  `json:"exitCode,omitempty"`
	ElapsedSec     *float64              `json:"elapsedSec,omitempty"`
	LogExcerpt     string                `json:"logExcerpt,omitempty"`
	ArtifactRefs   []string              `json:"artifactRefs,omitempty"`
}

// ReviewCandidate 是评价归属的实际执行档位；接管或换档后按实际执行的档位记账，不记给接手方。
type ReviewCandidate struct {
	Executor    string
	Tier        string
	Coord       string
	ModelSource string
	ModelID     string
	Reasoning   string
}

// Key 返回用于分组与比较的稳定文本键。
func (c ReviewCandidate) Key() string {
	return strings.Join([]string{c.Executor, c.Tier, c.Coord, c.ModelSource, c.ModelID, c.Reasoning}, "\x1f")
}

// TaskReview 是一次运行的一个评价修订版本，对应 task_reviews 的一行。
type TaskReview struct {
	ReviewID string
	// TaskID 是档案任务标识，由运行归属推导，不由调用方指定。
	TaskID string
	RunID  string
	// WorkspacePath 是归一化后的工作目录路径。
	WorkspacePath string
	// Revision 是该运行的修订版本号，首次为 0，每次修订递增。
	Revision         int
	PreviousReviewID string
	IdempotencyKey   string
	// Executor、Tier、Coord、ModelSource、ModelID 与 Reasoning 是实际执行档位。
	Executor    string
	Tier        string
	Coord       string
	ModelSource string
	ModelID     string
	Reasoning   string
	// ExecutionStatus 是下发终态，来自档案运行，缺失时为空串。
	ExecutionStatus string
	DeliveryStatus  string
	// ReviewStatus 取 ReviewStatus* 之一。
	ReviewStatus string
	// Grade 取 ReviewGrade* 之一，由交付、补救量与责任推导。
	Grade string
	// CountsTowardSample 为 true 时该评价才计入模型能力样本。
	CountsTowardSample bool
	Responsibility     string
	Remediation        string
	// RemediationRounds、RemediationFilesChanged 与 RemediationElapsedSec 是主 Agent 的补救量。
	RemediationRounds       int
	RemediationFilesChanged int
	RemediationElapsedSec   float64
	ReviewerKind            string
	ReviewerID              string
	// ReviewerVersion 是评价者版本，如主 Agent 或模型版本标识。
	ReviewerVersion string
	// IsUserCorrection 为 true 表示这是用户纠正版本，优先级高于主 Agent 评价。
	IsUserCorrection bool
	Voided           bool
	VoidReason       string
	Criteria         []ReviewCriterion
	Evidence         *ReviewEvidence
	Summary          string
	Notes            string
	// CreatedAt 与 UpdatedAt 是 Unix 毫秒。
	CreatedAt int64
	UpdatedAt int64
	// SupersededAt 是该版本被后续修订替换的时刻，Unix 毫秒；0 表示尚未被替换。
	SupersededAt int64
	// Effective 表示该版本当前是否为该运行的有效版本。
	Effective bool
}

// Candidate 返回该评价归属的实际执行档位。
func (r TaskReview) Candidate() ReviewCandidate {
	return ReviewCandidate{
		Executor: r.Executor, Tier: r.Tier, Coord: r.Coord,
		ModelSource: r.ModelSource, ModelID: r.ModelID, Reasoning: r.Reasoning,
	}
}

// TaskReviewInput 是提交一次验收评价、修订、纠正或撤回的入参。
type TaskReviewInput struct {
	// 后台延迟补写在本事务内检查全部历史，撤销过的评价也不得复活。
	OnlyIfUnreviewed bool
	RunID            string
	// WorkspacePath 可选；提供时校验该运行确实归属此工作目录。
	WorkspacePath string
	// IdempotencyKey 是幂等键，同工作区同键重复提交返回既有记录且不增样本。
	IdempotencyKey          string
	DeliveryStatus          string
	Responsibility          string
	Remediation             string
	RemediationRounds       int
	RemediationFilesChanged int
	RemediationElapsedSec   float64
	ReviewerKind            string
	ReviewerID              string
	ReviewerVersion         string
	Criteria                []ReviewCriterion
	Evidence                *ReviewEvidence
	Summary                 string
	Notes                   string
	// Candidate 为空时取档案运行上记录的执行档位。
	Candidate *ReviewCandidate
	// CorrectsReviewID 指向被纠正的评价；提供时校验其与本次提交属于同一运行。
	CorrectsReviewID string
	// Void 为 true 表示撤回当前有效版本。
	Void       bool
	VoidReason string
	// CreatedAt 可覆盖提交时刻，Unix 毫秒；缺省取当前时间。
	CreatedAt int64
}

// TaskReviewRepo 管理 task_reviews 表：按运行追加修订、事务内切换有效版本与幂等提交。
// 记录不存在时统一返回 ErrNotFound。
type TaskReviewRepo interface {
	// Submit 追加一个评价修订版本并在事务内切换有效版本，返回落库后的记录与是否新建。
	// 幂等键重复、内容与当前有效版本一致、或已有用户纠正而本次为主 Agent 评价时，
	// 原样返回当前有效记录且 created=false，不增样本。
	Submit(ctx context.Context, in TaskReviewInput) (TaskReview, bool, error)
	Get(ctx context.Context, reviewID string) (TaskReview, error)
	// ListByRun 按修订版本升序返回该运行的全部历史版本。
	ListByRun(ctx context.Context, runID string) ([]TaskReview, error)
	// Effective 返回该运行当前的有效评价；未评价时返回包装 ErrNotFound 的错误。
	Effective(ctx context.Context, runID string) (TaskReview, error)
}

// NewTaskReviewRepo 基于已迁移的 DB 创建评价仓库。
func NewTaskReviewRepo(db *DB) TaskReviewRepo {
	return &taskReviewRepo{db: db.sql}
}

type taskReviewRepo struct {
	db *sql.DB
}

// reviewIDFor 按运行与修订版本派生评价标识；同一运行同一版本只会有一行。
func reviewIDFor(runID string, revision int) string {
	sum := sha256.Sum256([]byte(runID + "\n" + fmt.Sprint(revision)))
	return "rv-" + hex.EncodeToString(sum[:12])
}

// reviewValueJSON 把可选快照序列化为列文本：nil 落默认文本，序列化失败时回落为默认文本。
func reviewValueJSON(v any, emptyDefault string) string {
	if v == nil {
		return emptyDefault
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return emptyDefault
	}
	return string(raw)
}

// deriveReviewGrade 按交付状态、补救量与责任归因推导评价等级。
// 未评价、已撤回、交付状态未知、退回澄清需求与不计入能力的责任一律落 N；
// 不计入能力的责任包括取消、限流、上游错误、超时、工具故障、需求不清与原因不明。
func deriveReviewGrade(delivery, remediation, responsibility string, rounds, files int, voided bool) string {
	if voided {
		return ReviewGradeN
	}
	switch responsibility {
	case AttributionCancelled, AttributionRateLimit, AttributionUpstream, AttributionTimeout,
		AttributionTooling, AttributionSpec, AttributionUnknown:
		return ReviewGradeN
	}
	switch delivery {
	case DeliveryStatusPartial, DeliveryStatusBlocked, DeliveryStatusFailed:
		if remediation == RemediationReturnSpec {
			return ReviewGradeN
		}
		return ReviewGradeE
	case DeliveryStatusDone:
	default:
		// 交付状态缺失时不推定完成，也不推定未完成，落 N 不计入能力样本。
		return ReviewGradeN
	}
	if remediation == "" {
		remediation = RemediationNone
	}
	switch remediation {
	case RemediationNone:
		if rounds == 0 && files == 0 {
			return ReviewGradeA
		}
	case RemediationReturnSpec:
		// 退回澄清需求不归责模型能力，落 N 不计入能力样本，与选型反馈分类保持一致。
		return ReviewGradeN
	case RemediationAbort:
		return ReviewGradeE
	case RemediationSwitchChannel, RemediationEscalateTier, RemediationManualTakeover:
		return ReviewGradeD
	case RemediationReworkSameTier:
		// 继续按补救量细分。
	default:
		// 未识别的补救动作无法判断代价，落 N 不计入能力样本。
		return ReviewGradeN
	}
	if rounds >= ReviewLargeRemediationRounds || files >= ReviewLargeRemediationFiles {
		return ReviewGradeD
	}
	if rounds <= ReviewLightFixMaxRounds && files < ReviewLightFixMaxFiles {
		return ReviewGradeB
	}
	return ReviewGradeC
}

// isDirectPass 判断是否为无补救且无矛盾证据的明确直接验收通过。
// 仅在调用方省略 responsibility 时作为正向入口，显式传 unknown 仍不计分。
func isDirectPass(in TaskReviewInput, delivery, remediation string) bool {
	if in.Void || delivery != DeliveryStatusDone {
		return false
	}
	if remediation != RemediationNone || in.RemediationRounds != 0 || in.RemediationFilesChanged != 0 {
		return false
	}
	for _, c := range in.Criteria {
		if c.Passed != nil && !*c.Passed {
			return false
		}
	}
	if in.Evidence != nil {
		if in.Evidence.BuildPassed != nil && !*in.Evidence.BuildPassed {
			return false
		}
		if in.Evidence.TestsPassed != nil && !*in.Evidence.TestsPassed {
			return false
		}
	}
	return true
}

// validateReviewEnums 校验评价字段枚举与补救量非负性，避免非法输入静默落入错误等级。
func validateReviewEnums(in TaskReviewInput, delivery, responsibility, remediation, reviewerKind string) error {
	if in.RemediationRounds < 0 || in.RemediationFilesChanged < 0 || in.RemediationElapsedSec < 0 {
		return fmt.Errorf("%w: 补救轮次、补救改动文件数与补救耗时不能为负", ErrInvalidConfig)
	}
	switch delivery {
	case DeliveryStatusUnknown, DeliveryStatusDone, DeliveryStatusPartial, DeliveryStatusBlocked, DeliveryStatusFailed:
	default:
		if !in.Void {
			return fmt.Errorf("%w: 非法交付状态 %q", ErrInvalidConfig, in.DeliveryStatus)
		}
	}
	switch responsibility {
	case AttributionNone, AttributionUnknown, AttributionModel, AttributionSpec,
		AttributionRateLimit, AttributionUpstream, AttributionCancelled, AttributionTimeout, AttributionTooling:
	default:
		if !in.Void {
			return fmt.Errorf("%w: 非法责任归因 %q", ErrInvalidConfig, in.Responsibility)
		}
	}
	switch remediation {
	case "", RemediationNone, RemediationReworkSameTier, RemediationSwitchChannel,
		RemediationEscalateTier, RemediationReturnSpec, RemediationManualTakeover, RemediationAbort:
	default:
		if !in.Void {
			return fmt.Errorf("%w: 非法补救动作 %q", ErrInvalidConfig, in.Remediation)
		}
	}
	switch reviewerKind {
	case "", ReviewerKindMainAgent, ReviewerKindUser, ReviewerKindSystem, ReviewerKindAutomated:
	default:
		return fmt.Errorf("%w: 非法评价者类别 %q", ErrInvalidConfig, in.ReviewerKind)
	}
	return nil
}

// reviewCountsTowardSample 返回该等级与责任是否计入模型能力样本。
// 只有明确归责于模型或未发现其他责任方，且等级落在 A–E 的评价才计入。
func reviewCountsTowardSample(grade, responsibility string) bool {
	if grade == ReviewGradeN {
		return false
	}
	switch responsibility {
	case AttributionNone, AttributionModel:
		return true
	default:
		return false
	}
}

// sameReviewContent 判断两次提交的评价内容是否一致，用于识别无幂等键的重复回报。
func sameReviewContent(a, b TaskReview) bool {
	if a.DeliveryStatus != b.DeliveryStatus || a.Responsibility != b.Responsibility ||
		a.Remediation != b.Remediation || a.RemediationRounds != b.RemediationRounds ||
		a.RemediationFilesChanged != b.RemediationFilesChanged ||
		a.RemediationElapsedSec != b.RemediationElapsedSec ||
		a.ReviewerKind != b.ReviewerKind || a.ReviewerID != b.ReviewerID ||
		a.ReviewerVersion != b.ReviewerVersion || a.Voided != b.Voided ||
		a.VoidReason != b.VoidReason || a.Summary != b.Summary || a.Notes != b.Notes ||
		a.ReviewStatus != b.ReviewStatus || a.Grade != b.Grade ||
		a.CountsTowardSample != b.CountsTowardSample ||
		a.Candidate() != b.Candidate() {
		return false
	}
	ca, errA := json.Marshal(a.Criteria)
	cb, errB := json.Marshal(b.Criteria)
	if errA != nil || errB != nil || string(ca) != string(cb) {
		return false
	}
	ea := reviewValueJSON(a.Evidence, reviewEvidenceJSONNull)
	eb := reviewValueJSON(b.Evidence, reviewEvidenceJSONNull)
	return ea == eb
}

// Submit 追加一个评价修订版本并在事务内切换有效版本。
func (r *taskReviewRepo) Submit(ctx context.Context, in TaskReviewInput) (TaskReview, bool, error) {
	if strings.TrimSpace(in.RunID) == "" {
		return TaskReview{}, false, fmt.Errorf("%w: 评价缺少运行标识", ErrInvalidConfig)
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return TaskReview{}, false, fmt.Errorf("开启评价事务: %w", err)
	}
	defer tx.Rollback()

	run, task, err := resolveReviewRunTx(ctx, tx, in.RunID, in.WorkspacePath)
	if err != nil {
		return TaskReview{}, false, err
	}

	// 幂等键先查：重复提交直接返回既有记录，不追加版本也不增样本。
	if key := strings.TrimSpace(in.IdempotencyKey); key != "" {
		existing, getErr := reviewByIdempotencyKeyTx(ctx, tx, task.WorkspacePath, key)
		if getErr == nil {
			if existing.RunID != in.RunID {
				return TaskReview{}, false, fmt.Errorf("%w: 幂等键 %s 已用于运行 %s",
					ErrConflict, key, existing.RunID)
			}
			if err := tx.Commit(); err != nil {
				return TaskReview{}, false, fmt.Errorf("提交评价事务: %w", err)
			}
			return existing, false, nil
		}
		if !errors.Is(getErr, ErrNotFound) {
			return TaskReview{}, false, getErr
		}
	}

	current, hasCurrent, err := effectiveReviewTx(ctx, tx, in.RunID)
	if err != nil {
		return TaskReview{}, false, err
	}
	if in.OnlyIfUnreviewed {
		var exists bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM task_reviews WHERE run_id=?)", in.RunID).Scan(&exists); err != nil {
			return TaskReview{}, false, err
		}
		if exists {
			return current, false, nil
		}
	}
	// 纠正目标必须属于同一运行，避免跨运行改写历史。
	if id := strings.TrimSpace(in.CorrectsReviewID); id != "" {
		target, getErr := reviewByIDTx(ctx, tx, id)
		if getErr != nil {
			return TaskReview{}, false, getErr
		}
		if target.RunID != in.RunID {
			return TaskReview{}, false, fmt.Errorf("%w: 纠正目标 %s 不属于运行 %s",
				ErrInvalidConfig, id, in.RunID)
		}
	}
	if in.Void && !hasCurrent {
		return TaskReview{}, false, fmt.Errorf("%w: 运行 %s 尚无有效评价可撤回", ErrNotFound, in.RunID)
	}
	delivery := strings.ToLower(strings.TrimSpace(in.DeliveryStatus))
	responsibility := strings.ToLower(strings.TrimSpace(in.Responsibility))
	remediation := strings.ToLower(strings.TrimSpace(in.Remediation))
	reviewerKind := strings.ToLower(strings.TrimSpace(in.ReviewerKind))
	if err := validateReviewEnums(in, delivery, responsibility, remediation, reviewerKind); err != nil {
		return TaskReview{}, false, err
	}
	// 用户纠正优先：已有用户纠正时，迟到的非用户评价（含撤回）不覆盖有效版本。
	if hasCurrent && current.IsUserCorrection && reviewerKind != ReviewerKindUser {
		if err := tx.Commit(); err != nil {
			return TaskReview{}, false, fmt.Errorf("提交评价事务: %w", err)
		}
		return current, false, nil
	}

	now := in.CreatedAt
	if now == 0 {
		now = time.Now().UnixMilli()
	}
	// 修订时刻必须晚于上一版本，否则有效区间会倒挂，旧时点无法复算。
	if hasCurrent && now <= current.CreatedAt {
		now = current.CreatedAt + 1
	}

	candidate := run.reviewCandidate()
	if in.Candidate != nil {
		candidate = *in.Candidate
	}
	if remediation == "" {
		if in.RemediationRounds > 0 || in.RemediationFilesChanged > 0 {
			remediation = RemediationReworkSameTier
		} else {
			remediation = RemediationNone
		}
	}
	if responsibility == "" && !isDirectPass(in, delivery, remediation) {
		responsibility = AttributionUnknown
	}
	reviewStatus := ReviewStatusReviewed
	if in.Void {
		reviewStatus = ReviewStatusVoided
	} else if reviewerKind == ReviewerKindUser {
		reviewStatus = ReviewStatusCorrected
	}
	grade := deriveReviewGrade(delivery, remediation, responsibility,
		in.RemediationRounds, in.RemediationFilesChanged, in.Void)

	next := TaskReview{
		TaskID: task.TaskID, RunID: in.RunID, WorkspacePath: task.WorkspacePath,
		IdempotencyKey: strings.TrimSpace(in.IdempotencyKey),
		Executor:       candidate.Executor, Tier: candidate.Tier, Coord: candidate.Coord,
		ModelSource: candidate.ModelSource, ModelID: candidate.ModelID, Reasoning: candidate.Reasoning,
		ExecutionStatus: run.Status, DeliveryStatus: delivery,
		ReviewStatus: reviewStatus, Grade: grade,
		CountsTowardSample:      reviewCountsTowardSample(grade, responsibility),
		Responsibility:          responsibility,
		Remediation:             remediation,
		RemediationRounds:       in.RemediationRounds,
		RemediationFilesChanged: in.RemediationFilesChanged,
		RemediationElapsedSec:   in.RemediationElapsedSec,
		ReviewerKind:            reviewerKind, ReviewerID: in.ReviewerID,
		ReviewerVersion:  in.ReviewerVersion,
		IsUserCorrection: reviewerKind == ReviewerKindUser,
		Voided:           in.Void, VoidReason: in.VoidReason,
		Criteria: in.Criteria, Evidence: in.Evidence, Summary: in.Summary, Notes: in.Notes,
		CreatedAt: now, UpdatedAt: now, Effective: true,
	}
	// 内容与当前有效版本完全一致时不追加版本，避免重复回报累加样本。
	if hasCurrent && sameReviewContent(current, next) {
		if err := tx.Commit(); err != nil {
			return TaskReview{}, false, fmt.Errorf("提交评价事务: %w", err)
		}
		return current, false, nil
	}

	var maxRevision int
	if err := tx.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(revision), -1) FROM task_reviews WHERE run_id = ?`, in.RunID).
		Scan(&maxRevision); err != nil {
		return TaskReview{}, false, fmt.Errorf("读取评价修订号 %s: %w", in.RunID, err)
	}
	next.Revision = maxRevision + 1
	next.ReviewID = reviewIDFor(in.RunID, next.Revision)
	if hasCurrent {
		next.PreviousReviewID = current.ReviewID
	}

	// 事务内切换有效版本：旧版本落 superseded_at 并让出有效位。
	if _, err := tx.ExecContext(ctx,
		`UPDATE task_reviews SET effective = 0, superseded_at = ?, updated_at = ?
		 WHERE run_id = ? AND effective = 1`, now, now, in.RunID); err != nil {
		return TaskReview{}, false, fmt.Errorf("切换有效评价 %s: %w", in.RunID, err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO task_reviews (`+taskReviewColumns+`) VALUES (`+taskReviewInsertPlaceholders+`)`,
		next.ReviewID, next.TaskID, next.RunID, next.WorkspacePath, next.Revision,
		next.PreviousReviewID, next.IdempotencyKey, next.Executor, next.Tier, next.Coord,
		next.ModelSource, next.ModelID, next.Reasoning, next.ExecutionStatus,
		next.DeliveryStatus, next.ReviewStatus, next.Grade, boolInt(next.CountsTowardSample),
		next.Responsibility, next.Remediation, next.RemediationRounds, next.RemediationFilesChanged,
		next.RemediationElapsedSec, next.ReviewerKind, next.ReviewerID, next.ReviewerVersion,
		boolInt(next.IsUserCorrection), boolInt(next.Voided), next.VoidReason,
		reviewValueJSON(next.Criteria, archiveEmptyArray),
		reviewValueJSON(next.Evidence, reviewEvidenceJSONNull),
		next.Summary, next.Notes, next.CreatedAt, next.UpdatedAt, 0, 1); err != nil {
		if strings.Contains(err.Error(), "UNIQUE constraint failed") {
			return TaskReview{}, false, fmt.Errorf("%w: 评价 %s/%d", ErrConflict, next.RunID, next.Revision)
		}
		return TaskReview{}, false, fmt.Errorf("写入 task_reviews %s: %w", next.RunID, err)
	}
	if err := tx.Commit(); err != nil {
		return TaskReview{}, false, fmt.Errorf("提交评价事务: %w", err)
	}
	return next, true, nil
}

// reviewRun 是评价归属所需的运行信息：任务档案归属与执行档位。
type reviewRun struct {
	TaskID       string
	Status       string
	ResultStatus string
	Executor     string
	Tier         string
	Coord        string
	ModelSource  string
	ModelID      string
	Reasoning    string
}

// reviewCandidate 返回该运行记录的实际执行档位。
func (r reviewRun) reviewCandidate() ReviewCandidate {
	return ReviewCandidate{
		Executor: r.Executor, Tier: r.Tier, Coord: r.Coord,
		ModelSource: r.ModelSource, ModelID: r.ModelID, Reasoning: r.Reasoning,
	}
}

// resolveReviewRunTx 校验运行归属并返回运行与档案任务。
// 运行尚未进档案但已存在于下发记录时，在同一事务内补齐档案关联，使提交后即可查询；
// 运行不存在时返回包装 ErrNotFound 的错误。
func resolveReviewRunTx(ctx context.Context, tx *sql.Tx, runID, workspacePath string) (reviewRun, ArchiveTask, error) {
	archive, err := getArchiveRunTx(ctx, tx, runID)
	if errors.Is(err, ErrNotFound) {
		d, dispErr := dispatchByRunIDTx(ctx, tx, runID)
		if dispErr != nil {
			return reviewRun{}, ArchiveTask{}, fmt.Errorf("%w: 运行 %s 不在档案与下发记录中", ErrNotFound, runID)
		}
		task, taskErr := resolveDispatchArchiveTaskTx(ctx, tx, d)
		if taskErr != nil {
			return reviewRun{}, ArchiveTask{}, taskErr
		}
		if _, insErr := insertArchiveRunTx(ctx, tx, d.ArchiveRun(task.TaskID)); insErr != nil {
			return reviewRun{}, ArchiveTask{}, insErr
		}
		if inv, ok := d.ArchiveInvocation(task.TaskID); ok {
			if _, invErr := insertInvocationTx(ctx, tx, inv); invErr != nil {
				return reviewRun{}, ArchiveTask{}, invErr
			}
		}
		archive = d.ArchiveRun(task.TaskID)
	} else if err != nil {
		return reviewRun{}, ArchiveTask{}, err
	}
	task, err := archiveTaskByIDTx(ctx, tx, archive.TaskID)
	if err != nil {
		return reviewRun{}, ArchiveTask{}, err
	}
	if p := strings.TrimSpace(workspacePath); p != "" {
		normalized, normErr := NormalizePath(p)
		if normErr != nil {
			return reviewRun{}, ArchiveTask{}, normErr
		}
		if !strings.EqualFold(normalized, task.WorkspacePath) {
			return reviewRun{}, ArchiveTask{}, fmt.Errorf("%w: 运行 %s 不属于工作目录 %s",
				ErrInvalidConfig, runID, normalized)
		}
	}
	return reviewRun{
		TaskID: archive.TaskID, Status: archive.Status, ResultStatus: archive.ResultStatus,
		Executor: archive.Executor, Tier: archive.Tier, Coord: archive.Coord,
		ModelSource: archive.ModelSource, ModelID: archive.ModelID, Reasoning: archive.Reasoning,
	}, task, nil
}

// dispatchByRunIDTx 按运行标识读取下发记录，不存在时返回包装 ErrNotFound 的错误。
func dispatchByRunIDTx(ctx context.Context, tx *sql.Tx, runID string) (Dispatch, error) {
	d, err := scanDispatch(tx.QueryRowContext(ctx,
		`SELECT `+dispatchColumnsExtended+` FROM dispatches WHERE run_id = ?`, runID))
	if errors.Is(err, sql.ErrNoRows) {
		return Dispatch{}, fmt.Errorf("%w: 下发记录 %s", ErrNotFound, runID)
	}
	return d, err
}

// archiveTaskByIDTx 按档案标识读取任务，不存在时返回包装 ErrNotFound 的错误。
func archiveTaskByIDTx(ctx context.Context, q sqlRowQuerier, taskID string) (ArchiveTask, error) {
	t, err := scanArchiveTask(q.QueryRowContext(ctx,
		`SELECT `+archiveTaskColumns+` FROM archive_tasks WHERE task_id = ?`, taskID))
	if errors.Is(err, sql.ErrNoRows) {
		return ArchiveTask{}, fmt.Errorf("%w: 档案任务 %s", ErrNotFound, taskID)
	}
	return t, err
}

// scanTaskReview 按列清单顺序读取一行评价。
func scanTaskReview(s rowScanner) (TaskReview, error) {
	var (
		out              TaskReview
		counts, userCorr int
		voided, eff      int
		criteriaJSON     string
		evidenceJSON     string
	)
	if err := s.Scan(&out.ReviewID, &out.TaskID, &out.RunID, &out.WorkspacePath, &out.Revision,
		&out.PreviousReviewID, &out.IdempotencyKey, &out.Executor, &out.Tier, &out.Coord,
		&out.ModelSource, &out.ModelID, &out.Reasoning, &out.ExecutionStatus,
		&out.DeliveryStatus, &out.ReviewStatus, &out.Grade, &counts, &out.Responsibility,
		&out.Remediation, &out.RemediationRounds, &out.RemediationFilesChanged,
		&out.RemediationElapsedSec, &out.ReviewerKind, &out.ReviewerID, &out.ReviewerVersion,
		&userCorr, &voided, &out.VoidReason, &criteriaJSON, &evidenceJSON, &out.Summary,
		&out.Notes, &out.CreatedAt, &out.UpdatedAt, &out.SupersededAt, &eff); err != nil {
		return TaskReview{}, fmt.Errorf("读取 task_reviews 行: %w", err)
	}
	out.CountsTowardSample = counts != 0
	out.IsUserCorrection = userCorr != 0
	out.Voided = voided != 0
	out.Effective = eff != 0
	if strings.TrimSpace(criteriaJSON) != "" && criteriaJSON != archiveEmptyArray {
		if err := json.Unmarshal([]byte(criteriaJSON), &out.Criteria); err != nil {
			return TaskReview{}, fmt.Errorf("解析评价验收项 %s: %w", out.ReviewID, err)
		}
	}
	if strings.TrimSpace(evidenceJSON) != "" && evidenceJSON != reviewEvidenceJSONNull {
		var ev ReviewEvidence
		if err := json.Unmarshal([]byte(evidenceJSON), &ev); err != nil {
			return TaskReview{}, fmt.Errorf("解析评价证据 %s: %w", out.ReviewID, err)
		}
		out.Evidence = &ev
	}
	return out, nil
}

// reviewByIDTx 按评价标识读取一行评价。
func reviewByIDTx(ctx context.Context, q sqlRowQuerier, reviewID string) (TaskReview, error) {
	rec, err := scanTaskReview(q.QueryRowContext(ctx,
		`SELECT `+taskReviewColumns+` FROM task_reviews WHERE review_id = ?`, reviewID))
	if errors.Is(err, sql.ErrNoRows) {
		return TaskReview{}, fmt.Errorf("%w: 评价 %s", ErrNotFound, reviewID)
	}
	return rec, err
}

// reviewByIdempotencyKeyTx 按工作区与幂等键读取既有评价。
func reviewByIdempotencyKeyTx(ctx context.Context, q sqlRowQuerier, workspacePath, key string) (TaskReview, error) {
	rec, err := scanTaskReview(q.QueryRowContext(ctx,
		`SELECT `+taskReviewColumns+` FROM task_reviews WHERE workspace_path = ? AND idempotency_key = ?`,
		workspacePath, key))
	if errors.Is(err, sql.ErrNoRows) {
		return TaskReview{}, fmt.Errorf("%w: 评价幂等键 %s", ErrNotFound, key)
	}
	return rec, err
}

// effectiveReviewTx 返回该运行当前的有效评价；没有有效版本时返回 ok=false 且无错误。
func effectiveReviewTx(ctx context.Context, q sqlRowQuerier, runID string) (TaskReview, bool, error) {
	rec, err := scanTaskReview(q.QueryRowContext(ctx,
		`SELECT `+taskReviewColumns+` FROM task_reviews WHERE run_id = ? AND effective = 1`, runID))
	if errors.Is(err, sql.ErrNoRows) {
		return TaskReview{}, false, nil
	}
	if err != nil {
		return TaskReview{}, false, err
	}
	return rec, true, nil
}

func (r *taskReviewRepo) Get(ctx context.Context, reviewID string) (TaskReview, error) {
	return reviewByIDTx(ctx, r.db, reviewID)
}

// ListByRun 按修订版本升序返回该运行的全部历史版本，包含已被替换的版本。
func (r *taskReviewRepo) ListByRun(ctx context.Context, runID string) ([]TaskReview, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+taskReviewColumns+` FROM task_reviews WHERE run_id = ?
		 ORDER BY revision ASC, review_id ASC`, runID)
	if err != nil {
		return nil, fmt.Errorf("查询 task_reviews %s: %w", runID, err)
	}
	defer rows.Close()
	var list []TaskReview
	for rows.Next() {
		rec, scanErr := scanTaskReview(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		list = append(list, rec)
	}
	return list, rows.Err()
}

// Effective 返回该运行当前的有效评价；未评价或已撤回且无有效版本时返回 ErrNotFound。
func (r *taskReviewRepo) Effective(ctx context.Context, runID string) (TaskReview, error) {
	rec, ok, err := effectiveReviewTx(ctx, r.db, runID)
	if err != nil {
		return TaskReview{}, err
	}
	if !ok {
		return TaskReview{}, fmt.Errorf("%w: 运行 %s 无有效评价", ErrNotFound, runID)
	}
	return rec, nil
}
