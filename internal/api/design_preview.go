package api

// 本地设计工作台预览事件主题。
const (
	TopicDesignPreviewOpen   = "design.preview.open"
	TopicDesignPreviewStatus = "design.preview.status"
	TopicDesignPreviewClosed = "design.preview.closed"
)

// 预览打开目标策略。
const (
	DesignPreviewTargetAuto    = "auto"
	DesignPreviewTargetDesktop = "desktop"
	DesignPreviewTargetBrowser = "browser"
	DesignPreviewTargetNone    = "none"
)

// 预览来源服务模式取值。
const (
	DesignPreviewModeLive       = "live"
	DesignPreviewModeStatic     = "static"
	DesignPreviewModeStatus     = "status"
	DesignPreviewModeHistorical = "historical"
)

// 本地设计工作台预览 RPC 方法描述符。
var (
	DesignPreviewOpen        = Method[DesignPreviewOpenParams, DesignPreviewOpenResult]{"design.preview.open"}
	DesignPreviewClose       = Method[DesignPreviewCloseParams, DesignPreviewStatusResult]{"design.preview.close"}
	DesignPreviewStatus      = Method[DesignPreviewStatusParams, DesignPreviewStatusResult]{"design.preview.status"}
	DesignPreviewClaim       = Method[DesignPreviewClaimParams, DesignPreviewClaimResult]{"design.preview.claim"}
	DesignPreviewBuild       = Method[DesignPreviewBuildParams, DesignPreviewBuildResult]{"design.preview.build"}
	DesignPreviewDiagnostics = Method[DesignPreviewDiagnosticsParams, DesignPreviewDiagnosticsResult]{"design.preview.diagnostics"}
)

// DesignPreviewOpenParams 是 design.preview.open 的参数：打开独立回环预览源并协调桌面或系统浏览器展示。
type DesignPreviewOpenParams struct {
	WorkspacePath string `json:"workspacePath"`
	ID            string `json:"id"`
	// Revision 为 0 时打开当前可编辑稿的实时预览；大于 0 时打开对应 S06 历史快照的只读预览。
	Revision int `json:"revision,omitempty"`
	// Target 取 auto（默认）、desktop、browser 或 none。
	Target         string   `json:"target,omitempty"`
	SessionID      string   `json:"sessionId,omitempty"`
	Page           string   `json:"page,omitempty"`
	LeaseOwner     string   `json:"leaseOwner,omitempty"`
	AllowedOrigins []string `json:"allowedOrigins,omitempty"`
	Offline        bool     `json:"offline,omitempty"`
	Async          bool     `json:"async,omitempty"`
	// ForceBrowser 为 true 且 Target 为 browser 时忽略打开去重，强制唤起系统浏览器。
	ForceBrowser bool `json:"forceBrowser,omitempty"`
}

// DesignPreviewOpenResult 返回独立预览 URL、产物路径、打开去向及修订关联状态。
type DesignPreviewOpenResult struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	WorkspacePath string `json:"workspacePath"`
	Revision      int    `json:"revision"`
	Historical    bool   `json:"historical"`
	PreviewKey    string `json:"previewKey"`
	OpenID        string `json:"openId,omitempty"`
	LeaseID       string `json:"leaseId,omitempty"`
	URL           string `json:"url"`
	DevURL        string `json:"devUrl,omitempty"`
	Origin        string `json:"origin"`
	ServingMode   string `json:"servingMode"`
	Status        string `json:"status"`
	// OpenedIn 取 desktop、browser、reused 或 none。
	OpenedIn           string                    `json:"openedIn"`
	ClaimedBy          string                    `json:"claimedBy,omitempty"`
	Deduplicated       bool                      `json:"deduplicated"`
	Dir                string                    `json:"dir"`
	HasArtifact        bool                      `json:"hasArtifact"`
	ArtifactDir        string                    `json:"artifactDir,omitempty"`
	ArtifactEntry      string                    `json:"artifactEntry,omitempty"`
	SourceGeneration   int64                     `json:"sourceGeneration"`
	ArtifactGeneration int64                     `json:"artifactGeneration"`
	ArtifactStale      bool                      `json:"artifactStale"`
	EnvIssue           *DesignRuntimeEnvIssue    `json:"envIssue,omitempty"`
	Diagnostics        []DesignRuntimeDiagnostic `json:"diagnostics"`
	UpdatedAt          int64                     `json:"updatedAt"`
}

// DesignPreviewCloseParams 是 design.preview.close 的参数：释放预览租约或关闭指定预览目标。
type DesignPreviewCloseParams struct {
	WorkspacePath string `json:"workspacePath,omitempty"`
	ID            string `json:"id,omitempty"`
	Revision      int    `json:"revision,omitempty"`
	LeaseID       string `json:"leaseId,omitempty"`
	Immediate     bool   `json:"immediate,omitempty"`
}

// DesignPreviewStatusParams 是 design.preview.status 的参数。
type DesignPreviewStatusParams struct {
	WorkspacePath string `json:"workspacePath"`
	ID            string `json:"id"`
	Revision      int    `json:"revision,omitempty"`
}

// DesignPreviewStatusResult 描述指定稿件/修订的独立预览状态与活跃连接数。
type DesignPreviewStatusResult struct {
	ID                 string                    `json:"id"`
	WorkspacePath      string                    `json:"workspacePath"`
	Revision           int                       `json:"revision"`
	Historical         bool                      `json:"historical"`
	PreviewKey         string                    `json:"previewKey"`
	URL                string                    `json:"url,omitempty"`
	DevURL             string                    `json:"devUrl,omitempty"`
	Origin             string                    `json:"origin,omitempty"`
	ServingMode        string                    `json:"servingMode"`
	Status             string                    `json:"status"`
	ActiveClients      int                       `json:"activeClients"`
	BrowserClients     int                       `json:"browserClients"`
	EmbedClients       int                       `json:"embedClients"`
	HasArtifact        bool                      `json:"hasArtifact"`
	ArtifactDir        string                    `json:"artifactDir,omitempty"`
	ArtifactEntry      string                    `json:"artifactEntry,omitempty"`
	SourceGeneration   int64                     `json:"sourceGeneration"`
	ArtifactGeneration int64                     `json:"artifactGeneration"`
	ArtifactStale      bool                      `json:"artifactStale"`
	EnvIssue           *DesignRuntimeEnvIssue    `json:"envIssue,omitempty"`
	Diagnostics        []DesignRuntimeDiagnostic `json:"diagnostics"`
	UpdatedAt          int64                     `json:"updatedAt"`
}

// DesignPreviewClaimParams 是桌面端认领 design.preview.open 事件的参数。
type DesignPreviewClaimParams struct {
	WorkspacePath string `json:"workspacePath"`
	OpenID        string `json:"openId"`
	ID            string `json:"id,omitempty"`
	Revision      int    `json:"revision,omitempty"`
	WindowID      string `json:"windowId,omitempty"`
	// Origin 是桌面嵌入页面的来源（例如 http://127.0.0.1:<bridgePort>），认领后立即放行 frame-ancestors。
	Origin string `json:"origin,omitempty"`
}

// DesignPreviewClaimResult 返回认领是否成功、对应预览地址及桌面端可释放租约。
type DesignPreviewClaimResult struct {
	Claimed bool   `json:"claimed"`
	OpenID  string `json:"openId"`
	URL     string `json:"url,omitempty"`
	LeaseID string `json:"leaseId,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

// DesignPreviewBuildParams 是 design.preview.build 的参数。
type DesignPreviewBuildParams struct {
	WorkspacePath string `json:"workspacePath"`
	ID            string `json:"id"`
	Revision      int    `json:"revision,omitempty"`
	Offline       bool   `json:"offline,omitempty"`
	Sourcemap     bool   `json:"sourcemap,omitempty"`
}

// DesignPreviewBuildResult 返回构建结果、产物入口路径以及 S06 快照关联状态。
type DesignPreviewBuildResult struct {
	DesignRuntimeBuildResult
	Revision         int    `json:"revision"`
	Historical       bool   `json:"historical"`
	ArtifactEntry    string `json:"artifactEntry,omitempty"`
	SnapshotAttached bool   `json:"snapshotAttached,omitempty"`
	SnapshotDigest   string `json:"snapshotDigest,omitempty"`
}

// DesignPreviewDiagnosticsParams 是 design.preview.diagnostics 的参数。
type DesignPreviewDiagnosticsParams struct {
	WorkspacePath string `json:"workspacePath"`
	ID            string `json:"id"`
	Revision      int    `json:"revision,omitempty"`
}

// DesignPreviewDiagnosticsResult 返回关联修订的诊断与预览状态。
type DesignPreviewDiagnosticsResult struct {
	DesignRuntimeDiagnosticsResult
	Revision    int    `json:"revision"`
	Historical  bool   `json:"historical"`
	URL         string `json:"url,omitempty"`
	ServingMode string `json:"servingMode,omitempty"`
}

// DesignPreviewOpenEvent 是 design.preview.open 事件负载，供匹配工作区的桌面端认领。
type DesignPreviewOpenEvent struct {
	OpenID        string `json:"openId"`
	ID            string `json:"id"`
	Name          string `json:"name"`
	WorkspacePath string `json:"workspacePath"`
	Revision      int    `json:"revision"`
	Historical    bool   `json:"historical"`
	PreviewKey    string `json:"previewKey"`
	SessionID     string `json:"sessionId,omitempty"`
	Page          string `json:"page,omitempty"`
	URL           string `json:"url"`
	Origin        string `json:"origin"`
	ArtifactDir   string `json:"artifactDir,omitempty"`
	ArtifactEntry string `json:"artifactEntry,omitempty"`
	Timestamp     int64  `json:"timestamp"`
}

// DesignPreviewClosedEvent 是 design.preview.closed 事件负载。
type DesignPreviewClosedEvent struct {
	ID            string `json:"id"`
	WorkspacePath string `json:"workspacePath"`
	Revision      int    `json:"revision"`
	Historical    bool   `json:"historical"`
	PreviewKey    string `json:"previewKey"`
	Reason        string `json:"reason"`
	Timestamp     int64  `json:"timestamp"`
}
