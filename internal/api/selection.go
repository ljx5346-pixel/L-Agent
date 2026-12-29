package api

import "encoding/json"

// 任务形态取值，区分清单任务与独立任务。
const (
	// TaskKindList 表示归属任务清单（listId + taskId/sliceId）的任务。
	TaskKindList = "list"
	// TaskKindStandalone 表示无清单归属、使用独立 taskUid 的任务。
	TaskKindStandalone = "standalone"
)

// 选型模式取值。
const (
	// SelectionModeAuto 表示由服务端按策略与有效样本自动选型。
	SelectionModeAuto = "auto"
	// SelectionModeManual 表示用户经独立鉴权入口手动指定模型/档位并留痕。
	SelectionModeManual = "manual"
	// SelectionModeLegacy 表示历史兼容记录，未经过新选型引擎。
	SelectionModeLegacy = "legacy"
)

// 手动选型鉴权来源取值（仅服务端写入，绝不接受请求声明授予权限）。
const (
	SelectionAuthAgent           = "main_agent"
	SelectionAuthNone            = ""
	SelectionAuthUserInstruction = "user_instruction"
	SelectionAuthUserDesktop     = "user_desktop"
	SelectionAuthUserCLI         = "user_cli"
	SelectionAuthPolicyDefault   = "policy_default"
)

// 任务重要性、难度与风险等级取值。
const (
	TaskImportanceLow      = "low"
	TaskImportanceNormal   = "normal"
	TaskImportanceHigh     = "high"
	TaskImportanceCritical = "critical"

	TaskDifficultyTrivial = "trivial"
	TaskDifficultyLow     = "low"
	TaskDifficultyMedium  = "medium"
	TaskDifficultyHigh    = "high"
	TaskDifficultyExtreme = "extreme"

	TaskRiskLow      = "low"
	TaskRiskNormal   = "normal"
	TaskRiskHigh     = "high"
	TaskRiskCritical = "critical"
)

// 验证方式取值。
const (
	VerificationModeNone      = "none"
	VerificationModeBuild     = "build"
	VerificationModeStatic    = "static"
	VerificationModeAutomated = "automated"
	VerificationModeManual    = "manual"
	VerificationModeBrowser   = "browser"
	VerificationModeMixed     = "mixed"
)

// 评分来源取值；前三项与 store.ScoreSource* 保持一致。
const (
	MetricScoreSourceMeasured  = "measured"
	MetricScoreSourceUserGiven = "user_given"
	MetricScoreSourceFolded    = "folded"
	MetricScoreSourceEstimated = "estimated"
	MetricScoreSourceUnknown   = "unknown"
	MetricScoreSourceMissing   = "missing"
)

// 交付状态取值，与执行状态（Status）及评价状态（ReviewStatus）相互独立。
const (
	// DeliveryOutcomeUnknown 表示未确认或历史记录缺省，不推定通过。
	DeliveryOutcomeUnknown = ""
	// DeliveryOutcomeDone 表示验收范围内的交付已全部完成。
	DeliveryOutcomeDone = "done"
	// DeliveryOutcomePartial 表示执行已结束，但交付仅部分完成。
	DeliveryOutcomePartial = "partial"
	// DeliveryOutcomeBlocked 表示因外部或前置条件阻塞未能完成交付。
	DeliveryOutcomeBlocked = "blocked"
	// DeliveryOutcomeFailed 表示交付失败。
	DeliveryOutcomeFailed = "failed"
)

// 评价状态取值，用于明确区分未评价、已评价、用户纠正与已撤销。
const (
	// ReviewStatusUnreviewed 表示尚未评价；不得与通过混淆。
	ReviewStatusUnreviewed = "unreviewed"
	// ReviewStatusReviewed 表示已完成验收评价。
	ReviewStatusReviewed = "reviewed"
	// ReviewStatusCorrected 表示用户已提交纠正版本。
	ReviewStatusCorrected = "corrected"
	// ReviewStatusVoided 表示该评价已撤销/作废，不计入有效样本。
	ReviewStatusVoided = "voided"
)

// 评价等级取值。
const (
	ReviewGradeA = "A"
	ReviewGradeB = "B"
	ReviewGradeC = "C"
	ReviewGradeD = "D"
	ReviewGradeE = "E"
	// ReviewGradeN 表示不计入模型能力样本（未评价、限流、取消、上游问题等）。
	ReviewGradeN = "N"
)

// 评价者类别取值。
const (
	ReviewerKindMainAgent = "main_agent"
	ReviewerKindUser      = "user"
	ReviewerKindSystem    = "system"
	ReviewerKindAutomated = "automated"
)

// 责任归因取值，决定结果是否计入模型能力样本及后续补救策略。
const (
	AttributionUnknown   = "unknown"
	AttributionModel     = "model"
	AttributionSpec      = "spec"
	AttributionRateLimit = "rate_limit"
	AttributionUpstream  = "upstream"
	AttributionCancelled = "cancelled"
	AttributionTimeout   = "timeout"
	AttributionTooling   = "tooling"
)

// 补救与重选动作取值。
const (
	RetryActionNone           = "none"
	RetryActionReworkSameTier = "rework_same_tier"
	RetryActionSwitchChannel  = "switch_channel"
	RetryActionEscalateTier   = "escalate_tier"
	RetryActionReturnSpec     = "return_spec"
	RetryActionManualTakeover = "manual_takeover"
	RetryActionAbort          = "abort"
)

// 候选排除原因码。
const (
	ExclusionReasonNotReady          = "not_ready"
	ExclusionReasonDisabled          = "disabled"
	ExclusionReasonStopped           = "stopped"
	ExclusionReasonMissingCapability = "missing_capability"
	ExclusionReasonBelowThreshold    = "below_threshold"
	ExclusionReasonOverBudget        = "over_budget"
	ExclusionReasonDominated         = "dominated"
	ExclusionReasonMissingCost       = "missing_cost"
	ExclusionReasonMissingScore      = "missing_score"
	ExclusionReasonMissingVersion    = "missing_version"
	ExclusionReasonExcludedByPolicy  = "excluded_by_policy"
	ExclusionReasonExcludedByRetry   = "excluded_by_retry"
	ExclusionReasonRateLimited       = "rate_limited"
	ExclusionReasonManualDenied      = "manual_denied"
)

// MetricValue 表示一项带来源与已知状态的指标分值。
// Value 为 nil 且 Known 为 false 表示未填/缺分，与 Known 为 true 且 *Value == 0 的零值明确区分。
type MetricValue struct {
	Value      *float64 `json:"value,omitempty"`
	Known      bool     `json:"known"`
	Source     string   `json:"source,omitempty"`
	SourceNote string   `json:"sourceNote,omitempty"`
	UpdatedAt  int64    `json:"updatedAt,omitempty"`
}

// RelativeCost 表示归一化相对成本（正小数），同时保留旧整数价格原值而不继承旧额度或刷新周期。
type RelativeCost struct {
	// Amount 为正小数相对成本；nil 表示尚未配置或未知。
	Amount *float64 `json:"amount,omitempty"`
	// Known 明确标识相对成本是否已知，避免与零值混淆。
	Known bool `json:"known"`
	// Unit 描述相对成本口径（如基准总量 100 下的单位）。
	Unit string `json:"unit,omitempty"`
	// LegacyPrice 保留旧 executor_scores.price 的原始整数值，仅作映射溯源。
	LegacyPrice *int   `json:"legacyPrice,omitempty"`
	Source      string `json:"source,omitempty"`
	SourceNote  string `json:"sourceNote,omitempty"`
}

// TaskIdentity 区分独立任务、清单任务、清单内编号与单次运行身份。
type TaskIdentity struct {
	// TaskUID 是跨项目用户级稳定任务标识；独立任务各自独立，清单任务按工作区+清单+任务编号归组。
	TaskUID string `json:"taskUid,omitempty"`
	// TaskKind 取 list 或 standalone。
	TaskKind      string `json:"taskKind,omitempty"`
	WorkspacePath string `json:"workspacePath,omitempty"`
	ProjectName   string `json:"projectName,omitempty"`
	// ListID 是清单编号（兼容旧 listId）；独立任务为空。
	ListID string `json:"listId,omitempty"`
	// TaskID 是清单内任务编号（新术语）；独立任务为空。
	TaskID string `json:"taskId,omitempty"`
	// SliceID 是旧切片编号（兼容旧 sliceId）。
	SliceID string `json:"sliceId,omitempty"`
	// TaskKey 是兼容标识「项目名/清单编号/切片编号」或独立任务键。
	TaskKey string `json:"taskKey,omitempty"`
	// RunID 是单次运行的唯一标识。
	RunID string `json:"runId,omitempty"`
	// ParentRunID 在返工、接力或重选时指向上一次运行。
	ParentRunID string `json:"parentRunId,omitempty"`
	// Attempt 是该任务第几次运行，从 1 开始；0 表示旧记录未填。
	Attempt int `json:"attempt,omitempty"`
	// LegacyIDFormat 标识是否来自旧清单/旧记录格式。
	LegacyIDFormat bool `json:"legacyIdFormat,omitempty"`
}

// CanonicalItemID 返回清单内任务编号，优先取新 TaskID，缺省时回退到旧 SliceID。
func (id TaskIdentity) CanonicalItemID() string {
	if id.TaskID != "" {
		return id.TaskID
	}
	return id.SliceID
}

// DelegationSnapshot 保存单次运行对应的委派正文、技术栈、依赖、参考文件及验收条件快照。
type DelegationSnapshot struct {
	Prompt         string   `json:"prompt,omitempty"`
	PromptFile     string   `json:"promptFile,omitempty"`
	PromptHash     string   `json:"promptHash,omitempty"`
	PromptBytes    *int     `json:"promptBytes,omitempty"`
	ListFile       string   `json:"listFile,omitempty"`
	ListTitle      string   `json:"listTitle,omitempty"`
	DetailFile     string   `json:"detailFile,omitempty"`
	DetailArchived bool     `json:"detailArchived,omitempty"`
	TechStack      []string `json:"techStack,omitempty"`
	FilesScope     []string `json:"filesScope,omitempty"`
	ReadFiles      []string `json:"readFiles,omitempty"`
	Dependencies   []string `json:"dependencies,omitempty"`
	Acceptance     []string `json:"acceptance,omitempty"`
	CapturedAt     int64    `json:"capturedAt,omitempty"`
}

// TaskFacts 描述主 Agent 提交的客观任务特征，供服务端按策略选型。
// 所有可空字段用指针区分未填（nil）与显式零值/false；本结构不包含任何手动选型或绕过授权字段。
type TaskFacts struct {
	Category             string          `json:"category,omitempty"`
	TaskType             string          `json:"taskType,omitempty"`
	TechStack            []string        `json:"techStack,omitempty"`
	Complexity           *float64        `json:"complexity,omitempty"`
	Difficulty           string          `json:"difficulty,omitempty"`
	Granularity          *int            `json:"granularity,omitempty"`
	Importance           string          `json:"importance,omitempty"`
	ScopeFileCount       *int            `json:"scopeFileCount,omitempty"`
	CrossModule          *bool           `json:"crossModule,omitempty"`
	HasReferenceImpl     *bool           `json:"hasReferenceImpl,omitempty"`
	ReferenceFiles       []string        `json:"referenceFiles,omitempty"`
	Dependencies         []string        `json:"dependencies,omitempty"`
	RequiredCapabilities []string        `json:"requiredCapabilities,omitempty"`
	AcceptanceCriteria   []string        `json:"acceptanceCriteria,omitempty"`
	VerificationMode     string          `json:"verificationMode,omitempty"`
	VerificationStrict   *bool           `json:"verificationStrict,omitempty"`
	RiskLevel            string          `json:"riskLevel,omitempty"`
	SpecClarity          *float64        `json:"specClarity,omitempty"`
	DelegationNote       string          `json:"delegationNote,omitempty"`
	Tags                 []string        `json:"tags,omitempty"`
	Extra                json.RawMessage `json:"extra,omitempty"`
}

// ModelCandidateKey 唯一标识一个参与选型或归档统计的执行器/渠道/账号/版本档位候选。
type ModelCandidateKey struct {
	Executor    string `json:"executor,omitempty"`
	Provider    string `json:"provider,omitempty"`
	AccountID   string `json:"accountId,omitempty"`
	ModelFamily string `json:"modelFamily,omitempty"`
	ModelID     string `json:"modelId,omitempty"`
	TierName    string `json:"tierName,omitempty"`
	Reasoning   string `json:"reasoning,omitempty"`
	Version     string `json:"version,omitempty"`
	Coord       string `json:"coord,omitempty"`
}

// EffectiveSampleSummary 汇总某个候选在匹配条件下的历史有效样本。
type EffectiveSampleSummary struct {
	RawCount         int     `json:"rawCount"`
	AttributedCount  int     `json:"attributedCount"`
	EffectiveSamples float64 `json:"effectiveSamples"`
	DistinctTasks    int     `json:"distinctTasks"`
	PassCount        float64 `json:"passCount"`
	FailCount        float64 `json:"failCount"`
	PartialCount     float64 `json:"partialCount"`
	NetPassRatio     float64 `json:"netPassRatio"`
	BucketLabel      string  `json:"bucketLabel,omitempty"`
	MaxCorrection    float64 `json:"maxCorrection"`
	Sufficient       bool    `json:"sufficient"`
	// AsOfMs 是取样时间截止点（Unix 毫秒），避免历史复算发生未来数据泄漏。
	AsOfMs int64 `json:"asOfMs,omitempty"`
}

// ScoreCorrectionDetail 记录历史反馈修正的基分、限幅前后修正量与证据链。
type ScoreCorrectionDetail struct {
	BaseScore      float64                `json:"baseScore"`
	Delta          float64                `json:"delta"`
	AdjustedScore  float64                `json:"adjustedScore"`
	Clamped        bool                   `json:"clamped"`
	Samples        EffectiveSampleSummary `json:"samples"`
	DecayApplied   bool                   `json:"decayApplied"`
	ScopeKey       string                 `json:"scopeKey,omitempty"`
	EvidenceRunIDs []string               `json:"evidenceRunIds,omitempty"`
	RevisionRefs   []string               `json:"revisionRefs,omitempty"`
	Reason         string                 `json:"reason,omitempty"`
	PolicyVersion  int                    `json:"policyVersion,omitempty"`
}

// CandidateDecision 记录单个候选档位在一次选型中的评估结果与逐项依据。
type CandidateDecision struct {
	Candidate        ModelCandidateKey      `json:"candidate"`
	Eligible         bool                   `json:"eligible"`
	ExcludedReasons  []string               `json:"excludedReasons,omitempty"`
	ExclusionDetails []string               `json:"exclusionDetails,omitempty"`
	Readiness        string                 `json:"readiness,omitempty"`
	Cost             RelativeCost           `json:"cost"`
	BaseScore        *float64               `json:"baseScore,omitempty"`
	ScoreKnown       bool                   `json:"scoreKnown"`
	EstimatedUsed    bool                   `json:"estimatedUsed"`
	MissingMetrics   []string               `json:"missingMetrics,omitempty"`
	MetricSources    map[string]string      `json:"metricSources,omitempty"`
	Correction       *ScoreCorrectionDetail `json:"correction,omitempty"`
	FinalScore       *float64               `json:"finalScore,omitempty"`
	Threshold        *float64               `json:"threshold,omitempty"`
	Budget           *float64               `json:"budget,omitempty"`
	ValueRatio       *float64               `json:"valueRatio,omitempty"`
	Rank             int                    `json:"rank,omitempty"`
	DominatedBy      string                 `json:"dominatedBy,omitempty"`
	Reason           string                 `json:"reason,omitempty"`
}

// SelectionDecisionSnapshot 固化一次选型或只读模拟的完整快照。
// 用户指派依据由主 Agent 转述，区别于已验证的桌面连接。
type SelectionDecisionSnapshot struct {
	DecisionID         string              `json:"decisionId,omitempty"`
	RunID              string              `json:"runId,omitempty"`
	TaskUID            string              `json:"taskUid,omitempty"`
	SelectionMode      string              `json:"selectionMode,omitempty"`
	Authorized         bool                `json:"authorized,omitempty"`
	AuthSource         string              `json:"authSource,omitempty"`
	AuthNote           string              `json:"authNote,omitempty"`
	ManualOverride     bool                `json:"manualOverride,omitempty"`
	PolicyVersion      int                 `json:"policyVersion,omitempty"`
	PolicyHash         string              `json:"policyHash,omitempty"`
	DecidedAt          int64               `json:"decidedAt,omitempty"`
	AsOfMs             int64               `json:"asOfMs,omitempty"`
	Selected           *ModelCandidateKey  `json:"selected,omitempty"`
	SelectedBaseScore  *float64            `json:"selectedBaseScore,omitempty"`
	SelectedDelta      *float64            `json:"selectedDelta,omitempty"`
	SelectedFinalScore *float64            `json:"selectedFinalScore,omitempty"`
	SelectedCost       *RelativeCost       `json:"selectedCost,omitempty"`
	Threshold          *float64            `json:"threshold,omitempty"`
	Budget             *float64            `json:"budget,omitempty"`
	Escalated          bool                `json:"escalated,omitempty"`
	EscalationCap      *float64            `json:"escalationCap,omitempty"`
	FallbackUsed       bool                `json:"fallbackUsed,omitempty"`
	NoCandidateReason  string              `json:"noCandidateReason,omitempty"`
	Reason             string              `json:"reason,omitempty"`
	TaskFactsSnapshot  *TaskFacts          `json:"taskFactsSnapshot,omitempty"`
	Candidates         []CandidateDecision `json:"candidates,omitempty"`
	LegacyCoord        string              `json:"legacyCoord,omitempty"`
	Replayed           bool                `json:"replayed,omitempty"`
}

// VerifyCommandEvidence 记录单条客观验证命令及其退出码。
type VerifyCommandEvidence struct {
	Cmd      string `json:"cmd"`
	ExitCode *int   `json:"exitCode,omitempty"`
	Summary  string `json:"summary,omitempty"`
}

// ReviewCriterionResult 记录主 Agent 或用户对单个验收条件的判定。
// Passed 为 nil 表示未评价/未验证，区别于 false 不通过。
type ReviewCriterionResult struct {
	Criterion string `json:"criterion"`
	Passed    *bool  `json:"passed,omitempty"`
	Evidence  string `json:"evidence,omitempty"`
	Note      string `json:"note,omitempty"`
}

// ReviewEvidence 保存一次运行关联的客观验收证据。
type ReviewEvidence struct {
	BuildPassed    *bool                   `json:"buildPassed,omitempty"`
	TestsPassed    *bool                   `json:"testsPassed,omitempty"`
	VerifyCommands []VerifyCommandEvidence `json:"verifyCommands,omitempty"`
	FilesChanged   []string                `json:"filesChanged,omitempty"`
	ExitCode       *int                    `json:"exitCode,omitempty"`
	ElapsedSec     *float64                `json:"elapsedSec,omitempty"`
	LogExcerpt     string                  `json:"logExcerpt,omitempty"`
	ArtifactRefs   []string                `json:"artifactRefs,omitempty"`
}

// TaskReviewRecord 保存某次运行的验收评价、修订版本、责任归因与证据。
// ExecutionStatus、DeliveryStatus 与 ReviewStatus 三者独立，可同时表达执行成功、交付部分完成与未评价。
type TaskReviewRecord struct {
	ReviewID           string                  `json:"reviewId,omitempty"`
	Revision           int                     `json:"revision,omitempty"`
	PreviousReviewID   string                  `json:"previousReviewId,omitempty"`
	IdempotencyKey     string                  `json:"idempotencyKey,omitempty"`
	RunID              string                  `json:"runId"`
	TaskUID            string                  `json:"taskUid,omitempty"`
	ActualCandidate    *ModelCandidateKey      `json:"actualCandidate,omitempty"`
	ExecutionStatus    string                  `json:"executionStatus,omitempty"`
	DeliveryStatus     string                  `json:"deliveryStatus,omitempty"`
	ReviewStatus       string                  `json:"reviewStatus,omitempty"`
	Grade              string                  `json:"grade,omitempty"`
	CountsTowardSample *bool                   `json:"countsTowardSample,omitempty"`
	Responsibility     string                  `json:"responsibility,omitempty"`
	Remediation        string                  `json:"remediation,omitempty"`
	ReviewerKind       string                  `json:"reviewerKind,omitempty"`
	ReviewerID         string                  `json:"reviewerId,omitempty"`
	IsUserCorrection   bool                    `json:"isUserCorrection,omitempty"`
	Voided             bool                    `json:"voided,omitempty"`
	VoidReason         string                  `json:"voidReason,omitempty"`
	Criteria           []ReviewCriterionResult `json:"criteria,omitempty"`
	Evidence           *ReviewEvidence         `json:"evidence,omitempty"`
	Summary            string                  `json:"summary,omitempty"`
	Notes              string                  `json:"notes,omitempty"`
	CreatedAt          int64                   `json:"createdAt,omitempty"`
	UpdatedAt          int64                   `json:"updatedAt,omitempty"`
	SupersededAt       int64                   `json:"supersededAt,omitempty"`
}

// IsEvaluated 返回该记录是否为有效的已评价或已纠正状态（排除未评价与已撤销）。
func (r TaskReviewRecord) IsEvaluated() bool {
	if r.Voided {
		return false
	}
	return r.ReviewStatus == ReviewStatusReviewed || r.ReviewStatus == ReviewStatusCorrected
}

// TaskReviewSubmitParams 是提交验收评价、修订、纠正或撤销的通用入参。
type TaskReviewSubmitParams struct {
	WorkspacePath    string                  `json:"workspacePath,omitempty"`
	RunID            string                  `json:"runId"`
	IdempotencyKey   string                  `json:"idempotencyKey,omitempty"`
	DeliveryStatus   string                  `json:"deliveryStatus,omitempty"`
	Grade            string                  `json:"grade,omitempty"`
	Responsibility   string                  `json:"responsibility,omitempty"`
	Remediation      string                  `json:"remediation,omitempty"`
	ReviewerKind     string                  `json:"reviewerKind,omitempty"`
	ReviewerID       string                  `json:"reviewerId,omitempty"`
	Criteria         []ReviewCriterionResult `json:"criteria,omitempty"`
	Evidence         *ReviewEvidence         `json:"evidence,omitempty"`
	Summary          string                  `json:"summary,omitempty"`
	Notes            string                  `json:"notes,omitempty"`
	ActualCandidate  *ModelCandidateKey      `json:"actualCandidate,omitempty"`
	CorrectsReviewID string                  `json:"correctsReviewId,omitempty"`
	Void             bool                    `json:"void,omitempty"`
	VoidReason       string                  `json:"voidReason,omitempty"`
}
