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
	SelectionReplay      = Method[SelectionReplayParams, SelectionReplayRPCResult]{"selection.replay"}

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

// SelectionReplayRPCResult 是只读模拟的返回结果，补充覆盖率与理论成本。
// 模拟只读，不发模型请求，不落执行或评价记录；预测结果不等同于实际质量。
type SelectionReplayRPCResult struct {
	SelectionReplayResult
	// CoverageRate 是新策略下给出候选的运行占比（0..1）。
	CoverageRate float64 `json:"coverageRate"`
	// BaselineCoverageRate 是原策略下给出候选的运行占比（0..1）。
	BaselineCoverageRate float64 `json:"baselineCoverageRate"`
	// TheoreticalCost 是新策略选中档位的相对成本合计；未给出候选的运行不计入。
	TheoreticalCost float64 `json:"theoreticalCost"`
	// BaselineTheoreticalCost 是原策略选中档位的相对成本合计。
	BaselineTheoreticalCost float64 `json:"baselineTheoreticalCost"`
	// NoLearningChangedCount 是关闭学习后与原策略选中结果不同的运行数。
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
	WorkspacePath           string                  `json:"workspacePath,omitempty"`
	RunID                   string                  `json:"runId"`
	IdempotencyKey          string                  `json:"idempotencyKey,omitempty"`
	DeliveryStatus          string                  `json:"deliveryStatus,omitempty"`
	Responsibility          string                  `json:"responsibility,omitempty"`
	Remediation             string                  `json:"remediation,omitempty"`
	RemediationRounds       int                     `json:"remediationRounds,omitempty"`
	RemediationFilesChanged int                     `json:"remediationFilesChanged,omitempty"`
	RemediationElapsedSec   float64                 `json:"remediationElapsedSec,omitempty"`
	ReviewerKind            string                  `json:"reviewerKind,omitempty"`
	// ReviewerID 仅保留字段兼容；服务端一律从可信连接或已绑定会话推导，忽略请求自报值。
	ReviewerID              string                  `json:"reviewerId,omitempty"`
	ReviewerVersion         string                  `json:"reviewerVersion,omitempty"`
	Criteria                []ReviewCriterionResult `json:"criteria,omitempty"`
	Evidence                *ReviewEvidence         `json:"evidence,omitempty"`
	Summary                 string                  `json:"summary,omitempty"`
	Notes                   string                  `json:"notes,omitempty"`
	ActualCandidate         *ModelCandidateKey      `json:"actualCandidate,omitempty"`
	CorrectsReviewID        string                  `json:"correctsReviewId,omitempty"`
	Void                    bool                    `json:"void,omitempty"`
	VoidReason              string                  `json:"voidReason,omitempty"`
}
