package api

// CLI 登录账号切换：claude、codex 两个工具的登录凭证文件快照与整体切换。
// 与 executors.* 不同，这里管理的是"用哪个账号登录某个 CLI 工具"，不涉及模型选型。

// CLIAccountsList 按工具列出已保存的账号快照；tool 为空时返回全部工具。
var CLIAccountsList = Method[CLIAccountsListParams, CLIAccountsListResult]{"cli_accounts.list"}

// CLIAccountsSave 把某工具当前生效的登录凭证另存为一个命名账号快照。
var CLIAccountsSave = Method[CLIAccountsSaveParams, CLIAccountItem]{"cli_accounts.save"}

// CLIAccountsSwitch 切换某工具当前生效的登录账号；占用检查未通过时返回错误，不会强切。
var CLIAccountsSwitch = Method[CLIAccountsSwitchParams, Empty]{"cli_accounts.switch"}

// CLIAccountsDelete 删除一个账号快照；当前生效的账号不可删除。
var CLIAccountsDelete = Method[CLIAccountsDeleteParams, Empty]{"cli_accounts.delete"}

// CLIAccountsListParams 是 cli_accounts.list 的参数。
type CLIAccountsListParams struct {
	// Tool 取 claude 或 codex；留空返回两者全部账号。
	Tool string `json:"tool"`
}

// CLIAccountItem 是单个账号快照的对外展示字段。
type CLIAccountItem struct {
	ID             string `json:"id"`
	Tool           string `json:"tool"`
	Label          string `json:"label"`
	Plan           string `json:"plan,omitempty"`
	IsActive       bool   `json:"isActive"`
	CreatedAt      int64  `json:"createdAt"`
	LastSwitchedAt int64  `json:"lastSwitchedAt"`
}

// CLIAccountsListResult 是 cli_accounts.list 的结果。
type CLIAccountsListResult struct {
	Items []CLIAccountItem `json:"items"`
	// 仅多账号工具返回占用状态，缺失时不能判定为空闲。
	BusyByTool map[string]bool `json:"busyByTool"`
}

// CLIAccountsSaveParams 是 cli_accounts.save 的参数。
type CLIAccountsSaveParams struct {
	Tool  string `json:"tool"`
	Label string `json:"label"`
}

// CLIAccountsSwitchParams 是 cli_accounts.switch 的参数。
type CLIAccountsSwitchParams struct {
	Tool     string `json:"tool"`
	TargetID string `json:"targetId"`
}

// CLIAccountsDeleteParams 是 cli_accounts.delete 的参数。
type CLIAccountsDeleteParams struct {
	ID string `json:"id"`
}
