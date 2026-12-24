package api

import "encoding/json"

// 本地设计工作台渠道与适配模式取值。
const (
	DesignFrameworkReact = "react"
	DesignFrameworkVue   = "vue"
	DesignFrameworkHTML  = "html"

	DesignAdaptModeProject    = "project"
	DesignAdaptModeStandalone = "standalone"
)

// 本地设计工作台的 RPC 错误码。
const (
	ErrDesignNotFound = -32070
	ErrDesignConflict = -32071
)

var (
	DesignList   = Method[DesignListParams, DesignListResult]{"design.list"}
	DesignCreate = Method[DesignCreateParams, DesignDetail]{"design.create"}
	DesignInfo   = Method[DesignInfoParams, DesignDetail]{"design.info"}
	DesignAdapt  = Method[DesignAdaptParams, DesignAdaptResult]{"design.adapt"}
)

// DesignListParams 是 design.list 的参数；WorkspacePath 为空时列举 L 数据目录下的独立稿。
type DesignListParams struct {
	WorkspacePath string `json:"workspacePath"`
}

type DesignListResult struct {
	Items []DesignSummary `json:"items"`
}

// DesignSummary 是稿件列表中的一项摘要。
type DesignSummary struct {
	ID string `json:"id"`
	// Name 是可改的显示名，引用始终以 ID 为准。
	Name string `json:"name"`
	// WorkspacePath 是所属项目真实根路径；独立稿为空串。
	WorkspacePath string `json:"workspacePath"`
	// Dir 是稿件目录的本地绝对路径。
	Dir string `json:"dir"`
	// Entry 是相对稿件目录的入口路径，统一使用正斜杠。
	Entry              string `json:"entry"`
	Revision           int    `json:"revision"`
	ArtifactGeneration int    `json:"artifactGeneration"`
	Framework          string `json:"framework"`
	Language           string `json:"language"`
	AdaptMode          string `json:"adaptMode"`
	// UpdatedAt 是最近修改时间，Unix 毫秒。
	UpdatedAt int64 `json:"updatedAt"`
}

// DesignCreateParams 是 design.create 的参数；WorkspacePath 为空时在 L 数据目录创建独立稿。
type DesignCreateParams struct {
	WorkspacePath string `json:"workspacePath"`
	Name          string `json:"name"`
	// Framework 取 react、vue 或 html。
	Framework string `json:"framework"`
	// Language 取 ts、tsx、js、jsx 或 html；为空时按框架取默认值。
	Language string `json:"language"`
	// AdaptMode 取 project 或 standalone；为空时按 standalone 处理。
	AdaptMode string `json:"adaptMode"`
	// TargetPackage 是适配模式下的项目相对目标包路径，可留空。
	TargetPackage  string `json:"targetPackage"`
	PackageManager string `json:"packageManager"`
	Styling        string `json:"styling"`
	// Entry 是相对稿件目录的入口路径；为空时按框架与语言取默认入口。
	Entry string   `json:"entry"`
	Pages []string `json:"pages"`
	// Options 是技术选型的扩展选项，服务端原样保存未知键值。
	Options map[string]json.RawMessage `json:"options,omitempty"`
}

// DesignInfoParams 是 design.info 的参数；WorkspacePath 限定稿件所属工作区，独立稿传空串。
type DesignInfoParams struct {
	ID            string `json:"id"`
	WorkspacePath string `json:"workspacePath"`
}

// DesignSource 描述稿件方案来源；Kind 取 new、fork 或 restore，fork 与 restore 带来源 ID 与修订。
type DesignSource struct {
	Kind     string `json:"kind"`
	DesignID string `json:"designId,omitempty"`
	Revision int    `json:"revision,omitempty"`
}

// DesignDetail 是 design.create 与 design.info 的返回详情，只包含本工作区内的本地路径与元数据。
type DesignDetail struct {
	ID string `json:"id"`
	// Name 是可改的显示名，引用始终以 ID 为准。
	Name string `json:"name"`
	// WorkspacePath 是所属项目真实根路径；独立稿为空串。
	WorkspacePath string `json:"workspacePath"`
	// Dir 是稿件目录的本地绝对路径；ManifestPath 是其下 design.json 的绝对路径。
	Dir          string   `json:"dir"`
	ManifestPath string   `json:"manifestPath"`
	Entry        string   `json:"entry"`
	Pages        []string `json:"pages"`
	Revision     int      `json:"revision"`
	// ArtifactGeneration 是最近一次成功构建产物的代次，尚未构建时为 0。
	ArtifactGeneration int                        `json:"artifactGeneration"`
	Framework          string                     `json:"framework"`
	Language           string                     `json:"language"`
	AdaptMode          string                     `json:"adaptMode"`
	TargetPackage      string                     `json:"targetPackage,omitempty"`
	PackageManager     string                     `json:"packageManager,omitempty"`
	Styling            string                     `json:"styling,omitempty"`
	Source             DesignSource               `json:"source"`
	Options            map[string]json.RawMessage `json:"options,omitempty"`
	// CreatedAt 与 UpdatedAt 是 Unix 毫秒。
	CreatedAt int64 `json:"createdAt"`
	UpdatedAt int64 `json:"updatedAt"`
}

// DesignAdaptParams 是 design.adapt 的参数：只读检测工作区目标包的技术栈并生成组件复用计划。
type DesignAdaptParams struct {
	WorkspacePath string `json:"workspacePath"`
	// TargetPath 是目标页面或目标包相对工作区的路径；留空时按唯一前端包自动选择。
	TargetPath     string            `json:"targetPath,omitempty"`
	TargetPackage  string            `json:"targetPackage,omitempty"`
	Framework      string            `json:"framework,omitempty"`
	PackageManager string            `json:"packageManager,omitempty"`
	LockFile       string            `json:"lockFile,omitempty"`
	Styling        []string          `json:"styling,omitempty"`
	UILibrary      string            `json:"uiLibrary,omitempty"`
	ThemeFiles     []string          `json:"themeFiles,omitempty"`
	Aliases        map[string]string `json:"aliases,omitempty"`
	Components     []string          `json:"components,omitempty"`
}

// DesignAdaptResult 是技术栈识别结果，状态取 resolved、needs_target 或 not_found。
type DesignAdaptResult struct {
	Status        string                 `json:"status"`
	Plan          DesignAdaptPlan        `json:"plan"`
	WorkspaceFile string                 `json:"workspaceFile,omitempty"`
	UILibraries   []DesignAdaptUILib     `json:"uiLibraries"`
	Evidence      []DesignAdaptFact      `json:"evidence"`
	Options       []DesignAdaptOption    `json:"options"`
	Candidates    []DesignAdaptCandidate `json:"candidates,omitempty"`
	Reasons       []string               `json:"reasons,omitempty"`
	Unreusable    []string               `json:"unreusable,omitempty"`
}

// DesignAdaptPlan 是交给引擎适配层的组件复用计划。
type DesignAdaptPlan struct {
	SchemaVersion      int                    `json:"schemaVersion"`
	Framework          string                 `json:"framework"`
	Language           string                 `json:"language"`
	TargetPackage      string                 `json:"targetPackage"`
	PackageRoot        string                 `json:"packageRoot"`
	WorkspaceRoot      string                 `json:"workspaceRoot"`
	PackageManager     string                 `json:"packageManager"`
	LockFile           string                 `json:"lockFile"`
	Entry              string                 `json:"entry,omitempty"`
	UILibrary          string                 `json:"uiLibrary,omitempty"`
	Styling            []string               `json:"styling,omitempty"`
	ThemeFiles         []string               `json:"themeFiles"`
	StyleFiles         []string               `json:"styleFiles,omitempty"`
	Themes             []string               `json:"themes,omitempty"`
	DefaultTheme       string                 `json:"defaultTheme,omitempty"`
	TokenNames         []string               `json:"tokenNames,omitempty"`
	Aliases            map[string]string      `json:"aliases,omitempty"`
	FrameworkInstances []string               `json:"frameworkInstances,omitempty"`
	Components         []DesignAdaptComponent `json:"components"`
	Excluded           []DesignAdaptExcluded  `json:"excluded"`
}

// DesignAdaptComponent 是复用计划中的一个组件；Kind 取 reuse 或 appearance。
type DesignAdaptComponent struct {
	Name         string `json:"name"`
	ImportedName string `json:"importedName,omitempty"`
	Package      string `json:"package,omitempty"`
	Source       string `json:"source,omitempty"`
	SourceRel    string `json:"sourceRel,omitempty"`
	Kind         string `json:"kind"`
	Reason       string `json:"reason,omitempty"`
}

// DesignAdaptExcluded 是被禁止加载的模块；AbsPath 供引擎插件做只读映射时比对。
type DesignAdaptExcluded struct {
	Path    string `json:"path"`
	AbsPath string `json:"absPath"`
	Reason  string `json:"reason"`
}

// DesignAdaptUILib 是检测到的 UI 库或本地公共组件库。
type DesignAdaptUILib struct {
	Name        string `json:"name"`
	DisplayName string `json:"displayName,omitempty"`
	Version     string `json:"version,omitempty"`
	Source      string `json:"source"`
	Local       bool   `json:"local,omitempty"`
}

// DesignAdaptFact 是一条判断证据，指向工作区内的真实文件或字段。
type DesignAdaptFact struct {
	Field  string `json:"field"`
	Value  string `json:"value"`
	Source string `json:"source"`
	Detail string `json:"detail,omitempty"`
}

// DesignAdaptOption 是 Agent 可覆盖的选项。
type DesignAdaptOption struct {
	Field       string   `json:"field"`
	Label       string   `json:"label"`
	Current     string   `json:"current,omitempty"`
	Choices     []string `json:"choices,omitempty"`
	Description string   `json:"description,omitempty"`
}

// DesignAdaptCandidate 是多前端仓库中等待限定的目标包候选。
type DesignAdaptCandidate struct {
	Path      string `json:"path"`
	Name      string `json:"name,omitempty"`
	Framework string `json:"framework,omitempty"`
}
