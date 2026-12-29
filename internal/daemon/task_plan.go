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
	raw    string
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
	p.raw = raw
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
	previous := map[string]string{}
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
		plan := dispatchPlan{project: project, listID: list, sliceID: id, planning: true, assignment: item.UserAssignment, agentAssignment: item.AgentAssignment}
		saved, err := s.readPlan(ctx, project, list, key)
		if err != nil {
			return out, err
		}
		if saved != nil {
			f := saved.Frozen
			if f.AuthSource == api.SelectionAuthAgent && plan.agentAssignment == nil {
				plan.agentAssignment = &api.AgentAssignment{Model: f.Selected.TierName, Reason: f.AuthNote}
			}
			if f.AuthSource == api.SelectionAuthUserInstruction && plan.assignment == nil {
				plan.assignment = &api.UserAssignment{Model: f.Selected.TierName, Instruction: f.AuthNote}
			}
			facts, d, err := selectionFacts(&plan, req)
			if err != nil {
				return out, err
			}
			// 用户指派跨重新规划保留，主 Agent 只能覆盖自动推荐或自己的旧决定。
			if !saved.matches(facts, d) || plan.assignment != nil && (f.AuthSource != api.SelectionAuthUserInstruction || f.Selected.TierName != plan.assignment.Model || f.AuthNote != plan.assignment.Instruction) ||
				plan.assignment == nil && plan.agentAssignment != nil && (f.AuthSource != api.SelectionAuthAgent || f.Selected.TierName != plan.agentAssignment.Model || f.AuthNote != plan.agentAssignment.Reason) {
				previous[key] = saved.raw
				saved = nil
			}
		}
		if saved == nil {
			if err := s.selectTask(ctx, &plan, req); err != nil {
				return out, fmt.Errorf("%s: %w", key, err)
			}
			saved = &savedTaskPlan{Frozen: plan.selection.frozen, Policy: plan.selection.policy, Inputs: plan.selection.inputs}
			data, err := json.Marshal(saved)
			if err != nil {
				return out, err
			}
			pending[key] = string(data)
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
		// 命令行脚本和常驻服务各有独立的锁，改选时必须核对读取的计划版本。
		if old, ok := previous[key]; ok {
			res, err := tx.ExecContext(ctx, "UPDATE task_plans SET snapshot=? WHERE workspace_path=? AND list_id=? AND task_key=? AND snapshot=?", raw, project, list, key, old)
			if err != nil {
				return api.TaskPlanResult{}, err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return api.TaskPlanResult{}, err
			}
			if n != 1 {
				return api.TaskPlanResult{}, rpc.Conflict("计划已更新，请重新核对：" + key)
			}
			continue
		}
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

// usePlannedTask 复用仍然适用的计划，事实或执行环境变化时按当前目录重新计算。
func (s *dispatchService) usePlannedTask(ctx context.Context, plan *dispatchPlan, req *dispatchRequest) (bool, error) {
	key := plan.sliceID
	if key == "" {
		key = req.RequestID
	}
	saved, err := s.readPlan(ctx, plan.project, plan.listID, key)
	if err != nil {
		// 旧快照故障时仍接受本次明确指派，普通任务按本次事实重新选择。
		s.logger.Warn("选型计划读取失败，改用本次委派", "task", key, "err", err)
		return false, nil
	}
	if saved == nil {
		return false, nil
	}
	f := saved.Frozen
	if req.Facts == nil {
		req.Facts = f.TaskFactsSnapshot
	}
	if plan.assignment != nil {
		return false, nil
	}
	if f.AuthSource == api.SelectionAuthUserInstruction {
		plan.assignment = &api.UserAssignment{Model: f.Selected.TierName, Instruction: f.AuthNote}
	} else if plan.agentAssignment != nil {
		return false, nil
	}
	facts, d, err := selectionFacts(plan, *req)
	if err != nil {
		return false, err
	}
	if f.AuthSource == api.SelectionAuthAgent {
		plan.agentAssignment = &api.AgentAssignment{Model: f.Selected.TierName, Reason: f.AuthNote}
	}
	if !saved.matches(facts, d) {
		return false, nil
	}
	policy, profiles, _ := s.liveSelectionInputs(ctx)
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
	// 目录更新后重新按名称解析原指派，执行命令始终来自当前目录。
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

func applyUserAssignment(snap *api.SelectionDecisionSnapshot, catalog []selection.CandidateInput, a api.UserAssignment) error {
	if strings.TrimSpace(a.Model) == "" || strings.TrimSpace(a.Instruction) == "" {
		return rpc.InvalidParams("指派须提供档位及依据")
	}
	var key *api.ModelCandidateKey
	for _, c := range catalog {
		if !strings.EqualFold(c.Key.TierName, strings.TrimSpace(a.Model)) || c.Readiness != selection.ReadinessReady || c.RateLimited || c.ExcludedByPolicy {
			continue
		}
		// 同档位可能有多个账号覆盖，优先保留默认绑定，跨执行器同名时不能猜测。
		if key != nil {
			if key.Executor != c.Key.Executor {
				return rpc.InvalidParams("指定档位匹配多个执行器：" + a.Model)
			}
			if c.Key.Provider != "" || c.Key.AccountID != "" {
				continue
			}
		}
		key = &c.Key
	}
	for i := range snap.Candidates {
		c := &snap.Candidates[i]
		if key != nil && c.Candidate == *key {
			applySelectedCandidate(snap, c, "用户指派："+a.Instruction)
			snap.SelectionMode, snap.AuthSource = api.SelectionModeManual, api.SelectionAuthUserInstruction
			snap.ManualOverride, snap.AuthNote = true, a.Instruction
			snap.Escalated, snap.FallbackUsed = false, false
			return nil
		}
	}
	return rpc.TierUnavailable("指定档位不存在或不可用，未自动换档：" + a.Model)
}
