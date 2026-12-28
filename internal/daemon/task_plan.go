package daemon

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
	"github.com/ljx5346-pixel/L-Agent/internal/selection"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// 清单只展示模型名称与坐标。受理时从用户库读取完整决定，不能信任可编辑的 Markdown 中的命令。
type savedTaskPlan struct {
	Frozen frozenSelection
	Policy api.SelectionPolicyConfig
	Inputs []selection.CandidateInput
}

func (s *dispatchService) readPlan(ctx context.Context, project, list, key string) (*savedTaskPlan, error) {
	if key == "" {
		return nil, nil
	}
	var raw string
	err := s.selectionDB.QueryRowContext(ctx, "SELECT snapshot FROM task_plans WHERE workspace_path=? AND list_id=? AND task_key=?", project, list, key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var p savedTaskPlan
	if json.Unmarshal([]byte(raw), &p) != nil || p.Frozen.Selected == nil || p.Frozen.TaskFactsSnapshot == nil || p.Frozen.Delegation == nil {
		return nil, rpc.InternalError("任务选型计划损坏：" + key)
	}
	return &p, nil
}

// planTasks 只写计划。整个批次验证完成后一次提交，失败时不留下半份清单。
func (s *dispatchService) planTasks(ctx context.Context, p api.TaskPlanParams) (api.TaskPlanResult, error) {
	var out api.TaskPlanResult
	project, err := normalizeWorkspace(p.WorkspacePath)
	if err != nil {
		return out, err
	}
	list := strings.TrimSpace(p.ListID)
	if len(p.Tasks) == 0 {
		return out, rpc.InvalidParams("tasks 不能为空")
	}
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	pending := map[string]string{}
	seen := map[string]bool{}
	for _, item := range p.Tasks {
		id := strings.TrimSpace(item.TaskID)
		key := id
		if list == "" {
			key = strings.TrimSpace(item.RequestID)
			if id != "" || key == "" || validateRequestID(key) != nil {
				return out, rpc.InvalidParams("独立任务须提供有效 requestId，省略 taskId")
			}
		} else if id == "" || item.RequestID != "" {
			return out, rpc.InvalidParams("清单任务须提供 taskId，省略 requestId")
		}
		if seen[key] {
			return out, rpc.InvalidParams("重复的选型任务：" + key)
		}
		seen[key] = true
		req := dispatchRequest{Project: project, ListID: list, SliceID: id, Facts: &item.Facts}
		if err := validateSelectionRequest(req); err != nil {
			return out, err
		}
		plan := dispatchPlan{project: project, listID: list, sliceID: id, planning: true}
		saved, err := s.readPlan(ctx, project, list, key)
		if err != nil {
			return out, err
		}
		if saved == nil {
			if err := s.selectTask(ctx, &plan, req); err != nil {
				return out, fmt.Errorf("%s: %w", key, err)
			}
			saved = &savedTaskPlan{plan.selection.frozen, plan.selection.policy, plan.selection.inputs}
			data, err := json.Marshal(saved)
			if err != nil {
				return out, err
			}
			pending[key] = string(data)
		} else {
			facts, d, err := selectionFacts(&plan, req)
			if err != nil {
				return out, err
			}
			if !saved.matches(facts, d) {
				return out, rpc.Conflict("任务事实已变更，请使用新任务编号重新规划：" + key)
			}
		}
		f := saved.Frozen
		k := f.Selected
		out.Items = append(out.Items, api.PlannedModel{TaskID: id, RequestID: item.RequestID, Model: k.TierName, Coord: strings.TrimSpace(k.Executor + " " + externalArguments(k.Executor, k.Coord)), DecidedAt: f.DecidedAt, Reason: f.Reason})
	}
	if len(pending) == 0 {
		return out, nil
	}
	tx, err := s.selectionDB.BeginTx(ctx, nil)
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	for key, raw := range pending {
		if _, err := tx.ExecContext(ctx, "INSERT INTO task_plans(workspace_path,list_id,task_key,snapshot) VALUES(?,?,?,?)", project, list, key, raw); err != nil {
			return api.TaskPlanResult{}, err
		}
	}
	return out, tx.Commit()
}

func (p *savedTaskPlan) matches(facts api.TaskFacts, d api.DelegationSnapshot) bool {
	old := p.Frozen.Delegation
	a, _ := json.Marshal(p.Frozen.TaskFactsSnapshot)
	b, _ := json.Marshal(facts)
	// 独立任务的具体文件在提交委派正文时绑定，不从其他工作区的清单导入。
	return string(a) == string(b) && (p.Frozen.TaskKind == api.TaskKindStandalone ||
		slices.Equal(old.FilesScope, d.FilesScope) && slices.Equal(old.ReadFiles, d.ReadFiles))
}

// usePlannedTask 在受理前检查前置任务、文件和当前可用性。仅档位失效时允许走原重选逻辑。
func (s *dispatchService) usePlannedTask(ctx context.Context, plan *dispatchPlan, req *dispatchRequest) (bool, error) {
	key := plan.sliceID
	if key == "" {
		key = req.RequestID
	}
	saved, err := s.readPlan(ctx, plan.project, plan.listID, key)
	if err != nil {
		return false, err
	}
	if saved == nil {
		if plan.listID != "" {
			return false, rpc.InvalidParams("清单任务尚未选型，请先调用 task_plan 或使用桌面手动指定入口")
		}
		return false, nil
	}
	f := saved.Frozen
	if req.Facts == nil {
		req.Facts = f.TaskFactsSnapshot
	}
	facts, d, err := selectionFacts(plan, *req)
	if err != nil {
		return false, err
	}
	if !saved.matches(facts, d) {
		return false, rpc.Conflict("任务事实或范围与规划不一致：" + key)
	}
	policy, err := s.loadCurrentSelectionPolicy(ctx)
	if err != nil {
		return false, err
	}
	if !policy.Enabled {
		return false, rpc.TierUnavailable("自动选型策略已禁用")
	}
	profiles, err := s.d.db.SelectionPolicies().ListCostProfiles(ctx, policy.Version)
	if err != nil {
		return false, err
	}
	catalog, templates, err := s.selectionCatalog(ctx, profiles, policy)
	if err != nil {
		return false, err
	}
	for _, c := range catalog {
		if c.Key != *f.Selected || c.Readiness != selection.ReadinessReady || c.RateLimited || c.ExcludedByPolicy {
			continue
		}
		if c.Key.Executor != dispatchExecutorSelf && f.TemplateHash != externalTemplateHash(templates[c.Key.Executor]) {
			continue
		}
		d.CapturedAt = time.Now().UnixMilli()
		f.Delegation = &d
		f.TaskUID = req.TaskUID
		f.ParentRunID = req.ParentRunID
		plan.selection = &taskSelection{frozen: f, policy: saved.Policy, inputs: saved.Inputs}
		plan.template = templates[c.Key.Executor]
		plan.bindSelection()
		return true, nil
	}
	plan.unavailableTier = f.Selected.TierName
	return false, nil
}

func (plan *dispatchPlan) bindSelection() {
	k := plan.selection.frozen.Selected
	plan.executor, plan.tier, plan.coord = k.Executor, k.TierName, k.Coord
	plan.modelID, plan.reasoning = k.ModelID, k.Reasoning
	if plan.executor == dispatchExecutorSelf {
		plan.modelSource = store.ModelSourceTier
	}
	plan.logFormat = logFormatOf(plan.template, plan.executor != dispatchExecutorSelf)
}
