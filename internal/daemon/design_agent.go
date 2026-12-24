package daemon

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/core"
	"github.com/ljx5346-pixel/L-Agent/internal/design/adapt"
	"github.com/ljx5346-pixel/L-Agent/internal/design/catalog"
	"github.com/ljx5346-pixel/L-Agent/internal/design/history"
	designrt "github.com/ljx5346-pixel/L-Agent/internal/design/runtime"
	"github.com/ljx5346-pixel/L-Agent/internal/llm"
	"github.com/ljx5346-pixel/L-Agent/internal/providers/aggregate"
	"github.com/ljx5346-pixel/L-Agent/internal/session"
	"github.com/ljx5346-pixel/L-Agent/internal/skills"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
	"github.com/ljx5346-pixel/L-Agent/internal/tools"
)

const (
	designSkillName        = "l-design"
	turnSnapshotTimeout    = 15 * time.Second
	postEditBriefDiagLimit = 2
	maxTurnScreenshots     = 4
)

// designTaskSystemPrompt 仅在判定为设计任务或会话调用设计工具后加载，不向普通会话注入，也不附带源码树或历史对话。
const designTaskSystemPrompt = `## 本地设计工作台约定

- 定位与建稿：先用 design_list 或 design_info 查看本工作区稿件，或用 design_create 创建稿件取得可编辑稿根 dir 与入口 entry。
- 按需读写源码：通过现有文件工具（read、edit、write、glob、grep）在稿根 dir 内按需查看和修改目标组件，禁止注入或一次性通读整棵源码树，禁止直接改写 .history 只读快照目录。
- 边界与复用：原型修改只落稿件目录，不改动正式项目包清单、锁文件或业务入口。
- 预览与诊断：新建或开始改稿前先用 design_open 打开或复用绑定当前会话的桌面预览，让用户在改稿开始时就能看到页面，不要等到轮末截图；改稿后可用 design_diagnostics 或 design_build 查看简短编译诊断并修复。
- 观察与交互：用 design_inspect 获取页面可见文本、元素选择器、布局溢出与控制台摘要；用 design_interact（click/input/scroll）复现交互并复用 observationId；支持图像的模型可结合 design_screenshot 查看画面，纯文本模型以 design_inspect 结构化摘要为准。
- 版本与引用：每轮有效修改结束时服务端会按内容摘要自动封存版本快照（也可显式调用 design_snapshot / design_restore / design_fork）；用户确认定稿后只按已确认修订读取；仅引用指定历史版本（revision > 0）时，用 design_info 传入 revision 获取只读快照目录按需读取，不混入其他修订或未定稿改动。`

var (
	reDraftID = regexp.MustCompile(`(?i)\bd-[0-9a-f]{8,64}\b`)
	// 匹配稿件 ID 紧邻或同句指定的历史版本号，如 d-xxx@1、d-xxx#2、d-xxx v1、d-xxx 的第 2 版 / 修订 2 / 版本 2 / revision 2。
	reDraftPinnedAfter  = regexp.MustCompile(`(?i)\b(d-[0-9a-f]{8,64})\b[^\n。；;]{0,36}?(?:[@#]\s*(\d{1,5})\b|\b(?:rev(?:ision)?|v)\s*(\d{1,5})\b|(?:第\s*(\d{1,5})\s*(?:版|个版本|次修订))|(?:(?:版本|修订)\s*v?(\d{1,5})\b))`)
	reDraftPinnedBefore = regexp.MustCompile(`(?i)(?:\b(?:rev(?:ision)?|v)\s*(\d{1,5})\b|(?:第\s*(\d{1,5})\s*(?:版|个版本|次修订))|(?:(?:版本|修订)\s*v?(\d{1,5})\b))[^\n。；;]{0,24}?\b(d-[0-9a-f]{8,64})\b`)
)

// designTaskKeywords 是显式触发本地设计工作台说明的短语，避开“架构设计”“接口设计”“设计模式”等普通开发词汇。
var designTaskKeywords = []string{
	".lhub/designs",
	".lhub\\designs",
	"l-design",
	"design_list",
	"design_create",
	"design_info",
	"design_open",
	"design_build",
	"design_diagnostics",
	"design_snapshot",
	"design_restore",
	"design_fork",
	"design_screenshot",
	"design_inspect",
	"design_interact",
	"设计稿",
	"原型稿",
	"页面原型",
	"交互原型",
	"界面原型",
	"前端原型",
	"视觉原型",
	"设计工作台",
	"本地稿",
	"新建稿",
	"创建稿",
	"创建一稿",
	"改稿",
	"预览稿",
	"做个原型",
	"画个原型",
	"搭个原型",
	"创建原型",
	"新建原型",
	"生成原型",
	"修改原型",
}

// pinnedVersionRef 记录用户输入中显式引用的单个历史版本（不含源码正文与其他修订）。
type pinnedVersionRef struct {
	ID            string
	Name          string
	Revision      int
	Framework     string
	Language      string
	AdaptMode     string
	TargetPackage string
	SourceDir     string
	Entry         string
	EntryPath     string
	Pages         []string
	ArtifactEntry string
}

type capturedScreenshot struct {
	ObservationID      string
	DesignID           string
	Revision           int
	RenderedGeneration int64
	URL                string
	Viewport           tools.DesignViewport
	MediaType          string
	DataBase64         string
}

// designTurnTracker 跟踪单个会话运行期内设计说明按需激活、只读历史目录保护、观察截图注入与轮末按内容摘要自动快照。
type designTurnTracker struct {
	svc            *designService
	sessionSvc     *sessionService
	workspacePath  string
	sessionID      string
	hasDesignSkill bool
	pinnedRefs     []pinnedVersionRef
	composePrompt  func(withDesign bool) string

	mu              sync.Mutex
	runner          *core.Runner
	designActive    bool
	knownDrafts     map[string]struct{}
	createdInTurn   map[string]struct{}
	touchedInTurn   map[string]struct{}
	openedInTurn    map[string]struct{}
	pendingShots    []capturedScreenshot
	shotsByToolCall map[string]capturedScreenshot
	shotOrder       []string
}

func (s *sessionService) newDesignTurnTracker(
	row store.Session,
	log *session.Log,
	loader *skills.Loader,
	input string,
	injectedSkills []string,
	compose func(withDesign bool) string,
) *designTurnTracker {
	designSvc := s.designService()
	if designSvc == nil {
		return nil
	}

	known := make(map[string]struct{})
	priorActive := hasSkillInList(injectedSkills, designSkillName)
	if log != nil {
		if activeFromLog, ids := scanLogDesignActivity(log.Events(0), row.WorkspacePath); activeFromLog {
			priorActive = true
			for _, id := range ids {
				known[id] = struct{}{}
			}
		}
	}

	var pinned []pinnedVersionRef
	// 仅在当前会话尚未在自身日志中直接编辑该稿件时，解析用户输入对指定历史版本的只读引用。
	for _, pair := range extractPinnedDraftRevisions(input) {
		if ref, ok := designSvc.resolvePinnedVersionRef(context.Background(), row.WorkspacePath, pair.id, pair.revision); ok {
			pinned = append(pinned, ref)
		}
	}

	active := priorActive || len(pinned) > 0 || isDesignTaskText(input) || isDesignTaskText(row.Title)

	hasSkill := false
	if loader != nil {
		for _, sk := range loader.List() {
			if strings.EqualFold(sk.Name, designSkillName) {
				hasSkill = true
				break
			}
		}
	}

	return &designTurnTracker{
		svc:             designSvc,
		sessionSvc:      s,
		workspacePath:   row.WorkspacePath,
		sessionID:       row.ID,
		hasDesignSkill:  hasSkill,
		pinnedRefs:      pinned,
		composePrompt:   compose,
		designActive:    active,
		knownDrafts:     known,
		createdInTurn:   make(map[string]struct{}),
		touchedInTurn:   make(map[string]struct{}),
		openedInTurn:    make(map[string]struct{}),
		shotsByToolCall: make(map[string]capturedScreenshot),
	}
}

func (t *designTurnTracker) bindRunner(r *core.Runner) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.runner = r
	active := t.designActive
	t.mu.Unlock()
	if active && r != nil && t.composePrompt != nil {
		r.SetSystemPrompt(t.composePrompt(true))
	}
}

func (t *designTurnTracker) isActive() bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.designActive
}

// promptSection 生成需要追加到系统提示中的设计说明与所选版本只读引用卡片（不含源码树或旧会话历史）。
func (t *designTurnTracker) promptSection() string {
	if t == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString(designTaskSystemPrompt)
	if t.hasDesignSkill {
		b.WriteString("\n- 详细指引：如需跨端协同或完整设计规范，可调用 skill 工具加载 " + designSkillName + "。")
	}
	if len(t.pinnedRefs) > 0 {
		b.WriteString("\n\n### 当前请求引用的指定设计版本（只读快照）\n")
		b.WriteString("本会话仅按需引用下列指定版本的定稿快照，不携带旧会话试错过程或其他修订；请仅从对应只读快照源码根按需 read 目标文件，勿读取稿件当前工作根中可能存在的其他版本改动：\n")
		for _, ref := range t.pinnedRefs {
			fmt.Fprintf(&b, "- 稿件 id=%s 名称=%q 指定修订=v%d 框架=%s/%s 模式=%s\n  只读快照源码根：%s\n  入口文件：%s（%s）",
				ref.ID, ref.Name, ref.Revision, ref.Framework, ref.Language, ref.AdaptMode,
				ref.SourceDir, ref.EntryPath, ref.Entry)
			if len(ref.Pages) > 0 {
				fmt.Fprintf(&b, "\n  页面列表：%s", strings.Join(ref.Pages, "、"))
			}
			if ref.ArtifactEntry != "" {
				fmt.Fprintf(&b, "\n  已构建产物入口：%s", ref.ArtifactEntry)
			}
			b.WriteByte('\n')
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

// activateDesignPrompt 在会话实际调用设计工具或编辑稿根文件时动态挂载设计说明。
func (t *designTurnTracker) activateDesignPrompt() {
	if t == nil {
		return
	}
	t.mu.Lock()
	already := t.designActive
	t.designActive = true
	runner := t.runner
	compose := t.composePrompt
	t.mu.Unlock()

	if !already && runner != nil && compose != nil {
		runner.SetSystemPrompt(compose(true))
	}
}

func (t *designTurnTracker) recordCreated(id string) {
	if t == nil || strings.TrimSpace(id) == "" {
		return
	}
	id = strings.ToLower(strings.TrimSpace(id))
	t.mu.Lock()
	t.knownDrafts[id] = struct{}{}
	t.createdInTurn[id] = struct{}{}
	t.touchedInTurn[id] = struct{}{}
	t.mu.Unlock()
}

func (t *designTurnTracker) recordTouched(id string) {
	if t == nil || strings.TrimSpace(id) == "" {
		return
	}
	id = strings.ToLower(strings.TrimSpace(id))
	t.mu.Lock()
	t.knownDrafts[id] = struct{}{}
	t.touchedInTurn[id] = struct{}{}
	t.mu.Unlock()
}

func (t *designTurnTracker) recordKnown(id string) {
	if t == nil || strings.TrimSpace(id) == "" {
		return
	}
	id = strings.ToLower(strings.TrimSpace(id))
	t.mu.Lock()
	t.knownDrafts[id] = struct{}{}
	t.mu.Unlock()
}

func (t *designTurnTracker) wasCreatedInTurn(id string) bool {
	if t == nil {
		return false
	}
	id = strings.ToLower(strings.TrimSpace(id))
	t.mu.Lock()
	defer t.mu.Unlock()
	_, ok := t.createdInTurn[id]
	return ok
}

func (t *designTurnTracker) markAllKnownTouched() {
	if t == nil {
		return
	}
	t.mu.Lock()
	for id := range t.knownDrafts {
		t.touchedInTurn[id] = struct{}{}
	}
	t.mu.Unlock()
}

// attachPreApprovalHooks 在审批前拦截对 .history 只读快照目录的直接文件写入。
func (t *designTurnTracker) attachPreApprovalHooks(hooks *core.HookChain) {
	if t == nil || hooks == nil {
		return
	}
	hooks.Register(core.HookTurnStart, func(_ context.Context, _ *core.HookEvent) (core.HookResult, error) {
		t.mu.Lock()
		clear(t.createdInTurn)
		clear(t.touchedInTurn)
		clear(t.openedInTurn)
		t.pendingShots = nil
		clear(t.shotsByToolCall)
		t.shotOrder = nil
		t.mu.Unlock()
		return core.AllowResult(), nil
	})
	hooks.Register(core.HookToolPreExecute, func(ctx context.Context, ev *core.HookEvent) (core.HookResult, error) {
		if ev == nil {
			return core.AllowResult(), nil
		}
		targetPath, ok := extractFileWriteTarget(t.workspacePath, ev.ToolCall.Name, ev.ToolCall.Arguments)
		if !ok {
			return core.AllowResult(), nil
		}
		rec, rel, matched := t.svc.matchDraftFile(ctx, t.workspacePath, targetPath)
		if !matched {
			return core.AllowResult(), nil
		}
		if isReadOnlyDraftRel(rel) {
			return core.DenyResult(fmt.Sprintf(
				"设计稿 %s 的历史快照目录 (.history) 为只读，禁止直接改写；如需在指定版本基础上衍生编辑，请使用 design_fork 或 design_restore。",
				rec.Manifest.ID,
			)), nil
		}
		return core.AllowResult(), nil
	})
}

// attachPostApprovalHooks 在审批通过后保护既有稿基线、跟踪本轮改动稿并在轮末按内容摘要封存版本。
func (t *designTurnTracker) attachPostApprovalHooks(hooks *core.HookChain) {
	if t == nil || hooks == nil {
		return
	}
	hooks.Register(core.HookToolPreExecute, func(ctx context.Context, ev *core.HookEvent) (core.HookResult, error) {
		if ev == nil {
			return core.AllowResult(), nil
		}
		targetPath, ok := extractFileWriteTarget(t.workspacePath, ev.ToolCall.Name, ev.ToolCall.Arguments)
		if !ok {
			return core.AllowResult(), nil
		}
		rec, rel, matched := t.svc.matchDraftFile(ctx, t.workspacePath, targetPath)
		if !matched || isIgnoredDraftRel(rel) {
			return core.AllowResult(), nil
		}
		// 开始改稿前先确保桌面预览已打开，用户在首次修改时即可看到页面，不必等到轮末截图。
		t.activateDesignPrompt()
		t.openPreviewAtEditStart(ctx, rec)
		// 既有稿首次通过文件工具改写前，若其当前修订尚未落快照则先封存改前基线，确保本轮修改形成新修订。
		if !t.wasCreatedInTurn(rec.Manifest.ID) {
			if _, err := t.svc.history.Resolve(ctx, t.workspacePath, rec.Manifest.ID, rec.Manifest.Revision); errors.Is(err, catalog.ErrNotFound) {
				_, _ = t.svc.history.Snapshot(ctx, t.workspacePath, rec.Manifest.ID, rec.Manifest.Revision)
			}
		}
		return core.AllowResult(), nil
	})

	hooks.Register(core.HookToolPostExecute, func(ctx context.Context, ev *core.HookEvent) (core.HookResult, error) {
		if ev == nil || ev.ToolIsError {
			return core.AllowResult(), nil
		}
		toolName := strings.TrimSpace(ev.ToolCall.Name)
		if tools.IsDesignToolName(toolName) {
			t.activateDesignPrompt()
			if toolName == tools.ToolDesignScreenshot {
				t.bindScreenshotToolCall(ev.ToolCall.ID, ev.ToolOutput)
			}
			return core.AllowResult(), nil
		}
		if toolName == tools.ToolShell {
			t.markAllKnownTouched()
			return core.AllowResult(), nil
		}
		targetPath, ok := extractFileWriteTarget(t.workspacePath, toolName, ev.ToolCall.Arguments)
		if !ok {
			return core.AllowResult(), nil
		}
		rec, rel, matched := t.svc.matchDraftFile(ctx, t.workspacePath, targetPath)
		if !matched || isIgnoredDraftRel(rel) {
			return core.AllowResult(), nil
		}
		t.activateDesignPrompt()
		t.recordTouched(rec.Manifest.ID)
		if note := t.svc.briefRuntimeNoteAfterEdit(rec, rel); note != "" {
			ev.ToolOutput = strings.TrimRight(ev.ToolOutput, "\n") + "\n" + note
		}
		return core.AllowResult(), nil
	})

	hooks.Register(core.HookLLMRequest, func(ctx context.Context, ev *core.HookEvent) (core.HookResult, error) {
		if ev != nil && ev.Request != nil {
			t.injectTurnScreenshots(ctx, ev.Request)
		}
		return core.AllowResult(), nil
	})

	hooks.Register(core.HookTurnEnd, func(ctx context.Context, ev *core.HookEvent) (core.HookResult, error) {
		t.mu.Lock()
		t.pendingShots = nil
		clear(t.shotsByToolCall)
		t.shotOrder = nil
		t.mu.Unlock()
		if ev == nil || ev.TurnReason != session.TurnReasonCompleted {
			return core.AllowResult(), nil
		}
		t.finalizeTurnSnapshots(ctx)
		return core.AllowResult(), nil
	})
}

// finalizeTurnSnapshots 在有效完成轮次末尾按内容摘要封存本轮触碰过的设计稿版本（内容未变时幂等跳过）。
func (t *designTurnTracker) finalizeTurnSnapshots(ctx context.Context) {
	t.mu.Lock()
	if len(t.touchedInTurn) == 0 {
		t.mu.Unlock()
		return
	}
	ids := make([]string, 0, len(t.touchedInTurn))
	for id := range t.touchedInTurn {
		ids = append(ids, id)
	}
	clear(t.touchedInTurn)
	clear(t.createdInTurn)
	t.mu.Unlock()

	slices.Sort(ids)
	snapCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), turnSnapshotTimeout)
	defer cancel()

	for _, id := range ids {
		rec, err := t.svc.store.Info(snapCtx, t.workspacePath, id)
		if err != nil {
			continue
		}
		saved, snapErr := t.svc.history.Snapshot(snapCtx, t.workspacePath, id, rec.Manifest.Revision)
		if snapErr != nil {
			t.svc.logger.Warn("轮末自动封存设计稿快照失败", "session", t.sessionID, "design", id, "err", snapErr)
			continue
		}
		t.svc.syncSnapshotRuntimeAndArtifact(snapCtx, saved)
	}
}

// sessionDesignBackend 将 designService 绑定到具体 L 会话的工作区与会话 ID，实现 tools.DesignBackend。
type sessionDesignBackend struct {
	svc           *designService
	tracker       *designTurnTracker
	workspacePath string
	sessionID     string
}

func newSessionDesignBackend(svc *designService, tracker *designTurnTracker, row store.Session) tools.DesignBackend {
	if svc == nil {
		return nil
	}
	return &sessionDesignBackend{
		svc:           svc,
		tracker:       tracker,
		workspacePath: row.WorkspacePath,
		sessionID:     row.ID,
	}
}

func (b *sessionDesignBackend) ListDesigns(ctx context.Context) ([]tools.DesignSummaryItem, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	b.tracker.activateDesignPrompt()
	records, err := b.svc.store.List(ctx, b.workspacePath)
	if err != nil {
		return nil, mapDesignError(err)
	}
	out := make([]tools.DesignSummaryItem, 0, len(records))
	for _, rec := range records {
		m := rec.Manifest
		out = append(out, tools.DesignSummaryItem{
			ID:                 m.ID,
			Name:               m.Name,
			Dir:                rec.Dir,
			RelDir:             relToWorkspace(b.workspacePath, rec.Dir),
			Entry:              m.Entry,
			Revision:           m.Revision,
			ArtifactGeneration: m.ArtifactGeneration,
			Framework:          m.Framework,
			Language:           m.Language,
			AdaptMode:          m.AdaptMode,
			UpdatedAt:          m.UpdatedAt,
		})
	}
	return out, nil
}

func (b *sessionDesignBackend) CreateDesign(ctx context.Context, req tools.DesignCreateRequest) (tools.DesignInfoResult, error) {
	if err := ctx.Err(); err != nil {
		return tools.DesignInfoResult{}, err
	}
	b.tracker.activateDesignPrompt()

	framework := strings.TrimSpace(req.Framework)
	targetPkg := strings.TrimSpace(req.TargetPackage)
	adaptMode := strings.TrimSpace(req.AdaptMode)
	if framework == "" && b.workspacePath != "" && (adaptMode == "" || strings.EqualFold(adaptMode, api.DesignAdaptModeProject)) {
		if detected, detErr := adapt.Detect(ctx, b.workspacePath, adapt.Options{TargetPath: targetPkg}); detErr == nil && detected.Status == adapt.StatusResolved {
			if detected.Plan.Framework != "" {
				framework = detected.Plan.Framework
			}
			if targetPkg == "" && strings.EqualFold(adaptMode, api.DesignAdaptModeProject) {
				targetPkg = detected.Plan.TargetPackage
			}
		}
	}
	if framework == "" {
		framework = api.DesignFrameworkReact
	}

	rec, err := b.svc.store.Create(ctx, b.workspacePath, catalog.CreateInput{
		Name:           req.Name,
		Framework:      framework,
		Language:       req.Language,
		AdaptMode:      adaptMode,
		TargetPackage:  targetPkg,
		PackageManager: req.PackageManager,
		Styling:        req.Styling,
		Entry:          req.Entry,
		Pages:          req.Pages,
		Options:        req.Options,
	})
	if err != nil {
		return tools.DesignInfoResult{}, mapDesignError(err)
	}
	if tplErr := designrt.EnsureTemplate(rec); tplErr != nil {
		b.svc.logger.Warn("L 会话新建设计稿释放模板失败", "session", b.sessionID, "id", rec.Manifest.ID, "err", tplErr)
	} else {
		b.svc.ensureTemplateAfterCreate(rec.Dir, rec.Manifest.Framework)
	}
	b.tracker.recordCreated(rec.Manifest.ID)
	b.tracker.activateDesignPrompt()
	b.tracker.openPreviewAtEditStart(ctx, rec)
	return b.toDesignInfoResult(rec, nil, nil), nil
}

// openPreviewAtEditStart 在新建或本轮首次改稿前打开绑定当前会话的桌面预览。
// 只请求桌面认领（target=desktop），未认领时不拉起系统浏览器；同一稿每轮只触发一次，显式 browser/none 仍由 design_open 控制。
func (t *designTurnTracker) openPreviewAtEditStart(ctx context.Context, rec catalog.Record) {
	if t == nil || t.svc == nil || strings.TrimSpace(rec.Manifest.ID) == "" {
		return
	}
	id := strings.ToLower(strings.TrimSpace(rec.Manifest.ID))
	t.mu.Lock()
	if _, done := t.openedInTurn[id]; done {
		t.mu.Unlock()
		return
	}
	t.mu.Unlock()

	openCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), turnSnapshotTimeout)
	defer cancel()
	res, err := t.svc.openPreview(openCtx, api.DesignPreviewOpenParams{
		WorkspacePath: t.workspacePath,
		ID:            rec.Manifest.ID,
		Revision:      0,
		Target:        api.DesignPreviewTargetDesktop,
		SessionID:     t.sessionID,
		Async:         true,
	})
	if err != nil {
		if t.svc.logger != nil {
			t.svc.logger.Warn("改稿前自动打开设计预览失败", "session", t.sessionID, "design", rec.Manifest.ID, "err", err)
		}
		return
	}
	if res.OpenID == "" {
		return
	}
	t.mu.Lock()
	if t.openedInTurn == nil {
		t.openedInTurn = make(map[string]struct{})
	}
	t.openedInTurn[id] = struct{}{}
	t.mu.Unlock()
}

func (b *sessionDesignBackend) GetDesignInfo(ctx context.Context, req tools.DesignInfoRequest) (tools.DesignInfoResult, error) {
	if err := ctx.Err(); err != nil {
		return tools.DesignInfoResult{}, err
	}
	b.tracker.activateDesignPrompt()

	if req.Revision > 0 {
		rec, err := b.svc.store.Info(ctx, b.workspacePath, req.ID)
		if err != nil {
			return tools.DesignInfoResult{}, mapDesignError(err)
		}
		ver, err := b.svc.history.Resolve(ctx, b.workspacePath, req.ID, req.Revision)
		if err != nil {
			return tools.DesignInfoResult{}, mapDesignError(err)
		}
		m := ver.Manifest
		artEntry := artifactEntryIfExists(ver.ArtifactDir)
		return tools.DesignInfoResult{
			ID:               rec.Manifest.ID,
			Name:             rec.Manifest.Name,
			WorkspacePath:    rec.WorkspacePath,
			SelectedRevision: req.Revision,
			Revision:         m.Revision,
			Framework:        m.Framework,
			Language:         m.Language,
			AdaptMode:        m.AdaptMode,
			TargetPackage:    m.TargetPackage,
			PackageManager:   m.PackageManager,
			Styling:          m.Styling,
			SourceDir:        ver.Dir,
			Entry:            m.Entry,
			EntryPath:        filepath.Join(ver.Dir, filepath.FromSlash(m.Entry)),
			PrimaryFiles:     discoverPrimaryFiles(ver.Dir, m.Entry),
			Pages:            slices.Clone(m.Pages),
			HasArtifact:      ver.ArtifactDir != "",
			ArtifactDir:      ver.ArtifactDir,
			ArtifactEntry:    artEntry,
			Source: tools.DesignSourceInfo{
				Kind:     m.Source.Kind,
				DesignID: m.Source.DesignID,
				Revision: m.Source.Revision,
			},
		}, nil
	}

	detail, err := b.svc.history.Info(ctx, b.workspacePath, req.ID)
	if err != nil {
		return tools.DesignInfoResult{}, mapDesignError(err)
	}
	b.tracker.recordKnown(detail.Record.Manifest.ID)
	info := b.toDesignInfoResult(detail.Record, detail.Versions, detail.Schemes)
	b.attachConfirmations(ctx, detail.Record.WorkspacePath, &info)
	return info, nil
}

// attachConfirmations 把工作区确认记录填入详情结果，供开发会话只按已确认修订读取。
func (b *sessionDesignBackend) attachConfirmations(ctx context.Context, workspace string, info *tools.DesignInfoResult) {
	if info == nil || b.svc == nil || b.svc.history == nil {
		return
	}
	confirmations, err := b.svc.history.Confirmations(ctx, workspace)
	if err != nil {
		return
	}
	if confirmed, ok := confirmations[info.ID]; ok {
		info.Confirmed = toToolDesignConfirmed(confirmed)
	}
	for i := range info.Schemes {
		if confirmed, ok := confirmations[info.Schemes[i].ID]; ok {
			info.Schemes[i].Confirmed = toToolDesignConfirmed(confirmed)
		}
	}
}

func toToolDesignConfirmed(confirmed history.Confirmed) *tools.DesignConfirmedItem {
	return &tools.DesignConfirmedItem{
		SchemeID:    confirmed.SchemeID,
		Name:        confirmed.Name,
		Revision:    confirmed.Revision,
		Digest:      confirmed.Digest,
		ConfirmedAt: confirmed.ConfirmedAt,
	}
}

func (b *sessionDesignBackend) OpenDesign(ctx context.Context, req tools.DesignOpenRequest) (tools.DesignOpenResult, error) {
	if err := ctx.Err(); err != nil {
		return tools.DesignOpenResult{}, err
	}
	b.tracker.activateDesignPrompt()
	if req.Revision == 0 {
		b.tracker.recordKnown(req.ID)
	}
	target := strings.TrimSpace(req.Target)
	if target == "" {
		// 内置会话默认只请求桌面认领，未认领时返回 none，不默认拉起系统浏览器。
		target = api.DesignPreviewTargetDesktop
	}
	res, err := b.svc.openPreview(ctx, api.DesignPreviewOpenParams{
		WorkspacePath: b.workspacePath,
		ID:            req.ID,
		Revision:      req.Revision,
		Target:        target,
		SessionID:     b.sessionID,
		Page:          req.Page,
		Offline:       req.Offline,
		Async:         req.Async,
		ForceBrowser:  req.ForceBrowser,
	})
	if err != nil {
		return tools.DesignOpenResult{}, err
	}
	return tools.DesignOpenResult{
		ID:                 res.ID,
		Name:               res.Name,
		Revision:           res.Revision,
		Historical:         res.Historical,
		Status:             res.Status,
		ServingMode:        res.ServingMode,
		OpenedIn:           res.OpenedIn,
		ClaimedBy:          res.ClaimedBy,
		URL:                res.URL,
		Origin:             res.Origin,
		Dir:                res.Dir,
		HasArtifact:        res.HasArtifact,
		ArtifactDir:        res.ArtifactDir,
		ArtifactEntry:      res.ArtifactEntry,
		SourceGeneration:   res.SourceGeneration,
		ArtifactGeneration: res.ArtifactGeneration,
		ArtifactStale:      res.ArtifactStale,
		EnvIssue:           toToolDesignEnvIssue(res.EnvIssue),
		Diagnostics:        toToolDesignDiagnostics(res.Diagnostics),
	}, nil
}

func (b *sessionDesignBackend) BuildDesign(ctx context.Context, req tools.DesignBuildRequest) (tools.DesignBuildResult, error) {
	if err := ctx.Err(); err != nil {
		return tools.DesignBuildResult{}, err
	}
	b.tracker.activateDesignPrompt()
	if req.Revision == 0 {
		b.tracker.recordKnown(req.ID)
	}
	res, err := b.svc.buildPreview(ctx, api.DesignPreviewBuildParams{
		WorkspacePath: b.workspacePath,
		ID:            req.ID,
		Revision:      req.Revision,
		Offline:       req.Offline,
		Sourcemap:     req.Sourcemap,
	})
	if err != nil {
		return tools.DesignBuildResult{}, err
	}
	return tools.DesignBuildResult{
		ID:                 res.ID,
		Revision:           res.Revision,
		Historical:         res.Historical,
		Success:            res.Success,
		DurationMs:         res.DurationMs,
		SourceGeneration:   res.SourceGeneration,
		ArtifactGeneration: res.ArtifactGeneration,
		HasArtifact:        res.HasArtifact,
		ArtifactDir:        res.ArtifactDir,
		ArtifactEntry:      res.ArtifactEntry,
		ArtifactStale:      res.ArtifactStale,
		SnapshotAttached:   res.SnapshotAttached,
		EnvIssue:           toToolDesignEnvIssue(res.EnvIssue),
		Diagnostics:        toToolDesignDiagnostics(res.Diagnostics),
	}, nil
}

func (b *sessionDesignBackend) GetDesignDiagnostics(ctx context.Context, req tools.DesignDiagnosticsRequest) (tools.DesignDiagnosticsResult, error) {
	if err := ctx.Err(); err != nil {
		return tools.DesignDiagnosticsResult{}, err
	}
	b.tracker.activateDesignPrompt()
	res, err := b.svc.previewDiagnostics(ctx, api.DesignPreviewDiagnosticsParams{
		WorkspacePath: b.workspacePath,
		ID:            req.ID,
		Revision:      req.Revision,
	})
	if err != nil {
		return tools.DesignDiagnosticsResult{}, err
	}
	logs := make([]tools.DesignLogItem, 0, len(res.RecentLogs))
	for _, entry := range res.RecentLogs {
		logs = append(logs, tools.DesignLogItem{
			Level:     entry.Level,
			Message:   entry.Message,
			Timestamp: entry.Timestamp,
		})
	}
	return tools.DesignDiagnosticsResult{
		ID:                 res.ID,
		Revision:           res.Revision,
		Historical:         res.Historical,
		Status:             res.Status,
		ServingMode:        res.ServingMode,
		URL:                res.URL,
		HasArtifact:        res.HasArtifact,
		ArtifactDir:        res.ArtifactDir,
		ArtifactEntry:      artifactEntryIfExists(res.ArtifactDir),
		SourceGeneration:   res.SourceGeneration,
		ArtifactGeneration: res.ArtifactGeneration,
		ArtifactStale:      res.ArtifactStale,
		EnvIssue:           toToolDesignEnvIssue(res.EnvIssue),
		Diagnostics:        toToolDesignDiagnostics(res.Diagnostics),
		RecentLogs:         logs,
	}, nil
}

func (b *sessionDesignBackend) SnapshotDesign(ctx context.Context, req tools.DesignSnapshotRequest) (tools.DesignInfoResult, error) {
	if err := ctx.Err(); err != nil {
		return tools.DesignInfoResult{}, err
	}
	b.tracker.activateDesignPrompt()
	rec, err := b.svc.history.Snapshot(ctx, b.workspacePath, req.ID, req.ExpectedRevision)
	if err != nil {
		return tools.DesignInfoResult{}, mapDesignError(err)
	}
	b.svc.syncSnapshotRuntimeAndArtifact(ctx, rec)
	b.tracker.recordTouched(rec.Manifest.ID)
	return b.toDesignInfoResult(rec, nil, nil), nil
}

func (b *sessionDesignBackend) RestoreDesign(ctx context.Context, req tools.DesignRestoreRequest) (tools.DesignInfoResult, error) {
	if err := ctx.Err(); err != nil {
		return tools.DesignInfoResult{}, err
	}
	b.tracker.activateDesignPrompt()
	rec, err := b.svc.history.Restore(ctx, b.workspacePath, req.ID, req.ExpectedRevision, req.Revision)
	if err != nil {
		return tools.DesignInfoResult{}, mapDesignError(err)
	}
	b.svc.syncSnapshotRuntimeAndArtifact(ctx, rec)
	b.tracker.recordTouched(rec.Manifest.ID)
	return b.toDesignInfoResult(rec, nil, nil), nil
}

func (b *sessionDesignBackend) ForkDesign(ctx context.Context, req tools.DesignForkRequest) (tools.DesignInfoResult, error) {
	if err := ctx.Err(); err != nil {
		return tools.DesignInfoResult{}, err
	}
	b.tracker.activateDesignPrompt()
	rec, err := b.svc.history.Fork(ctx, b.workspacePath, req.ID, req.ExpectedRevision, req.Revision, req.Name)
	if err != nil {
		return tools.DesignInfoResult{}, mapDesignError(err)
	}
	b.tracker.recordTouched(rec.Manifest.ID)
	return b.toDesignInfoResult(rec, nil, nil), nil
}

func (b *sessionDesignBackend) InspectDesign(ctx context.Context, req tools.DesignObserveRequest) (tools.DesignInspectResult, error) {
	if err := ctx.Err(); err != nil {
		return tools.DesignInspectResult{}, err
	}
	b.tracker.activateDesignPrompt()
	if req.Revision == 0 {
		b.tracker.recordKnown(req.ID)
	}
	res, err := b.svc.inspectDesign(ctx, toObserveAPIParams(b.workspacePath, req))
	if err != nil {
		return tools.DesignInspectResult{}, err
	}
	elements := make([]tools.DesignElementItem, 0, len(res.Elements))
	for _, el := range res.Elements {
		elements = append(elements, toToolDesignElement(el))
	}
	overflow := make([]tools.DesignOverflowItem, 0, len(res.Overflow))
	for _, ov := range res.Overflow {
		overflow = append(overflow, tools.DesignOverflowItem{
			DesignElementItem: toToolDesignElement(ov.DesignElement),
			ExcessX:           ov.ExcessX,
			ExcessY:           ov.ExcessY,
		})
	}
	return tools.DesignInspectResult{
		DesignObservationResult: toToolDesignObservation(res.DesignObservation),
		Title:                   res.Title,
		Text:                    res.Text,
		Elements:                elements,
		Overflow:                overflow,
		Console:                 slices.Clone(res.Console),
		Truncated:               res.Truncated,
	}, nil
}

func (b *sessionDesignBackend) ScreenshotDesign(ctx context.Context, req tools.DesignObserveRequest) (tools.DesignScreenshotResult, error) {
	if err := ctx.Err(); err != nil {
		return tools.DesignScreenshotResult{}, err
	}
	b.tracker.activateDesignPrompt()
	if req.Revision == 0 {
		b.tracker.recordKnown(req.ID)
	}
	res, err := b.svc.screenshotDesign(ctx, toObserveAPIParams(b.workspacePath, req))
	if err != nil {
		return tools.DesignScreenshotResult{}, err
	}
	rawBytes, decErr := base64.StdEncoding.DecodeString(strings.TrimSpace(res.DataBase64))
	if decErr != nil {
		return tools.DesignScreenshotResult{}, fmt.Errorf("解码截图数据失败: %w", decErr)
	}
	mediaType := strings.TrimSpace(res.MediaType)
	if mediaType == "" {
		mediaType = "image/png"
	}
	obs := toToolDesignObservation(res.DesignObservation)
	canDeliver, note := b.tracker.visionDeliveryStatus(ctx)
	attached := false
	if canDeliver && len(rawBytes) > 0 {
		b.tracker.queuePendingScreenshot(capturedScreenshot{
			ObservationID:      obs.ObservationID,
			DesignID:           obs.ID,
			Revision:           obs.Revision,
			RenderedGeneration: obs.RenderedGeneration,
			URL:                obs.URL,
			Viewport:           obs.Viewport,
			MediaType:          mediaType,
			DataBase64:         strings.TrimSpace(res.DataBase64),
		})
		attached = true
		note = "截图图像已随消息附带，可结合画面与 observationId 继续验证；如需精确选择器或溢出坐标，请配合 design_inspect。"
	}
	return tools.DesignScreenshotResult{
		DesignObservationResult: obs,
		MediaType:               mediaType,
		ByteSize:                len(rawBytes),
		ImageAttached:           attached,
		ImageNote:               note,
	}, nil
}

func (b *sessionDesignBackend) InteractDesign(ctx context.Context, req tools.DesignInteractRequest) (tools.DesignObservationResult, error) {
	if err := ctx.Err(); err != nil {
		return tools.DesignObservationResult{}, err
	}
	b.tracker.activateDesignPrompt()
	if req.Revision == 0 {
		b.tracker.recordKnown(req.ID)
	}
	res, err := b.svc.interactDesign(ctx, api.DesignInteractParams{
		DesignObserveParams: toObserveAPIParams(b.workspacePath, req.DesignObserveRequest),
		Action:              req.Action,
		Selector:            req.Selector,
		Text:                req.Text,
		DeltaX:              req.DeltaX,
		DeltaY:              req.DeltaY,
	})
	if err != nil {
		return tools.DesignObservationResult{}, err
	}
	return toToolDesignObservation(res), nil
}

func toObserveAPIParams(workspacePath string, req tools.DesignObserveRequest) api.DesignObserveParams {
	return api.DesignObserveParams{
		WorkspacePath: workspacePath,
		ID:            req.ID,
		Revision:      req.Revision,
		Page:          req.Page,
		Viewport: api.DesignViewport{
			Width:  req.Viewport.Width,
			Height: req.Viewport.Height,
		},
		ObservationID: req.ObservationID,
		Offline:       req.Offline,
	}
}

func toToolDesignObservation(obs api.DesignObservation) tools.DesignObservationResult {
	return tools.DesignObservationResult{
		ObservationID:      obs.ObservationID,
		ID:                 obs.ID,
		Revision:           obs.Revision,
		Historical:         obs.Historical,
		ServingMode:        obs.ServingMode,
		RenderedGeneration: obs.RenderedGeneration,
		Page:               obs.Page,
		URL:                obs.URL,
		Viewport: tools.DesignViewport{
			Width:  obs.Viewport.Width,
			Height: obs.Viewport.Height,
		},
		StateNote: obs.StateNote,
	}
}

func toToolDesignElement(el api.DesignElement) tools.DesignElementItem {
	return tools.DesignElementItem{
		Selector: el.Selector,
		Tag:      el.Tag,
		Role:     el.Role,
		Text:     el.Text,
		X:        el.X,
		Y:        el.Y,
		Width:    el.Width,
		Height:   el.Height,
	}
}

func (t *designTurnTracker) queuePendingScreenshot(shot capturedScreenshot) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.pendingShots = append(t.pendingShots, shot)
	t.mu.Unlock()
}

func (t *designTurnTracker) bindScreenshotToolCall(toolCallID, toolOutput string) {
	if t == nil || strings.TrimSpace(toolCallID) == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.pendingShots) == 0 {
		return
	}
	matchIdx := 0
	for i, shot := range t.pendingShots {
		if shot.ObservationID != "" && strings.Contains(toolOutput, "observationId="+shot.ObservationID) {
			matchIdx = i
			break
		}
	}
	shot := t.pendingShots[matchIdx]
	t.pendingShots = append(t.pendingShots[:matchIdx], t.pendingShots[matchIdx+1:]...)
	if t.shotsByToolCall == nil {
		t.shotsByToolCall = make(map[string]capturedScreenshot)
	}
	t.shotsByToolCall[toolCallID] = shot
	t.shotOrder = append(t.shotOrder, toolCallID)
}

func (t *designTurnTracker) injectTurnScreenshots(ctx context.Context, req *llm.ChatRequest) {
	if t == nil || req == nil || len(req.Messages) == 0 {
		return
	}
	t.mu.Lock()
	if len(t.shotsByToolCall) == 0 {
		t.mu.Unlock()
		return
	}
	shots := make(map[string]capturedScreenshot, len(t.shotsByToolCall))
	for k, v := range t.shotsByToolCall {
		shots[k] = v
	}
	order := slices.Clone(t.shotOrder)
	t.mu.Unlock()

	canDeliver, _ := t.visionDeliveryStatus(ctx)
	if !canDeliver {
		return
	}

	present := make(map[string]struct{}, len(req.Messages))
	for _, m := range req.Messages {
		if m.Role == llm.RoleTool && m.ToolCallID != "" {
			present[m.ToolCallID] = struct{}{}
		}
	}
	selected := make(map[string]capturedScreenshot, maxTurnScreenshots)
	for i := len(order) - 1; i >= 0 && len(selected) < maxTurnScreenshots; i-- {
		id := order[i]
		if _, ok := present[id]; !ok {
			continue
		}
		if shot, ok := shots[id]; ok {
			selected[id] = shot
		}
	}
	if len(selected) == 0 {
		return
	}

	updated := make([]llm.Message, 0, len(req.Messages)+len(selected))
	for i := 0; i < len(req.Messages); {
		m := req.Messages[i]
		if m.Role != llm.RoleTool {
			updated = append(updated, m)
			i++
			continue
		}
		var batchShots []capturedScreenshot
		for i < len(req.Messages) && req.Messages[i].Role == llm.RoleTool {
			tm := req.Messages[i]
			updated = append(updated, tm)
			if shot, ok := selected[tm.ToolCallID]; ok {
				batchShots = append(batchShots, shot)
			}
			i++
		}
		if len(batchShots) > 0 {
			updated = append(updated, buildScreenshotUserMessage(batchShots))
		}
	}
	req.Messages = updated
}

func buildScreenshotUserMessage(shots []capturedScreenshot) llm.Message {
	var desc strings.Builder
	desc.WriteString("以下为刚才 design_screenshot 工具截取的隔离观察页图像（仅供参考，与用户界面交互状态互不同步）：")
	images := make([]llm.ImagePart, 0, len(shots))
	for _, s := range shots {
		fmt.Fprintf(&desc, "\n- observationId=%s id=%s revision=v%d renderedGeneration=%d viewport=%dx%d url=%s",
			s.ObservationID, s.DesignID, s.Revision, s.RenderedGeneration, s.Viewport.Width, s.Viewport.Height, s.URL)
		images = append(images, llm.ImagePart{
			MediaType: s.MediaType,
			Data:      s.DataBase64,
		})
	}
	return llm.Message{
		Role:    llm.RoleUser,
		Content: desc.String(),
		Images:  images,
	}
}

// visionDeliveryStatus 判断当前会话模型与传输通道是否支持投递多模态图像。
func (t *designTurnTracker) visionDeliveryStatus(ctx context.Context) (bool, string) {
	if t == nil || t.sessionSvc == nil || t.sessionSvc.d == nil {
		return false, "当前会话未就绪，未附带像素图像；请使用 design_inspect 获取结构化摘要。"
	}
	row, err := t.sessionSvc.d.sessions.Get(ctx, t.sessionID)
	if err != nil {
		return false, "未读取到会话模型配置，未附带像素图像；请使用 design_inspect 获取结构化摘要。"
	}
	cfg := t.sessionSvc.d.cfg.Get()
	modelID := strings.TrimSpace(row.ModelID)

	if strings.HasPrefix(modelID, "official:") {
		rest := strings.TrimPrefix(modelID, "official:")
		epID, realModel, ok := strings.Cut(rest, "/")
		if !ok {
			return false, "当前官方模型标识无效，未附带像素图像；请改用 design_inspect。"
		}
		t.sessionSvc.mu.Lock()
		endpoints := t.sessionSvc.endpoints
		t.sessionSvc.mu.Unlock()
		if endpoints != nil {
			if ep, epErr := endpoints.endpointByID(ctx, strings.TrimSpace(epID)); epErr == nil {
				if strings.EqualFold(ep.Preset, store.EndpointPresetDeepSeek) || isTextOnlyModelName(realModel) {
					return false, "当前模型为纯文本模型（不支持图像输入），未附带像素图像；请改用 design_inspect 获取结构化 DOM、选择器、溢出与控制台摘要。"
				}
				return true, ""
			}
		}
		if isTextOnlyModelName(realModel) {
			return false, "当前模型为纯文本模型（不支持图像输入），未附带像素图像；请改用 design_inspect。"
		}
		return true, ""
	}

	if prefix, _, hasSlash := strings.Cut(modelID, "/"); hasSlash && strings.TrimSpace(prefix) != "" {
		return t.directChannelVisionStatus(ctx, modelID)
	}

	tierName := strings.TrimSpace(row.Tier)
	if tierName == "" {
		tierName = cfg.LLM.DefaultTier
	}
	tier, ok := cfg.Tiers[tierName]
	if !ok {
		return false, "未找到当前会话档位配置，未附带像素图像；请改用 design_inspect。"
	}
	if tier.Endpoint == store.MyAgentEndpointName {
		fullModel := strings.TrimSpace(tier.Model)
		if ch := strings.TrimSpace(tier.Channel); ch != "" {
			fullModel = ch + "/" + fullModel
		}
		return t.directChannelVisionStatus(ctx, fullModel)
	}
	if isTextOnlyModelName(tier.Model) {
		return false, "当前档位模型为纯文本模型（不支持图像输入），未附带像素图像；请改用 design_inspect 获取结构化 DOM、选择器、溢出与控制台摘要。"
	}
	return true, ""
}

func (t *designTurnTracker) directChannelVisionStatus(ctx context.Context, modelID string) (bool, string) {
	t.sessionSvc.mu.Lock()
	engine := t.sessionSvc.engine
	t.sessionSvc.mu.Unlock()
	supportsVision := false
	if engine != nil {
		if snap, err := engine.Snapshot(ctx); err == nil {
			supportsVision = snapshotModelSupportsVision(snap, modelID)
		}
	}
	if !supportsVision {
		return false, "当前模型不支持图像输入（纯文本模式），未附带像素图像；请改用 design_inspect 获取结构化 DOM、元素选择器、溢出与控制台摘要。"
	}
	return false, "当前会话使用内置渠道直连（暂未透传多模态图像块），未附带像素图像；请改用 design_inspect 获取结构化 DOM、元素选择器、溢出与控制台摘要。"
}

func snapshotModelSupportsVision(snap aggregate.Snapshot, modelID string) bool {
	trimmed := strings.TrimSpace(modelID)
	if trimmed == "" {
		return false
	}
	if strings.HasPrefix(strings.ToLower(trimmed), aggregate.RoutePrefix+"/") {
		key := aggregate.ResolveModelName(trimmed)
		for _, m := range snap.Models {
			if m.ID != key {
				continue
			}
			for _, c := range m.Candidates {
				if c.State == aggregate.StateAllowed && providerModelSupportsVision(snap, c.Provider, c.RealID) {
					return true
				}
			}
		}
		return false
	}
	if prov, realID, ok := strings.Cut(trimmed, "/"); ok {
		return providerModelSupportsVision(snap, prov, realID)
	}
	return false
}

func providerModelSupportsVision(snap aggregate.Snapshot, provider, realID string) bool {
	for _, cat := range snap.Providers {
		if cat.Provider != provider {
			continue
		}
		for _, m := range cat.Models {
			if m.ID != realID {
				continue
			}
			for _, mod := range m.InputModalities {
				if strings.EqualFold(strings.TrimSpace(mod), "image") {
					return true
				}
			}
			return false
		}
	}
	return false
}

func isTextOnlyModelName(model string) bool {
	lower := strings.ToLower(strings.TrimSpace(model))
	if lower == "" {
		return true
	}
	if strings.Contains(lower, "vision") || strings.Contains(lower, "-vl") || strings.Contains(lower, "omni") {
		return false
	}
	if strings.Contains(lower, "deepseek") || strings.Contains(lower, "gpt-3.5") || strings.Contains(lower, "-coder") || strings.Contains(lower, "codellama") {
		return true
	}
	return false
}

func (b *sessionDesignBackend) toDesignInfoResult(rec catalog.Record, versions []history.Version, schemes []history.Scheme) tools.DesignInfoResult {
	m := rec.Manifest
	distDir := filepath.Join(rec.Dir, "dist")
	artEntry := artifactEntryIfExists(distDir)
	hasArt := artEntry != ""
	artDir := ""
	if hasArt {
		artDir = distDir
	}

	verItems := make([]tools.DesignVersionItem, 0, len(versions))
	for _, v := range versions {
		verItems = append(verItems, tools.DesignVersionItem{
			Revision:    v.Manifest.Revision,
			SavedAt:     v.SavedAt,
			Entry:       v.Manifest.Entry,
			SourceDir:   v.Dir,
			HasArtifact: v.ArtifactDir != "",
			ArtifactDir: v.ArtifactDir,
			Source: tools.DesignSourceInfo{
				Kind:     v.Manifest.Source.Kind,
				DesignID: v.Manifest.Source.DesignID,
				Revision: v.Manifest.Source.Revision,
			},
		})
	}

	schemeItems := make([]tools.DesignSchemeItem, 0, len(schemes))
	for _, sc := range schemes {
		item := tools.DesignSchemeItem{
			ID:       sc.Manifest.ID,
			Name:     sc.Manifest.Name,
			Revision: sc.Manifest.Revision,
		}
		if sc.Origin.Kind == "fork" {
			item.Origin = &tools.DesignSourceInfo{
				Kind:     sc.Origin.Kind,
				DesignID: sc.Origin.DesignID,
				Revision: sc.Origin.Revision,
			}
		}
		schemeItems = append(schemeItems, item)
	}

	return tools.DesignInfoResult{
		ID:                 m.ID,
		Name:               m.Name,
		WorkspacePath:      rec.WorkspacePath,
		Revision:           m.Revision,
		ArtifactGeneration: m.ArtifactGeneration,
		Framework:          m.Framework,
		Language:           m.Language,
		AdaptMode:          m.AdaptMode,
		TargetPackage:      m.TargetPackage,
		PackageManager:     m.PackageManager,
		Styling:            m.Styling,
		Dir:                rec.Dir,
		RelDir:             relToWorkspace(b.workspacePath, rec.Dir),
		ManifestPath:       rec.ManifestPath,
		Entry:              m.Entry,
		EntryPath:          filepath.Join(rec.Dir, filepath.FromSlash(m.Entry)),
		PrimaryFiles:       discoverPrimaryFiles(rec.Dir, m.Entry),
		Pages:              slices.Clone(m.Pages),
		HasArtifact:        hasArt,
		ArtifactDir:        artDir,
		ArtifactEntry:      artEntry,
		Source: tools.DesignSourceInfo{
			Kind:     m.Source.Kind,
			DesignID: m.Source.DesignID,
			Revision: m.Source.Revision,
		},
		Versions: verItems,
		Schemes:  schemeItems,
	}
}

// syncSnapshotRuntimeAndArtifact 在快照封存或恢复后将非过期静态产物关联到当前快照，并同步打开中预览的修订号。
func (s *designService) syncSnapshotRuntimeAndArtifact(ctx context.Context, rec catalog.Record) {
	if s == nil {
		return
	}
	if mgr, err := s.runtimeManager(); err == nil {
		st := mgr.Status(rec)
		if st.HasArtifact && !st.ArtifactStale && strings.TrimSpace(st.ArtifactDir) != "" {
			if ver, verErr := s.history.Resolve(ctx, rec.WorkspacePath, rec.Manifest.ID, rec.Manifest.Revision); verErr == nil && ver.ArtifactDir == "" {
				_, _ = s.history.AttachArtifact(ctx, rec.WorkspacePath, rec.Manifest.ID, rec.Manifest.Revision, ver.Digest, st.ArtifactDir)
			}
		}
	}
	if prev, _, err := s.previewServices(); err == nil {
		_, _ = prev.Status(ctx, rec, 0)
	}
}

// matchDraftFile 判断目标文件路径是否落在本工作区某份设计稿根内，返回匹配到的稿件与稿内相对路径（正斜杠）。
func (s *designService) matchDraftFile(ctx context.Context, workspacePath, targetPath string) (catalog.Record, string, bool) {
	if s == nil || strings.TrimSpace(targetPath) == "" {
		return catalog.Record{}, "", false
	}
	records, err := s.store.List(ctx, workspacePath)
	if err != nil || len(records) == 0 {
		return catalog.Record{}, "", false
	}
	normTarget := normalizeExistingPrefix(targetPath)
	for _, rec := range records {
		normBase := normalizeExistingPrefix(rec.Dir)
		if rel, ok := relativeWithinFold(normBase, normTarget); ok {
			return rec, rel, true
		}
	}
	return catalog.Record{}, "", false
}

// briefRuntimeNoteAfterEdit 在编辑已启动托管运行的设计稿源码后返回简短路径与当前诊断提示。
func (s *designService) briefRuntimeNoteAfterEdit(rec catalog.Record, rel string) string {
	if s == nil {
		return ""
	}
	mgr, err := s.runtimeManager()
	if err != nil {
		return ""
	}
	st := mgr.Status(rec)
	if st.Status == api.DesignRuntimeIdle || st.Status == api.DesignRuntimeStopped {
		return fmt.Sprintf("设计稿 %s（%s）：已记录修改，轮末将按内容摘要封存版本。", rec.Manifest.ID, rel)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "设计稿 %s（%s）：运行状态=%s", rec.Manifest.ID, rel, st.Status)
	if len(st.Diagnostics) == 0 {
		b.WriteString("，当前无编译报错（如需确认热更新后诊断可调用 design_diagnostics）。")
		return b.String()
	}
	shown := len(st.Diagnostics)
	if shown > postEditBriefDiagLimit {
		shown = postEditBriefDiagLimit
	}
	fmt.Fprintf(&b, "，当前诊断 %d 条：", len(st.Diagnostics))
	for _, d := range st.Diagnostics[:shown] {
		loc := strings.TrimSpace(d.File)
		if loc != "" && d.Line > 0 {
			loc = fmt.Sprintf("%s:%d", loc, d.Line)
		}
		msg := strings.Join(strings.Fields(d.Message), " ")
		if runes := []rune(msg); len(runes) > 140 {
			msg = string(runes[:140]) + "…"
		}
		if loc != "" {
			fmt.Fprintf(&b, "\n  - [%s] %s: %s", d.Phase, loc, msg)
		} else {
			fmt.Fprintf(&b, "\n  - [%s] %s", d.Phase, msg)
		}
	}
	return b.String()
}

func (s *designService) resolvePinnedVersionRef(ctx context.Context, workspacePath, id string, revision int) (pinnedVersionRef, bool) {
	if s == nil || revision < 1 {
		return pinnedVersionRef{}, false
	}
	rec, err := s.store.Info(ctx, workspacePath, strings.ToLower(strings.TrimSpace(id)))
	if err != nil {
		return pinnedVersionRef{}, false
	}
	ver, err := s.history.Resolve(ctx, workspacePath, rec.Manifest.ID, revision)
	if err != nil {
		return pinnedVersionRef{}, false
	}
	m := ver.Manifest
	return pinnedVersionRef{
		ID:            rec.Manifest.ID,
		Name:          rec.Manifest.Name,
		Revision:      m.Revision,
		Framework:     m.Framework,
		Language:      m.Language,
		AdaptMode:     m.AdaptMode,
		TargetPackage: m.TargetPackage,
		SourceDir:     ver.Dir,
		Entry:         m.Entry,
		EntryPath:     filepath.Join(ver.Dir, filepath.FromSlash(m.Entry)),
		Pages:         slices.Clone(m.Pages),
		ArtifactEntry: artifactEntryIfExists(ver.ArtifactDir),
	}, true
}

type draftRevPair struct {
	id       string
	revision int
}

func extractPinnedDraftRevisions(text string) []draftRevPair {
	if strings.TrimSpace(text) == "" || !reDraftID.MatchString(text) {
		return nil
	}
	seen := make(map[string]struct{})
	var out []draftRevPair
	add := func(rawID string, rev int) {
		if rev < 1 {
			return
		}
		id := strings.ToLower(strings.TrimSpace(rawID))
		key := fmt.Sprintf("%s#%d", id, rev)
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		out = append(out, draftRevPair{id: id, revision: rev})
	}

	for _, m := range reDraftPinnedAfter.FindAllStringSubmatch(text, -1) {
		if len(m) < 2 {
			continue
		}
		for _, grp := range m[2:] {
			if grp != "" {
				if rev, err := strconv.Atoi(grp); err == nil {
					add(m[1], rev)
				}
				break
			}
		}
	}
	for _, m := range reDraftPinnedBefore.FindAllStringSubmatch(text, -1) {
		if len(m) < 5 {
			continue
		}
		id := m[len(m)-1]
		for _, grp := range m[1 : len(m)-1] {
			if grp != "" {
				if rev, err := strconv.Atoi(grp); err == nil {
					add(id, rev)
				}
				break
			}
		}
	}
	return out
}

func isDesignTaskText(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return false
	}
	if reDraftID.MatchString(trimmed) {
		return true
	}
	lower := strings.ToLower(trimmed)
	for _, kw := range designTaskKeywords {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

func scanLogDesignActivity(events []session.Event, workspacePath string) (bool, []string) {
	active := false
	seenIDs := make(map[string]struct{})
	recordIDsFromText := func(s string) {
		for _, id := range reDraftID.FindAllString(strings.ToLower(s), -1) {
			seenIDs[id] = struct{}{}
		}
	}

	for _, ev := range events {
		switch ev.Type {
		case session.EventAssistantMessage:
			var msg session.AssistantMessage
			if err := ev.DecodeData(&msg); err != nil {
				continue
			}
			for _, tc := range msg.ToolCalls {
				name := strings.TrimSpace(tc.Name)
				if tools.IsDesignToolName(name) {
					active = true
					recordIDsFromText(tc.Arguments)
					continue
				}
				if name == tools.ToolSkill && strings.Contains(strings.ToLower(tc.Arguments), designSkillName) {
					active = true
					continue
				}
				if target, ok := extractFileWriteTarget(workspacePath, name, tc.Arguments); ok {
					if isPathUnderDesignsDir(workspacePath, target) {
						active = true
						recordIDsFromText(target)
					}
				}
			}
		case session.EventToolResult:
			var tr session.ToolResult
			if err := ev.DecodeData(&tr); err != nil {
				continue
			}
			if tools.IsDesignToolName(tr.Name) && !tr.IsError {
				active = true
				recordIDsFromText(tr.Content)
			}
		}
	}

	ids := make([]string, 0, len(seenIDs))
	for id := range seenIDs {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return active, ids
}

func extractFileWriteTarget(workspacePath, toolName, rawArgs string) (string, bool) {
	switch strings.TrimSpace(toolName) {
	case tools.ToolWrite, tools.ToolEdit:
	default:
		return "", false
	}
	var args struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(rawArgs)), &args); err != nil {
		return "", false
	}
	p := strings.TrimSpace(args.Path)
	if p == "" {
		return "", false
	}
	if filepath.IsAbs(p) {
		return filepath.Clean(p), true
	}
	if strings.TrimSpace(workspacePath) == "" {
		abs, err := filepath.Abs(p)
		if err != nil {
			return filepath.Clean(p), true
		}
		return abs, true
	}
	return filepath.Join(workspacePath, p), true
}

func isPathUnderDesignsDir(workspacePath, targetPath string) bool {
	if strings.TrimSpace(workspacePath) != "" {
		designsDir := filepath.Join(workspacePath, filepath.FromSlash(catalog.WorkspaceDesignsRel))
		if _, ok := relativeWithinFold(normalizeExistingPrefix(designsDir), normalizeExistingPrefix(targetPath)); ok {
			return true
		}
	}
	slash := strings.ToLower(filepath.ToSlash(targetPath))
	return strings.Contains(slash, "/.lhub/designs/")
}

func isReadOnlyDraftRel(rel string) bool {
	clean := strings.ToLower(strings.TrimPrefix(filepath.ToSlash(rel), "./"))
	return clean == ".history" || strings.HasPrefix(clean, ".history/")
}

func isIgnoredDraftRel(rel string) bool {
	if isReadOnlyDraftRel(rel) {
		return true
	}
	clean := strings.ToLower(strings.TrimPrefix(filepath.ToSlash(rel), "./"))
	if clean == "." || clean == "" || clean == strings.ToLower(catalog.ManifestFileName) {
		return true
	}
	first, _, _ := strings.Cut(clean, "/")
	switch first {
	case "dist", "node_modules", ".git", ".vite", ".vite-temp", ".cache", ".runtime", ".logs":
		return true
	}
	return strings.HasSuffix(clean, ".tmp") || strings.HasSuffix(clean, ".tsbuildinfo")
}

// discoverPrimaryFiles 返回稿根下主要入口与顶层 App 组件的真实路径（最多 3 个，只给路径不读内容）。
func discoverPrimaryFiles(dir, entry string) []string {
	candidates := []string{
		entry,
		"src/App.tsx",
		"src/App.jsx",
		"src/App.vue",
		"src/main.js",
		"index.html",
	}
	seen := make(map[string]struct{}, len(candidates))
	out := make([]string, 0, 3)
	for _, rel := range candidates {
		clean := strings.TrimSpace(filepath.ToSlash(rel))
		if clean == "" {
			continue
		}
		key := strings.ToLower(clean)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		full := filepath.Join(dir, filepath.FromSlash(clean))
		if info, err := os.Stat(full); err == nil && !info.IsDir() {
			out = append(out, full)
			if len(out) >= 3 {
				break
			}
		}
	}
	return out
}

func artifactEntryIfExists(artifactDir string) string {
	if strings.TrimSpace(artifactDir) == "" {
		return ""
	}
	entry := filepath.Join(artifactDir, "index.html")
	if info, err := os.Stat(entry); err == nil && !info.IsDir() {
		return entry
	}
	return ""
}

func relToWorkspace(workspacePath, targetDir string) string {
	if strings.TrimSpace(workspacePath) == "" || strings.TrimSpace(targetDir) == "" {
		return ""
	}
	rel, ok := relativeWithinFold(normalizeExistingPrefix(workspacePath), normalizeExistingPrefix(targetDir))
	if !ok || rel == "." {
		return ""
	}
	return rel
}

func normalizeExistingPrefix(p string) string {
	cleaned := filepath.Clean(strings.TrimSpace(p))
	if abs, err := filepath.Abs(cleaned); err == nil {
		cleaned = abs
	}
	// 逐级向上寻找已存在祖先以解析链接与真实盘符大小写，再拼回尚未创建的子路径。
	probe := cleaned
	var tail []string
	for {
		if resolved, err := filepath.EvalSymlinks(probe); err == nil {
			if norm, normErr := store.NormalizePath(resolved); normErr == nil {
				resolved = norm
			}
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			return filepath.Clean(resolved)
		}
		parent := filepath.Dir(probe)
		if parent == probe {
			return cleaned
		}
		tail = append(tail, filepath.Base(probe))
		probe = parent
	}
}

func relativeWithinFold(baseDir, targetPath string) (string, bool) {
	base := strings.TrimRight(filepath.Clean(baseDir), `\/`)
	target := strings.TrimRight(filepath.Clean(targetPath), `\/`)
	if base == "" || target == "" {
		return "", false
	}
	if strings.EqualFold(base, target) {
		return ".", true
	}
	if len(target) <= len(base) {
		return "", false
	}
	if !strings.EqualFold(target[:len(base)], base) {
		return "", false
	}
	sep := target[len(base)]
	if sep != '\\' && sep != '/' {
		return "", false
	}
	rel := filepath.ToSlash(target[len(base)+1:])
	if rel == "" || rel == ".." || strings.HasPrefix(rel, "../") {
		return "", false
	}
	return rel, true
}

func hasSkillInList(names []string, target string) bool {
	for _, n := range names {
		if strings.EqualFold(strings.TrimSpace(n), target) {
			return true
		}
	}
	return false
}

func toToolDesignEnvIssue(in *api.DesignRuntimeEnvIssue) *tools.DesignEnvIssue {
	if in == nil {
		return nil
	}
	return &tools.DesignEnvIssue{
		Kind:    in.Kind,
		Message: in.Message,
		Retry:   in.Retry,
	}
}

func toToolDesignDiagnostics(in []api.DesignRuntimeDiagnostic) []tools.DesignDiagnosticItem {
	if len(in) == 0 {
		return nil
	}
	out := make([]tools.DesignDiagnosticItem, 0, len(in))
	for _, d := range in {
		out = append(out, tools.DesignDiagnosticItem{
			Phase:   d.Phase,
			Code:    d.Code,
			Message: d.Message,
			File:    d.File,
			Line:    d.Line,
			Column:  d.Column,
			Frame:   d.Frame,
		})
	}
	return out
}

// isSelfMCPServer 避免内置会话回连本机服务，重复注册工具并长期占用管道连接。
func isSelfMCPServer(srv store.MCPServerConfig) bool {
	if typ := strings.TrimSpace(srv.Type); typ != "" && !strings.EqualFold(typ, "stdio") {
		return false
	}
	base := strings.TrimSuffix(strings.ToLower(filepath.Base(strings.Trim(strings.TrimSpace(srv.Command), "\""))), ".exe")
	return (base == "l" || base == "myagent") && len(srv.Args) > 0 && strings.EqualFold(strings.TrimSpace(srv.Args[0]), "mcp")
}
