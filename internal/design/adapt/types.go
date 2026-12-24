// Package adapt 只读解析目标前端包的技术栈、工作区、锁文件、路径别名、主题与 UI 库，
// 并生成组件复用计划，供引擎适配层在预览时只读映射公共组件。
package adapt

import (
	"context"
	"errors"
)

// SchemaVersion 是适配计划二进制接口的版本，驱动与插件据此校验计划结构。
const SchemaVersion = 1

// 适配结果状态。
const (
	// StatusResolved 表示已确定目标包并产出可用计划。
	StatusResolved = "resolved"
	// StatusNeedsTarget 表示存在多个前端包或无法确定目标包，需要调用方从候选中指定。
	StatusNeedsTarget = "needs_target"
	// StatusNotFound 表示未检测到前端包，应使用独立模式。
	StatusNotFound = "not_found"
)

// 组件复用方式。
const (
	// ComponentReuse 表示组件可经 Vite 解析器只读映射直接复用。
	ComponentReuse = "reuse"
	// ComponentAppearance 表示组件依赖业务上下文，改用外观适配。
	ComponentAppearance = "appearance"
)

// 适配失败类别；daemon 层用 errors.Is 映射为 RPC 错误码。
var (
	// ErrWorkspace 表示工作目录不存在或不是目录。
	ErrWorkspace = errors.New("adapt: 工作目录不存在或不是目录")
	// ErrInvalid 表示参数非法。
	ErrInvalid = errors.New("adapt: 参数非法")
	// ErrUnsafePath 表示路径越界、包含穿越片段或指向链接。
	ErrUnsafePath = errors.New("adapt: 路径越界或指向链接")
)

// Overrides 是调用方可覆盖的检测结果；零值字段沿用检测值。
type Overrides struct {
	// TargetPackage 是相对工作区的目标包路径，用于多前端仓库限定目标包。
	TargetPackage string
	// Framework 取 react 或 vue。
	Framework string
	// PackageManager 取 npm、pnpm 或 yarn。
	PackageManager string
	// LockFile 是锁文件路径，相对工作区或包根目录，或工作区内的绝对路径。
	LockFile string
	// Styling 是样式方案取值，如 css、scss、less、tailwind。
	Styling []string
	// UILibrary 是选用的 UI 库名称，local 表示本地公共组件。
	UILibrary string
	// ThemeFiles 是覆盖后的主题样式文件，相对工作区或包根目录。
	ThemeFiles []string
	// Aliases 是覆盖后的路径别名，键为路径前缀，值为相对包根目录或工作区内的目标路径。
	Aliases map[string]string
	// Components 显式指定要映射的组件名；为空时枚举本地公共组件与已检测 UI 库组件。
	Components []string
}

// Options 是技术栈识别的入参。
type Options struct {
	// TargetPath 是目标页面或目标包的路径，相对工作区；留空时在唯一前端包中自动选择。
	TargetPath string
	Overrides  Overrides
}

// Evidence 是一条判断证据，指向工作区内真实的文件、字段或行号。
type Evidence struct {
	Field  string `json:"field"`
	Value  string `json:"value"`
	Source string `json:"source"`
	Detail string `json:"detail,omitempty"`
}

// Candidate 是多前端仓库中等待选择的目标包候选。
type Candidate struct {
	Path      string `json:"path"`
	Name      string `json:"name,omitempty"`
	Framework string `json:"framework,omitempty"`
}

// Option 描述一个可覆盖选项及其当前值与候选取值。
type Option struct {
	Field       string   `json:"field"`
	Label       string   `json:"label"`
	Current     string   `json:"current,omitempty"`
	Choices     []string `json:"choices,omitempty"`
	Description string   `json:"description,omitempty"`
}

// UILibrary 是检测到的 UI 库或本地公共组件库。
type UILibrary struct {
	Name        string `json:"name"`
	DisplayName string `json:"displayName,omitempty"`
	Version     string `json:"version,omitempty"`
	Source      string `json:"source"`
	// Local 为真表示来自目标包内部的公共组件目录，而非第三方依赖。
	Local bool `json:"local,omitempty"`
}

// Component 是计划中一个可复用的组件导出。
type Component struct {
	Name         string `json:"name"`
	ImportedName string `json:"importedName,omitempty"`
	// Package 是第三方 UI 库的包名，本地组件为空。
	Package string `json:"package,omitempty"`
	// Source 是本地组件源文件绝对路径；SourceRel 是相对目标包根目录的路径。
	Source    string `json:"source,omitempty"`
	SourceRel string `json:"sourceRel,omitempty"`
	Kind      string `json:"kind"`
	// Reason 说明改用外观适配的原因；直接复用时为空。
	Reason string `json:"reason,omitempty"`
}

// Excluded 是被禁止加载的模块及其原因。
type Excluded struct {
	Path    string `json:"path"`
	AbsPath string `json:"absPath"`
	Reason  string `json:"reason"`
}

// Plan 是交给引擎适配层的组件复用计划。
type Plan struct {
	SchemaVersion  int      `json:"schemaVersion"`
	Framework      string   `json:"framework"`
	Language       string   `json:"language"`
	TargetPackage  string   `json:"targetPackage"`
	PackageRoot    string   `json:"packageRoot"`
	WorkspaceRoot  string   `json:"workspaceRoot"`
	PackageManager string   `json:"packageManager"`
	LockFile       string   `json:"lockFile"`
	Entry          string   `json:"entry,omitempty"`
	UILibrary      string   `json:"uiLibrary,omitempty"`
	Styling        []string `json:"styling,omitempty"`
	ThemeFiles     []string `json:"themeFiles"`
	// StyleFiles 是引擎加载的顺序化样式文件绝对路径，含主题与组件库样式。
	StyleFiles   []string          `json:"styleFiles,omitempty"`
	Themes       []string          `json:"themes,omitempty"`
	DefaultTheme string            `json:"defaultTheme,omitempty"`
	TokenNames   []string          `json:"tokenNames,omitempty"`
	Aliases      map[string]string `json:"aliases,omitempty"`
	// FrameworkInstances 是需统一到目标包同一份副本的框架包名，由引擎按真实路径去重。
	FrameworkInstances []string    `json:"frameworkInstances,omitempty"`
	Components         []Component `json:"components"`
	Excluded           []Excluded  `json:"excluded"`
}

// Result 是技术栈识别的完整结果，供 Agent 查看证据、覆盖选项与复用计划。
type Result struct {
	Status        string      `json:"status"`
	Plan          Plan        `json:"plan"`
	WorkspaceFile string      `json:"workspaceFile,omitempty"`
	UILibraries   []UILibrary `json:"uiLibraries"`
	Evidence      []Evidence  `json:"evidence"`
	Options       []Option    `json:"options"`
	Candidates    []Candidate `json:"candidates,omitempty"`
	Reasons       []string    `json:"reasons,omitempty"`
	Unreusable    []string    `json:"unreusable,omitempty"`
}

// Detect 从目标页面最近的 package.json 向上解析工作区、锁、路径别名、主题与 UI 库，
// 并产出组件复用计划。全程只读，不修改目标项目清单、锁文件或源码。
func Detect(ctx context.Context, workspacePath string, opts Options) (Result, error) {
	return detect(ctx, workspacePath, opts)
}
