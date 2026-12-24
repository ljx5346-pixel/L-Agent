package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/core"
)

// 本地设计工作台内置工具名常量，与 L mcp 对外工具集保持同名对齐。
const (
	ToolDesignList        = "design_list"
	ToolDesignCreate      = "design_create"
	ToolDesignInfo        = "design_info"
	ToolDesignOpen        = "design_open"
	ToolDesignBuild       = "design_build"
	ToolDesignDiagnostics = "design_diagnostics"
	ToolDesignSnapshot    = "design_snapshot"
	ToolDesignRestore     = "design_restore"
	ToolDesignFork        = "design_fork"
	ToolDesignScreenshot  = "design_screenshot"
	ToolDesignInspect     = "design_inspect"
	ToolDesignInteract    = "design_interact"
)

const (
	externalMCPPrefix      = "mcp__"
	maxBriefDiagnostics    = 5
	maxBriefRecentLogs     = 5
	maxDiagMessageRunes    = 240
	maxDiagFrameRunes      = 240
	maxDiagLogEntryRunes   = 200
	maxInspectElements     = 64
	maxInspectOverflow     = 24
	maxInspectConsole      = 16
	maxInspectTextRunes    = 2400
	maxInspectLabelRunes   = 120
)

var builtinDesignToolSet = map[string]struct{}{
	ToolDesignList:        {},
	ToolDesignCreate:      {},
	ToolDesignInfo:        {},
	ToolDesignOpen:        {},
	ToolDesignBuild:       {},
	ToolDesignDiagnostics: {},
	ToolDesignSnapshot:    {},
	ToolDesignRestore:     {},
	ToolDesignFork:        {},
	ToolDesignScreenshot:  {},
	ToolDesignInspect:     {},
	ToolDesignInteract:    {},
}

// IsDesignToolName 判断工具名是否属于本地设计工作台内置工具。
func IsDesignToolName(name string) bool {
	_, ok := builtinDesignToolSet[strings.ToLower(strings.TrimSpace(name))]
	return ok
}

// StripExternalDesignDuplicates 移除注册表中已存在的同名或外部 MCP 桥接同名设计工具，
// 确保内置设计工具绑定当前工作区与会话并唯一生效。
func StripExternalDesignDuplicates(reg *core.Registry) {
	if reg == nil {
		return
	}
	for _, existing := range reg.Names() {
		if IsDesignToolName(existing) {
			reg.Unregister(existing)
			continue
		}
		for _, remote := range extractExternalToolCandidates(existing) {
			if IsDesignToolName(remote) {
				reg.Unregister(existing)
				break
			}
		}
	}
}

// ShouldSkipExternalTool 判断外部工具（如 MCP 工具）是否与已注册内置工具或内置设计工具重复。
func ShouldSkipExternalTool(reg *core.Registry, extName string, hasDesignBackend bool) bool {
	trimmed := strings.TrimSpace(extName)
	if trimmed == "" {
		return true
	}
	if reg != nil && reg.Has(trimmed) {
		return true
	}
	if hasDesignBackend && IsDesignToolName(trimmed) {
		return true
	}
	for _, remote := range extractExternalToolCandidates(trimmed) {
		if reg != nil && reg.Has(remote) {
			return true
		}
		if hasDesignBackend && IsDesignToolName(remote) {
			return true
		}
	}
	return false
}

// extractExternalToolCandidates 从 mcp__<server>__<tool> 形式的注册名提取候选远端工具名。
func extractExternalToolCandidates(name string) []string {
	if !strings.HasPrefix(name, externalMCPPrefix) {
		return nil
	}
	rest := strings.TrimPrefix(name, externalMCPPrefix)
	var out []string
	if _, first, ok := strings.Cut(rest, "__"); ok && strings.TrimSpace(first) != "" {
		out = append(out, strings.TrimSpace(first))
	}
	if idx := strings.LastIndex(rest, "__"); idx >= 0 {
		last := strings.TrimSpace(rest[idx+2:])
		if last != "" && (len(out) == 0 || out[0] != last) {
			out = append(out, last)
		}
	}
	return out
}

// DesignSummaryItem 是当前工作区单个设计稿的简短摘要。
type DesignSummaryItem struct {
	ID                 string
	Name               string
	Dir                string
	RelDir             string
	Entry              string
	Revision           int
	ArtifactGeneration int
	Framework          string
	Language           string
	AdaptMode          string
	UpdatedAt          int64
}

// DesignCreateRequest 是创建设计稿的参数；工作区由服务端会话上下文强制绑定。
type DesignCreateRequest struct {
	Name           string
	Framework      string
	Language       string
	AdaptMode      string
	TargetPackage  string
	PackageManager string
	Styling        string
	Entry          string
	Pages          []string
	Options        map[string]json.RawMessage
}

// DesignInfoRequest 查询指定稿件详情；Revision > 0 时仅读取该历史版本的只读元数据与快照路径。
type DesignInfoRequest struct {
	ID       string
	Revision int
}

// DesignSourceInfo 描述稿件或版本的来源。
type DesignSourceInfo struct {
	Kind     string
	DesignID string
	Revision int
}

// DesignVersionItem 描述一条已封存的历史修订索引（不含源码正文）。
type DesignVersionItem struct {
	Revision    int
	SavedAt     int64
	Entry       string
	SourceDir   string
	HasArtifact bool
	ArtifactDir string
	Source      DesignSourceInfo
}

// DesignSchemeItem 描述同一工作区内存在分叉关系的方案摘要。
type DesignSchemeItem struct {
	ID        string
	Name      string
	Revision  int
	Origin    *DesignSourceInfo
	Confirmed *DesignConfirmedItem
}

// DesignConfirmedItem 描述某方案当前由用户确认的不可变修订。
type DesignConfirmedItem struct {
	SchemeID    string
	Name        string
	Revision    int
	Digest      string
	ConfirmedAt int64
}

// DesignInfoResult 返回稿件或单个指定修订的本地路径、入口与版本索引。
type DesignInfoResult struct {
	ID                 string
	Name               string
	WorkspacePath      string
	SelectedRevision   int
	Revision           int
	ArtifactGeneration int
	Framework          string
	Language           string
	AdaptMode          string
	TargetPackage      string
	PackageManager     string
	Styling            string
	Dir                string
	RelDir             string
	SourceDir          string
	ManifestPath       string
	Entry              string
	EntryPath          string
	PrimaryFiles       []string
	Pages              []string
	HasArtifact        bool
	ArtifactDir        string
	ArtifactEntry      string
	Source             DesignSourceInfo
	Versions           []DesignVersionItem
	Schemes            []DesignSchemeItem
	Confirmed          *DesignConfirmedItem
}

// DesignEnvIssue 描述编译或运行环境准备缺项。
type DesignEnvIssue struct {
	Kind    string
	Message string
	Retry   bool
}

// DesignDiagnosticItem 描述单条编译、构建或运行诊断。
type DesignDiagnosticItem struct {
	Phase   string
	Code    string
	Message string
	File    string
	Line    int
	Column  int
	Frame   string
}

// DesignLogItem 描述一条简短运行日志。
type DesignLogItem struct {
	Level     string
	Message   string
	Timestamp int64
}

// DesignOpenRequest 是打开独立预览的参数；工作区与来源会话由服务端上下文绑定。
type DesignOpenRequest struct {
	ID           string
	Revision     int
	Target       string
	Page         string
	Offline      bool
	Async        bool
	ForceBrowser bool
}

// DesignOpenResult 返回预览地址、产物入口与简短诊断。
type DesignOpenResult struct {
	ID                 string
	Name               string
	Revision           int
	Historical         bool
	Status             string
	ServingMode        string
	OpenedIn           string
	ClaimedBy          string
	URL                string
	Origin             string
	Dir                string
	HasArtifact        bool
	ArtifactDir        string
	ArtifactEntry      string
	SourceGeneration   int64
	ArtifactGeneration int64
	ArtifactStale      bool
	EnvIssue           *DesignEnvIssue
	Diagnostics        []DesignDiagnosticItem
}

// DesignBuildRequest 是执行离线静态构建的参数。
type DesignBuildRequest struct {
	ID        string
	Revision  int
	Offline   bool
	Sourcemap bool
}

// DesignBuildResult 返回构建状态、产物路径与简短诊断。
type DesignBuildResult struct {
	ID                 string
	Revision           int
	Historical         bool
	Success            bool
	DurationMs         int64
	SourceGeneration   int64
	ArtifactGeneration int64
	HasArtifact        bool
	ArtifactDir        string
	ArtifactEntry      string
	ArtifactStale      bool
	SnapshotAttached   bool
	EnvIssue           *DesignEnvIssue
	Diagnostics        []DesignDiagnosticItem
}

// DesignDiagnosticsRequest 是查询稿件或指定版本诊断的参数。
type DesignDiagnosticsRequest struct {
	ID       string
	Revision int
}

// DesignDiagnosticsResult 返回运行状态、产物入口、简短诊断与最近日志摘要。
type DesignDiagnosticsResult struct {
	ID                 string
	Revision           int
	Historical         bool
	Status             string
	ServingMode        string
	URL                string
	HasArtifact        bool
	ArtifactDir        string
	ArtifactEntry      string
	SourceGeneration   int64
	ArtifactGeneration int64
	ArtifactStale      bool
	EnvIssue           *DesignEnvIssue
	Diagnostics        []DesignDiagnosticItem
	RecentLogs         []DesignLogItem
}

// DesignSnapshotRequest 封存指定稿件当前修订快照。
type DesignSnapshotRequest struct {
	ID               string
	ExpectedRevision int
}

// DesignRestoreRequest 恢复指定稿件到目标历史版本（先封存在手修改再生成新修订）。
type DesignRestoreRequest struct {
	ID               string
	ExpectedRevision int
	Revision         int
}

// DesignForkRequest 从指定稿件的历史版本分叉出独立新方案。
type DesignForkRequest struct {
	ID               string
	ExpectedRevision int
	Revision         int
	Name             string
}

// DesignViewport 描述观察视口尺寸（CSS 像素）。
type DesignViewport struct {
	Width  int `json:"width"`
	Height int `json:"height"`
}

// DesignObserveRequest 是 design_screenshot 与 design_inspect 的参数。
type DesignObserveRequest struct {
	ID            string
	Revision      int
	Page          string
	Viewport      DesignViewport
	ObservationID string
	Offline       bool
}

// DesignInteractRequest 是 design_interact 的参数。
type DesignInteractRequest struct {
	DesignObserveRequest
	Action   string
	Selector string
	Text     string
	DeltaX   int
	DeltaY   int
}

// DesignObservationResult 描述独立观察页会话、版本代次与当前视口状态。
type DesignObservationResult struct {
	ObservationID      string
	ID                 string
	Revision           int
	Historical         bool
	ServingMode        string
	RenderedGeneration int64
	Page               string
	URL                string
	Viewport           DesignViewport
	StateNote          string
}

// DesignElementItem 描述页面可见语义或交互元素的位置与定位选择器。
type DesignElementItem struct {
	Selector string
	Tag      string
	Role     string
	Text     string
	X        int
	Y        int
	Width    int
	Height   int
}

// DesignOverflowItem 描述发生内容溢出的元素及超出尺寸。
type DesignOverflowItem struct {
	DesignElementItem
	ExcessX int
	ExcessY int
}

// DesignInspectResult 是 design_inspect 的结构化页面摘要。
type DesignInspectResult struct {
	DesignObservationResult
	Title     string
	Text      string
	Elements  []DesignElementItem
	Overflow  []DesignOverflowItem
	Console   []string
	Truncated bool
}

// DesignScreenshotResult 是 design_screenshot 的观察摘要与图像投递结果。
type DesignScreenshotResult struct {
	DesignObservationResult
	MediaType     string
	ByteSize      int
	ImageAttached bool
	ImageNote     string
}

// DesignBackend 是本地设计工作台内置工具依赖的服务端接口，由 daemon 绑定会话工作区与会话 ID 后注入。
type DesignBackend interface {
	ListDesigns(ctx context.Context) ([]DesignSummaryItem, error)
	CreateDesign(ctx context.Context, req DesignCreateRequest) (DesignInfoResult, error)
	GetDesignInfo(ctx context.Context, req DesignInfoRequest) (DesignInfoResult, error)
	OpenDesign(ctx context.Context, req DesignOpenRequest) (DesignOpenResult, error)
	BuildDesign(ctx context.Context, req DesignBuildRequest) (DesignBuildResult, error)
	GetDesignDiagnostics(ctx context.Context, req DesignDiagnosticsRequest) (DesignDiagnosticsResult, error)
	SnapshotDesign(ctx context.Context, req DesignSnapshotRequest) (DesignInfoResult, error)
	RestoreDesign(ctx context.Context, req DesignRestoreRequest) (DesignInfoResult, error)
	ForkDesign(ctx context.Context, req DesignForkRequest) (DesignInfoResult, error)
	InspectDesign(ctx context.Context, req DesignObserveRequest) (DesignInspectResult, error)
	ScreenshotDesign(ctx context.Context, req DesignObserveRequest) (DesignScreenshotResult, error)
	InteractDesign(ctx context.Context, req DesignInteractRequest) (DesignObservationResult, error)
}

func designTools(ts *toolset) []core.Tool {
	return []core.Tool{
		&designListTool{ts: ts},
		&designCreateTool{ts: ts},
		&designInfoTool{ts: ts},
		&designOpenTool{ts: ts},
		&designBuildTool{ts: ts},
		&designDiagnosticsTool{ts: ts},
		&designSnapshotTool{ts: ts},
		&designRestoreTool{ts: ts},
		&designForkTool{ts: ts},
		&designScreenshotTool{ts: ts},
		&designInspectTool{ts: ts},
		&designInteractTool{ts: ts},
	}
}

func (t *toolset) requireDesign(ctx context.Context) (DesignBackend, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if t.opts.Design == nil {
		return nil, fmt.Errorf("当前会话未接入本地设计工作台服务")
	}
	return t.opts.Design, nil
}

type designListTool struct{ ts *toolset }

func (t *designListTool) Name() string { return ToolDesignList }

func (t *designListTool) Description() string {
	return "列出当前工作区的设计稿摘要（ID、名称、框架、当前修订、入口与稿件根目录路径）。"
}

func (t *designListTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{}}`)
}

func (t *designListTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	var args struct{}
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	backend, err := t.ts.requireDesign(ctx)
	if err != nil {
		return "", err
	}
	items, err := backend.ListDesigns(ctx)
	if err != nil {
		return "", err
	}
	if len(items) == 0 {
		return "当前工作区暂无设计稿。", nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "当前工作区共 %d 份设计稿：\n", len(items))
	for _, it := range items {
		loc := it.Dir
		if it.RelDir != "" {
			loc = fmt.Sprintf("%s（相对路径 %s）", it.Dir, it.RelDir)
		}
		fmt.Fprintf(&b, "- id=%s 名称=%q 框架=%s/%s 模式=%s 修订=v%d 入口=%s 目录=%s\n",
			it.ID, it.Name, it.Framework, it.Language, it.AdaptMode, it.Revision, it.Entry, loc)
	}
	return strings.TrimRight(b.String(), "\n"), nil
}

type designCreateTool struct{ ts *toolset }

func (t *designCreateTool) Name() string { return ToolDesignCreate }

func (t *designCreateTool) Description() string {
	return "在当前工作区创建设计稿并准备初始模板，返回稳定稿件 ID、可编辑根目录 dir、入口路径与当前修订。创建后通过 read/edit/write 按需编辑稿根内文件。"
}

func (t *designCreateTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "name": { "type": "string", "description": "稿件显示名称" },
    "framework": { "type": "string", "enum": ["react", "vue", "html"], "description": "技术框架：react、vue 或 html" },
    "language": { "type": "string", "enum": ["ts", "tsx", "js", "jsx", "html"], "description": "源码语言，省略时按框架取默认值" },
    "adaptMode": { "type": "string", "enum": ["project", "standalone"], "description": "适配模式：project 复用当前项目前端栈，standalone 为独立模板，省略默认 standalone" },
    "targetPackage": { "type": "string", "description": "project 模式下的项目内目标前端包相对路径，可省略" },
    "packageManager": { "type": "string", "description": "包管理器标识，可省略" },
    "styling": { "type": "string", "description": "样式方案标识（如 tailwind、scss、css），可省略" },
    "entry": { "type": "string", "description": "相对稿件目录的入口路径，省略按框架取默认入口" },
    "pages": { "type": "array", "items": { "type": "string" }, "description": "页面相对路径列表，可省略" },
    "options": { "type": "object", "description": "扩展技术选型键值，可省略" }
  }
}`)
}

func (t *designCreateTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	var args struct {
		Name           string                     `json:"name"`
		Framework      string                     `json:"framework"`
		Language       string                     `json:"language"`
		AdaptMode      string                     `json:"adaptMode"`
		TargetPackage  string                     `json:"targetPackage"`
		PackageManager string                     `json:"packageManager"`
		Styling        string                     `json:"styling"`
		Entry          string                     `json:"entry"`
		Pages          []string                   `json:"pages"`
		Options        map[string]json.RawMessage `json:"options"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	backend, err := t.ts.requireDesign(ctx)
	if err != nil {
		return "", err
	}
	info, err := backend.CreateDesign(ctx, DesignCreateRequest{
		Name:           strings.TrimSpace(args.Name),
		Framework:      strings.TrimSpace(args.Framework),
		Language:       strings.TrimSpace(args.Language),
		AdaptMode:      strings.TrimSpace(args.AdaptMode),
		TargetPackage:  strings.TrimSpace(args.TargetPackage),
		PackageManager: strings.TrimSpace(args.PackageManager),
		Styling:        strings.TrimSpace(args.Styling),
		Entry:          strings.TrimSpace(args.Entry),
		Pages:          args.Pages,
		Options:        args.Options,
	})
	if err != nil {
		return "", err
	}
	return formatDesignInfo("已创建设计稿", info), nil
}

type designInfoTool struct{ ts *toolset }

func (t *designInfoTool) Name() string { return ToolDesignInfo }

func (t *designInfoTool) Description() string {
	return "按 id 查询当前工作区的设计稿路径、入口、修订与关联方案。指定 revision（>0）时仅返回该所选历史版本的只读快照路径与元数据，不携带其他修订或在手未定稿内容。"
}

func (t *designInfoTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "id": { "type": "string", "description": "稿件稳定 ID（形如 d-...）" },
    "revision": { "type": "integer", "description": "可选历史修订号；省略或为 0 时查询当前稿及版本列表，大于 0 时仅返回该版本的只读快照信息" }
  },
  "required": ["id"]
}`)
}

func (t *designInfoTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	var args struct {
		ID       string `json:"id"`
		Revision int    `json:"revision"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	if err := requireText("id", args.ID); err != nil {
		return "", err
	}
	if args.Revision < 0 {
		return "", fmt.Errorf("参数 revision 不能为负数")
	}
	backend, err := t.ts.requireDesign(ctx)
	if err != nil {
		return "", err
	}
	info, err := backend.GetDesignInfo(ctx, DesignInfoRequest{
		ID:       strings.TrimSpace(args.ID),
		Revision: args.Revision,
	})
	if err != nil {
		return "", err
	}
	head := "设计稿详情"
	if info.SelectedRevision > 0 {
		head = fmt.Sprintf("设计稿指定版本 v%d（只读快照）", info.SelectedRevision)
	}
	return formatDesignInfo(head, info), nil
}

type designOpenTool struct{ ts *toolset }

func (t *designOpenTool) Name() string { return ToolDesignOpen }

func (t *designOpenTool) Description() string {
	return "打开或复用当前工作区设计稿 id 的独立回环预览（自动关联当前会话），返回预览 URL、产物入口路径与简短诊断。新建或首次改稿前调用，让桌面在改稿开始时就显示预览；target 省略时仅请求桌面认领，不默认拉起系统浏览器；显式传 browser 或 none 时按原意图执行。revision>0 时打开指定历史版本只读预览。"
}

func (t *designOpenTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "id": { "type": "string", "description": "稿件稳定 ID" },
    "revision": { "type": "integer", "description": "可选历史修订号，0 或省略为当前实时预览，大于 0 为只读历史预览" },
    "target": { "type": "string", "enum": ["auto", "desktop", "browser", "none"], "description": "展示去向；省略默认 desktop（仅桌面认领，未认领返回 none）；browser 显式唤起系统浏览器，none 仅准备预览源不展示" },
    "page": { "type": "string", "description": "初始相对页面路径或 hash 路由，可省略" },
    "offline": { "type": "boolean", "description": "是否仅用离线本地缓存准备环境" },
    "async": { "type": "boolean", "description": "为 true 时先返回已有静态产物并在后台启动开发服务" },
    "forceBrowser": { "type": "boolean", "description": "target 为 browser 时是否忽略去重强制唤起浏览器" }
  },
  "required": ["id"]
}`)
}

func (t *designOpenTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	var args struct {
		ID           string `json:"id"`
		Revision     int    `json:"revision"`
		Target       string `json:"target"`
		Page         string `json:"page"`
		Offline      bool   `json:"offline"`
		Async        bool   `json:"async"`
		ForceBrowser bool   `json:"forceBrowser"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	if err := requireText("id", args.ID); err != nil {
		return "", err
	}
	if args.Revision < 0 {
		return "", fmt.Errorf("参数 revision 不能为负数")
	}
	backend, err := t.ts.requireDesign(ctx)
	if err != nil {
		return "", err
	}
	res, err := backend.OpenDesign(ctx, DesignOpenRequest{
		ID:           strings.TrimSpace(args.ID),
		Revision:     args.Revision,
		Target:       strings.TrimSpace(args.Target),
		Page:         strings.TrimSpace(args.Page),
		Offline:      args.Offline,
		Async:        args.Async,
		ForceBrowser: args.ForceBrowser,
	})
	if err != nil {
		return "", err
	}
	return formatDesignOpen(res), nil
}

type designBuildTool struct{ ts *toolset }

func (t *designBuildTool) Name() string { return ToolDesignBuild }

func (t *designBuildTool) Description() string {
	return "对当前工作区设计稿 id 执行离线静态构建，返回产物路径与简短诊断；revision>0 时构建或复用指定历史版本产物。"
}

func (t *designBuildTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "id": { "type": "string", "description": "稿件稳定 ID" },
    "revision": { "type": "integer", "description": "可选历史修订号，0 或省略时构建当前源码" },
    "offline": { "type": "boolean", "description": "是否仅用离线本地缓存" },
    "sourcemap": { "type": "boolean", "description": "是否输出 sourcemap，默认 false" }
  },
  "required": ["id"]
}`)
}

func (t *designBuildTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	var args struct {
		ID        string `json:"id"`
		Revision  int    `json:"revision"`
		Offline   bool   `json:"offline"`
		Sourcemap bool   `json:"sourcemap"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	if err := requireText("id", args.ID); err != nil {
		return "", err
	}
	if args.Revision < 0 {
		return "", fmt.Errorf("参数 revision 不能为负数")
	}
	backend, err := t.ts.requireDesign(ctx)
	if err != nil {
		return "", err
	}
	res, err := backend.BuildDesign(ctx, DesignBuildRequest{
		ID:        strings.TrimSpace(args.ID),
		Revision:  args.Revision,
		Offline:   args.Offline,
		Sourcemap: args.Sourcemap,
	})
	if err != nil {
		return "", err
	}
	return formatDesignBuild(res), nil
}

type designDiagnosticsTool struct{ ts *toolset }

func (t *designDiagnosticsTool) Name() string { return ToolDesignDiagnostics }

func (t *designDiagnosticsTool) Description() string {
	return "查询当前工作区设计稿 id（或指定历史 revision）的运行状态、产物状态与简短编译/运行诊断。"
}

func (t *designDiagnosticsTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "id": { "type": "string", "description": "稿件稳定 ID" },
    "revision": { "type": "integer", "description": "可选历史修订号，0 或省略时查询当前稿" }
  },
  "required": ["id"]
}`)
}

func (t *designDiagnosticsTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	var args struct {
		ID       string `json:"id"`
		Revision int    `json:"revision"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	if err := requireText("id", args.ID); err != nil {
		return "", err
	}
	if args.Revision < 0 {
		return "", fmt.Errorf("参数 revision 不能为负数")
	}
	backend, err := t.ts.requireDesign(ctx)
	if err != nil {
		return "", err
	}
	res, err := backend.GetDesignDiagnostics(ctx, DesignDiagnosticsRequest{
		ID:       strings.TrimSpace(args.ID),
		Revision: args.Revision,
	})
	if err != nil {
		return "", err
	}
	return formatDesignDiagnosticsResult(res), nil
}

type designSnapshotTool struct{ ts *toolset }

func (t *designSnapshotTool) Name() string { return ToolDesignSnapshot }

func (t *designSnapshotTool) Description() string {
	return "按内容摘要封存设计稿 id 的版本快照；expectedRevision 填当前修订号，源码无变化时复用已有修订不产生冗余版本。"
}

func (t *designSnapshotTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "id": { "type": "string", "description": "稿件稳定 ID" },
    "expectedRevision": { "type": "integer", "description": "调用方当前看到的稿件修订号" }
  },
  "required": ["id", "expectedRevision"]
}`)
}

func (t *designSnapshotTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	var args struct {
		ID               string `json:"id"`
		ExpectedRevision int    `json:"expectedRevision"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	if err := requireText("id", args.ID); err != nil {
		return "", err
	}
	if args.ExpectedRevision < 1 {
		return "", fmt.Errorf("参数 expectedRevision 必须为正整数")
	}
	backend, err := t.ts.requireDesign(ctx)
	if err != nil {
		return "", err
	}
	info, err := backend.SnapshotDesign(ctx, DesignSnapshotRequest{
		ID:               strings.TrimSpace(args.ID),
		ExpectedRevision: args.ExpectedRevision,
	})
	if err != nil {
		return "", err
	}
	return formatDesignInfo("已保存设计稿版本快照", info), nil
}

type designRestoreTool struct{ ts *toolset }

func (t *designRestoreTool) Name() string { return ToolDesignRestore }

func (t *designRestoreTool) Description() string {
	return "将设计稿 id 恢复到指定历史修订 revision（先封存在手修改再生成新修订）；expectedRevision 填当前修订号。"
}

func (t *designRestoreTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "id": { "type": "string", "description": "稿件稳定 ID" },
    "expectedRevision": { "type": "integer", "description": "调用方当前看到的稿件修订号" },
    "revision": { "type": "integer", "description": "要恢复到的目标历史修订号" }
  },
  "required": ["id", "expectedRevision", "revision"]
}`)
}

func (t *designRestoreTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	var args struct {
		ID               string `json:"id"`
		ExpectedRevision int    `json:"expectedRevision"`
		Revision         int    `json:"revision"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	if err := requireText("id", args.ID); err != nil {
		return "", err
	}
	if args.ExpectedRevision < 1 || args.Revision < 1 {
		return "", fmt.Errorf("参数 expectedRevision 与 revision 必须为正整数")
	}
	backend, err := t.ts.requireDesign(ctx)
	if err != nil {
		return "", err
	}
	info, err := backend.RestoreDesign(ctx, DesignRestoreRequest{
		ID:               strings.TrimSpace(args.ID),
		ExpectedRevision: args.ExpectedRevision,
		Revision:         args.Revision,
	})
	if err != nil {
		return "", err
	}
	return formatDesignInfo("已恢复设计稿历史版本", info), nil
}

type designForkTool struct{ ts *toolset }

func (t *designForkTool) Name() string { return ToolDesignFork }

func (t *designForkTool) Description() string {
	return "从设计稿 id 的指定历史修订 revision 分叉出独立新方案，返回新方案稳定 ID 与可编辑目录；expectedRevision 填源稿当前修订号。"
}

func (t *designForkTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "id": { "type": "string", "description": "源稿件稳定 ID" },
    "expectedRevision": { "type": "integer", "description": "调用方当前看到的源稿修订号" },
    "revision": { "type": "integer", "description": "作为分叉起点的已封存修订号" },
    "name": { "type": "string", "description": "新方案显示名称，可省略" }
  },
  "required": ["id", "expectedRevision", "revision"]
}`)
}

func (t *designForkTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	var args struct {
		ID               string `json:"id"`
		ExpectedRevision int    `json:"expectedRevision"`
		Revision         int    `json:"revision"`
		Name             string `json:"name"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	if err := requireText("id", args.ID); err != nil {
		return "", err
	}
	if args.ExpectedRevision < 1 || args.Revision < 1 {
		return "", fmt.Errorf("参数 expectedRevision 与 revision 必须为正整数")
	}
	backend, err := t.ts.requireDesign(ctx)
	if err != nil {
		return "", err
	}
	info, err := backend.ForkDesign(ctx, DesignForkRequest{
		ID:               strings.TrimSpace(args.ID),
		ExpectedRevision: args.ExpectedRevision,
		Revision:         args.Revision,
		Name:             strings.TrimSpace(args.Name),
	})
	if err != nil {
		return "", err
	}
	return formatDesignInfo("已分叉设计稿新方案", info), nil
}

func formatDesignInfo(head string, info DesignInfoResult) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s：id=%s 名称=%q 框架=%s/%s 模式=%s 修订=v%d",
		head, info.ID, info.Name, info.Framework, info.Language, info.AdaptMode, info.Revision)
	if info.TargetPackage != "" {
		fmt.Fprintf(&b, " 目标包=%s", info.TargetPackage)
	}
	if info.Styling != "" {
		fmt.Fprintf(&b, " 样式=%s", info.Styling)
	}
	if info.Source.Kind != "" && info.Source.Kind != "new" {
		fmt.Fprintf(&b, " 来源=%s(%s@v%d)", info.Source.Kind, info.Source.DesignID, info.Source.Revision)
	}
	if info.SelectedRevision > 0 {
		fmt.Fprintf(&b, "\n只读快照源码根：%s", info.SourceDir)
	} else if info.Dir != "" {
		if info.RelDir != "" {
			fmt.Fprintf(&b, "\n可编辑稿根：%s（相对工作区 %s）", info.Dir, info.RelDir)
		} else {
			fmt.Fprintf(&b, "\n可编辑稿根：%s", info.Dir)
		}
	}
	if info.EntryPath != "" {
		fmt.Fprintf(&b, "\n入口文件：%s（%s）", info.EntryPath, info.Entry)
	} else if info.Entry != "" {
		fmt.Fprintf(&b, "\n入口：%s", info.Entry)
	}
	if len(info.PrimaryFiles) > 0 {
		fmt.Fprintf(&b, "\n主要源码路径：%s", strings.Join(info.PrimaryFiles, "、"))
	}
	if len(info.Pages) > 0 {
		fmt.Fprintf(&b, "\n页面列表：%s", strings.Join(info.Pages, "、"))
	}
	if info.ArtifactEntry != "" {
		fmt.Fprintf(&b, "\n静态产物入口：%s", info.ArtifactEntry)
	} else if info.ArtifactDir != "" {
		fmt.Fprintf(&b, "\n静态产物目录：%s", info.ArtifactDir)
	}
	if info.SelectedRevision > 0 {
		b.WriteString("\n提示：以上路径为指定历史版本的只读快照，按需用 read/glob 查看目标组件，勿直接改写只读目录。")
		return b.String()
	}
	if info.Confirmed != nil {
		fmt.Fprintf(&b, "\n已确认定稿：v%d（确认时间 %s，摘要 %s）", info.Confirmed.Revision,
			time.UnixMilli(info.Confirmed.ConfirmedAt).Format("2006-01-02 15:04:05"), info.Confirmed.Digest)
		b.WriteString("\n提示：正式开发只按已确认修订读取，勿把在手未确认改动当作定稿。")
	} else {
		b.WriteString("\n已确认定稿：无（尚未由用户确认，正式开发不得读取在手未确认变更）。")
	}
	if len(info.Versions) > 0 {
		fmt.Fprintf(&b, "\n已封存版本（共 %d 个）：", len(info.Versions))
		for _, v := range info.Versions {
			art := "无静态产物"
			if v.HasArtifact {
				art = "含静态产物"
			}
			saved := ""
			if v.SavedAt > 0 {
				saved = " " + time.UnixMilli(v.SavedAt).Format("2006-01-02 15:04:05")
			}
			fmt.Fprintf(&b, "\n  - v%d%s 入口=%s（%s） 快照根=%s", v.Revision, saved, v.Entry, art, v.SourceDir)
		}
	}
	if len(info.Schemes) > 1 {
		fmt.Fprintf(&b, "\n同组方案（共 %d 个）：", len(info.Schemes))
		for _, sc := range info.Schemes {
			origin := ""
			if sc.Origin != nil && sc.Origin.DesignID != "" {
				origin = fmt.Sprintf(" 分叉自 %s@v%d", sc.Origin.DesignID, sc.Origin.Revision)
			}
			confirmed := "未确认"
			if sc.Confirmed != nil {
				confirmed = fmt.Sprintf("已确认=v%d", sc.Confirmed.Revision)
			}
			fmt.Fprintf(&b, "\n  - id=%s 名称=%q 当前修订=v%d %s%s", sc.ID, sc.Name, sc.Revision, confirmed, origin)
		}
	}
	return b.String()
}

func formatDesignOpen(res DesignOpenResult) string {
	var b strings.Builder
	modeLabel := "实时预览"
	if res.Historical {
		modeLabel = "历史只读预览"
	}
	fmt.Fprintf(&b, "已打开%s：id=%s 修订=v%d 状态=%s 服务模式=%s 打开位置=%s",
		modeLabel, res.ID, res.Revision, res.Status, res.ServingMode, res.OpenedIn)
	if res.ClaimedBy != "" {
		fmt.Fprintf(&b, " 桌面窗口=%s", res.ClaimedBy)
	}
	if res.URL != "" {
		fmt.Fprintf(&b, "\n预览地址：%s", res.URL)
	}
	if !res.Historical && res.Dir != "" {
		fmt.Fprintf(&b, "\n可编辑稿根：%s", res.Dir)
	}
	if res.ArtifactEntry != "" {
		stale := ""
		if res.ArtifactStale {
			stale = "（当前源码未生效，暂显最近成功产物）"
		}
		fmt.Fprintf(&b, "\n静态产物入口：%s%s", res.ArtifactEntry, stale)
	}
	appendEnvIssueAndDiagnostics(&b, res.EnvIssue, res.Diagnostics)
	return b.String()
}

func formatDesignBuild(res DesignBuildResult) string {
	var b strings.Builder
	state := "成功"
	if !res.Success {
		state = "失败"
	}
	fmt.Fprintf(&b, "设计稿构建%s：id=%s 修订=v%d 耗时=%dms", state, res.ID, res.Revision, res.DurationMs)
	if res.SnapshotAttached {
		b.WriteString("（已关联版本快照产物）")
	}
	if res.ArtifactEntry != "" {
		stale := ""
		if res.ArtifactStale {
			stale = "（旧产物保留，最新源码构建未通过）"
		}
		fmt.Fprintf(&b, "\n静态产物入口：%s%s", res.ArtifactEntry, stale)
	} else if res.ArtifactDir != "" {
		fmt.Fprintf(&b, "\n静态产物目录：%s", res.ArtifactDir)
	}
	appendEnvIssueAndDiagnostics(&b, res.EnvIssue, res.Diagnostics)
	return b.String()
}

func formatDesignDiagnosticsResult(res DesignDiagnosticsResult) string {
	var b strings.Builder
	fmt.Fprintf(&b, "设计稿诊断：id=%s 修订=v%d 状态=%s", res.ID, res.Revision, res.Status)
	if res.ServingMode != "" {
		fmt.Fprintf(&b, " 服务模式=%s", res.ServingMode)
	}
	if res.ArtifactStale {
		b.WriteString(" 产物状态=待更新")
	} else if res.HasArtifact {
		b.WriteString(" 产物状态=已同步")
	}
	if res.URL != "" {
		fmt.Fprintf(&b, "\n预览地址：%s", res.URL)
	}
	if res.ArtifactEntry != "" {
		fmt.Fprintf(&b, "\n静态产物入口：%s", res.ArtifactEntry)
	}
	if res.EnvIssue == nil && len(res.Diagnostics) == 0 {
		b.WriteString("\n诊断：无编译或运行错误。")
	} else {
		appendEnvIssueAndDiagnostics(&b, res.EnvIssue, res.Diagnostics)
	}
	if len(res.RecentLogs) > 0 {
		logs := res.RecentLogs
		if len(logs) > maxBriefRecentLogs {
			logs = logs[len(logs)-maxBriefRecentLogs:]
		}
		fmt.Fprintf(&b, "\n最近日志（%d 条）：", len(logs))
		for _, item := range logs {
			fmt.Fprintf(&b, "\n  [%s] %s", item.Level, truncateBriefText(singleLineText(item.Message), maxDiagLogEntryRunes))
		}
	}
	return b.String()
}

func appendEnvIssueAndDiagnostics(b *strings.Builder, issue *DesignEnvIssue, diags []DesignDiagnosticItem) {
	if issue != nil {
		retry := "不可重试"
		if issue.Retry {
			retry = "可重试"
		}
		fmt.Fprintf(b, "\n环境问题[%s]（%s）：%s", issue.Kind, retry, truncateBriefText(singleLineText(issue.Message), maxDiagMessageRunes))
	}
	if len(diags) == 0 {
		return
	}
	shown := len(diags)
	if shown > maxBriefDiagnostics {
		shown = maxBriefDiagnostics
	}
	fmt.Fprintf(b, "\n简短诊断（共 %d 条）：", len(diags))
	for _, d := range diags[:shown] {
		loc := strings.TrimSpace(d.File)
		if loc != "" && d.Line > 0 {
			if d.Column > 0 {
				loc = fmt.Sprintf("%s:%d:%d", loc, d.Line, d.Column)
			} else {
				loc = fmt.Sprintf("%s:%d", loc, d.Line)
			}
		}
		head := d.Phase
		if d.Code != "" {
			head = fmt.Sprintf("%s/%s", head, d.Code)
		}
		if loc != "" {
			fmt.Fprintf(b, "\n  - [%s] %s：%s", head, loc, truncateBriefText(singleLineText(d.Message), maxDiagMessageRunes))
		} else {
			fmt.Fprintf(b, "\n  - [%s] %s", head, truncateBriefText(singleLineText(d.Message), maxDiagMessageRunes))
		}
		if frame := compactDiagnosticFrame(d.Frame); frame != "" {
			fmt.Fprintf(b, "\n    %s", frame)
		}
	}
	if len(diags) > shown {
		fmt.Fprintf(b, "\n  ... 其余 %d 条诊断已省略", len(diags)-shown)
	}
}

func compactDiagnosticFrame(frame string) string {
	trimmed := strings.TrimSpace(strings.ReplaceAll(frame, "\r\n", "\n"))
	if trimmed == "" {
		return ""
	}
	lines := strings.Split(trimmed, "\n")
	if len(lines) > 3 {
		lines = lines[:3]
	}
	joined := strings.Join(lines, " | ")
	return truncateBriefText(joined, maxDiagFrameRunes)
}

func singleLineText(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func truncateBriefText(s string, limit int) string {
	if limit <= 0 {
		return ""
	}
	runes := []rune(strings.TrimSpace(s))
	if len(runes) <= limit {
		return string(runes)
	}
	return string(runes[:limit]) + "…"
}

const observeParametersSchema = `{
  "type": "object",
  "properties": {
    "id": { "type": "string", "description": "稿件稳定 ID" },
    "revision": { "type": "integer", "description": "可选历史修订号，0 或省略为当前稿，大于 0 为指定历史快照" },
    "page": { "type": "string", "description": "可选初始相对页面路径或 hash 路由" },
    "viewport": {
      "type": "object",
      "description": "可选视口尺寸（CSS 像素，首次调用默认 1280x820）",
      "properties": {
        "width": { "type": "integer", "description": "视口宽度（CSS 像素）" },
        "height": { "type": "integer", "description": "视口高度（CSS 像素）" }
      },
      "required": ["width", "height"]
    },
    "observationId": { "type": "string", "description": "可选观察会话标识；省略时新建观察标签，后续传入以复用同一标签状态" },
    "offline": { "type": "boolean", "description": "是否仅用离线本地缓存准备环境" }
  },
  "required": ["id"]
}`

type designObserveArgs struct {
	ID            string         `json:"id"`
	Revision      int            `json:"revision"`
	Page          string         `json:"page"`
	Viewport      DesignViewport `json:"viewport"`
	ObservationID string         `json:"observationId"`
	Offline       bool           `json:"offline"`
}

func toDesignObserveRequest(args designObserveArgs) (DesignObserveRequest, error) {
	if err := requireText("id", args.ID); err != nil {
		return DesignObserveRequest{}, err
	}
	if args.Revision < 0 {
		return DesignObserveRequest{}, fmt.Errorf("参数 revision 不能为负数")
	}
	return DesignObserveRequest{
		ID:            strings.TrimSpace(args.ID),
		Revision:      args.Revision,
		Page:          strings.TrimSpace(args.Page),
		Viewport:      args.Viewport,
		ObservationID: strings.TrimSpace(args.ObservationID),
		Offline:       args.Offline,
	}, nil
}

type designScreenshotTool struct{ ts *toolset }

func (t *designScreenshotTool) Name() string { return ToolDesignScreenshot }

func (t *designScreenshotTool) Description() string {
	return "对当前工作区设计稿 id 的隔离观察页截图，返回包含 observationId、revision、renderedGeneration、url、viewport 与 stateNote 的摘要；视觉模型会同时收到页面图像附件，纯文本模型仅收到观察摘要（建议改用 design_inspect）。"
}

func (t *designScreenshotTool) Parameters() json.RawMessage {
	return json.RawMessage(observeParametersSchema)
}

func (t *designScreenshotTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	var args designObserveArgs
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	req, err := toDesignObserveRequest(args)
	if err != nil {
		return "", err
	}
	backend, err := t.ts.requireDesign(ctx)
	if err != nil {
		return "", err
	}
	res, err := backend.ScreenshotDesign(ctx, req)
	if err != nil {
		return "", err
	}
	return formatDesignScreenshot(res), nil
}

type designInspectTool struct{ ts *toolset }

func (t *designInspectTool) Name() string { return ToolDesignInspect }

func (t *designInspectTool) Description() string {
	return "检查当前工作区设计稿 id 的隔离观察页，返回适用于纯文本与视觉模型的结构化摘要：observationId、revision、renderedGeneration、url、viewport、stateNote、title、text、elements（含可用于 design_interact 的 selector）、overflow 与 console。传入同一 observationId 可复用交互后的页面状态。"
}

func (t *designInspectTool) Parameters() json.RawMessage {
	return json.RawMessage(observeParametersSchema)
}

func (t *designInspectTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	var args designObserveArgs
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	req, err := toDesignObserveRequest(args)
	if err != nil {
		return "", err
	}
	backend, err := t.ts.requireDesign(ctx)
	if err != nil {
		return "", err
	}
	res, err := backend.InspectDesign(ctx, req)
	if err != nil {
		return "", err
	}
	return formatDesignInspect(res), nil
}

type designInteractTool struct{ ts *toolset }

func (t *designInteractTool) Name() string { return ToolDesignInteract }

func (t *designInteractTool) Description() string {
	return "在当前工作区设计稿 id 的隔离观察页上复现交互（action 可取 click、input 或 scroll），返回更新后的 observationId、revision、renderedGeneration、url、viewport 与 stateNote。click 与 input 需提供 selector（可取自 design_inspect 的 elements[].selector）；scroll 需提供非零 deltaX 或 deltaY。操作后可携带同一 observationId 调用 design_inspect 或 design_screenshot 验证。"
}

func (t *designInteractTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "id": { "type": "string", "description": "稿件稳定 ID" },
    "action": { "type": "string", "enum": ["click", "input", "scroll"], "description": "交互动作：click、input 或 scroll" },
    "selector": { "type": "string", "description": "目标元素 CSS 选择器；click 与 input 必填，scroll 省略时滚动整页" },
    "text": { "type": "string", "description": "action 为 input 时写入输入框的替换文本" },
    "deltaX": { "type": "integer", "description": "action 为 scroll 时的横向相对滚动量（CSS 像素）" },
    "deltaY": { "type": "integer", "description": "action 为 scroll 时的纵向相对滚动量（CSS 像素）" },
    "revision": { "type": "integer", "description": "可选历史修订号，0 或省略为当前稿，大于 0 为指定历史快照" },
    "page": { "type": "string", "description": "可选初始相对页面路径或 hash 路由" },
    "viewport": {
      "type": "object",
      "description": "可选视口尺寸（CSS 像素，首次调用默认 1280x820）",
      "properties": {
        "width": { "type": "integer", "description": "视口宽度（CSS 像素）" },
        "height": { "type": "integer", "description": "视口高度（CSS 像素）" }
      },
      "required": ["width", "height"]
    },
    "observationId": { "type": "string", "description": "可选观察会话标识；建议传入已有 observationId 以在同一隔离页面内操作" },
    "offline": { "type": "boolean", "description": "是否仅用离线本地缓存准备环境" }
  },
  "required": ["id", "action"]
}`)
}

func (t *designInteractTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	var args struct {
		designObserveArgs
		Action   string `json:"action"`
		Selector string `json:"selector"`
		Text     string `json:"text"`
		DeltaX   int    `json:"deltaX"`
		DeltaY   int    `json:"deltaY"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	base, err := toDesignObserveRequest(args.designObserveArgs)
	if err != nil {
		return "", err
	}
	if err := requireText("action", args.Action); err != nil {
		return "", err
	}
	backend, err := t.ts.requireDesign(ctx)
	if err != nil {
		return "", err
	}
	res, err := backend.InteractDesign(ctx, DesignInteractRequest{
		DesignObserveRequest: base,
		Action:               strings.TrimSpace(args.Action),
		Selector:             strings.TrimSpace(args.Selector),
		Text:                 args.Text,
		DeltaX:               args.DeltaX,
		DeltaY:               args.DeltaY,
	})
	if err != nil {
		return "", err
	}
	return formatDesignInteract(res), nil
}

func formatDesignObservation(head string, obs DesignObservationResult) string {
	var b strings.Builder
	scope := "当前稿"
	if obs.Historical {
		scope = "历史只读快照"
	}
	fmt.Fprintf(&b, "%s：id=%s 修订=v%d（%s） observationId=%s 服务模式=%s 渲染代次=%d 视口=%dx%d",
		head, obs.ID, obs.Revision, scope, obs.ObservationID, obs.ServingMode, obs.RenderedGeneration,
		obs.Viewport.Width, obs.Viewport.Height)
	if obs.URL != "" {
		fmt.Fprintf(&b, "\n页面地址：%s", obs.URL)
	}
	if obs.Page != "" {
		fmt.Fprintf(&b, "（初始定位 page=%s）", obs.Page)
	}
	if obs.StateNote != "" {
		fmt.Fprintf(&b, "\n状态说明：%s", obs.StateNote)
	}
	return b.String()
}

func formatDesignScreenshot(res DesignScreenshotResult) string {
	var b strings.Builder
	b.WriteString(formatDesignObservation("设计稿页面截图", res.DesignObservationResult))
	fmt.Fprintf(&b, "\n图像格式：%s（%d 字节）", res.MediaType, res.ByteSize)
	if res.ImageAttached {
		b.WriteString("\n图像投递：已附带给当前视觉模型。")
	} else {
		b.WriteString("\n图像投递：未附带像素图像。")
	}
	if strings.TrimSpace(res.ImageNote) != "" {
		fmt.Fprintf(&b, "\n提示：%s", strings.TrimSpace(res.ImageNote))
	}
	return b.String()
}

func formatDesignInspect(res DesignInspectResult) string {
	var b strings.Builder
	b.WriteString(formatDesignObservation("设计稿页面检查", res.DesignObservationResult))
	if res.Title != "" {
		fmt.Fprintf(&b, "\n页面标题：%s", truncateBriefText(singleLineText(res.Title), 160))
	}
	if res.Truncated {
		b.WriteString("\n截断标记：true（页面文本或元素列表已按上限截断）")
	}
	if text := truncateBriefText(strings.TrimSpace(res.Text), maxInspectTextRunes); text != "" {
		fmt.Fprintf(&b, "\n可见文本：\n%s", text)
	} else {
		b.WriteString("\n可见文本：（空）")
	}

	if len(res.Elements) == 0 {
		b.WriteString("\n交互与语义元素：无")
	} else {
		shown := len(res.Elements)
		if shown > maxInspectElements {
			shown = maxInspectElements
		}
		fmt.Fprintf(&b, "\n交互与语义元素（共 %d 个", len(res.Elements))
		if len(res.Elements) > shown {
			fmt.Fprintf(&b, "，展示前 %d 个", shown)
		}
		b.WriteString("）：")
		for _, el := range res.Elements[:shown] {
			role := ""
			if el.Role != "" {
				role = fmt.Sprintf(" role=%s", el.Role)
			}
			label := truncateBriefText(singleLineText(el.Text), maxInspectLabelRunes)
			if label != "" {
				label = fmt.Sprintf(" %q", label)
			}
			fmt.Fprintf(&b, "\n  - [%s%s] (%d,%d %dx%d)%s selector=%s",
				el.Tag, role, el.X, el.Y, el.Width, el.Height, label, el.Selector)
		}
	}

	if len(res.Overflow) == 0 {
		b.WriteString("\n布局溢出：无")
	} else {
		shown := len(res.Overflow)
		if shown > maxInspectOverflow {
			shown = maxInspectOverflow
		}
		fmt.Fprintf(&b, "\n布局溢出（共 %d 处", len(res.Overflow))
		if len(res.Overflow) > shown {
			fmt.Fprintf(&b, "，展示前 %d 处", shown)
		}
		b.WriteString("）：")
		for _, ov := range res.Overflow[:shown] {
			fmt.Fprintf(&b, "\n  - [%s] excessX=%d excessY=%d (%d,%d %dx%d) selector=%s",
				ov.Tag, ov.ExcessX, ov.ExcessY, ov.X, ov.Y, ov.Width, ov.Height, ov.Selector)
		}
	}

	if len(res.Console) == 0 {
		b.WriteString("\n控制台异常/警告：无")
	} else {
		shown := len(res.Console)
		if shown > maxInspectConsole {
			shown = maxInspectConsole
		}
		fmt.Fprintf(&b, "\n控制台异常/警告（共 %d 条）：", len(res.Console))
		for _, line := range res.Console[:shown] {
			fmt.Fprintf(&b, "\n  - %s", truncateBriefText(singleLineText(line), maxDiagLogEntryRunes))
		}
	}
	return b.String()
}

func formatDesignInteract(res DesignObservationResult) string {
	var b strings.Builder
	b.WriteString(formatDesignObservation("已完成页面交互", res))
	b.WriteString("\n提示：可携带同一 observationId 调用 design_inspect 或 design_screenshot 验证交互后界面。")
	return b.String()
}
