package daemon

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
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

type desktopChoice struct {
	Candidate api.ModelCandidateKey
	Reason    string
	WindowID  string `json:"-"`
}

// frozenSelection 与首次决策一同写入 chosen_json。后续请求只读这份快照，避免归档或评价修订改变回执。
type frozenSelection struct {
	api.SelectionDecisionSnapshot
	// 模板含环境变量，排队时只保存摘要用于启动前比对。
	TemplateHash string                  `json:"templateHash,omitempty"`
	TaskKind     string                  `json:"taskKind"`
	ParentRunID  string                  `json:"parentRunId,omitempty"`
	Attempt      int                     `json:"attempt"`
	Delegation   *api.DelegationSnapshot `json:"delegation,omitempty"`
}

type taskSelection struct {
	frozen frozenSelection
	policy api.SelectionPolicyConfig
	inputs []selection.CandidateInput
}

func (f frozenSelection) attach(out *api.DispatchRecord) {
	out.TaskUID, out.TaskKind, out.TaskID = f.TaskUID, f.TaskKind, out.SliceID
	out.ParentRunID, out.Attempt, out.SelectionMode = f.ParentRunID, f.Attempt, f.SelectionMode
	if f.Selected != nil {
		out.Decision = &f.SelectionDecisionSnapshot
	}
}

func (s *dispatchService) readSelection(ctx context.Context, runID string) (frozenSelection, error) {
	rows, err := s.d.db.Archive().ListDecisions(ctx, runID)
	if err != nil {
		return frozenSelection{}, mapStoreError(err)
	}
	for _, row := range rows {
		// 历史回填只保存了坐标，没有策略版本或完整的候选快照。
		if row.Revision != 0 || row.PolicyVersion == "" {
			continue
		}
		var f frozenSelection
		if err := json.Unmarshal([]byte(row.ChosenJSON), &f); err != nil || f.RunID != runID || f.Selected == nil {
			return frozenSelection{}, rpc.InternalError("任务选型快照损坏：" + runID)
		}
		return f, nil
	}
	return frozenSelection{SelectionDecisionSnapshot: api.SelectionDecisionSnapshot{SelectionMode: api.SelectionModeLegacy}}, nil
}

// frozenDecisionBundle 保存单次运行受理时冻结的完整决策快照，供历史复现逐项核验。
// 任何字段缺失或损坏均显式记录在 MissingItems，不中断整批回放，也不使用当前数据补齐。
type frozenDecisionBundle struct {
	Found          bool
	HasSnapshot    bool
	LegacyBackfill bool
	PolicyVersion  string
	Frozen         frozenSelection
	Policy         api.SelectionPolicyConfig
	HasPolicy      bool
	Inputs         []selection.CandidateInput
	HasInputs      bool
	Corrections    map[string]api.ScoreCorrectionDetail
	HasCorrections bool
	DecidedAt      int64
	AsOfMs         int64
	RowDecidedAt   int64
	RowRecordedAt  int64
	LegacyCand     *api.ModelCandidateKey
	MissingItems   []string
}

func (s *dispatchService) readSelectionSnapshot(ctx context.Context, runID string) (frozenDecisionBundle, error) {
	rows, err := s.d.db.Archive().ListDecisions(ctx, runID)
	if err != nil {
		return frozenDecisionBundle{}, mapStoreError(err)
	}
	bundle := frozenDecisionBundle{
		Frozen: frozenSelection{SelectionDecisionSnapshot: api.SelectionDecisionSnapshot{SelectionMode: api.SelectionModeLegacy}},
	}
	var backfillRow *store.ArchiveDecision
	for i := range rows {
		row := &rows[i]
		if row.Revision != 0 {
			continue
		}
		if strings.TrimSpace(row.PolicyVersion) == "" {
			if backfillRow == nil {
				backfillRow = row
			}
			continue
		}
		bundle.Found = true
		bundle.PolicyVersion = strings.TrimSpace(row.PolicyVersion)
		bundle.RowDecidedAt = row.DecidedAt
		bundle.RowRecordedAt = row.RecordedAt

		var f frozenSelection
		if err := json.Unmarshal([]byte(row.ChosenJSON), &f); err != nil || f.RunID != runID || f.Selected == nil {
			bundle.MissingItems = append(bundle.MissingItems, "decision_snapshot")
		} else {
			bundle.HasSnapshot = true
			bundle.Frozen = f
			if f.TaskFactsSnapshot == nil {
				bundle.MissingItems = append(bundle.MissingItems, "task_facts")
			}
			bundle.DecidedAt = f.DecidedAt
			if bundle.DecidedAt == 0 {
				bundle.DecidedAt = row.DecidedAt
			}
			if bundle.DecidedAt == 0 {
				bundle.MissingItems = append(bundle.MissingItems, "decided_at")
			}
			bundle.AsOfMs = f.AsOfMs
		}

		policyRaw := strings.TrimSpace(row.PolicyJSON)
		if policyRaw == "" || policyRaw == "{}" {
			bundle.MissingItems = append(bundle.MissingItems, "policy_json")
		} else {
			var cfg api.SelectionPolicyConfig
			if err := json.Unmarshal([]byte(policyRaw), &cfg); err != nil || cfg.BaselineTotal <= 0 {
				bundle.MissingItems = append(bundle.MissingItems, "policy_json")
			} else {
				if cfg.Version <= 0 {
					if v, convErr := strconv.Atoi(bundle.PolicyVersion); convErr == nil && v > 0 {
						cfg.Version = v
					}
				}
				bundle.Policy = selection.NormalizePolicy(cfg)
				bundle.HasPolicy = true
			}
		}

		sampleRaw := strings.TrimSpace(row.SampleJSON)
		var rawEv struct {
			Inputs      []selection.CandidateInput            `json:"inputs"`
			Corrections map[string]*api.ScoreCorrectionDetail `json:"corrections"`
		}
		if sampleRaw == "" || sampleRaw == "{}" {
			bundle.MissingItems = append(bundle.MissingItems, "candidate_inputs", "correction_evidence")
		} else if err := json.Unmarshal([]byte(sampleRaw), &rawEv); err != nil {
			bundle.MissingItems = append(bundle.MissingItems, "candidate_inputs", "correction_evidence")
		} else {
			if len(rawEv.Inputs) == 0 {
				bundle.MissingItems = append(bundle.MissingItems, "candidate_inputs")
			} else {
				bundle.Inputs = rawEv.Inputs
				bundle.HasInputs = true
			}
			if rawEv.Corrections != nil {
				bundle.Corrections = make(map[string]api.ScoreCorrectionDetail, len(rawEv.Corrections))
				for k, v := range rawEv.Corrections {
					if v != nil {
						bundle.Corrections[k] = *v
					}
				}
				bundle.HasCorrections = true
			} else if bundle.HasSnapshot && len(bundle.Frozen.Candidates) > 0 {
				recovered := make(map[string]api.ScoreCorrectionDetail)
				for _, c := range bundle.Frozen.Candidates {
					if c.Correction != nil {
						recovered[selection.CandidateKeyString(c.Candidate)] = *c.Correction
					}
				}
				if len(recovered) > 0 {
					bundle.Corrections = recovered
					bundle.HasCorrections = true
				}
			}
			if !bundle.HasCorrections {
				bundle.MissingItems = append(bundle.MissingItems, "correction_evidence")
			}
		}
		return bundle, nil
	}

	if backfillRow != nil {
		bundle.Found = true
		bundle.LegacyBackfill = true
		bundle.RowDecidedAt = backfillRow.DecidedAt
		bundle.RowRecordedAt = backfillRow.RecordedAt
		var legacy struct {
			Coord     string `json:"coord"`
			Executor  string `json:"executor"`
			Tier      string `json:"tier"`
			ModelID   string `json:"modelId"`
			Reasoning string `json:"reasoning"`
		}
		if json.Unmarshal([]byte(backfillRow.ChosenJSON), &legacy) == nil && (legacy.Executor != "" || legacy.Tier != "" || legacy.Coord != "" || legacy.ModelID != "") {
			bundle.LegacyCand = &api.ModelCandidateKey{
				Executor: legacy.Executor, TierName: legacy.Tier, Coord: legacy.Coord,
				ModelID: legacy.ModelID, Reasoning: legacy.Reasoning,
			}
		}
	}
	bundle.MissingItems = []string{"decision_snapshot", "policy_json", "candidate_inputs", "task_facts"}
	return bundle, nil
}

// optionalSelection 查询和排队使用下发记录作为执行依据，缺失的附加证据不妨碍取回结果。
func (s *dispatchService) optionalSelection(ctx context.Context, id string) frozenSelection {
	f, err := s.readSelection(ctx, id)
	if err != nil {
		s.logger.Warn("读取选型快照失败", "run", id, "err", err)
	}
	return f
}

func (s *dispatchService) dispatchWithDecision(ctx context.Context, rec store.Dispatch) (api.DispatchRecord, error) {
	f := s.optionalSelection(ctx, rec.RunID)
	out := toDispatchRecord(rec, readResultJSON(rec.ResultPath))
	f.attach(&out)
	return out, nil
}

func validateSelectionRequest(req dispatchRequest) error {
	for _, value := range []string{req.Executor, req.Tier, req.Coord, req.ModelSource, req.ModelID, req.Reasoning} {
		if strings.TrimSpace(value) != "" {
			return rpc.InvalidParams("提交阶段不能直接指定执行坐标，请使用 userAssignment 或 agentAssignment")
		}
	}
	if req.Facts != nil && len(req.Facts.Extra) > 0 {
		return rejectSelectionMetadata(req.Facts.Extra)
	}
	return nil
}

func rejectSelectionMetadata(raw []byte) error {
	var data any
	if err := json.Unmarshal(raw, &data); err != nil {
		return rpc.InvalidParams("任务附加数据必须是合法 JSON")
	}
	fieldNormalizer := strings.NewReplacer("_", "", "-", "")
	var check func(any) error
	check = func(v any) error {
		switch x := v.(type) {
		case []any:
			for _, item := range x {
				if err := check(item); err != nil {
					return err
				}
			}
		case map[string]any:
			for k, item := range x {
				switch fieldNormalizer.Replace(strings.ToLower(strings.TrimSpace(k))) {
				case "executor", "template", "templatename", "coord", "tier", "tiername", "model", "modelsource", "modelid", "reasoning", "provider", "accountid", "manual", "manualoverride", "authorized", "authsource", "selectionmode", "decision", "forcecoord", "bypass", "isuser":
					return rpc.InvalidParams("任务附加数据不得指定选型或授权字段：" + k)
				}
				if err := check(item); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return check(data)
}

func (s *dispatchService) selectTask(ctx context.Context, plan *dispatchPlan, req dispatchRequest) error {
	plan.desktopAssigned = req.manual != nil
	// 已规划的任务沿用原决定。缺少计划时直接使用本次委派信息。
	if !plan.planning && req.manual == nil {
		if ok, err := s.usePlannedTask(ctx, plan, &req); ok || err != nil {
			return err
		}
	}
	facts, delegation, err := selectionFacts(plan, req)
	if err != nil {
		return err
	}
	policy, profiles, degraded := s.liveSelectionInputs(ctx)
	candidates, templates, err := s.selectionCatalog(ctx, profiles, policy)
	if err != nil {
		return err
	}
	now := time.Now().UnixMilli()
	var records []selection.FeedbackRecord
	explicit := req.manual != nil || plan.assignment != nil || plan.agentAssignment != nil
	if !explicit && !degraded {
		// 历史反馈仅用于调整排序，取样失败不能阻止本次派发。
		_, history, asOf, e := s.loadSelectionFeedbackAt(ctx, store.SelectionSampleQuery{})
		if e == nil {
			records, now = history, asOf
		} else {
			degraded = true
		}
	}
	input := selection.EvaluateRequest{Policy: policy, Facts: facts, Candidates: candidates, DecidedAt: now, AsOfMs: now}
	result, err := selection.EvaluateWithFeedback(input, records)
	if err != nil {
		input.Policy = api.DefaultSelectionPolicyConfig()
		policy = input.Policy
		result, err = selection.Evaluate(input)
		degraded = true
	}
	snap := result.Snapshot
	if err != nil {
		snap = api.SelectionDecisionSnapshot{SelectionMode: api.SelectionModeAuto, PolicyVersion: policy.Version, TaskFactsSnapshot: &facts, DecidedAt: now, AsOfMs: now}
		for _, c := range candidates {
			snap.Candidates = append(snap.Candidates, api.CandidateDecision{Candidate: c.Key, Readiness: c.Readiness, Cost: c.Cost})
		}
	}
	if req.manual != nil {
		applyDesktopChoice(&snap, *req.manual)
	} else if plan.assignment != nil {
		if err := applyUserAssignment(&snap, candidates, *plan.assignment); err != nil {
			return err
		}
	} else if a := plan.agentAssignment; a != nil {
		if err := applyUserAssignment(&snap, candidates, api.UserAssignment{Model: a.Model, Instruction: a.Reason}); err != nil {
			return err
		}
		// 主 Agent 的调整不锁定后续故障重选，用户指定才锁定档位。
		snap.ManualOverride = false
		snap.AuthSource = api.SelectionAuthAgent
		snap.Reason = "主 Agent 指派：" + a.Reason
	} else {
		if snap.Selected == nil {
			// 评分、价格或预算阈值无解时保留就绪和必要能力约束。
			selection.SelectAvailable(&snap, candidates, facts.RequiredCapabilities)
		} else if degraded {
			snap.FallbackUsed = true
			snap.Reason = "部分选型信息不可用，按基础规则推荐。" + snap.Reason
		}
	}
	if snap.Selected == nil {
		return selectionDenied(snap, snap.NoCandidateReason)
	}
	if plan.unavailableTier != "" {
		snap.FallbackUsed = true
		snap.Reason = "规划档位已不可用，重新选型（" + plan.unavailableTier + "）。" + snap.Reason
	}
	snap.TaskUID = strings.TrimSpace(req.TaskUID)
	key := *snap.Selected
	plan.template = templates[key.Executor]
	delegation.CapturedAt = now
	kind := api.TaskKindStandalone
	if plan.listID != "" {
		kind = api.TaskKindList
	}
	plan.selection = &taskSelection{policy: policy, inputs: candidates, frozen: frozenSelection{
		SelectionDecisionSnapshot: snap, Delegation: &delegation, TaskKind: kind,
		ParentRunID: strings.TrimSpace(req.ParentRunID),
	}}
	plan.bindSelection()
	if plan.executor != dispatchExecutorSelf {
		plan.selection.frozen.TemplateHash = externalTemplateHash(plan.template)
	}
	return nil
}

func selectionDenied(snap api.SelectionDecisionSnapshot, reason string) error {
	snap.Selected, snap.SelectedBaseScore, snap.SelectedDelta, snap.SelectedFinalScore, snap.SelectedCost = nil, nil, nil, nil, nil
	snap.NoCandidateReason, snap.Reason = reason, reason
	err := rpc.TierUnavailable(reason)
	err.Data = snap
	return err
}

// 用户可以覆盖评分与预算排序，不能借此执行任意命令或启用停用的档位。
func applyDesktopChoice(snap *api.SelectionDecisionSnapshot, choice desktopChoice) {
	snap.SelectionMode, snap.AuthSource = api.SelectionModeManual, api.SelectionAuthUserDesktop
	snap.Authorized, snap.ManualOverride = true, true
	snap.AuthNote = fmt.Sprintf("窗口 %s：%s", choice.WindowID, choice.Reason)
	snap.Selected = nil
	snap.NoCandidateReason = "指定档位不存在或不可用"
	for _, c := range snap.Candidates {
		if c.Readiness != selection.ReadinessReady {
			continue
		}
		k, want := c.Candidate, choice.Candidate
		if k.Executor != want.Executor || k.TierName != want.TierName || k.Provider != want.Provider || k.AccountID != want.AccountID ||
			want.Coord != "" && k.Coord != want.Coord || want.Version != "" && k.Version != want.Version ||
			want.ModelID != "" && k.ModelID != want.ModelID || want.Reasoning != "" && k.Reasoning != want.Reasoning ||
			want.ModelFamily != "" && k.ModelFamily != want.ModelFamily {
			continue
		}
		snap.Selected, snap.SelectedCost = &c.Candidate, &c.Cost
		snap.SelectedBaseScore, snap.SelectedFinalScore, snap.SelectedDelta = c.BaseScore, c.FinalScore, nil
		if c.Correction != nil {
			snap.SelectedDelta = &c.Correction.Delta
		}
		snap.NoCandidateReason, snap.Reason = "", "用户手动指定："+choice.Reason
		snap.Escalated, snap.FallbackUsed = false, false
		return
	}
}

func selectionFacts(plan *dispatchPlan, req dispatchRequest) (api.TaskFacts, api.DelegationSnapshot, error) {
	var facts api.TaskFacts
	var d api.DelegationSnapshot
	if req.Facts != nil {
		facts = *req.Facts
	}
	if req.Delegation != nil {
		d = *req.Delegation
	}
	facts.Category = strings.TrimSpace(facts.Category)
	kind := api.TaskKindStandalone
	if plan.listID != "" {
		kind = api.TaskKindList
	}
	if (req.TaskKind != "" && req.TaskKind != kind) || utf8.RuneCountInString(req.TaskUID) > api.TaskMaxTaskUIDLen ||
		utf8.RuneCountInString(facts.Category) > api.TaskMaxCategoryLen {
		return facts, d, rpc.InvalidParams("任务类型、任务标识或类别无效")
	}
	if len(facts.TechStack) == 0 {
		facts.TechStack = d.TechStack
	}
	if len(facts.AcceptanceCriteria) == 0 {
		facts.AcceptanceCriteria = d.Acceptance
	}
	if len(facts.Dependencies) == 0 {
		facts.Dependencies = d.Dependencies
	}
	if len(d.Dependencies) > 0 && !slices.Equal(facts.Dependencies, d.Dependencies) {
		return facts, d, rpc.InvalidParams("任务与委派依赖不一致")
	}
	if kind == api.TaskKindList {
		if err := bindTaskList(plan, &facts, &d); err != nil {
			return facts, d, err
		}
	} else if d.ListFile != "" || d.ListTitle != "" || d.DetailArchived {
		return facts, d, rpc.InvalidParams("独立任务不能关联清单或归档标记")
	}
	if plan.title == "" {
		plan.title = defaultTaskTitle(plan.prompt)
	}
	for _, items := range [][]string{facts.ReferenceFiles, d.ReadFiles, d.FilesScope, facts.Dependencies, facts.TechStack, facts.RequiredCapabilities, facts.AcceptanceCriteria, facts.Tags} {
		if len(items) > api.TaskMaxFactListItems {
			return facts, d, rpc.InvalidParams("任务事实条目过多")
		}
		seen := map[string]bool{}
		for _, item := range items {
			k := strings.ToLower(strings.TrimSpace(item))
			if k == "" || seen[k] {
				return facts, d, rpc.InvalidParams("任务事实含空项或重复项：" + item)
			}
			seen[k] = true
		}
	}
	if err := validateTaskFiles(plan.project, &facts, &d, plan.planning); err != nil {
		return facts, d, err
	}
	if err := selection.ValidateTaskFacts(facts); err != nil {
		return facts, d, rpc.InvalidParams(err.Error())
	}
	d.TechStack, d.Dependencies, d.Acceptance = facts.TechStack, facts.Dependencies, facts.AcceptanceCriteria
	d.Prompt, d.PromptFile = plan.prompt, req.PromptFile
	sum := sha256.Sum256([]byte(plan.prompt))
	size := len(plan.prompt)
	d.PromptHash, d.PromptBytes = hex.EncodeToString(sum[:]), &size
	return facts, d, nil
}

// liveSelectionInputs 不让策略开关或损坏的版本阻止读取当前执行目录。
func (s *dispatchService) liveSelectionInputs(ctx context.Context) (api.SelectionPolicyConfig, []store.SelectionCostProfile, bool) {
	policy, err := s.loadCurrentSelectionPolicy(ctx)
	degraded := err != nil || !policy.Enabled
	if degraded {
		policy = api.DefaultSelectionPolicyConfig()
	}
	profiles, err := s.d.db.SelectionPolicies().ListCostProfiles(ctx, 0)
	if err != nil || len(profiles) == 0 {
		return policy, nil, true
	}
	return policy, profiles, degraded
}

// 旧清单将前置编号写在备注开头，后面的首例、请求键和运行编号不属于任务依赖。
var listPrerequisites = regexp.MustCompile(`(?:前置|依赖)[：: ]*([A-Za-z]+[0-9]+(?:[、,， ]+[A-Za-z]+[0-9]+)*)`)
var listFilePath = regexp.MustCompile("`([^`]+)`")

func bindTaskList(plan *dispatchPlan, facts *api.TaskFacts, d *api.DelegationSnapshot) error {
	docs, err := loadSliceLists(plan.project)
	if err != nil {
		return rpc.InvalidParams(err.Error())
	}
	for _, doc := range docs {
		if doc.listID != plan.listID {
			continue
		}
		rows := make(map[string]sliceRow)
		for _, r := range doc.slices {
			if _, exists := rows[r.id]; exists {
				return rpc.InvalidParams("清单任务编号重复：" + r.id)
			}
			rows[r.id] = r
		}
		row, ok := rows[plan.sliceID]
		if !ok {
			break
		}
		// 清单中的指派标记用于防止漏传依据时误走自动选型，坐标列不参与执行。
		if plan.assignment == nil && !plan.desktopAssigned && (strings.HasPrefix(row.remark, "用户指定 ") || strings.Contains(row.remark, "。用户指定 ")) {
			return rpc.InvalidParams("用户指定任务请在规划项中提供 userAssignment.model 和 instruction")
		}
		for _, file := range []struct{ supplied, expected string }{{d.ListFile, doc.filePath}, {d.DetailFile, doc.details[row.id]}} {
			if file.supplied == "" {
				continue
			}
			path := filepath.FromSlash(file.supplied)
			if !filepath.IsAbs(path) {
				path = filepath.Join(plan.project, path)
			}
			if !strings.EqualFold(filepath.Clean(path), file.expected) {
				return rpc.InvalidParams("委派文件与清单索引不一致：" + file.supplied)
			}
		}
		if plan.title == "" {
			plan.title = compressTitle(row.description)
		}
		d.ListFile, d.ListTitle, d.DetailFile, d.DetailArchived = doc.filePath, doc.fileName, doc.details[row.id], doc.archived
		if row.category != "" && row.category != statusPlacehold {
			if facts.Category != "" && facts.Category != row.category {
				return rpc.InvalidParams("任务类别与清单不一致")
			}
			facts.Category = row.category
		}
		if row.granularity > 0 {
			if facts.Granularity != nil && *facts.Granularity != row.granularity {
				return rpc.InvalidParams("任务粒度与清单不一致")
			}
			facts.Granularity = &row.granularity
		}
		if strings.HasPrefix(row.remark, "无前置") && len(facts.Dependencies) > 0 {
			return rpc.InvalidParams("清单任务没有前置依赖")
		}
		if match := listPrerequisites.FindStringSubmatch(row.remark); match != nil {
			required := strings.FieldsFunc(match[1], func(r rune) bool { return strings.ContainsRune("、,， ", r) })
			if len(facts.Dependencies) == 0 {
				facts.Dependencies = required
			}
			if len(facts.Dependencies) != len(required) {
				return rpc.InvalidParams("任务依赖与清单前置项不一致")
			}
			for _, id := range required {
				if !slices.Contains(facts.Dependencies, id) {
					return rpc.InvalidParams("缺少清单前置任务：" + id)
				}
			}
		}
		for _, id := range facts.Dependencies {
			dep, ok := rows[id]
			if !ok || id == row.id || !plan.planning && !strings.Contains(dep.status, "✅") && dep.status != "已完成" && dep.status != "done" {
				return rpc.InvalidParams("清单依赖无效或尚未完成：" + id)
			}
		}
		// 清单列出的读写范围分别校验，只把可修改文件计入选型范围。
		scope, read, _ := strings.Cut(strings.ReplaceAll(row.fileScope, "读:", "读："), "读：")
		if err := bindListedFiles(plan.project, scope, &d.FilesScope); err != nil {
			return err
		}
		return bindListedFiles(plan.project, read, &d.ReadFiles)
	}
	return rpc.InvalidParams("当前工作区清单中不存在任务：" + plan.listID + "/" + plan.sliceID)
}

func bindListedFiles(project, scope string, files *[]string) error {
	var listed []string
	for _, m := range listFilePath.FindAllStringSubmatch(scope, -1) {
		listed = append(listed, filepath.ToSlash(filepath.Clean(strings.TrimSpace(m[1]))))
	}
	if len(listed) == 0 {
		return nil
	}
	for _, path := range *files {
		rel := filepath.Clean(strings.TrimSpace(path))
		if filepath.IsAbs(rel) {
			var err error
			rel, err = filepath.Rel(project, rel)
			if err != nil {
				return rpc.InvalidParams("文件超出工作区：" + path)
			}
		}
		if !slices.ContainsFunc(listed, func(item string) bool { return strings.EqualFold(item, filepath.ToSlash(rel)) }) {
			return rpc.InvalidParams("文件超出清单范围：" + path)
		}
	}
	*files = listed
	return nil
}

func validateTaskFiles(project string, facts *api.TaskFacts, d *api.DelegationSnapshot, planning bool) error {
	if facts.HasReferenceImpl != nil && *facts.HasReferenceImpl && len(facts.ReferenceFiles) == 0 {
		return rpc.InvalidParams("声明有参考实现时必须提供参考文件")
	}
	root, err := os.OpenRoot(project)
	if err != nil {
		return rpc.InvalidParams(err.Error())
	}
	defer root.Close()
	check := func(files []string, allowNew bool) error {
		seen := map[string]bool{}
		for _, path := range files {
			rel := filepath.Clean(strings.TrimSpace(path))
			if filepath.IsAbs(rel) {
				rel, err = filepath.Rel(project, rel)
			}
			key := strings.ToLower(rel)
			if err != nil || !filepath.IsLocal(rel) || seen[key] {
				return rpc.InvalidParams("文件超出工作区或重复：" + path)
			}
			seen[key] = true
			info, statErr := root.Stat(rel)
			if allowNew && os.IsNotExist(statErr) {
				continue
			}
			if statErr != nil || !info.Mode().IsRegular() {
				return rpc.InvalidParams("文件不存在或不是普通文件：" + path)
			}
		}
		return nil
	}
	if err := check(facts.ReferenceFiles, false); err != nil {
		return err
	}
	if d.DetailFile != "" {
		if err := check([]string{d.DetailFile}, false); err != nil {
			return err
		}
	}
	if len(facts.ReferenceFiles) > 0 && facts.HasReferenceImpl == nil {
		hasRef := true
		facts.HasReferenceImpl = &hasRef
	}
	// 前置任务产出的文件在整批规划时可能尚未创建，下发时仍须存在。
	if err := check(d.ReadFiles, planning); err != nil {
		return err
	}
	if err := check(d.FilesScope, true); err != nil {
		return err
	}
	if len(d.FilesScope) > 0 {
		count := len(d.FilesScope)
		if facts.ScopeFileCount != nil && *facts.ScopeFileCount != count {
			return rpc.InvalidParams("scopeFileCount 与文件范围不一致")
		}
		facts.ScopeFileCount = &count
	}
	return nil
}

// loadSelectionFeedbackAt 统一实时选型、榜单与当前策略模拟的取样与评价时点口径：
// query.AsOfMs 为 0 时按已提交有效位取样并以 max(now, max(createdAt)) 作为衰减基准时点；
// query.AsOfMs > 0 时严格按 [created_at, superseded_at) 复算该截止时点成立的有效评价，不引入未来数据。
func (s *dispatchService) loadSelectionFeedbackAt(ctx context.Context, query store.SelectionSampleQuery) ([]store.SelectionSample, []selection.FeedbackRecord, int64, error) {
	samples, err := s.d.db.SelectionHistory().EffectiveReviewsAt(ctx, query)
	if err != nil {
		return nil, nil, 0, mapStoreError(err)
	}
	evalAsOf := query.AsOfMs
	if evalAsOf == 0 {
		evalAsOf = time.Now().UnixMilli()
		for _, sample := range samples {
			evalAsOf = max(evalAsOf, sample.CreatedAt)
		}
	}
	records, err := s.selectionFeedback(ctx, samples, evalAsOf)
	if err != nil {
		return nil, nil, 0, mapStoreError(err)
	}
	return samples, records, evalAsOf, nil
}

// selectionFeedback 以评价仓库的有效版本为准。任务表可能随返工更新，匹配条件和版本优先取各次运行冻结的值。
func (s *dispatchService) selectionFeedback(ctx context.Context, samples []store.SelectionSample, asOf int64) ([]selection.FeedbackRecord, error) {
	if len(samples) == 0 {
		return nil, nil
	}
	ids := make([]string, len(samples))
	for i, sample := range samples {
		ids[i] = sample.RunID
	}
	raw, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	rows, err := s.selectionDB.QueryContext(ctx, `SELECT run_id, COALESCE(json_extract(chosen_json,'$.taskFactsSnapshot'), ''), COALESCE(json_extract(chosen_json,'$.selected'), '')
		FROM archive_decisions WHERE revision=0 AND policy_version<>'' AND run_id IN (SELECT value FROM json_each(?))`, string(raw))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	history := make(map[string]selection.FeedbackRecord, len(samples))
	for rows.Next() {
		var id string
		var facts, key sql.NullString
		var item selection.FeedbackRecord
		if err := rows.Scan(&id, &facts, &key); err != nil {
			return nil, err
		}
		if strings.TrimSpace(facts.String) == "" || strings.TrimSpace(key.String) == "" {
			continue
		}
		if err := json.Unmarshal([]byte(facts.String), &item.Facts); err != nil {
			continue
		}
		if err := json.Unmarshal([]byte(key.String), &item.Candidate); err != nil {
			continue
		}
		history[id] = item
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	// 仅当存在未携带 review_status 的样本时才补查 task_reviews，避免撤回版本在反馈分类时被误标为 reviewed。
	type reviewMeta struct {
		status string
		voided bool
	}
	var missingMetaIDs []string
	for _, sample := range samples {
		if strings.TrimSpace(sample.ReviewStatus) == "" && strings.TrimSpace(sample.ReviewID) != "" {
			missingMetaIDs = append(missingMetaIDs, sample.ReviewID)
		}
	}
	metas := make(map[string]reviewMeta, len(missingMetaIDs))
	if len(missingMetaIDs) > 0 {
		rawReviewIDs, err := json.Marshal(missingMetaIDs)
		if err != nil {
			return nil, err
		}
		metaRows, err := s.selectionDB.QueryContext(ctx,
			`SELECT review_id, review_status, voided FROM task_reviews WHERE review_id IN (SELECT value FROM json_each(?))`,
			string(rawReviewIDs))
		if err != nil {
			return nil, err
		}
		defer metaRows.Close()
		for metaRows.Next() {
			var rid, status string
			var voided int
			if err := metaRows.Scan(&rid, &status, &voided); err != nil {
				return nil, err
			}
			metas[rid] = reviewMeta{status: status, voided: voided != 0}
		}
		if err := metaRows.Err(); err != nil {
			return nil, err
		}
	}
	records := make([]selection.FeedbackRecord, 0, len(samples))
	for _, sample := range samples {
		item, found := history[sample.RunID]
		c := sample.Candidate
		if !found {
			item.Facts = api.TaskFacts{Category: sample.Category, TechStack: strings.FieldsFunc(sample.Stack, func(r rune) bool { return strings.ContainsRune(",、;", r) })}
		}
		// 接管后的实际档位由评价指定，不能继承原档位的家族、账号或版本。
		k := item.Candidate
		if !found || k.Executor != c.Executor || k.TierName != c.Tier || k.Coord != c.Coord || k.ModelID != c.ModelID || k.Reasoning != c.Reasoning {
			item.Candidate = api.ModelCandidateKey{Executor: c.Executor, TierName: c.Tier, ModelID: c.ModelID, Reasoning: c.Reasoning, Coord: c.Coord}
			if !found {
				item.Candidate.Version = sample.Version
			}
		}
		status := strings.TrimSpace(sample.ReviewStatus)
		voided := sample.Voided
		if status == "" {
			if m, ok := metas[sample.ReviewID]; ok {
				status = m.status
				voided = m.voided
			}
		}
		if status == "" {
			status = api.ReviewStatusReviewed
			if sample.IsUserCorrection {
				status = api.ReviewStatusCorrected
			}
		}
		item.RunID, item.TaskUID, item.Attempt = sample.RunID, sample.TaskID, sample.Attempt
		item.RemediationRounds, item.RemediationFilesChanged = sample.RemediationRounds, sample.RemediationFilesChanged
		item.Review = api.TaskReviewRecord{
			RunID: sample.RunID, TaskUID: sample.TaskID, ReviewID: sample.ReviewID, Revision: sample.Revision,
			ReviewStatus: status, Grade: sample.Grade, CountsTowardSample: &sample.CountsTowardSample,
			ExecutionStatus: sample.ExecutionStatus, DeliveryStatus: sample.DeliveryStatus, Responsibility: sample.Responsibility,
			Remediation: sample.Remediation, IsUserCorrection: sample.IsUserCorrection,
			Voided: voided, CreatedAt: sample.CreatedAt, SupersededAt: sample.SupersededAt,
		}
		// 半衰期按完整天计算，防止同日第三条满权样本因毫秒级衰减被向下取整到两条。修订有效区间仍精确到毫秒。
		if asOf > 0 {
			const day = int64(24 * time.Hour / time.Millisecond)
			item.OccurredAt = asOf - (asOf-sample.CreatedAt)/day*day
		} else {
			item.OccurredAt = sample.CreatedAt
		}
		records = append(records, item)
	}
	return records, nil
}
