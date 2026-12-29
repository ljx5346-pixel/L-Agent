package api

import "encoding/json"

// 选型策略版本、任务档案检索、榜单、评价修订、手动例外、重选与只读模拟的 RPC 方法与载体。
// 本文件只描述契约与参数边界，权限校验与取样时点判定一律由服务端按连接身份与历史数据完成。
const (
	// ClientMCP 是 MCP 桥接进程的命名管道客户端类型，仅允许工作区内的查询与受限主 Agent 评价，
	// 不得被当作桌面端用户授权。
	ClientMCP = "mcp"
	// SelectionMaxRankLimit 是榜单单次可返回的最大行数，超过即拒绝而非截断。
	SelectionMaxRankLimit = 200
	// SelectionMaxReplayLimit 是只读模拟单次复算的最大运行数。
	SelectionMaxReplayLimit = 200
	// SelectionMaxChangeNoteLen 是策略变更说明的最大长度（按码点计）。
	SelectionMaxChangeNoteLen = 500
	// SelectionMaxUpdatedByLen 是策略更新者的最大长度（按码点计）。
	SelectionMaxUpdatedByLen = 100
	// SelectionMaxQueryTextLen 是类别、技术栈、版本等过滤词的最大长度（按码点计）。
	SelectionMaxQueryTextLen = 120
	// SelectionDefaultRankLimit 是榜单未指定 limit 时的返回行数。
	SelectionDefaultRankLimit = 50
)

// 方法描述符。
var (
	SelectionPolicyList = Method[Empty, SelectionPolicyListResult]{"selection.policy.list"}
	SelectionPolicyGet  = Method[SelectionPolicyGetParams, SelectionPolicyVersionItem]{"selection.policy.get"}
	SelectionPolicySave = Method[SelectionPolicySaveParams, SelectionPolicyVersionItem]{"selection.policy.save"}

	SelectionArchiveList = Method[SelectionArchiveListParams, SelectionArchiveListResult]{"selection.archive.list"}
	SelectionArchiveGet  = Method[SelectionArchiveGetParams, SelectionArchiveDetail]{"selection.archive.get"}

	SelectionDecisionGet = Method[SelectionDecisionGetParams, SelectionDecisionDetail]{"selection.decision.get"}
	SelectionRanks       = Method[SelectionRanksParams, SelectionRanksResult]{"selection.ranks"}
	SelectionReplay      = Method[SelectionReplayRPCParams, SelectionReplayRPCResult]{"selection.replay"}

	TaskReviewSubmit = Method[SelectionReviewSubmitParams, TaskReviewRecord]{"task.review.submit"}
	TaskReselect     = Method[TaskReselectParams, TaskReselectResult]{"task.reselect"}
	TaskSubmitManual = Method[TaskSubmitManualParams, TaskRecord]{"task.submit_manual"}
)

// SelectionPolicyVersionItem 是一个带版本号的选型策略配置。
type SelectionPolicyVersionItem struct {
	Version    int                   `json:"version"`
	UpdatedAt  int64                 `json:"updatedAt,omitempty"`
	PolicyHash string                `json:"policyHash,omitempty"`
	Policy     SelectionPolicyConfig `json:"policy"`
}

// SelectionPolicyListResult 是 selection.policy.list 的返回结果，按版本号倒序。
type SelectionPolicyListResult struct {
	Versions []SelectionPolicyVersionItem `json:"versions"`
}

// SelectionPolicyGetParams 按版本号读取策略；version 为 0 表示最新已提交版本。
type SelectionPolicyGetParams struct {
	Version int `json:"version,omitempty"`
}

// SelectionPolicySaveParams 保存一个新的选型策略版本。
// IdempotencyKey 为写入幂等键；内容与最新版本一致时不新增版本，直接返回既有版本。
type SelectionPolicySaveParams struct {
	Policy         SelectionPolicyConfig `json:"policy"`
	IdempotencyKey string                `json:"idempotencyKey,omitempty"`
	UpdatedBy      string                `json:"updatedBy,omitempty"`
	ChangeNote     string                `json:"changeNote,omitempty"`
}

// SelectionArchiveListParams 是跨项目任务档案检索的过滤与分页参数；workspacePath 留空表示不限定项目。
type SelectionArchiveListParams struct {
	ListOnly      bool   `json:"listOnly,omitempty"`
	WorkspacePath string `json:"workspacePath,omitempty"`
	Category      string `json:"category,omitempty"`
	Stack         string `json:"stack,omitempty"`
	Version       string `json:"version,omitempty"`
	// ListID 为空表示不按清单过滤；等于 standalone 时只取独立任务。
	ListID        string `json:"listId,omitempty"`
	CreatedAfter  int64  `json:"createdAfter,omitempty"`
	CreatedBefore int64  `json:"createdBefore,omitempty"`
	Offset        int    `json:"offset,omitempty"`
	Limit         int    `json:"limit,omitempty"`
}

// SelectionArchiveItem 是任务档案列表中的一条任务摘要。
type SelectionArchiveItem struct {
	LatestTier    string `json:"latestTier,omitempty"`
	LatestStatus  string `json:"latestStatus,omitempty"`
	ListedModel   string `json:"listedModel,omitempty"`
	ListedStatus  string `json:"listedStatus,omitempty"`
	ListPath      string `json:"listPath,omitempty"`
	TaskUID       string `json:"taskUid"`
	WorkspacePath string `json:"workspacePath,omitempty"`
	ListID        string `json:"listId,omitempty"`
	TaskID        string `json:"taskId,omitempty"`
	TaskNo        string `json:"taskNo,omitempty"`
	Title         string `json:"title,omitempty"`
	Kind          string `json:"kind,omitempty"`
	Category      string `json:"category,omitempty"`
	Stack         string `json:"stack,omitempty"`
	Version       string `json:"version,omitempty"`
	CreatedAt     int64  `json:"createdAt,omitempty"`
	UpdatedAt     int64  `json:"updatedAt,omitempty"`
}

// SelectionArchiveListResult 是任务档案检索的分页结果。
type SelectionArchiveListResult struct {
	Items  []SelectionArchiveItem `json:"items"`
	Total  int                    `json:"total"`
	Offset int                    `json:"offset"`
	Limit  int                    `json:"limit"`
}

// SelectionArchiveGetParams 按任务档案标识取回跨项目档案详情。
type SelectionArchiveGetParams struct {
	TaskUID string `json:"taskUid"`
}

// SelectionArchiveInvocation 是一次运行的委派原文快照。
type SelectionArchiveInvocation struct {
	RunID      string `json:"runId,omitempty"`
	RequestID  string `json:"requestId,omitempty"`
	SourcePath string `json:"sourcePath,omitempty"`
	Prompt     string `json:"prompt,omitempty"`
	Executor   string `json:"executor,omitempty"`
	Tier       string `json:"tier,omitempty"`
	Coord      string `json:"coord,omitempty"`
	RecordedAt int64  `json:"recordedAt,omitempty"`
}

// SelectionArchiveDecision 是一次运行的决策快照版本；Snapshot 是 chosen_json 解析后的决策。
type SelectionArchiveDecision struct {
	RunID          string                     `json:"runId,omitempty"`
	Revision       int                        `json:"revision"`
	PolicyVersion  string                     `json:"policyVersion,omitempty"`
	ManualOverride bool                       `json:"manualOverride,omitempty"`
	Reason         string                     `json:"reason,omitempty"`
	DecidedAt      int64                      `json:"decidedAt,omitempty"`
	RecordedAt     int64                      `json:"recordedAt,omitempty"`
	Snapshot       *SelectionDecisionSnapshot `json:"snapshot,omitempty"`
	CostJSON       json.RawMessage            `json:"costJson,omitempty"`
}

// SelectionArchiveRun 是一次运行及其委派、决策与有效评价。
type SelectionArchiveRun struct {
	RunID        string                       `json:"runId"`
	TaskUID      string                       `json:"taskUid,omitempty"`
	RequestID    string                       `json:"requestId,omitempty"`
	Executor     string                       `json:"executor,omitempty"`
	Tier         string                       `json:"tier,omitempty"`
	Coord        string                       `json:"coord,omitempty"`
	ModelSource  string                       `json:"modelSource,omitempty"`
	ModelID      string                       `json:"modelId,omitempty"`
	Reasoning    string                       `json:"reasoning,omitempty"`
	Status       string                       `json:"status,omitempty"`
	ResultStatus string                       `json:"resultStatus,omitempty"`
	ExitCode     int                          `json:"exitCode"`
	FilesChanged int                          `json:"filesChanged"`
	ErrorMessage string                       `json:"errorMessage,omitempty"`
	StartedAt    int64                        `json:"startedAt,omitempty"`
	FinishedAt   int64                        `json:"finishedAt,omitempty"`
	ElapsedSec   float64                      `json:"elapsedSec,omitempty"`
	Invocations  []SelectionArchiveInvocation `json:"invocations,omitempty"`
	Decisions    []SelectionArchiveDecision   `json:"decisions,omitempty"`
	Review       *TaskReviewRecord            `json:"review,omitempty"`
}

// SelectionArchiveDetail 是跨项目任务档案详情，含历次运行、委派原文、决策快照与有效评价。
type SelectionArchiveDetail struct {
	Task  SelectionArchiveItem  `json:"task"`
	Runs  []SelectionArchiveRun `json:"runs"`
	Total int                   `json:"total"`
}

// SelectionDecisionGetParams 按运行查询决策证据；工作区用于限定访问范围。
type SelectionDecisionGetParams struct {
	WorkspacePath string `json:"workspacePath"`
	RunID         string `json:"runId"`
}

// SelectionDecisionDetail 是一次运行的决策、委派与评价证据。
// Frozen 为 false 表示该运行没有新选型快照，属于历史兼容记录。
type SelectionDecisionDetail struct {
	RunID         string                     `json:"runId"`
	TaskUID       string                     `json:"taskUid,omitempty"`
	TaskKind      string                     `json:"taskKind,omitempty"`
	TaskID        string                     `json:"taskId,omitempty"`
	WorkspacePath string                     `json:"workspacePath,omitempty"`
	Status        string                     `json:"status,omitempty"`
	ResultStatus  string                     `json:"resultStatus,omitempty"`
	SelectionMode string                     `json:"selectionMode,omitempty"`
	Frozen        bool                       `json:"frozen"`
	Decision      *SelectionDecisionSnapshot `json:"decision,omitempty"`
	Delegation    *DelegationSnapshot        `json:"delegation,omitempty"`
	Review        *TaskReviewRecord          `json:"review,omitempty"`
	ReviewHistory []TaskReviewRecord         `json:"reviewHistory,omitempty"`
}

// SelectionRanksParams 是三类榜单的查询参数；board 取 capability、track_record 或 value。
type SelectionRanksParams struct {
	Board         string `json:"board,omitempty"`
	WorkspacePath string `json:"workspacePath,omitempty"`
	Category      string `json:"category,omitempty"`
	Stack         string `json:"stack,omitempty"`
	Version       string `json:"version,omitempty"`
	PolicyVersion *int   `json:"policyVersion,omitempty"`
	AsOfMs        *int64 `json:"asOfMs,omitempty"`
	Offset        int    `json:"offset,omitempty"`
	Limit         int    `json:"limit,omitempty"`
}

// SelectionRanksResult 是单个榜单的分页结果；Total 是过滤后的全部行数。
type SelectionRanksResult struct {
	Board  ModelRankBoard `json:"board"`
	Total  int            `json:"total"`
	Offset int            `json:"offset"`
	Limit  int            `json:"limit"`
}

// 选型回放/模拟模式取值；留空时兼容旧请求按 current_policy 处理。
const (
	// ReplayModeHistorical 逐运行读取受理时冻结的快照复现当时推荐，不引入新账号、当前状态或事后评价。
	ReplayModeHistorical = "historical"
	// ReplayModeCurrentPolicy 在统一截止时点与同一任务集上，对比基线、新策略与关闭历史学习。
	ReplayModeCurrentPolicy = "current_policy"
)

// 单条回放记录的可还原状态取值。
const (
	ReplayRestoreExact        = "exact"
	ReplayRestorePartial      = "partial"
	ReplayRestoreUnrestorable = "unrestorable"
)

// SelectionReplayRPCParams 扩展 selection.replay 入参，支持显式区分历史复现与当前策略模拟；
// 旧请求省略 mode 时保持兼容，按 current_policy 处理。
type SelectionReplayRPCParams struct {
	SelectionReplayParams
	Mode string `json:"mode,omitempty"`
}

// SelectionReplayRPCItem 扩展单条回放记录，明确实际手动/自动来源、可还原状态、缺失项与成本差异。
type SelectionReplayRPCItem struct {
	SelectionReplayItem
	// Restorable 为 true 表示具备还原所需快照，不与「结果未变化」混淆。
	Restorable bool `json:"restorable"`
	// RestoreStatus 取 exact、partial 或 unrestorable。
	RestoreStatus string `json:"restoreStatus,omitempty"`
	// RestoreReason 说明不可还原或仅部分还原的具体原因。
	RestoreReason string `json:"restoreReason,omitempty"`
	// MissingItems 列出缺失或损坏的快照项与证据项。
	MissingItems []string `json:"missingItems,omitempty"`
	// ActualSelectionMode 区分实际运行为 auto、manual 或 legacy。
	ActualSelectionMode string `json:"actualSelectionMode,omitempty"`
	// ActualManualOverride 为 true 表示实际运行由用户手动指定，而非当时自动推荐。
	ActualManualOverride bool `json:"actualManualOverride,omitempty"`
	// ActualCost 记录实际运行选中候选的相对成本（已知时）。
	ActualCost *RelativeCost `json:"actualCost,omitempty"`
	// ActualPolicyVersion 与 ActualDecidedAt / ActualAsOfMs 记录受理时冻结的策略版本与时间。
	ActualPolicyVersion int   `json:"actualPolicyVersion,omitempty"`
	ActualDecidedAt     int64 `json:"actualDecidedAt,omitempty"`
	ActualAsOfMs        int64 `json:"actualAsOfMs,omitempty"`
	// AutoRecommended 在历史复现模式下保存冻结快照重算出的当时自动推荐；
	// 若实际为手动指定，可与 ActualCandidate 直接区分。
	AutoRecommended *SelectionDecisionSnapshot `json:"autoRecommended,omitempty"`
	// NoLearning 保存关闭历史学习后的选型快照。
	NoLearning *SelectionDecisionSnapshot `json:"noLearning,omitempty"`
	// ActualVsProposedCostDelta 是新策略理论成本减去实际选中成本（两者均已知时）。
	ActualVsProposedCostDelta *float64 `json:"actualVsProposedCostDelta,omitempty"`
	// ActualVsBaselineCostDelta 是基线理论成本减去实际选中成本（两者均已知时）。
	ActualVsBaselineCostDelta *float64 `json:"actualVsBaselineCostDelta,omitempty"`
	// BaselineNoCandidate / ProposedNoCandidate 标记对应侧是否出现无合格候选。
	BaselineNoCandidate bool `json:"baselineNoCandidate,omitempty"`
	ProposedNoCandidate bool `json:"proposedNoCandidate,omitempty"`
	// EvidenceCovered 表示该运行在本次回放/模拟中有冻结修正证据或有效评价证据覆盖。
	EvidenceCovered bool `json:"evidenceCovered,omitempty"`
	// EvidenceMissingItems 列出证据缺失项。
	EvidenceMissingItems []string `json:"evidenceMissingItems,omitempty"`
}

// SelectionReplayRPCResult 是只读模拟/回放的返回结果，补充模式、统一时点、可还原状态、
// 证据覆盖率、实际与理论成本差异、无解数与缺失汇总。
// 模拟只读，不发模型请求，不落执行或评价记录；预测结果不等同于实际质量。
type SelectionReplayRPCResult struct {
	SelectionReplayResult
	// Items 覆盖基类 Items 字段，补充每条记录的回放状态、来源区分与缺失项；JSON 键仍为 items。
	Items []SelectionReplayRPCItem `json:"items"`
	// Mode 为本次回放口径：historical 或 current_policy。
	Mode string `json:"mode,omitempty"`
	// EffectiveAsOfMs 是实际生效的统一取样截止时点。
	EffectiveAsOfMs int64 `json:"effectiveAsOfMs,omitempty"`
	// PolicyVersions 记录本次涉及的策略版本（去重升序）。
	PolicyVersions []int `json:"policyVersions,omitempty"`
	// Offset 与 Limit 回显分页参数，Total 为过滤后的全集运行数。
	Offset int `json:"offset"`
	Limit  int `json:"limit"`
	// RestorableCount / PartialCount / UnrestorableCount 分别统计当前页精确可还原、部分还原与不可还原的运行数。
	RestorableCount   int `json:"restorableCount"`
	PartialCount      int `json:"partialCount"`
	UnrestorableCount int `json:"unrestorableCount"`
	// ManualOverrideCount 统计当前页中实际由用户手动指定的运行数。
	ManualOverrideCount int `json:"manualOverrideCount"`
	// BaselineNoCandidateCount / ProposedNoCandidateCount 统计当前页基线与新策略的无解运行数。
	BaselineNoCandidateCount int `json:"baselineNoCandidateCount"`
	ProposedNoCandidateCount int `json:"proposedNoCandidateCount"`
	// EvidenceCoverageRate 是当前页具备有效评价/修正证据覆盖的运行占比（0..1）。
	EvidenceCoverageRate float64 `json:"evidenceCoverageRate"`
	// EvidenceCoveredCount 是当前页具备证据覆盖的运行数。
	EvidenceCoveredCount int `json:"evidenceCoveredCount"`
	// MissingEvidenceCount 是当前页存在快照或证据缺失的运行数。
	MissingEvidenceCount int `json:"missingEvidenceCount"`
	// CoverageRate 是新策略下给出候选的运行占比（0..1）。
	CoverageRate float64 `json:"coverageRate"`
	// BaselineCoverageRate 是原策略下给出候选的运行占比（0..1）。
	BaselineCoverageRate float64 `json:"baselineCoverageRate"`
	// TheoreticalCost 是新策略选中档位的相对成本合计；未给出候选的运行不计入。
	TheoreticalCost float64 `json:"theoreticalCost"`
	// BaselineTheoreticalCost 是原策略选中档位的相对成本合计。
	BaselineTheoreticalCost float64 `json:"baselineTheoreticalCost"`
	// ActualCostTotal 是实际选中候选且成本已知的合计；ActualCostKnownCount 为对应运行数。
	ActualCostTotal      float64 `json:"actualCostTotal"`
	ActualCostKnownCount int     `json:"actualCostKnownCount"`
	// TheoreticalVsActualCostDelta 是可同时获得实际与新策略理论成本的运行合计差值（理论 - 实际）。
	TheoreticalVsActualCostDelta *float64 `json:"theoreticalVsActualCostDelta,omitempty"`
	// BaselineVsActualCostDelta 是可同时获得实际与基线理论成本的运行合计差值（基线 - 实际）。
	BaselineVsActualCostDelta *float64 `json:"baselineVsActualCostDelta,omitempty"`
	// NoLearningChangedCount 是关闭学习后与新策略选中结果不同的运行数。
	NoLearningChangedCount int `json:"noLearningChangedCount"`
}

// TaskReselectCounts 汇总同一任务累计的尝试与各类补救次数。
type TaskReselectCounts struct {
	TotalAttempts   int `json:"totalAttempts"`
	ReworkSameTier  int `json:"reworkSameTier"`
	ChannelSwitches int `json:"channelSwitches"`
	Escalations     int `json:"escalations"`
}

// TaskReselectParams 是针对一条终态运行发起返工、换渠道、升档或重选的入参。
// 自动路径不得携带 manualCandidate；手动指定仅允许已绑定工作区的桌面连接提交。
type TaskReselectParams struct {
	WorkspacePath   string             `json:"workspacePath"`
	ParentRunID     string             `json:"parentRunId"`
	Action          string             `json:"action,omitempty"`
	Reason          string             `json:"reason,omitempty"`
	Responsibility  string             `json:"responsibility,omitempty"`
	Summary         string             `json:"summary,omitempty"`
	Unfinished      []string           `json:"unfinished,omitempty"`
	ModifiedFiles   []string           `json:"modifiedFiles,omitempty"`
	ExtraPrompt     string             `json:"extraPrompt,omitempty"`
	RequestID       string             `json:"requestId,omitempty"`
	TimeoutSec      int                `json:"timeoutSec,omitempty"`
	ManualCandidate *ModelCandidateKey `json:"manualCandidate,omitempty"`
	ManualReason    string             `json:"manualReason,omitempty"`
}

// TaskReselectResult 是重选结果、停止原因与审计依据。
type TaskReselectResult struct {
	ParentRunID        string                     `json:"parentRunId"`
	TaskUID            string                     `json:"taskUid,omitempty"`
	Action             string                     `json:"action"`
	Reason             string                     `json:"reason,omitempty"`
	Retried            bool                       `json:"retried"`
	Reused             bool                       `json:"reused,omitempty"`
	Stopped            bool                       `json:"stopped"`
	StopReason         string                     `json:"stopReason,omitempty"`
	Attempt            int                        `json:"attempt,omitempty"`
	CountsTowardSample bool                       `json:"countsTowardSample"`
	EscalationLevel    int                        `json:"escalationLevel,omitempty"`
	ExcludedKeys       []string                   `json:"excludedKeys,omitempty"`
	ExcludedPools      []string                   `json:"excludedPools,omitempty"`
	Counts             TaskReselectCounts         `json:"counts"`
	Record             *TaskRecord                `json:"record,omitempty"`
	Decision           *SelectionDecisionSnapshot `json:"decision,omitempty"`
}

// TaskSubmitManualParams 是用户单次手动指定档位的提交入参，仅桌面连接可用。
type TaskSubmitManualParams struct {
	TaskSubmitParams
	Candidate ModelCandidateKey `json:"candidate"`
	Reason    string            `json:"reason"`
}

// SelectionReviewSubmitParams 是 task.review.submit 的入参：提交验收评价、修订、用户纠正或撤回。
// 在 api.TaskReviewSubmitParams 的基础上补充主 Agent 补救量字段，供 S07 存储层推导等级与样本。
// 幂等键重复提交返回既有记录；用户纠正可覆盖主 Agent 评价，撤回后不计入有效样本。
type SelectionReviewSubmitParams struct {
	WorkspacePath           string  `json:"workspacePath,omitempty"`
	RunID                   string  `json:"runId"`
	IdempotencyKey          string  `json:"idempotencyKey,omitempty"`
	DeliveryStatus          string  `json:"deliveryStatus,omitempty"`
	Responsibility          string  `json:"responsibility,omitempty"`
	Remediation             string  `json:"remediation,omitempty"`
	RemediationRounds       int     `json:"remediationRounds,omitempty"`
	RemediationFilesChanged int     `json:"remediationFilesChanged,omitempty"`
	RemediationElapsedSec   float64 `json:"remediationElapsedSec,omitempty"`
	ReviewerKind            string  `json:"reviewerKind,omitempty"`
	// ReviewerID 仅保留字段兼容；服务端一律从可信连接或已绑定会话推导，忽略请求自报值。
	ReviewerID       string                  `json:"reviewerId,omitempty"`
	ReviewerVersion  string                  `json:"reviewerVersion,omitempty"`
	Criteria         []ReviewCriterionResult `json:"criteria,omitempty"`
	Evidence         *ReviewEvidence         `json:"evidence,omitempty"`
	Summary          string                  `json:"summary,omitempty"`
	Notes            string                  `json:"notes,omitempty"`
	ActualCandidate  *ModelCandidateKey      `json:"actualCandidate,omitempty"`
	CorrectsReviewID string                  `json:"correctsReviewId,omitempty"`
	Void             bool                    `json:"void,omitempty"`
	VoidReason       string                  `json:"voidReason,omitempty"`
}
