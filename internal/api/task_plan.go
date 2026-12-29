package api

// TaskPlan 在创建清单时固定候选决策，不创建运行或占用执行名额。
var TaskPlan = Method[TaskPlanParams, TaskPlanResult]{"task.plan"}

type TaskPlanParams struct {
	WorkspacePath string     `json:"workspacePath,omitempty"`
	ListID        string     `json:"listId,omitempty"`
	Tasks         []PlanItem `json:"tasks"`
}

// 用户指派优先于自动评分。只接受目录档位和指派依据，执行命令始终从目录读取。
type UserAssignment struct {
	Model       string `json:"model"`
	Instruction string `json:"instruction"`
}

// AgentAssignment 只记录主 Agent 的调度理由，不具有用户指派的优先级。
type AgentAssignment struct {
	Model  string `json:"model"`
	Reason string `json:"reason"`
}

// 独立委派没有清单行，须预留正式提交时的 requestId。
type PlanItem struct {
	AgentAssignment *AgentAssignment `json:"agentAssignment,omitempty"`
	UserAssignment  *UserAssignment  `json:"userAssignment,omitempty"`
	TaskID          string           `json:"taskId,omitempty"`
	RequestID       string           `json:"requestId,omitempty"`
	Facts           TaskFacts        `json:"facts"`
}

type TaskPlanResult struct {
	Items []PlannedModel `json:"items"`
}

type PlannedModel struct {
	TaskID    string `json:"taskId,omitempty"`
	RequestID string `json:"requestId,omitempty"`
	Model     string `json:"model"`
	Coord     string `json:"coord"`
	DecidedAt int64  `json:"decidedAt"`
	Reason    string `json:"reason"`
}
