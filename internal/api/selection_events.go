package api

// 选型策略、决策、档案与验收评价的桌面事件主题与负载。
// 事件只在服务端真实写入后发布，模拟与查询不发布任何事件。
const (
	// TopicSelectionPolicyChanged 在保存新的选型策略版本后发布。
	TopicSelectionPolicyChanged = "selection.policy.changed"
	// TopicSelectionDecisionChanged 在手动例外或重选生成新决策后发布。
	TopicSelectionDecisionChanged = "selection.decision.changed"
	// TopicSelectionArchiveChanged 在任务档案新增运行或决策快照后发布。
	TopicSelectionArchiveChanged = "selection.archive.changed"
	// TopicTaskReviewChanged 在提交、修订或撤回验收评价后发布。
	TopicTaskReviewChanged = "task.review.changed"
)

// SelectionPolicyChangedEvent 是 selection.policy.changed 的事件负载。
type SelectionPolicyChangedEvent struct {
	Version    int    `json:"version"`
	PolicyHash string `json:"policyHash,omitempty"`
	UpdatedAt  int64  `json:"updatedAt,omitempty"`
	UpdatedBy  string `json:"updatedBy,omitempty"`
	ChangeNote string `json:"changeNote,omitempty"`
}

// SelectionDecisionChangedEvent 是 selection.decision.changed 的事件负载。
type SelectionDecisionChangedEvent struct {
	RunID          string `json:"runId"`
	TaskUID        string `json:"taskUid,omitempty"`
	WorkspacePath  string `json:"workspacePath,omitempty"`
	SelectionMode  string `json:"selectionMode,omitempty"`
	PolicyVersion  int    `json:"policyVersion,omitempty"`
	Action         string `json:"action,omitempty"`
	Reason         string `json:"reason,omitempty"`
	ManualOverride bool   `json:"manualOverride,omitempty"`
	DecidedAt      int64  `json:"decidedAt,omitempty"`
}

// SelectionArchiveChangedEvent 是 selection.archive.changed 的事件负载。
type SelectionArchiveChangedEvent struct {
	TaskUID       string `json:"taskUid,omitempty"`
	RunID         string `json:"runId,omitempty"`
	WorkspacePath string `json:"workspacePath,omitempty"`
	Kind          string `json:"kind,omitempty"`
	RecordedAt    int64  `json:"recordedAt,omitempty"`
}

// TaskReviewChangedEvent 是 task.review.changed 的事件负载。
type TaskReviewChangedEvent struct {
	RunID         string `json:"runId"`
	TaskUID       string `json:"taskUid,omitempty"`
	WorkspacePath string `json:"workspacePath,omitempty"`
	ReviewID      string `json:"reviewId,omitempty"`
	Revision      int    `json:"revision,omitempty"`
	ReviewStatus  string `json:"reviewStatus,omitempty"`
	Grade         string `json:"grade,omitempty"`
	ReviewerKind  string `json:"reviewerKind,omitempty"`
	UpdatedAt     int64  `json:"updatedAt,omitempty"`
}
