package api

var WorkspaceSetup = Method[SetupRequest, SetupReport]{"workspace.setup"}

const MCPName = "L"
const SetupMCP = MCPName + " MCP"

type SetupRequest struct {
	Path string `json:"path"`
	// 检测和保存偏好都不会执行项目变更。
	Action string `json:"action"`
	// 每个客户端单独授权，replace- 前缀仅用于确认替换同名冲突项。
	Selected    []string          `json:"selected,omitempty"`
	Preferences *SetupPreferences `json:"preferences,omitempty"`
}

type SetupPreferences struct {
	Disabled bool     `json:"disabled"`
	Ignored  []string `json:"ignored"`
	// 默认取消勾选的操作，按操作标识跨项目复用。
	Excluded []string `json:"excluded"`
}

type SetupItem struct {
	ID     string `json:"id"`
	Group  string `json:"group"`
	Label  string `json:"label"`
	Detail string `json:"detail"`
	// ready 已就绪，pending 可执行，conflict 需明确选择，optional 为可选操作，blocked 仅提示。
	State string `json:"state"`
}

type SetupReport struct {
	Mode        string           `json:"mode"`
	Outer       []string         `json:"outer"`
	Items       []SetupItem      `json:"items"`
	Preferences SetupPreferences `json:"preferences"`
	Log         []string         `json:"log"`
}
