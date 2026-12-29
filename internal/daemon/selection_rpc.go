package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
	"github.com/ljx5346-pixel/L-Agent/internal/selection"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// selectionService 提供选型策略版本、跨项目档案检索、决策证据、三类榜单、
// 验收评价修订、手动例外与重选，以及只读选型模拟。
// 全部写入均按连接身份校验权限；模拟只读，不发模型请求，不落执行或评价记录。
// 它不是独立服务，RPC 由下发器管理服务（executors.go）统一注册。
type selectionService struct {
	d          *deps
	dispatches *dispatchService
	windows    *windowService
}

func newSelectionService(d *deps, dispatches *dispatchService, windows *windowService) *selectionService {
	return &selectionService{d: d, dispatches: dispatches, windows: windows}
}

func (s *selectionService) registerRPC(r *rpc.Router) {
	rpc.Register(r, api.SelectionPolicyList, func(ctx context.Context, _ *rpc.Conn, _ api.Empty) (api.SelectionPolicyListResult, error) {
		return s.listPolicies(ctx)
	})
	rpc.Register(r, api.SelectionPolicyGet, func(ctx context.Context, _ *rpc.Conn, p api.SelectionPolicyGetParams) (api.SelectionPolicyVersionItem, error) {
		return s.getPolicy(ctx, p)
	})
	rpc.Register(r, api.SelectionPolicySave, func(ctx context.Context, c *rpc.Conn, p api.SelectionPolicySaveParams) (api.SelectionPolicyVersionItem, error) {
		return s.savePolicy(ctx, c, p)
	})
	rpc.Register(r, api.SelectionArchiveList, func(ctx context.Context, _ *rpc.Conn, p api.SelectionArchiveListParams) (api.SelectionArchiveListResult, error) {
		return s.listArchive(ctx, p)
	})
	rpc.Register(r, api.SelectionArchiveGet, func(ctx context.Context, _ *rpc.Conn, p api.SelectionArchiveGetParams) (api.SelectionArchiveDetail, error) {
		return s.getArchive(ctx, p)
	})
	rpc.Register(r, api.SelectionDecisionGet, func(ctx context.Context, c *rpc.Conn, p api.SelectionDecisionGetParams) (api.SelectionDecisionDetail, error) {
		return s.getDecision(ctx, c, p)
	})
	rpc.Register(r, api.SelectionRanks, func(ctx context.Context, _ *rpc.Conn, p api.SelectionRanksParams) (api.SelectionRanksResult, error) {
		return s.ranks(ctx, p)
	})
	rpc.Register(r, api.SelectionReplay, func(ctx context.Context, _ *rpc.Conn, p api.SelectionReplayRPCParams) (api.SelectionReplayRPCResult, error) {
		return s.replay(ctx, p)
	})
	rpc.Register(r, api.TaskReviewSubmit, func(ctx context.Context, c *rpc.Conn, p api.SelectionReviewSubmitParams) (api.TaskReviewRecord, error) {
		return s.submitReview(ctx, c, p)
	})
	rpc.Register(r, api.TaskReselect, func(ctx context.Context, c *rpc.Conn, p api.TaskReselectParams) (api.TaskReselectResult, error) {
		return s.reselect(ctx, c, p)
	})
	rpc.Register(r, api.TaskSubmitManual, func(ctx context.Context, c *rpc.Conn, p api.TaskSubmitManualParams) (api.TaskRecord, error) {
		return s.submitManual(ctx, c, p)
	})
}

// requireUserWrite 校验写入权限：只有已握手的桌面连接可以保存策略、修订评价与发起重选。
// 命令行、MCP 桥接与委派会话均不得被直接当作用户授权，请求体中的任何权限声明都不被采信。
func requireUserWrite(c *rpc.Conn, what string) error {
	if c == nil || c.ClientInfo().Client != api.ClientDesktop {
		return rpc.InvalidParams(what + "仅允许用户经桌面端发起")
	}
	return nil
}

// selectionAuthSource 返回写入鉴权来源：仅由服务端按已验证的桌面连接判定。
func selectionAuthSource(c *rpc.Conn) string {
	if c != nil && c.ClientInfo().Client == api.ClientDesktop {
		return api.SelectionAuthUserDesktop
	}
	return api.SelectionAuthNone
}

// reviewCaller 描述由服务端可信连接或已绑定委派上下文解析出的调用方身份，绝不采信请求自报值。
type reviewCaller struct {
	boundSessionID  string
	connClient      string
	desktopWindowID string
}

func (s *selectionService) callerFromConn(c *rpc.Conn, workspacePath string) (reviewCaller, error) {
	if c == nil {
		return reviewCaller{}, rpc.InvalidParams("缺少可信连接身份")
	}
	client := strings.TrimSpace(c.ClientInfo().Client)
	switch client {
	case api.ClientDesktop, api.ClientCLI, api.ClientMCP:
	default:
		return reviewCaller{}, rpc.InvalidParams("未识别的客户端连接类型，拒绝访问")
	}
	caller := reviewCaller{connClient: client}
	if client == api.ClientDesktop && s.windows != nil && strings.TrimSpace(workspacePath) != "" {
		s.windows.mu.Lock()
		claim, ok := s.windows.byConn[c]
		owns := ok && s.windows.byWorkspace[claim.normKey] == c
		s.windows.mu.Unlock()
		if owns && checkWorkspaceScope(workspacePath, claim.workspacePath) == nil {
			caller.desktopWindowID = claim.windowID
		}
	}
	return caller, nil
}

// reviewerID 返回由服务端可信来源生成的评价者标识，忽略请求体自报的 reviewerId。
func (rc reviewCaller) reviewerID(kind string) string {
	if rc.boundSessionID != "" {
		return rc.boundSessionID
	}
	if kind == api.ReviewerKindUser {
		if rc.desktopWindowID != "" {
			return rc.desktopWindowID
		}
		return api.SelectionAuthUserDesktop
	}
	return rc.connClient
}

// checkTaskCallerScope 校验调用方对目标运行是否有查询或主 Agent 评价权限。
// 原生会话严格核对服务端绑定的发起会话；MCP 与 CLI 连接禁止访问任何归属原生会话或缺少绑定的 tool 来源运行，
// 但保留对工作区内非会话任务（如 MCP 下发任务重连后回收）的合法访问。
func checkTaskCallerScope(caller reviewCaller, rec store.Dispatch, action string) error {
	if caller.boundSessionID != "" {
		return checkTaskSessionScope(caller.boundSessionID, rec)
	}
	switch caller.connClient {
	case api.ClientDesktop:
		return nil
	case api.ClientCLI, api.ClientMCP:
		owner := taskSourceSessionID(rec.Metadata)
		if owner != "" {
			return rpc.InvalidParams("任务归属于指定发起会话，当前连接缺少匹配的会话绑定，拒绝跨会话" + action)
		}
		if rec.Origin == store.DispatchOriginTool {
			return rpc.InvalidParams("任务缺少发起会话绑定，拒绝给予跨会话" + action + "权限")
		}
		return nil
	default:
		return rpc.InvalidParams("缺少可信连接身份，拒绝" + action)
	}
}

// validateQueryText 校验过滤词的码点长度上限，避免超长输入进入查询。
func validateQueryText(name, value string) error {
	if utf8.RuneCountInString(value) > api.SelectionMaxQueryTextLen {
		return rpc.InvalidParams(fmt.Sprintf("%s 超过 %d 字上限", name, api.SelectionMaxQueryTextLen))
	}
	return nil
}

// validatePage 校验分页参数：limit 默认取 def，超过上限直接拒绝而非截断。
func validatePage(offset, limit, def, maxLimit int) (int, error) {
	if limit == 0 {
		limit = def
	}
	if limit < 1 || limit > maxLimit {
		return 0, rpc.InvalidParams(fmt.Sprintf("limit 须在 1..%d 之间，实际为 %d", maxLimit, limit))
	}
	if offset < 0 || offset > api.TaskMaxListOffset {
		return 0, rpc.InvalidParams(fmt.Sprintf("offset 须在 0..%d 之间，实际为 %d", api.TaskMaxListOffset, offset))
	}
	return limit, nil
}

// decodePolicy 把存储行中的 JSON 还原为规范化后的策略配置。
func decodePolicy(row store.SelectionPolicy) (api.SelectionPolicyConfig, error) {
	var cfg api.SelectionPolicyConfig
	if err := json.Unmarshal(row.ConfigJSON, &cfg); err != nil {
		return api.SelectionPolicyConfig{}, rpc.InvalidConfig("选型策略版本 " + fmt.Sprint(row.Version) + " 损坏：" + err.Error())
	}
	cfg.Version = row.Version
	cfg.UpdatedAt = row.UpdatedAt
	cfg.PolicyHash = ""
	cfg = selection.NormalizePolicy(cfg)
	cfg.Version = row.Version
	return cfg, nil
}

func policyItem(row store.SelectionPolicy) (api.SelectionPolicyVersionItem, error) {
	cfg, err := decodePolicy(row)
	if err != nil {
		return api.SelectionPolicyVersionItem{}, err
	}
	return api.SelectionPolicyVersionItem{
		Version: row.Version, UpdatedAt: row.UpdatedAt, PolicyHash: cfg.PolicyHash, Policy: cfg,
	}, nil
}

func (s *selectionService) listPolicies(ctx context.Context) (api.SelectionPolicyListResult, error) {
	rows, err := s.d.db.SelectionPolicies().ListPolicies(ctx)
	if err != nil {
		return api.SelectionPolicyListResult{}, mapStoreError(err)
	}
	out := api.SelectionPolicyListResult{Versions: make([]api.SelectionPolicyVersionItem, 0, len(rows))}
	for _, row := range rows {
		item, err := policyItem(row)
		if err != nil {
			return api.SelectionPolicyListResult{}, err
		}
		out.Versions = append(out.Versions, item)
	}
	return out, nil
}

func (s *selectionService) getPolicy(ctx context.Context, p api.SelectionPolicyGetParams) (api.SelectionPolicyVersionItem, error) {
	if p.Version < 0 {
		return api.SelectionPolicyVersionItem{}, rpc.InvalidParams(fmt.Sprintf("version 不能为负，实际为 %d", p.Version))
	}
	row, err := s.d.db.SelectionPolicies().GetPolicy(ctx, p.Version)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return api.SelectionPolicyVersionItem{}, rpc.InvalidParams(fmt.Sprintf("选型策略版本 %d 不存在", p.Version))
		}
		return api.SelectionPolicyVersionItem{}, mapStoreError(err)
	}
	return policyItem(row)
}

// savePolicy 保存一个新的策略版本。内容与最新版本一致时复用既有版本，不产生冗余修订。
func (s *selectionService) savePolicy(ctx context.Context, c *rpc.Conn, p api.SelectionPolicySaveParams) (api.SelectionPolicyVersionItem, error) {
	if err := requireUserWrite(c, "保存选型策略"); err != nil {
		return api.SelectionPolicyVersionItem{}, err
	}
	key := strings.TrimSpace(p.IdempotencyKey)
	if key != "" {
		if err := validateRequestID(key); err != nil {
			return api.SelectionPolicyVersionItem{}, err
		}
	}
	updatedBy := strings.TrimSpace(p.UpdatedBy)
	if utf8.RuneCountInString(updatedBy) > api.SelectionMaxUpdatedByLen {
		return api.SelectionPolicyVersionItem{}, rpc.InvalidParams("updatedBy 超过长度上限")
	}
	note := strings.TrimSpace(p.ChangeNote)
	if utf8.RuneCountInString(note) > api.SelectionMaxChangeNoteLen {
		return api.SelectionPolicyVersionItem{}, rpc.InvalidParams("changeNote 超过长度上限")
	}
	if updatedBy == "" {
		updatedBy = selectionAuthSource(c)
	}
	cfg := selection.NormalizePolicy(p.Policy)
	if err := selection.ValidatePolicy(cfg); err != nil {
		return api.SelectionPolicyVersionItem{}, rpc.InvalidConfig(err.Error())
	}
	cfg.UpdatedBy, cfg.ChangeNote = updatedBy, note
	cfg.Version = 0
	cfg.PolicyHash = ""

	policies := s.d.db.SelectionPolicies()
	latest, err := policies.GetPolicy(ctx, 0)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return api.SelectionPolicyVersionItem{}, mapStoreError(err)
	}
	if err == nil {
		latestCfg, decodeErr := decodePolicy(latest)
		if decodeErr != nil {
			return api.SelectionPolicyVersionItem{}, decodeErr
		}
		// 与最新版本内容一致时不新增版本，重复提交同一份策略保持幂等。
		if samePolicyContent(latestCfg, cfg) {
			return policyItem(latest)
		}
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return api.SelectionPolicyVersionItem{}, rpc.InternalError(err.Error())
	}
	saved, err := policies.SavePolicy(ctx, raw)
	if err != nil {
		return api.SelectionPolicyVersionItem{}, mapStoreError(err)
	}
	item, err := policyItem(saved)
	if err != nil {
		return api.SelectionPolicyVersionItem{}, err
	}
	s.d.bus.Publish(api.TopicSelectionPolicyChanged, api.SelectionPolicyChangedEvent{
		Version: item.Version, PolicyHash: item.PolicyHash, UpdatedAt: item.UpdatedAt,
		UpdatedBy: updatedBy, ChangeNote: note,
	})
	return item, nil
}

// samePolicyContent 比较两份策略的规则内容是否一致；审计备注与版本号不参与比较。
func samePolicyContent(a, b api.SelectionPolicyConfig) bool {
	left, right := a, b
	left.PolicyHash, right.PolicyHash = "", ""
	left.UpdatedAt, right.UpdatedAt = 0, 0
	left.UpdatedBy, right.UpdatedBy = "", ""
	left.ChangeNote, right.ChangeNote = "", ""
	left.Version, right.Version = 0, 0
	return selection.ComputePolicyHash(left) == selection.ComputePolicyHash(right)
}

// listArchive 跨项目检索任务档案；不限定工作区，按过滤条件分页返回。
func (s *selectionService) listArchive(ctx context.Context, p api.SelectionArchiveListParams) (api.SelectionArchiveListResult, error) {
	limit, err := validatePage(p.Offset, p.Limit, api.TaskDefaultListLimit, api.TaskMaxListLimit)
	if err != nil {
		return api.SelectionArchiveListResult{}, err
	}
	for _, f := range []struct{ name, value string }{
		{"category", p.Category}, {"stack", p.Stack}, {"version", p.Version}, {"listId", p.ListID},
	} {
		if err := validateQueryText(f.name, f.value); err != nil {
			return api.SelectionArchiveListResult{}, err
		}
	}
	if p.CreatedAfter < 0 || p.CreatedBefore < 0 || (p.CreatedBefore > 0 && p.CreatedAfter > p.CreatedBefore) {
		return api.SelectionArchiveListResult{}, rpc.InvalidParams("createdAfter 与 createdBefore 必须为非负且不早于区间终点")
	}
	ws := strings.TrimSpace(p.WorkspacePath)
	if ws != "" {
		norm, err := store.NormalizePath(ws)
		if err != nil {
			return api.SelectionArchiveListResult{}, rpc.InvalidParams(err.Error())
		}
		ws = norm
	}
	tasks, total, err := s.d.db.Archive().ListTasks(ctx, store.ArchiveFilter{
		ListOnly:      p.ListOnly,
		WorkspacePath: ws, Category: strings.TrimSpace(p.Category), Stack: strings.TrimSpace(p.Stack),
		Version: strings.TrimSpace(p.Version), ListID: strings.TrimSpace(p.ListID),
		CreatedAfter: p.CreatedAfter, CreatedBefore: p.CreatedBefore, Offset: p.Offset, Limit: limit,
	})
	if err != nil {
		return api.SelectionArchiveListResult{}, mapStoreError(err)
	}
	out := api.SelectionArchiveListResult{
		Items:  make([]api.SelectionArchiveItem, 0, len(tasks)),
		Total:  total,
		Offset: p.Offset,
		Limit:  limit,
	}
	for _, t := range tasks {
		out.Items = append(out.Items, archiveTaskItem(t))
	}
	return out, nil
}

func archiveTaskItem(t store.ArchiveTask) api.SelectionArchiveItem {
	item := api.SelectionArchiveItem{
		LatestTier: t.LatestTier, LatestStatus: t.LatestStatus,
		ListedModel: t.ListedModel, ListedStatus: t.ListedStatus, ListPath: t.ListPath,
		TaskUID: t.TaskID, WorkspacePath: t.WorkspacePath, Title: t.Title, Kind: t.Kind,
		Category: t.Category, Stack: t.Stack, Version: t.Version,
		CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt,
	}
	if t.Standalone() {
		item.TaskNo = t.TaskNo
		return item
	}
	item.ListID, item.TaskID = t.ListID, t.TaskNo
	return item
}

// getArchive 按任务档案标识取回历次运行、委派原文、决策快照与有效评价。
func (s *selectionService) getArchive(ctx context.Context, p api.SelectionArchiveGetParams) (api.SelectionArchiveDetail, error) {
	taskUID := strings.TrimSpace(p.TaskUID)
	if taskUID == "" {
		return api.SelectionArchiveDetail{}, rpc.InvalidParams("taskUid 不能为空")
	}
	task, err := s.d.db.Archive().GetTask(ctx, taskUID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return api.SelectionArchiveDetail{}, rpc.InvalidParams("任务档案不存在：" + taskUID)
		}
		return api.SelectionArchiveDetail{}, mapStoreError(err)
	}
	runs, err := s.d.db.Archive().ListRuns(ctx, taskUID)
	if err != nil {
		return api.SelectionArchiveDetail{}, mapStoreError(err)
	}
	detail := api.SelectionArchiveDetail{Task: archiveTaskItem(task), Total: len(runs)}
	detail.Runs = make([]api.SelectionArchiveRun, 0, len(runs))
	for _, run := range runs {
		item := api.SelectionArchiveRun{
			RunID: run.RunID, TaskUID: run.TaskID, RequestID: run.RequestID,
			Executor: run.Executor, Tier: run.Tier, Coord: run.Coord,
			ModelSource: run.ModelSource, ModelID: run.ModelID, Reasoning: run.Reasoning,
			Status: run.Status, ResultStatus: run.ResultStatus, ExitCode: run.ExitCode,
			FilesChanged: run.FilesChanged, ErrorMessage: run.ErrorMessage,
			StartedAt: run.StartedAt, FinishedAt: run.FinishedAt, ElapsedSec: run.ElapsedSec,
		}
		if invocations, err := s.d.db.Archive().ListInvocations(ctx, run.RunID); err != nil {
			return api.SelectionArchiveDetail{}, mapStoreError(err)
		} else {
			for _, inv := range invocations {
				item.Invocations = append(item.Invocations, api.SelectionArchiveInvocation{
					RunID: run.RunID, RequestID: inv.RequestID, SourcePath: inv.SourcePath,
					Prompt: inv.Prompt, Executor: inv.Executor, Tier: inv.Tier, Coord: inv.Coord,
					RecordedAt: inv.RecordedAt,
				})
			}
		}
		decisions, err := s.d.db.Archive().ListDecisions(ctx, run.RunID)
		if err != nil {
			return api.SelectionArchiveDetail{}, mapStoreError(err)
		}
		for _, d := range decisions {
			item.Decisions = append(item.Decisions, toArchiveDecision(run.RunID, d))
		}
		if rv, rvErr := s.d.db.TaskReviews().Effective(ctx, run.RunID); rvErr == nil {
			rec := toReviewRecord(rv)
			item.Review = &rec
		} else if !errors.Is(rvErr, store.ErrNotFound) {
			return api.SelectionArchiveDetail{}, mapStoreError(rvErr)
		}
		detail.Runs = append(detail.Runs, item)
	}
	return detail, nil
}

func toArchiveDecision(runID string, d store.ArchiveDecision) api.SelectionArchiveDecision {
	out := api.SelectionArchiveDecision{
		RunID: runID, Revision: d.Revision, PolicyVersion: d.PolicyVersion,
		ManualOverride: d.ManualOverride, Reason: d.Reason,
		DecidedAt: d.DecidedAt, RecordedAt: d.RecordedAt,
	}
	if strings.TrimSpace(d.CostJSON) != "" && d.CostJSON != "{}" {
		out.CostJSON = json.RawMessage(d.CostJSON)
	}
	if strings.TrimSpace(d.ChosenJSON) != "" {
		var snap api.SelectionDecisionSnapshot
		if err := json.Unmarshal([]byte(d.ChosenJSON), &snap); err == nil && snap.RunID != "" {
			out.Snapshot = &snap
		}
	}
	return out
}

// toReviewRecord 把存储层评价转换为 api 记录；未填项保持零值，不推定通过。
func toReviewRecord(rv store.TaskReview) api.TaskReviewRecord {
	rec := api.TaskReviewRecord{
		ReviewID: rv.ReviewID, Revision: rv.Revision, PreviousReviewID: rv.PreviousReviewID,
		IdempotencyKey: rv.IdempotencyKey, RunID: rv.RunID, TaskUID: rv.TaskID,
		ExecutionStatus: rv.ExecutionStatus, DeliveryStatus: rv.DeliveryStatus,
		ReviewStatus: rv.ReviewStatus, Grade: rv.Grade,
		Responsibility: rv.Responsibility, Remediation: rv.Remediation,
		ReviewerKind: rv.ReviewerKind, ReviewerID: rv.ReviewerID,
		IsUserCorrection: rv.IsUserCorrection, Voided: rv.Voided, VoidReason: rv.VoidReason,
		Summary: rv.Summary, Notes: rv.Notes,
		CreatedAt: rv.CreatedAt, UpdatedAt: rv.UpdatedAt, SupersededAt: rv.SupersededAt,
	}
	counts := rv.CountsTowardSample
	rec.CountsTowardSample = &counts
	rec.ActualCandidate = &api.ModelCandidateKey{
		Executor: rv.Executor, TierName: rv.Tier, Coord: rv.Coord, ModelID: rv.ModelID, Reasoning: rv.Reasoning,
	}
	if len(rv.Criteria) > 0 {
		rec.Criteria = make([]api.ReviewCriterionResult, 0, len(rv.Criteria))
		for _, item := range rv.Criteria {
			rec.Criteria = append(rec.Criteria, api.ReviewCriterionResult{
				Criterion: item.Criterion, Passed: item.Passed, Evidence: item.Evidence, Note: item.Note,
			})
		}
	}
	if rv.Evidence != nil {
		evidence := &api.ReviewEvidence{
			BuildPassed: rv.Evidence.BuildPassed, TestsPassed: rv.Evidence.TestsPassed,
			FilesChanged: rv.Evidence.FilesChanged, ExitCode: rv.Evidence.ExitCode,
			ElapsedSec: rv.Evidence.ElapsedSec, LogExcerpt: rv.Evidence.LogExcerpt,
			ArtifactRefs: rv.Evidence.ArtifactRefs,
		}
		for _, cmd := range rv.Evidence.VerifyCommands {
			evidence.VerifyCommands = append(evidence.VerifyCommands, api.VerifyCommandEvidence{
				Cmd: cmd.Cmd, ExitCode: cmd.ExitCode, Summary: cmd.Summary,
			})
		}
		rec.Evidence = evidence
	}
	return rec
}

// getDecision 返回一次运行的决策快照、委派与评价证据；按可信连接与工作区限定访问范围。
func (s *selectionService) getDecision(ctx context.Context, c *rpc.Conn, p api.SelectionDecisionGetParams) (api.SelectionDecisionDetail, error) {
	caller, err := s.callerFromConn(c, p.WorkspacePath)
	if err != nil {
		return api.SelectionDecisionDetail{}, err
	}
	return s.getDecisionWithCaller(ctx, caller, p)
}

func (s *selectionService) getDecisionWithCaller(ctx context.Context, caller reviewCaller, p api.SelectionDecisionGetParams) (api.SelectionDecisionDetail, error) {
	runID := strings.TrimSpace(p.RunID)
	if runID == "" {
		return api.SelectionDecisionDetail{}, rpc.InvalidParams("runId 不能为空")
	}
	rec, err := s.dispatches.d.dispatches.Get(ctx, runID)
	if err != nil {
		return api.SelectionDecisionDetail{}, mapDispatchGetError(err, runID)
	}
	if err := checkWorkspaceScope(p.WorkspacePath, rec.WorkspacePath); err != nil {
		return api.SelectionDecisionDetail{}, err
	}
	if err := checkTaskCallerScope(caller, rec, "查询"); err != nil {
		return api.SelectionDecisionDetail{}, err
	}
	frozen, err := s.dispatches.readSelection(ctx, runID)
	if err != nil {
		return api.SelectionDecisionDetail{}, err
	}
	out := api.SelectionDecisionDetail{
		RunID: runID, TaskUID: frozen.TaskUID, TaskKind: frozen.TaskKind, TaskID: rec.SliceID,
		WorkspacePath: rec.WorkspacePath, Status: rec.Status, ResultStatus: rec.ResultStatus,
		SelectionMode: frozen.SelectionMode, Delegation: frozen.Delegation,
	}
	if frozen.Selected != nil {
		out.Frozen = true
		out.Decision = &frozen.SelectionDecisionSnapshot
	}
	if rv, rvErr := s.d.db.TaskReviews().Effective(ctx, runID); rvErr == nil {
		record := toReviewRecord(rv)
		out.Review = &record
	} else if !errors.Is(rvErr, store.ErrNotFound) {
		return api.SelectionDecisionDetail{}, mapStoreError(rvErr)
	}
	history, err := s.d.db.TaskReviews().ListByRun(ctx, runID)
	if err != nil {
		return api.SelectionDecisionDetail{}, mapStoreError(err)
	}
	for _, rv := range history {
		out.ReviewHistory = append(out.ReviewHistory, toReviewRecord(rv))
	}
	return out, nil
}

// ranks 生成能力、实战或性价比三类榜单中的一类。
// 榜单只用真实评价与成本计算；预测值不作为质量，样本不足时给出明确标记。
func (s *selectionService) ranks(ctx context.Context, p api.SelectionRanksParams) (api.SelectionRanksResult, error) {
	board := strings.TrimSpace(p.Board)
	if board == "" {
		board = api.RankBoardCapability
	}
	switch board {
	case api.RankBoardCapability, api.RankBoardTrackRecord, api.RankBoardValue:
	default:
		return api.SelectionRanksResult{}, rpc.InvalidParams(fmt.Sprintf("board 只接受 capability、track_record 或 value，实际为 %q", p.Board))
	}
	limit, err := validatePage(p.Offset, p.Limit, api.SelectionDefaultRankLimit, api.SelectionMaxRankLimit)
	if err != nil {
		return api.SelectionRanksResult{}, err
	}
	for _, f := range []struct{ name, value string }{
		{"category", p.Category}, {"stack", p.Stack}, {"version", p.Version},
	} {
		if err := validateQueryText(f.name, f.value); err != nil {
			return api.SelectionRanksResult{}, err
		}
	}
	asOf, err := resolveAsOf(p.AsOfMs)
	if err != nil {
		return api.SelectionRanksResult{}, err
	}
	version := 0
	if p.PolicyVersion != nil {
		if *p.PolicyVersion < 0 {
			return api.SelectionRanksResult{}, rpc.InvalidParams("policyVersion 不能为负")
		}
		version = *p.PolicyVersion
	}
	policies := s.d.db.SelectionPolicies()
	row, err := policies.GetPolicy(ctx, version)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return api.SelectionRanksResult{}, rpc.InvalidParams(fmt.Sprintf("选型策略版本 %d 不存在", version))
		}
		return api.SelectionRanksResult{}, mapStoreError(err)
	}
	policy, err := decodePolicy(row)
	if err != nil {
		return api.SelectionRanksResult{}, err
	}
	profiles, err := policies.ListCostProfiles(ctx, row.Version)
	if err != nil {
		return api.SelectionRanksResult{}, mapStoreError(err)
	}
	inputs, _, err := s.dispatches.selectionCatalog(ctx, profiles, policy)
	if err != nil {
		return api.SelectionRanksResult{}, err
	}
	query := store.SelectionSampleQuery{
		Category: strings.TrimSpace(p.Category), Stack: strings.TrimSpace(p.Stack),
		Version: strings.TrimSpace(p.Version), AsOfMs: asOf,
	}
	if ws := strings.TrimSpace(p.WorkspacePath); ws != "" {
		norm, err := store.NormalizePath(ws)
		if err != nil {
			return api.SelectionRanksResult{}, rpc.InvalidParams(err.Error())
		}
		query.WorkspacePath = norm
	}
	_, records, evalAsOf, err := s.dispatches.loadSelectionFeedbackAt(ctx, query)
	if err != nil {
		return api.SelectionRanksResult{}, err
	}
	stats, err := s.d.db.SelectionHistory().Stats(ctx, query)
	if err != nil {
		return api.SelectionRanksResult{}, mapStoreError(err)
	}
	rows := buildRankRows(board, policy, inputs, records, stats, rankFacts(p), evalAsOf)
	total := len(rows)
	if p.Offset >= total {
		rows = nil
	} else {
		end := min(p.Offset+limit, total)
		rows = rows[p.Offset:end]
	}
	if rows == nil {
		rows = []api.ModelRankRow{}
	}
	return api.SelectionRanksResult{
		Board: api.ModelRankBoard{Board: board, Category: strings.TrimSpace(p.Category), PolicyVersion: row.Version, AsOfMs: p.AsOfMs, Rows: rows},
		Total: total, Offset: p.Offset, Limit: limit,
	}, nil
}

// rankFacts 把榜单的过滤条件还原为任务特征，供门槛与预算求值使用；
// 未填项保持空值，不额外推定难度或重要性。
func rankFacts(p api.SelectionRanksParams) api.TaskFacts {
	facts := api.TaskFacts{Category: strings.TrimSpace(p.Category)}
	if stack := strings.TrimSpace(p.Stack); stack != "" {
		facts.TechStack = []string{stack}
	}
	return facts
}

// resolveAsOf 校验历史取样时点：0 表示当前时点，负值或未来时刻直接拒绝。
func resolveAsOf(asOfMs *int64) (int64, error) {
	if asOfMs == nil {
		return 0, nil
	}
	if *asOfMs < 0 {
		return 0, rpc.InvalidParams("asOfMs 不能为负")
	}
	if *asOfMs > time.Now().UnixMilli() {
		return 0, rpc.InvalidParams("asOfMs 不能晚于当前时刻，避免把未来数据当作历史样本")
	}
	return *asOfMs, nil
}

// buildRankRows 按榜单口径计算每个候选行的分数并排序。
// 能力榜按分项评分基分降序；实战榜按加权通过净比例降序；
// 性价比榜按有效分与相对成本之比降序。效率、可靠性、覆盖率与返工代价取自真实历史统计。
// 缺失的分数保持 nil 而非零值，预测值不作为质量依据。
func buildRankRows(board string, policy api.SelectionPolicyConfig, inputs []selection.CandidateInput, records []selection.FeedbackRecord, stats []store.SelectionStats, facts api.TaskFacts, asOf int64) []api.ModelRankRow {
	result, err := selection.EvaluateWithFeedback(selection.EvaluateRequest{
		Policy: policy, Facts: facts, Candidates: inputs, AsOfMs: asOf, DecidedAt: asOf,
	}, records)
	if err != nil {
		return []api.ModelRankRow{}
	}
	statsByKey := make(map[string]store.SelectionStats, len(stats))
	for _, st := range stats {
		statsByKey[rankCandidateKey(st.Candidate)] = st
	}
	rows := make([]api.ModelRankRow, 0, len(result.Snapshot.Candidates))
	for _, decision := range result.Snapshot.Candidates {
		row := api.ModelRankRow{
			Candidate:        decision.Candidate,
			Readiness:        decision.Readiness,
			Cost:             decision.Cost,
			CapabilityScore:  copyFloat(decision.BaseScore),
			ValueScore:       copyFloat(decision.ValueRatio),
			MissingMetrics:   decision.MissingMetrics,
			EstimatedUsed:    decision.EstimatedUsed,
			SampleSufficient: false,
		}
		if decision.Correction != nil {
			correction := *decision.Correction
			row.Correction = &correction
			row.SampleCount = correction.Samples.RawCount
			row.EffectiveSamples = correction.Samples.EffectiveSamples
			row.SampleSufficient = correction.Samples.Sufficient
			net := correction.Samples.NetPassRatio
			row.TrackRecordScore = &net
		}
		if st, ok := statsByKey[rankCandidateKeyFromKey(decision.Candidate)]; ok {
			reliability := st.Reliability
			coverage := st.CompletionRate
			rework := st.ReworkRate
			row.ReliabilityRate = &reliability
			row.CoverageRate = &coverage
			row.ReworkRate = &rework
			if st.Attempts > 0 {
				eff := st.AvgElapsedSec
				row.EfficiencyScore = &eff
			}
			if st.EffectiveSamples > 0 && st.AvgRemediationElapsedSec > 0 {
				reworkCost := st.AvgRemediationElapsedSec
				row.ReworkCost = &reworkCost
			}
			if row.SampleCount == 0 {
				row.SampleCount = st.Reviewed
				row.EffectiveSamples = float64(st.EffectiveSamples)
			}
		}
		row.PredictedOnly = row.SampleCount == 0
		if row.ValueScore == nil && decision.Cost.Known && decision.Cost.Amount != nil && *decision.Cost.Amount > 0 && decision.FinalScore != nil {
			ratio := *decision.FinalScore / *decision.Cost.Amount
			row.ValueScore = &ratio
		}
		rows = append(rows, row)
	}
	sortRankRows(rows, board)
	for i := range rows {
		rows[i].Rank = i + 1
	}
	return rows
}

// copyFloat 复制浮点指针，避免榜单行与决策快照共享同一内存。
func copyFloat(p *float64) *float64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// rankCandidateKey 把存储层评价档位还原为候选规范键，用于与目录候选对齐。
func rankCandidateKey(c store.ReviewCandidate) string {
	return rankCandidateKeyFromKey(api.ModelCandidateKey{
		Executor: c.Executor, TierName: c.Tier, Coord: c.Coord, ModelID: c.ModelID, Reasoning: c.Reasoning,
	})
}

func rankCandidateKeyFromKey(k api.ModelCandidateKey) string {
	return selection.CandidateKeyString(k)
}

// sortRankRows 按榜单口径做确定性排序；缺分排在最后，同分按候选键稳定排序。
// 效率榜按平均耗时升序（耗时越短越优），返工代价仅在行内展示不参与排序。
func sortRankRows(rows []api.ModelRankRow, board string) {
	pick := func(row api.ModelRankRow) (float64, bool) {
		switch board {
		case api.RankBoardTrackRecord:
			if row.TrackRecordScore != nil {
				return *row.TrackRecordScore, true
			}
			return 0, false
		case api.RankBoardValue:
			if row.ValueScore != nil {
				return *row.ValueScore, true
			}
			return 0, false
		default:
			if row.CapabilityScore != nil {
				return *row.CapabilityScore, true
			}
			return 0, false
		}
	}
	slices.SortStableFunc(rows, func(a, b api.ModelRankRow) int {
		av, aok := pick(a)
		bv, bok := pick(b)
		switch {
		case aok != bok:
			if aok {
				return -1
			}
			return 1
		case aok && !sameFloat(av, bv):
			if av > bv {
				return -1
			}
			return 1
		}
		return strings.Compare(selection.CandidateKeyString(a.Candidate), selection.CandidateKeyString(b.Candidate))
	})
}

func sameFloat(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

// submitReview 提交验收评价、修订、用户纠正或撤回。
// 主 Agent 评价与用户纠正均按可信连接身份与服务端绑定上下文判定，忽略请求自报 reviewerId。
func (s *selectionService) submitReview(ctx context.Context, c *rpc.Conn, p api.SelectionReviewSubmitParams) (api.TaskReviewRecord, error) {
	caller, err := s.callerFromConn(c, p.WorkspacePath)
	if err != nil {
		return api.TaskReviewRecord{}, err
	}
	return s.submitReviewWithCaller(ctx, caller, p)
}

func (s *selectionService) submitReviewWithCaller(ctx context.Context, caller reviewCaller, p api.SelectionReviewSubmitParams) (api.TaskReviewRecord, error) {
	runID := strings.TrimSpace(p.RunID)
	if runID == "" {
		return api.TaskReviewRecord{}, rpc.InvalidParams("runId 不能为空")
	}
	key := strings.TrimSpace(p.IdempotencyKey)
	if key != "" {
		if err := validateRequestID(key); err != nil {
			return api.TaskReviewRecord{}, err
		}
	}
	if p.RemediationRounds < 0 || p.RemediationFilesChanged < 0 || p.RemediationElapsedSec < 0 {
		return api.TaskReviewRecord{}, rpc.InvalidParams("补救轮次、补救改动文件数与补救耗时不能为负")
	}
	if utf8.RuneCountInString(p.Notes) > api.TaskMaxReviewNotesLen || utf8.RuneCountInString(p.Summary) > api.TaskMaxReviewNotesLen {
		return api.TaskReviewRecord{}, rpc.InvalidParams(fmt.Sprintf("评价备注超过 %d 字上限", api.TaskMaxReviewNotesLen))
	}
	if len(p.Criteria) > api.TaskMaxReviewCriteria {
		return api.TaskReviewRecord{}, rpc.InvalidParams(fmt.Sprintf("验收条目超过 %d 条上限", api.TaskMaxReviewCriteria))
	}
	kind := strings.ToLower(strings.TrimSpace(p.ReviewerKind))
	if kind == "" {
		// 未指定评价者类别时按主 Agent 评价处理，不推定为用户纠正。
		kind = api.ReviewerKindMainAgent
	}
	switch kind {
	case api.ReviewerKindMainAgent, api.ReviewerKindUser:
	default:
		return api.TaskReviewRecord{}, rpc.InvalidParams(fmt.Sprintf("reviewerKind 只接受 main_agent 或 user，实际为 %q", p.ReviewerKind))
	}
	if kind == api.ReviewerKindUser {
		if caller.boundSessionID != "" || caller.connClient != api.ClientDesktop {
			return api.TaskReviewRecord{}, rpc.InvalidParams("用户纠正评价仅允许用户经桌面端发起")
		}
	} else if caller.boundSessionID == "" && caller.connClient == api.ClientDesktop {
		return api.TaskReviewRecord{}, rpc.InvalidParams("桌面端请以 user 评价者类别提交用户纠正")
	}
	rec, err := s.dispatches.d.dispatches.Get(ctx, runID)
	if err != nil {
		return api.TaskReviewRecord{}, mapDispatchGetError(err, runID)
	}
	if err := checkWorkspaceScope(p.WorkspacePath, rec.WorkspacePath); err != nil {
		return api.TaskReviewRecord{}, err
	}
	// 主 Agent 评价一律按可信调用方校验运行归属，禁止通过省略或伪造 reviewerId 绕过检查。
	if kind == api.ReviewerKindMainAgent {
		if err := checkTaskCallerScope(caller, rec, "评价"); err != nil {
			return api.TaskReviewRecord{}, err
		}
	}
	input := store.TaskReviewInput{
		RunID: runID, WorkspacePath: rec.WorkspacePath, IdempotencyKey: key,
		DeliveryStatus: strings.TrimSpace(p.DeliveryStatus), Responsibility: strings.TrimSpace(p.Responsibility),
		Remediation:       strings.TrimSpace(p.Remediation),
		RemediationRounds: p.RemediationRounds, RemediationFilesChanged: p.RemediationFilesChanged,
		RemediationElapsedSec: p.RemediationElapsedSec,
		ReviewerKind:          kind, ReviewerID: caller.reviewerID(kind), ReviewerVersion: strings.TrimSpace(p.ReviewerVersion),
		Summary: strings.TrimSpace(p.Summary), Notes: p.Notes,
		CorrectsReviewID: strings.TrimSpace(p.CorrectsReviewID),
		Void:             p.Void, VoidReason: strings.TrimSpace(p.VoidReason),
	}
	for _, item := range p.Criteria {
		input.Criteria = append(input.Criteria, store.ReviewCriterion{
			Criterion: item.Criterion, Passed: item.Passed, Evidence: item.Evidence, Note: item.Note,
		})
	}
	if p.Evidence != nil {
		evidence := &store.ReviewEvidence{
			BuildPassed: p.Evidence.BuildPassed, TestsPassed: p.Evidence.TestsPassed,
			FilesChanged: p.Evidence.FilesChanged, ExitCode: p.Evidence.ExitCode,
			ElapsedSec: p.Evidence.ElapsedSec, LogExcerpt: p.Evidence.LogExcerpt,
			ArtifactRefs: p.Evidence.ArtifactRefs,
		}
		for _, cmd := range p.Evidence.VerifyCommands {
			evidence.VerifyCommands = append(evidence.VerifyCommands, store.VerifyCommandRecord{
				Cmd: cmd.Cmd, ExitCode: cmd.ExitCode, Summary: cmd.Summary,
			})
		}
		input.Evidence = evidence
	}
	if p.ActualCandidate != nil {
		input.Candidate = &store.ReviewCandidate{
			Executor: p.ActualCandidate.Executor, Tier: p.ActualCandidate.TierName,
			Coord: p.ActualCandidate.Coord, ModelID: p.ActualCandidate.ModelID, Reasoning: p.ActualCandidate.Reasoning,
		}
	}
	saved, created, err := s.d.db.TaskReviews().Submit(ctx, input)
	if err != nil && kind == api.ReviewerKindMainAgent && !input.Void && input.CorrectsReviewID == "" &&
		!errors.Is(err, store.ErrInvalidConfig) && !errors.Is(err, store.ErrConflict) && !errors.Is(err, store.ErrNotFound) && s.retryReview(input) {
		return api.TaskReviewRecord{RunID: runID, ReviewStatus: api.ReviewStatusUnreviewed, Summary: "评价暂未入库，已安排后台补写，可继续回收任务"}, nil
	}
	if err != nil {
		return api.TaskReviewRecord{}, mapReviewStoreError(err)
	}
	out := toReviewRecord(saved)
	if created {
		s.d.bus.Publish(api.TopicTaskReviewChanged, api.TaskReviewChangedEvent{
			RunID: saved.RunID, TaskUID: saved.TaskID, WorkspacePath: saved.WorkspacePath,
			ReviewID: saved.ReviewID, Revision: saved.Revision, ReviewStatus: saved.ReviewStatus,
			Grade: saved.Grade, ReviewerKind: saved.ReviewerKind, UpdatedAt: saved.UpdatedAt,
		})
		// 评价事务已提交后再触发合规返工/重选；自动接管失败不回滚或覆盖已提交的评价回执。
		if s.shouldTriggerReviewTakeover(ctx, rec, saved, p) {
			s.triggerReviewTakeover(ctx, rec, saved)
		}
	}
	return out, nil
}

// retryReview 仅补录尚无评价的运行，延迟到达的评价不再触发返工或覆盖后续修订。
func (s *selectionService) retryReview(input store.TaskReviewInput) bool {
	svc := s.dispatches
	if svc == nil {
		return false
	}
	svc.mu.Lock()
	defer svc.mu.Unlock()
	if svc.stopped {
		return false
	}
	svc.takeoverWG.Add(1)
	input.OnlyIfUnreviewed = true
	go func() {
		defer svc.takeoverWG.Done()
		// 短暂写锁通常在数秒内释放，有限退避避免故障期间持续争用数据库。
		for _, delay := range []time.Duration{time.Second, 3 * time.Second, 9 * time.Second} {
			select {
			case <-svc.stopCh:
				return
			case <-time.After(delay):
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			saved, created, err := s.d.db.TaskReviews().Submit(ctx, input)
			cancel()
			if err != nil {
				svc.logger.Warn("后台补写验收评价失败", "run", input.RunID, "err", err)
				continue
			}
			if created {
				s.d.bus.Publish(api.TopicTaskReviewChanged, api.TaskReviewChangedEvent{RunID: saved.RunID, TaskUID: saved.TaskID, WorkspacePath: saved.WorkspacePath, ReviewID: saved.ReviewID, Revision: saved.Revision, ReviewStatus: saved.ReviewStatus, Grade: saved.Grade, ReviewerKind: saved.ReviewerKind, UpdatedAt: saved.UpdatedAt})
			}
			return
		}
	}()
	return true
}

// shouldTriggerReviewTakeover 判定一条新建验收评价是否符合自动返工触发条件：
// 排除用户纠正、撤回、纠正/修订旧评价、历史回填、已取消/活动运行与不可归责结果，防止误触发。
func (s *selectionService) shouldTriggerReviewTakeover(ctx context.Context, rec store.Dispatch, saved store.TaskReview, p api.SelectionReviewSubmitParams) bool {
	if s.dispatches == nil || s.dispatches.isStopping() {
		return false
	}
	if strings.TrimSpace(p.CorrectsReviewID) != "" {
		return false
	}
	if !isAttributableReworkReview(saved) {
		return false
	}
	if rec.Status == store.DispatchStatusCancelled || api.TaskStatusActive(rec.Status) {
		return false
	}
	frozen, err := s.dispatches.readSelection(ctx, rec.RunID)
	if err != nil || frozen.SelectionMode == api.SelectionModeLegacy || frozen.Selected == nil {
		return false
	}
	if _, _, exists, findErr := s.dispatches.findExistingChildRun(ctx, rec.RunID); findErr == nil && exists {
		return false
	}
	// 若此前已存在非系统评价（如主 Agent 首评或用户纠正），本次属于修订旧评价，不自动启动任务。
	history, err := s.d.db.TaskReviews().ListByRun(ctx, saved.RunID)
	if err != nil {
		return false
	}
	for _, prev := range history {
		if prev.Revision < saved.Revision && prev.ReviewerKind != api.ReviewerKindSystem {
			return false
		}
	}
	return true
}

// isAttributableReworkReview 判定一条主 Agent 评价是否属于明确可归责的返工/换路/退回评价。
func isAttributableReworkReview(rv store.TaskReview) bool {
	if rv.Voided || rv.IsUserCorrection || rv.ReviewerKind != api.ReviewerKindMainAgent {
		return false
	}
	delivery := strings.ToLower(strings.TrimSpace(rv.DeliveryStatus))
	resp := strings.ToLower(strings.TrimSpace(rv.Responsibility))
	rem := strings.ToLower(strings.TrimSpace(rv.Remediation))

	if resp == api.AttributionCancelled {
		return false
	}
	if rem == api.RetryActionAbort || rem == api.RetryActionManualTakeover {
		return false
	}
	if resp == api.AttributionSpec || rem == api.RetryActionReturnSpec {
		return true
	}

	// 交付已标记完成时，若主 Agent 已自行补救或评为 A 级，不得误触发后台返工。
	if delivery == api.DeliveryOutcomeDone {
		if rv.Grade == api.ReviewGradeA {
			return false
		}
		if rv.RemediationRounds > 0 || rv.RemediationFilesChanged > 0 || rv.RemediationElapsedSec > 0 {
			return false
		}
		switch rem {
		case api.RetryActionReworkSameTier, api.RetryActionSwitchChannel, api.RetryActionEscalateTier:
			return reviewHasFailureSignal(rv) && isAttributableResponsibility(resp)
		default:
			return false
		}
	}

	// 交付未完成（partial / failed / blocked）或显式指定补救动作：仅在归责明确时触发。
	switch rem {
	case api.RetryActionReworkSameTier, api.RetryActionSwitchChannel, api.RetryActionEscalateTier:
		return isAttributableResponsibility(resp)
	}
	if delivery == api.DeliveryOutcomePartial || delivery == api.DeliveryOutcomeFailed || delivery == api.DeliveryOutcomeBlocked {
		return isAttributableResponsibility(resp)
	}
	return false
}

func isAttributableResponsibility(resp string) bool {
	switch resp {
	case api.AttributionModel, api.AttributionRateLimit, api.AttributionUpstream,
		api.AttributionTooling, api.AttributionTimeout, api.AttributionSpec:
		return true
	default:
		return false
	}
}

func reviewHasFailureSignal(rv store.TaskReview) bool {
	for _, c := range rv.Criteria {
		if c.Passed != nil && !*c.Passed {
			return true
		}
	}
	if rv.Evidence != nil {
		if rv.Evidence.BuildPassed != nil && !*rv.Evidence.BuildPassed {
			return true
		}
		if rv.Evidence.TestsPassed != nil && !*rv.Evidence.TestsPassed {
			return true
		}
	}
	return false
}

// triggerReviewTakeover 在评价提交成功后登记 pending 并执行统一接管入口；
// 纳入 takeoverWG 防止关闭竞态，出错时仅记日志并写入停止原因，不影响已提交评价的返回。
func (s *selectionService) triggerReviewTakeover(ctx context.Context, rec store.Dispatch, saved store.TaskReview) {
	if _, err := s.dispatches.updateDispatchTakeoverState(context.WithoutCancel(ctx), rec.RunID, taskTakeoverState{
		Status:      takeoverStatusPending,
		Trigger:     retryTriggerAutoReview,
		ReviewID:    saved.ReviewID,
		RequestedAt: time.Now().UnixMilli(),
	}); err != nil {
		s.dispatches.logger.Warn("记录评价返工待接管状态失败", "run", rec.RunID, "review", saved.ReviewID, "err", err)
		return
	}
	s.dispatches.mu.Lock()
	if s.dispatches.stopped {
		s.dispatches.mu.Unlock()
		return
	}
	if s.dispatches.takeoverInFlight == nil {
		s.dispatches.takeoverInFlight = make(map[string]struct{})
	}
	if _, busy := s.dispatches.takeoverInFlight[rec.RunID]; busy {
		s.dispatches.mu.Unlock()
		return
	}
	s.dispatches.takeoverInFlight[rec.RunID] = struct{}{}
	s.dispatches.takeoverWG.Add(1)
	s.dispatches.mu.Unlock()
	defer s.dispatches.takeoverWG.Done()
	defer func() {
		s.dispatches.mu.Lock()
		delete(s.dispatches.takeoverInFlight, rec.RunID)
		s.dispatches.mu.Unlock()
	}()

	runCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), autoTakeoverTimeout)
	defer cancel()
	if _, err := s.dispatches.executeAutoTakeover(runCtx, taskRetryRequest{
		WorkspacePath: rec.WorkspacePath,
		ParentRunID:   rec.RunID,
		Summary:       saved.Summary,
		trigger:       retryTriggerAutoReview,
		reviewID:      saved.ReviewID,
	}); err != nil {
		s.dispatches.logger.Warn("评价触发自动返工失败", "run", rec.RunID, "review", saved.ReviewID, "err", err)
	}
}

// mapReviewStoreError 把评价仓库错误映射为明确的 RPC 错误。
func mapReviewStoreError(err error) error {
	switch {
	case errors.Is(err, store.ErrNotFound):
		return rpc.RequestNotFound(err.Error())
	case errors.Is(err, store.ErrConflict):
		return rpc.Conflict(err.Error())
	case errors.Is(err, store.ErrInvalidConfig):
		return rpc.InvalidConfig(err.Error())
	}
	return mapStoreError(err)
}

// reselect 针对一条终态运行按原因返工、换渠道、升档或重选。
// 手动指定档位仅允许已绑定该工作区的桌面连接提交，其余入口一律拒绝。
func (s *selectionService) reselect(ctx context.Context, c *rpc.Conn, p api.TaskReselectParams) (api.TaskReselectResult, error) {
	if err := requireUserWrite(c, "重选"); err != nil {
		return api.TaskReselectResult{}, err
	}
	req := taskRetryRequest{
		WorkspacePath: p.WorkspacePath, ParentRunID: p.ParentRunID, Action: p.Action,
		Reason: p.Reason, Responsibility: p.Responsibility, Summary: p.Summary,
		Unfinished: p.Unfinished, ModifiedFiles: p.ModifiedFiles, ExtraPrompt: p.ExtraPrompt,
		RequestID: p.RequestID, Origin: store.DispatchOriginRPC, TimeoutSec: p.TimeoutSec,
		trigger: retryTriggerManual,
	}
	if p.ManualCandidate != nil {
		choice, err := s.desktopChoiceFor(ctx, c, p.WorkspacePath, *p.ManualCandidate, p.ManualReason)
		if err != nil {
			return api.TaskReselectResult{}, err
		}
		req.manual = choice
	}
	res, err := s.dispatches.retryTask(ctx, req)
	if err != nil {
		return api.TaskReselectResult{}, err
	}
	out := api.TaskReselectResult{
		ParentRunID: res.ParentRunID, TaskUID: res.TaskUID, Action: res.Action, Reason: res.Reason,
		Retried: res.Retried, Reused: res.Reused, Stopped: res.Stopped, StopReason: res.StopReason,
		Attempt: res.Attempt, CountsTowardSample: res.CountsTowardSample,
		EscalationLevel: res.EscalationLevel, ExcludedKeys: res.ExcludedKeys,
		ExcludedPools: res.ExcludedPools, Record: res.Record, Decision: res.Decision,
		Counts: api.TaskReselectCounts{
			TotalAttempts: res.Counts.TotalAttempts, ReworkSameTier: res.Counts.ReworkSameTier,
			ChannelSwitches: res.Counts.ChannelSwitches, Escalations: res.Counts.Escalations,
		},
	}
	return out, nil
}

// submitManual 是用户单次手动指定档位的提交入口；仅桌面连接且已绑定该工作区时可用。
func (s *selectionService) submitManual(ctx context.Context, c *rpc.Conn, p api.TaskSubmitManualParams) (api.TaskRecord, error) {
	if c == nil || c.ClientInfo().Client != api.ClientDesktop {
		return api.TaskRecord{}, rpc.InvalidParams("手动选型仅允许已绑定的桌面窗口")
	}
	reason := strings.TrimSpace(p.Reason)
	if reason == "" {
		return api.TaskRecord{}, rpc.InvalidParams("手动选型须提供确认原因")
	}
	if strings.TrimSpace(p.RequestID) == "" {
		return api.TaskRecord{}, rpc.InvalidParams("手动选型须提供请求键")
	}
	if p.Candidate.Executor == "" || p.Candidate.TierName == "" {
		return api.TaskRecord{}, rpc.InvalidParams("手动选型须提供目录档位")
	}
	rec, err := s.dispatches.submitDesktopTask(ctx, s.windows, c, p.TaskSubmitParams, p.Candidate, reason)
	if err != nil {
		return api.TaskRecord{}, err
	}
	if rec.RunID != "" {
		s.publishDecisionChanged(rec.RunID, rec.TaskUID, p.WorkspacePath, api.RetryActionNone, rec.Decision)
	}
	return rec, nil
}

// desktopChoiceFor 校验桌面连接是否占用请求工作区，并构造服务端留痕的手动选择。
func (s *selectionService) desktopChoiceFor(ctx context.Context, c *rpc.Conn, workspacePath string, key api.ModelCandidateKey, reason string) (*desktopChoice, error) {
	if c == nil || c.ClientInfo().Client != api.ClientDesktop {
		return nil, rpc.InvalidParams("手动选型仅允许已绑定的桌面窗口")
	}
	if strings.TrimSpace(reason) == "" {
		return nil, rpc.InvalidParams("手动选型须提供确认原因")
	}
	ws, err := normalizeWorkspace(workspacePath)
	if err != nil {
		return nil, err
	}
	if s.windows == nil {
		return nil, rpc.InvalidParams("当前窗口未绑定任务工作区")
	}
	s.windows.mu.Lock()
	claim, ok := s.windows.byConn[c]
	ownsWorkspace := ok && s.windows.byWorkspace[claim.normKey] == c
	s.windows.mu.Unlock()
	if !ownsWorkspace || checkWorkspaceScope(ws, claim.workspacePath) != nil {
		return nil, rpc.InvalidParams("当前窗口未绑定任务工作区")
	}
	return &desktopChoice{Candidate: key, Reason: reason, WindowID: claim.windowID}, nil
}

// publishDecisionChanged 在手动例外或重选产生新运行后发布决策变更事件，
// 同时发布档案变更事件，供档案视图刷新历次运行。
func (s *selectionService) publishDecisionChanged(runID, taskUID, workspacePath, action string, snap *api.SelectionDecisionSnapshot) {
	if s.dispatches != nil {
		s.dispatches.publishDecisionChanged(runID, taskUID, workspacePath, action, snap)
		return
	}
	event := api.SelectionDecisionChangedEvent{
		RunID: runID, TaskUID: taskUID, WorkspacePath: workspacePath, Action: action,
	}
	if snap != nil {
		event.SelectionMode = snap.SelectionMode
		event.PolicyVersion = snap.PolicyVersion
		event.Reason = snap.Reason
		event.ManualOverride = snap.ManualOverride
		event.DecidedAt = snap.DecidedAt
	}
	s.d.bus.Publish(api.TopicSelectionDecisionChanged, event)
	s.d.bus.Publish(api.TopicSelectionArchiveChanged, api.SelectionArchiveChangedEvent{
		TaskUID: taskUID, RunID: runID, WorkspacePath: workspacePath,
		Kind: action, RecordedAt: time.Now().UnixMilli(),
	})
}

// replay 是只读选型回放与模拟入口，支持两种口径：
// - historical：逐运行读取受理时冻结的策略、候选、任务事实、修正证据与时间，禁止引入新账号、当前状态、事后评价或后续纠正；
// - current_policy（默认，兼容旧请求）：在统一截止时点与同一任务集上，对比基线、新策略与关闭历史学习。
// 全程只读，不发起模型请求，不写入执行、重试、策略或评价记录。
func (s *selectionService) replay(ctx context.Context, p api.SelectionReplayRPCParams) (api.SelectionReplayRPCResult, error) {
	mode := strings.ToLower(strings.TrimSpace(p.Mode))
	if mode == "" {
		mode = api.ReplayModeCurrentPolicy
	}
	switch mode {
	case api.ReplayModeHistorical, api.ReplayModeCurrentPolicy:
	default:
		return api.SelectionReplayRPCResult{}, rpc.InvalidParams(fmt.Sprintf("mode 只接受 %s 或 %s，实际为 %q", api.ReplayModeHistorical, api.ReplayModeCurrentPolicy, p.Mode))
	}
	limit, err := validatePage(p.Offset, p.Limit, api.SelectionDefaultRankLimit, api.SelectionMaxReplayLimit)
	if err != nil {
		return api.SelectionReplayRPCResult{}, err
	}
	if err := validateQueryText("category", p.Category); err != nil {
		return api.SelectionReplayRPCResult{}, err
	}
	if len(p.RunIDs) > api.SelectionMaxReplayLimit {
		return api.SelectionReplayRPCResult{}, rpc.InvalidParams(fmt.Sprintf("runIds 数量超过 %d 上限", api.SelectionMaxReplayLimit))
	}
	if len(p.TaskUIDs) > api.SelectionMaxReplayLimit {
		return api.SelectionReplayRPCResult{}, rpc.InvalidParams(fmt.Sprintf("taskUids 数量超过 %d 上限", api.SelectionMaxReplayLimit))
	}
	ws := strings.TrimSpace(p.WorkspacePath)
	if ws != "" {
		norm, err := store.NormalizePath(ws)
		if err != nil {
			return api.SelectionReplayRPCResult{}, rpc.InvalidParams(err.Error())
		}
		ws = norm
	}
	category := strings.TrimSpace(p.Category)
	asOf, err := resolveAsOf(p.AsOfMs)
	if err != nil {
		return api.SelectionReplayRPCResult{}, err
	}

	if mode == api.ReplayModeHistorical {
		if p.Policy != nil || p.PolicyVersion != nil || p.ComparePolicy != nil || p.ComparePolicyVersion != nil {
			return api.SelectionReplayRPCResult{}, rpc.InvalidParams("historical 模式逐运行还原冻结策略，不接受覆盖或对比策略参数")
		}
		return s.replayHistorical(ctx, p, ws, category, p.Offset, limit, asOf)
	}
	return s.replayCurrentPolicy(ctx, p, ws, category, p.Offset, limit, asOf)
}

func (s *selectionService) replayHistorical(ctx context.Context, p api.SelectionReplayRPCParams, ws, category string, offset, limit int, asOf int64) (api.SelectionReplayRPCResult, error) {
	runIDs, total, err := s.replayRunIDs(ctx, p.SelectionReplayParams, ws, category, offset, limit, asOf)
	if err != nil {
		return api.SelectionReplayRPCResult{}, err
	}
	result := api.SelectionReplayRPCResult{
		SelectionReplayResult: api.SelectionReplayResult{
			AsOfMs: p.AsOfMs, Total: total, ReadOnly: true,
		},
		Items:  make([]api.SelectionReplayRPCItem, 0, len(runIDs)),
		Mode:   api.ReplayModeHistorical,
		Offset: offset,
		Limit:  limit,
	}
	if asOf > 0 {
		result.EffectiveAsOfMs = asOf
	}
	acc := &replayTally{}
	versionSet := map[int]struct{}{}
	for _, runID := range runIDs {
		item, err := s.replayHistoricalItem(ctx, runID, acc, versionSet)
		if err != nil {
			return api.SelectionReplayRPCResult{}, err
		}
		result.Items = append(result.Items, item)
	}
	versions := make([]int, 0, len(versionSet))
	for v := range versionSet {
		versions = append(versions, v)
	}
	slices.Sort(versions)
	result.PolicyVersions = versions
	if len(versions) == 1 {
		result.BaselineVersion = versions[0]
		result.ProposedVersion = versions[0]
	} else if len(versions) > 1 {
		result.BaselineVersion = versions[0]
		result.ProposedVersion = versions[len(versions)-1]
	}
	applyReplayTally(&result, acc)
	return result, nil
}

func (s *selectionService) replayCurrentPolicy(ctx context.Context, p api.SelectionReplayRPCParams, ws, category string, offset, limit int, asOf int64) (api.SelectionReplayRPCResult, error) {
	policies := s.d.db.SelectionPolicies()
	baseline, baselineVersion, err := s.replayPolicy(ctx, policies, p.PolicyVersion, p.Policy)
	if err != nil {
		return api.SelectionReplayRPCResult{}, err
	}
	proposed, proposedVersion, err := s.replayPolicy(ctx, policies, p.ComparePolicyVersion, p.ComparePolicy)
	if err != nil {
		return api.SelectionReplayRPCResult{}, err
	}
	// 未显式给出对比策略时以原策略为基线，只展示关闭学习后的差异。
	if proposedVersion == 0 && p.ComparePolicy == nil && p.ComparePolicyVersion == nil && baselineVersion != 0 {
		proposed, proposedVersion = baseline, baselineVersion
	}
	// 候选集合按同一已提交版本读取，确保基线、新策略与关闭学习在同一候选集上公平对比。
	profileVersion := max(baselineVersion, proposedVersion)
	if profileVersion == 0 {
		latest, latestErr := policies.GetPolicy(ctx, 0)
		if latestErr != nil && !errors.Is(latestErr, store.ErrNotFound) {
			return api.SelectionReplayRPCResult{}, mapStoreError(latestErr)
		}
		if latestErr == nil {
			profileVersion = latest.Version
		}
	}
	profiles, err := policies.ListCostProfiles(ctx, profileVersion)
	if err != nil {
		return api.SelectionReplayRPCResult{}, mapStoreError(err)
	}
	candidates, _, err := s.dispatches.selectionCatalog(ctx, profiles, proposed)
	if err != nil {
		return api.SelectionReplayRPCResult{}, err
	}
	// 与实时选型和榜单共用同一取样与衰减时点口径。
	samples, records, evalAsOf, err := s.dispatches.loadSelectionFeedbackAt(ctx, store.SelectionSampleQuery{AsOfMs: asOf})
	if err != nil {
		return api.SelectionReplayRPCResult{}, err
	}
	reviewAtAsOf := make(map[string]store.SelectionSample, len(samples))
	for _, sample := range samples {
		reviewAtAsOf[sample.RunID] = sample
	}
	runIDs, total, err := s.replayRunIDs(ctx, p.SelectionReplayParams, ws, category, offset, limit, asOf)
	if err != nil {
		return api.SelectionReplayRPCResult{}, err
	}
	versions := make([]int, 0, 2)
	if baselineVersion > 0 {
		versions = append(versions, baselineVersion)
	}
	if proposedVersion > 0 && proposedVersion != baselineVersion {
		versions = append(versions, proposedVersion)
	}
	slices.Sort(versions)
	result := api.SelectionReplayRPCResult{
		SelectionReplayResult: api.SelectionReplayResult{
			BaselineVersion: baselineVersion, ProposedVersion: proposedVersion,
			AsOfMs: p.AsOfMs, Total: total, ReadOnly: true,
		},
		Items:           make([]api.SelectionReplayRPCItem, 0, len(runIDs)),
		Mode:            api.ReplayModeCurrentPolicy,
		EffectiveAsOfMs: evalAsOf,
		PolicyVersions:  versions,
		Offset:          offset,
		Limit:           limit,
	}
	acc := &replayTally{}
	for _, runID := range runIDs {
		item, err := s.replayItem(ctx, runID, p.DisableFeedback, baseline, proposed, candidates, records, evalAsOf, evalAsOf, reviewAtAsOf, acc)
		if err != nil {
			return api.SelectionReplayRPCResult{}, err
		}
		result.Items = append(result.Items, item)
	}
	applyReplayTally(&result, acc)
	return result, nil
}

// replayTally 汇总回放/模拟过程中的覆盖率、可还原状态、无解与实际/理论成本差异。
type replayTally struct {
	changed             int
	noLearningChanged   int
	restorable          int
	partial             int
	unrestorable        int
	manualOverride      int
	baselineNoCandidate int
	proposedNoCandidate int
	evidenceCovered     int
	missingEvidence     int
	coverage            float64
	baselineCoverage    float64
	theoreticalCost     float64
	baselineCost        float64
	actualCostTotal     float64
	actualCostCount     int
	pairedProposedDelta float64
	pairedProposedCount int
	pairedBaselineDelta float64
	pairedBaselineCount int
}

func applyReplayTally(result *api.SelectionReplayRPCResult, acc *replayTally) {
	result.ChangedCount = acc.changed
	result.NoLearningChangedCount = acc.noLearningChanged
	result.RestorableCount = acc.restorable
	result.PartialCount = acc.partial
	result.UnrestorableCount = acc.unrestorable
	result.ManualOverrideCount = acc.manualOverride
	result.BaselineNoCandidateCount = acc.baselineNoCandidate
	result.ProposedNoCandidateCount = acc.proposedNoCandidate
	result.EvidenceCoveredCount = acc.evidenceCovered
	result.MissingEvidenceCount = acc.missingEvidence
	if n := len(result.Items); n > 0 {
		result.CoverageRate = acc.coverage / float64(n)
		result.BaselineCoverageRate = acc.baselineCoverage / float64(n)
		result.EvidenceCoverageRate = float64(acc.evidenceCovered) / float64(n)
	}
	result.TheoreticalCost = acc.theoreticalCost
	result.BaselineTheoreticalCost = acc.baselineCost
	result.ActualCostTotal = acc.actualCostTotal
	result.ActualCostKnownCount = acc.actualCostCount
	if acc.pairedProposedCount > 0 {
		d := acc.pairedProposedDelta
		result.TheoreticalVsActualCostDelta = &d
	}
	if acc.pairedBaselineCount > 0 {
		d := acc.pairedBaselineDelta
		result.BaselineVsActualCostDelta = &d
	}
}

const (
	replayNoteNoLearningDiff = "no_learning_diff"
	replayNoteUnrestorable   = "unrestorable"
	replayNoteManualOverride = "manual_override"
	replayNoteReworkSameTier = "rework_same_tier"
)

// replayPolicy 解析模拟使用的策略：优先取请求内联策略，其次取指定版本，缺省取最新已提交版本。
func (s *selectionService) replayPolicy(ctx context.Context, policies *store.SelectionPolicyRepo, version *int, inline *api.SelectionPolicyConfig) (api.SelectionPolicyConfig, int, error) {
	if inline != nil {
		cfg := selection.NormalizePolicy(*inline)
		if err := selection.ValidatePolicy(cfg); err != nil {
			return api.SelectionPolicyConfig{}, 0, rpc.InvalidConfig(err.Error())
		}
		return cfg, cfg.Version, nil
	}
	want := 0
	if version != nil {
		if *version < 0 {
			return api.SelectionPolicyConfig{}, 0, rpc.InvalidParams("policyVersion 不能为负")
		}
		want = *version
	}
	row, err := policies.GetPolicy(ctx, want)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return api.SelectionPolicyConfig{}, 0, rpc.InvalidParams(fmt.Sprintf("选型策略版本 %d 不存在", want))
		}
		return api.SelectionPolicyConfig{}, 0, mapStoreError(err)
	}
	cfg, err := decodePolicy(row)
	if err != nil {
		return api.SelectionPolicyConfig{}, 0, err
	}
	return cfg, row.Version, nil
}

// replayRunCategory 返回运行所属类别：优先取冻结决策快照中的 taskFactsSnapshot.category，缺失时回退取档案任务类别。
func (s *selectionService) replayRunCategory(ctx context.Context, runID, fallbackCategory string) string {
	bundle, err := s.dispatches.readSelectionSnapshot(ctx, runID)
	if err == nil && bundle.HasSnapshot && bundle.Frozen.TaskFactsSnapshot != nil {
		if cat := strings.TrimSpace(bundle.Frozen.TaskFactsSnapshot.Category); cat != "" {
			return cat
		}
	}
	if strings.TrimSpace(fallbackCategory) != "" {
		return strings.TrimSpace(fallbackCategory)
	}
	if tasks, taskErr := s.d.db.Archive().ListTasksByRun(ctx, runID); taskErr == nil && len(tasks) > 0 {
		return strings.TrimSpace(tasks[0].Category)
	}
	return ""
}

// replayRunIDs 按工作区、类别、截止时点与显式 runIds/taskUids 解析过滤后的全集有序运行与当前分页切片。
func (s *selectionService) replayRunIDs(ctx context.Context, p api.SelectionReplayParams, ws, category string, offset, limit int, asOf int64) ([]string, int, error) {
	seen := map[string]bool{}
	var all []string
	matchesMeta := func(runID, runWS, fallbackCat string, startedAt int64) bool {
		if asOf > 0 && startedAt > asOf {
			return false
		}
		if ws != "" && !strings.EqualFold(strings.TrimSpace(runWS), ws) {
			return false
		}
		if category != "" && !strings.EqualFold(s.replayRunCategory(ctx, runID, fallbackCat), category) {
			return false
		}
		return true
	}
	add := func(runID string) {
		runID = strings.TrimSpace(runID)
		if runID == "" || seen[runID] {
			return
		}
		seen[runID] = true
		all = append(all, runID)
	}

	switch {
	case len(p.RunIDs) > 0:
		for _, raw := range p.RunIDs {
			runID := strings.TrimSpace(raw)
			if runID == "" || seen[runID] {
				continue
			}
			if ws != "" || category != "" || asOf > 0 {
				var runWS, fallbackCat string
				var startedAt int64
				found := false
				if rec, err := s.dispatches.d.dispatches.Get(ctx, runID); err == nil {
					found, runWS, startedAt = true, rec.WorkspacePath, rec.StartedAt
				} else if !errors.Is(err, store.ErrNotFound) {
					return nil, 0, mapDispatchGetError(err, runID)
				}
				if tasks, err := s.d.db.Archive().ListTasksByRun(ctx, runID); err == nil && len(tasks) > 0 {
					if !found {
						found = true
						runWS = tasks[0].WorkspacePath
					}
					fallbackCat = tasks[0].Category
				} else if err != nil {
					return nil, 0, mapStoreError(err)
				}
				if !found {
					if ws != "" || category != "" {
						continue
					}
				} else if !matchesMeta(runID, runWS, fallbackCat, startedAt) {
					continue
				}
			}
			add(runID)
		}
	case len(p.TaskUIDs) > 0:
		seenTasks := map[string]bool{}
		for _, rawTask := range p.TaskUIDs {
			taskUID := strings.TrimSpace(rawTask)
			if taskUID == "" || seenTasks[taskUID] {
				continue
			}
			seenTasks[taskUID] = true
			task, err := s.d.db.Archive().GetTask(ctx, taskUID)
			if errors.Is(err, store.ErrNotFound) {
				continue
			}
			if err != nil {
				return nil, 0, mapStoreError(err)
			}
			if ws != "" && !strings.EqualFold(task.WorkspacePath, ws) {
				continue
			}
			runs, err := s.d.db.Archive().ListRuns(ctx, taskUID)
			if err != nil {
				return nil, 0, mapStoreError(err)
			}
			for _, run := range runs {
				if !matchesMeta(run.RunID, task.WorkspacePath, task.Category, run.StartedAt) {
					continue
				}
				add(run.RunID)
			}
		}
	default:
		rows, err := s.dispatches.selectionDB.QueryContext(ctx,
			`SELECT ar.run_id, COALESCE(t.workspace_path, ''), COALESCE(t.category, ''), ar.started_at
			 FROM archive_runs ar
			 LEFT JOIN archive_tasks t ON t.task_id = ar.task_id
			 WHERE (? = '' OR t.workspace_path = ?)
			   AND (? = 0 OR ar.started_at <= ?)
			 ORDER BY ar.started_at DESC, ar.run_id DESC`,
			ws, ws, asOf, asOf)
		if err != nil {
			return nil, 0, mapStoreError(err)
		}
		type runRow struct {
			id, ws, cat string
			startedAt   int64
		}
		var list []runRow
		for rows.Next() {
			var r runRow
			if err := rows.Scan(&r.id, &r.ws, &r.cat, &r.startedAt); err != nil {
				rows.Close()
				return nil, 0, mapStoreError(err)
			}
			list = append(list, r)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, 0, mapStoreError(err)
		}
		rows.Close()
		for _, r := range list {
			if category != "" && !strings.EqualFold(s.replayRunCategory(ctx, r.id, r.cat), category) {
				continue
			}
			add(r.id)
		}
	}

	total := len(all)
	if offset >= total {
		return []string{}, total, nil
	}
	end := min(offset+limit, total)
	return all[offset:end], total, nil
}

// replayHistoricalItem 逐运行读取受理时冻结的策略、候选、任务事实、修正证据与时间重算当时推荐。
// 不访问实时目录、新账号、当前状态、本次事后评价或后续纠正。
func (s *selectionService) replayHistoricalItem(ctx context.Context, runID string, acc *replayTally, versionSet map[int]struct{}) (api.SelectionReplayRPCItem, error) {
	bundle, err := s.dispatches.readSelectionSnapshot(ctx, runID)
	if err != nil {
		return api.SelectionReplayRPCItem{}, err
	}
	item := api.SelectionReplayRPCItem{
		SelectionReplayItem: api.SelectionReplayItem{
			RunID:           runID,
			TaskUID:         bundle.Frozen.TaskUID,
			ActualCandidate: bundle.Frozen.Selected,
		},
		ActualSelectionMode:  bundle.Frozen.SelectionMode,
		ActualManualOverride: bundle.Frozen.ManualOverride || bundle.Frozen.SelectionMode == api.SelectionModeManual,
		ActualCost:           bundle.Frozen.SelectedCost,
		ActualDecidedAt:      bundle.DecidedAt,
		ActualAsOfMs:         bundle.AsOfMs,
	}
	if !bundle.HasSnapshot && bundle.LegacyCand != nil {
		item.ActualCandidate = bundle.LegacyCand
	}
	if bundle.HasPolicy && bundle.Policy.Version > 0 {
		item.ActualPolicyVersion = bundle.Policy.Version
		versionSet[bundle.Policy.Version] = struct{}{}
	} else if v, convErr := strconv.Atoi(bundle.PolicyVersion); convErr == nil && v > 0 {
		item.ActualPolicyVersion = v
	}

	var retryMeta taskRetryMeta
	if rec, getErr := s.dispatches.d.dispatches.Get(ctx, runID); getErr == nil {
		item.ListID, item.SliceID = rec.ListID, rec.SliceID
		item.TaskID = rec.SliceID
		retryMeta = parseRetryMeta(rec.Metadata)
	} else if !errors.Is(getErr, store.ErrNotFound) {
		return api.SelectionReplayRPCItem{}, mapDispatchGetError(getErr, runID)
	}
	if item.TaskUID == "" {
		if tasks, taskErr := s.d.db.Archive().ListTasksByRun(ctx, runID); taskErr == nil && len(tasks) > 0 {
			item.TaskUID = tasks[0].TaskID
			if item.Category == "" {
				item.Category = tasks[0].Category
			}
		} else if taskErr != nil {
			return api.SelectionReplayRPCItem{}, mapStoreError(taskErr)
		}
	}
	if bundle.HasSnapshot && bundle.Frozen.TaskFactsSnapshot != nil {
		item.Category = bundle.Frozen.TaskFactsSnapshot.Category
	}

	// 严格核验历史还原所需的冻结项：缺任一核心输入即报告不可还原，不冒充精确复现。
	hasCore := bundle.HasSnapshot && bundle.HasPolicy && bundle.HasInputs && bundle.Frozen.TaskFactsSnapshot != nil
	if !hasCore {
		item.Restorable = false
		item.RestoreStatus = api.ReplayRestoreUnrestorable
		item.MissingItems = slices.Clone(bundle.MissingItems)
		item.EvidenceMissingItems = slices.Clone(bundle.MissingItems)
		item.RestoreReason = "缺少受理时冻结的快照项（" + strings.Join(bundle.MissingItems, "、") + "），无法精确复现"
		item.Notes = replayNoteUnrestorable
		acc.unrestorable++
		acc.missingEvidence++
		if item.ActualManualOverride {
			acc.manualOverride++
		}
		if item.ActualCost != nil && item.ActualCost.Known && item.ActualCost.Amount != nil {
			acc.actualCostTotal += *item.ActualCost.Amount
			acc.actualCostCount++
		}
		return item, nil
	}

	// 只使用冻结策略、冻结候选、冻结任务事实、冻结修正证据与冻结时间，禁止调用实时目录或查询事后评价。
	evalReq := selection.EvaluateRequest{
		Policy:               bundle.Policy,
		Facts:                *bundle.Frozen.TaskFactsSnapshot,
		Candidates:           bundle.Inputs,
		Corrections:          bundle.Corrections,
		EscalationLevel:      retryMeta.EscalationLevel,
		ExcludeCandidateKeys: retryMeta.ExcludedKeys,
		ExcludePools:         retryMeta.ExcludedPools,
		DecidedAt:            bundle.DecidedAt,
		AsOfMs:               bundle.AsOfMs,
		Replayed:             true,
	}
	autoRes, err := selection.Evaluate(evalReq)
	if err != nil {
		item.Restorable = false
		item.RestoreStatus = api.ReplayRestoreUnrestorable
		item.MissingItems = append(slices.Clone(bundle.MissingItems), "policy_eval_error")
		item.EvidenceMissingItems = slices.Clone(item.MissingItems)
		item.RestoreReason = "冻结快照无法求值：" + err.Error()
		item.Notes = replayNoteUnrestorable
		acc.unrestorable++
		acc.missingEvidence++
		return item, nil
	}
	noLearnReq := evalReq
	noLearnReq.DisableFeedback = true
	noLearnRes, err := selection.Evaluate(noLearnReq)
	if err != nil {
		return api.SelectionReplayRPCItem{}, rpc.InvalidConfig(err.Error())
	}

	autoSnap := autoRes.Snapshot
	noLearnSnap := noLearnRes.Snapshot
	actualSnap := bundle.Frozen.SelectionDecisionSnapshot
	item.AutoRecommended = &autoSnap
	item.NoLearning = &noLearnSnap

	if item.ActualManualOverride {
		// 手动指定运行明确区分当时自动推荐与用户实际手动选择。
		item.Baseline = &autoSnap
		item.Proposed = &actualSnap
		item.Changed = !sameSelectionTarget(autoSnap.Selected, actualSnap.Selected)
		item.Notes = replayNoteManualOverride
		acc.manualOverride++
	} else {
		item.Baseline = &actualSnap
		item.Proposed = &autoSnap
		item.Changed = !sameSelectionTarget(actualSnap.Selected, autoSnap.Selected)
		if item.Changed && retryMeta.Action == api.RetryActionReworkSameTier {
			item.Notes = replayNoteReworkSameTier
			item.RestoreReason = "该运行为原档返工，实际保留父运行档位而非自动排序首位"
		}
	}

	if len(bundle.MissingItems) == 0 {
		item.Restorable = true
		item.RestoreStatus = api.ReplayRestoreExact
		acc.restorable++
	} else {
		item.Restorable = true
		item.RestoreStatus = api.ReplayRestorePartial
		item.MissingItems = slices.Clone(bundle.MissingItems)
		item.EvidenceMissingItems = slices.Clone(bundle.MissingItems)
		if item.RestoreReason == "" {
			item.RestoreReason = "已按冻结核心输入重算，但缺少非核心快照项：" + strings.Join(bundle.MissingItems, "、")
		}
		acc.partial++
		acc.missingEvidence++
	}
	item.EvidenceCovered = bundle.HasCorrections
	if item.EvidenceCovered {
		acc.evidenceCovered++
	}
	if !sameSelectionTarget(autoSnap.Selected, noLearnSnap.Selected) {
		acc.noLearningChanged++
		if item.Notes == "" {
			item.Notes = replayNoteNoLearningDiff
		}
	}
	recordReplayDeltas(&item, item.Baseline, item.Proposed, item.ActualCost, acc)
	return item, nil
}

// replayItem 在当前策略模拟模式下复算单条运行：基线、新策略与关闭学习共用同一任务集与统一截止时点。
func (s *selectionService) replayItem(
	ctx context.Context,
	runID string,
	disableProposedFeedback bool,
	baseline, proposed api.SelectionPolicyConfig,
	candidates []selection.CandidateInput,
	records []selection.FeedbackRecord,
	asOf, now int64,
	reviewAtAsOf map[string]store.SelectionSample,
	acc *replayTally,
) (api.SelectionReplayRPCItem, error) {
	bundle, err := s.dispatches.readSelectionSnapshot(ctx, runID)
	if err != nil {
		return api.SelectionReplayRPCItem{}, err
	}
	item := api.SelectionReplayRPCItem{
		SelectionReplayItem: api.SelectionReplayItem{
			RunID:           runID,
			TaskUID:         bundle.Frozen.TaskUID,
			ActualCandidate: bundle.Frozen.Selected,
		},
		ActualSelectionMode:  bundle.Frozen.SelectionMode,
		ActualManualOverride: bundle.Frozen.ManualOverride || bundle.Frozen.SelectionMode == api.SelectionModeManual,
		ActualCost:           bundle.Frozen.SelectedCost,
		ActualDecidedAt:      bundle.DecidedAt,
		ActualAsOfMs:         bundle.AsOfMs,
	}
	if !bundle.HasSnapshot && bundle.LegacyCand != nil {
		item.ActualCandidate = bundle.LegacyCand
	}
	if bundle.HasPolicy && bundle.Policy.Version > 0 {
		item.ActualPolicyVersion = bundle.Policy.Version
	} else if v, convErr := strconv.Atoi(bundle.PolicyVersion); convErr == nil && v > 0 {
		item.ActualPolicyVersion = v
	}
	if item.ActualManualOverride {
		acc.manualOverride++
	}

	facts := api.TaskFacts{}
	var missing []string
	if bundle.HasSnapshot && bundle.Frozen.TaskFactsSnapshot != nil {
		facts = *bundle.Frozen.TaskFactsSnapshot
	} else {
		missing = append(missing, "task_facts")
		if tasks, taskErr := s.d.db.Archive().ListTasksByRun(ctx, runID); taskErr == nil && len(tasks) > 0 {
			if item.TaskUID == "" {
				item.TaskUID = tasks[0].TaskID
			}
			facts.Category = tasks[0].Category
			if strings.TrimSpace(tasks[0].Stack) != "" {
				facts.TechStack = strings.FieldsFunc(tasks[0].Stack, func(r rune) bool { return strings.ContainsRune(",、;", r) })
			}
		} else if taskErr != nil {
			return api.SelectionReplayRPCItem{}, mapStoreError(taskErr)
		}
	}
	item.Category = facts.Category

	if rec, getErr := s.dispatches.d.dispatches.Get(ctx, runID); getErr == nil {
		item.ListID, item.SliceID = rec.ListID, rec.SliceID
		item.TaskID = rec.SliceID
		if asOf == 0 || (rec.FinishedAt > 0 && rec.FinishedAt <= asOf) {
			item.ActualDelivery = rec.ResultStatus
		}
	} else if !errors.Is(getErr, store.ErrNotFound) {
		return api.SelectionReplayRPCItem{}, mapDispatchGetError(getErr, runID)
	}

	// 只读取截止时点有效的评价，禁止把未来评价或纠正带入历史时点模拟。
	if rv, ok := reviewAtAsOf[runID]; ok && !rv.Voided && (rv.ReviewStatus == api.ReviewStatusReviewed || rv.ReviewStatus == api.ReviewStatusCorrected || rv.ReviewStatus == "") {
		item.ActualDelivery = rv.DeliveryStatus
		item.ActualGrade = rv.Grade
		item.EvidenceCovered = true
		acc.evidenceCovered++
	} else {
		item.EvidenceMissingItems = append(item.EvidenceMissingItems, "review_evidence")
	}

	if !bundle.HasSnapshot || bundle.Frozen.TaskFactsSnapshot == nil {
		if facts.Category == "" && len(facts.TechStack) == 0 {
			item.Restorable = false
			item.RestoreStatus = api.ReplayRestoreUnrestorable
			item.MissingItems = append(slices.Clone(missing), "decision_snapshot")
			item.EvidenceMissingItems = append(item.EvidenceMissingItems, item.MissingItems...)
			item.RestoreReason = "缺少任务特征与决策快照，无法纳入当前策略模拟"
			item.Notes = replayNoteUnrestorable
			acc.unrestorable++
			acc.missingEvidence++
			if item.ActualCost != nil && item.ActualCost.Known && item.ActualCost.Amount != nil {
				acc.actualCostTotal += *item.ActualCost.Amount
				acc.actualCostCount++
			}
			return item, nil
		}
		item.Restorable = true
		item.RestoreStatus = api.ReplayRestorePartial
		item.MissingItems = slices.Clone(missing)
		item.EvidenceMissingItems = append(item.EvidenceMissingItems, item.MissingItems...)
		item.RestoreReason = "缺少冻结任务事实快照，已仅按档案类别与技术栈参与模拟"
		acc.partial++
		acc.missingEvidence++
	} else {
		item.Restorable = true
		item.RestoreStatus = api.ReplayRestoreExact
		acc.restorable++
		if !item.EvidenceCovered {
			acc.missingEvidence++
		}
	}

	base, err := s.evaluateReplay(baseline, facts, candidates, records, asOf, now, false)
	if err != nil {
		return api.SelectionReplayRPCItem{}, err
	}
	next, err := s.evaluateReplay(proposed, facts, candidates, records, asOf, now, disableProposedFeedback)
	if err != nil {
		return api.SelectionReplayRPCItem{}, err
	}
	noLearning, err := s.evaluateReplay(proposed, facts, candidates, records, asOf, now, true)
	if err != nil {
		return api.SelectionReplayRPCItem{}, err
	}
	item.Baseline, item.Proposed, item.NoLearning = &base, &next, &noLearning
	item.Changed = !sameSelectionTarget(base.Selected, next.Selected)
	if !sameSelectionTarget(next.Selected, noLearning.Selected) {
		item.Notes = replayNoteNoLearningDiff
		acc.noLearningChanged++
	}
	recordReplayDeltas(&item, &base, &next, item.ActualCost, acc)
	return item, nil
}

func recordReplayDeltas(item *api.SelectionReplayRPCItem, base, next *api.SelectionDecisionSnapshot, actualCost *api.RelativeCost, acc *replayTally) {
	if item.Changed {
		acc.changed++
	}
	if base != nil {
		if base.Selected == nil {
			item.BaselineNoCandidate = true
			acc.baselineNoCandidate++
		} else {
			acc.baselineCoverage++
			if base.SelectedCost != nil && base.SelectedCost.Amount != nil {
				acc.baselineCost += *base.SelectedCost.Amount
			}
		}
	}
	if next != nil {
		if next.Selected == nil {
			item.ProposedNoCandidate = true
			acc.proposedNoCandidate++
		} else {
			acc.coverage++
			if next.SelectedCost != nil && next.SelectedCost.Amount != nil {
				acc.theoreticalCost += *next.SelectedCost.Amount
			}
		}
	}
	if base != nil && next != nil {
		if base.SelectedCost != nil && base.SelectedCost.Amount != nil && next.SelectedCost != nil && next.SelectedCost.Amount != nil {
			delta := *next.SelectedCost.Amount - *base.SelectedCost.Amount
			item.CostDelta = &delta
		}
		if base.SelectedFinalScore != nil && next.SelectedFinalScore != nil {
			delta := *next.SelectedFinalScore - *base.SelectedFinalScore
			item.ScoreDelta = &delta
		}
	}
	if actualCost != nil && actualCost.Known && actualCost.Amount != nil {
		acc.actualCostTotal += *actualCost.Amount
		acc.actualCostCount++
		if next != nil && next.SelectedCost != nil && next.SelectedCost.Amount != nil {
			d := *next.SelectedCost.Amount - *actualCost.Amount
			item.ActualVsProposedCostDelta = &d
			acc.pairedProposedDelta += d
			acc.pairedProposedCount++
		}
		if base != nil && base.SelectedCost != nil && base.SelectedCost.Amount != nil {
			d := *base.SelectedCost.Amount - *actualCost.Amount
			item.ActualVsBaselineCostDelta = &d
			acc.pairedBaselineDelta += d
			acc.pairedBaselineCount++
		}
	}
}

// evaluateReplay 以只读方式执行一次选型求值；disableFeedback 为 true 时关闭历史学习。
func (s *selectionService) evaluateReplay(policy api.SelectionPolicyConfig, facts api.TaskFacts, candidates []selection.CandidateInput, records []selection.FeedbackRecord, asOf, now int64, disableFeedback bool) (api.SelectionDecisionSnapshot, error) {
	result, err := selection.EvaluateWithFeedback(selection.EvaluateRequest{
		Policy: policy, Facts: facts, Candidates: candidates, DecidedAt: now, AsOfMs: asOf,
		Replayed: true, DisableFeedback: disableFeedback,
	}, records)
	if err != nil {
		return api.SelectionDecisionSnapshot{}, rpc.InvalidConfig(err.Error())
	}
	return result.Snapshot, nil
}

// sameSelectionTarget 比较两次决策选中的档位是否一致。
func sameSelectionTarget(a, b *api.ModelCandidateKey) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return selection.CandidateKeyString(*a) == selection.CandidateKeyString(*b)
}
