package daemon

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
	"github.com/ljx5346-pixel/L-Agent/internal/selection"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

const (
	// retryHandoffMarker 标记提示词末尾的接力上下文段，多次返工时只保留最新一段以免无限膨胀。
	retryHandoffMarker = "<!-- myagent-retry-handoff -->"

	// dispatches.metadata 中的重试溯源键名（均避开保留键与选型禁用键）。
	retryMetaActionKey             = "retryAction"
	retryMetaReasonKey             = "retryReason"
	retryMetaParentRunKey          = "retryParentRunId"
	retryMetaEscalationKey         = "retryEscalationLevel"
	retryMetaCountsTowardSampleKey = "retryCountsTowardSample"
	retryMetaExcludedKeysKey       = "retryExcludedKeys"
	retryMetaExcludedPoolsKey      = "retryExcludedPools"
	retryMetaTakeoverKey           = "takeover"
	retryMetaChainKey              = "retryChain"
	retryMetaModifiedFilesKey      = "retryModifiedFiles"
	retryMetaReviewIDKey           = "retryReviewId"
	retryMetaTriggerKey            = "retryTrigger"

	// 父运行 metadata.takeover.status 的取值，用于跨等待与重启追踪接管进展。
	takeoverStatusPending = "pending"
	takeoverStatusRetried = "retried"
	takeoverStatusStopped = "stopped"

	// 接管触发来源标识（仅服务端内部流转，不接受外部请求体伪造）。
	retryTriggerAutoTerminal = "terminal_failure"
	retryTriggerAutoReview   = "review_rework"
	retryTriggerRecovery     = "recovery"
	retryTriggerManual       = "manual"

	// retryFloatEpsilon 用于浮点成本与分数比较，与 selection 包一致。
	retryFloatEpsilon = 1e-9

	// retryMaxChainHops 限制运行链追踪跳数，避免异常数据造成死循环。
	retryMaxChainHops = 32
	// retryMaxMetaFiles 限制保存在 metadata 中的已改文件数，确保不超过元数据字节上限。
	retryMaxMetaFiles = 40
	// autoTakeoverTimeout 为单次自动接管或恢复执行设置保护时限。
	autoTakeoverTimeout = 15 * time.Second
)

// taskTakeoverState 记录父运行接管/重选的当前状态与最终原因，落盘于父运行 dispatches.metadata.takeover。
type taskTakeoverState struct {
	Status          string          `json:"status"`
	Trigger         string          `json:"trigger,omitempty"`
	ReviewID        string          `json:"reviewId,omitempty"`
	Action          string          `json:"action,omitempty"`
	Reason          string          `json:"reason,omitempty"`
	StopReason      string          `json:"stopReason,omitempty"`
	ChildRunID      string          `json:"childRunId,omitempty"`
	EscalationLevel int             `json:"escalationLevel,omitempty"`
	Counts          taskRetryCounts `json:"counts,omitempty"`
	RequestedAt     int64           `json:"requestedAt,omitempty"`
	UpdatedAt       int64           `json:"updatedAt,omitempty"`
}

// taskRetryRequest 描述针对一条终态运行的返工、换渠道、升档或接力请求。
// 本结构不接受任何绕过策略或手动强制坐标字段；manual/trigger/reviewID 仅供服务端内部填充。
type taskRetryRequest struct {
	WorkspacePath  string   `json:"workspacePath"`
	ParentRunID    string   `json:"parentRunId"`
	Reason         string   `json:"reason,omitempty"`
	Responsibility string   `json:"responsibility,omitempty"`
	Action         string   `json:"action,omitempty"`
	Summary        string   `json:"summary,omitempty"`
	Unfinished     []string `json:"unfinished,omitempty"`
	ModifiedFiles  []string `json:"modifiedFiles,omitempty"`
	ExtraPrompt    string   `json:"extraPrompt,omitempty"`
	RequestID      string   `json:"requestId,omitempty"`
	Origin         string   `json:"origin,omitempty"`
	TimeoutSec     int      `json:"timeoutSec,omitempty"`
	manual         *desktopChoice
	trigger        string
	reviewID       string
}

func (r taskRetryRequest) isAutomatic() bool {
	switch r.trigger {
	case retryTriggerAutoTerminal, retryTriggerAutoReview, retryTriggerRecovery:
		return true
	default:
		return false
	}
}

func (r taskRetryRequest) effectiveTrigger() string {
	if r.trigger != "" {
		return r.trigger
	}
	return retryTriggerManual
}

// taskRetryCounts 汇总同一任务在当前重试决策前的累计尝试与各类动作次数。
type taskRetryCounts struct {
	TotalAttempts   int `json:"totalAttempts"`
	ReworkSameTier  int `json:"reworkSameTier"`
	ChannelSwitches int `json:"channelSwitches"`
	Escalations     int `json:"escalations"`
}

// taskRetryResult 向调用方（含 S10 查询/重选接口）返回重选结果、停止原因与审计依据。
type taskRetryResult struct {
	ParentRunID        string                         `json:"parentRunId"`
	TaskUID            string                         `json:"taskUid,omitempty"`
	Action             string                         `json:"action"`
	Reason             string                         `json:"reason,omitempty"`
	Retried            bool                           `json:"retried"`
	Reused             bool                           `json:"reused,omitempty"`
	Stopped            bool                           `json:"stopped"`
	StopReason         string                         `json:"stopReason,omitempty"`
	Attempt            int                            `json:"attempt,omitempty"`
	CountsTowardSample bool                           `json:"countsTowardSample"`
	EscalationLevel    int                            `json:"escalationLevel,omitempty"`
	ExcludedKeys       []string                       `json:"excludedKeys,omitempty"`
	ExcludedPools      []string                       `json:"excludedPools,omitempty"`
	Counts             taskRetryCounts                `json:"counts"`
	Record             *api.TaskRecord                `json:"record,omitempty"`
	Decision           *api.SelectionDecisionSnapshot `json:"decision,omitempty"`
}

type taskRetryMeta struct {
	Action             string   `json:"retryAction"`
	Reason             string   `json:"retryReason"`
	ParentRunID        string   `json:"retryParentRunId"`
	EscalationLevel    int      `json:"retryEscalationLevel"`
	CountsTowardSample bool     `json:"retryCountsTowardSample"`
	ExcludedKeys       []string `json:"retryExcludedKeys"`
	ExcludedPools      []string `json:"retryExcludedPools"`
	Chain              []string `json:"retryChain"`
	ModifiedFiles      []string `json:"retryModifiedFiles"`
	ReviewID           string   `json:"retryReviewId"`
	Trigger            string   `json:"retryTrigger"`
}

type taskRetryLineage struct {
	TaskUID              string
	Counts               taskRetryCounts
	MaxEscalationLevel   int
	RateLimitedKeys      []string
	RateLimitedPools     []string
	CapabilityFailedKeys []string
	ActiveSiblingRunID   string
	ExistingChildRunID   string
	LatestRunID          string
	RunChain             []string
	ModifiedFiles        []string
	LatestReview         *store.TaskReview
}

type retryClassification struct {
	action             string
	responsibility     string
	detail             string
	stopReason         string
	stopped            bool
	countsTowardSample bool
}

// retryTask 按实际原因对一条终态运行执行返工、换渠道重选或升档接力：
// 同一终态重复通知、并发手动重选与进程恢复共用父运行幂等检查，至多产生一个子运行；
// 取消优先，尊重策略开关、最大尝试数与预算限制，无解时停止并持久化可查原因。
func (s *dispatchService) retryTask(ctx context.Context, req taskRetryRequest) (taskRetryResult, error) {
	parentRunID := strings.TrimSpace(req.ParentRunID)
	if parentRunID == "" {
		return taskRetryResult{}, rpc.InvalidParams("parentRunId 不能为空")
	}
	workspace := strings.TrimSpace(req.WorkspacePath)
	if workspace == "" {
		return taskRetryResult{}, rpc.InvalidParams("workspacePath 不能为空")
	}
	normWS, err := normalizeWorkspace(workspace)
	if err != nil {
		return taskRetryResult{}, err
	}
	if req.RequestID = strings.TrimSpace(req.RequestID); req.RequestID != "" {
		if err := validateRequestID(req.RequestID); err != nil {
			return taskRetryResult{}, err
		}
	}
	if req.TimeoutSec < 0 || req.TimeoutSec > api.TaskMaxTimeoutSec {
		return taskRetryResult{}, rpc.InvalidParams(fmt.Sprintf("timeoutSec 须在 0..%d 之间，实际为 %d", api.TaskMaxTimeoutSec, req.TimeoutSec))
	}
	req.ParentRunID = parentRunID

	res, parentUpdated, retriedWS, err := s.retryTaskLocked(ctx, normWS, req)
	if err != nil {
		return taskRetryResult{}, err
	}

	// 释放 persistMu 后再广播事件并唤醒等待方，避免事件订阅者重入死锁。
	if parentUpdated {
		if latestParent, getErr := s.d.dispatches.Get(context.WithoutCancel(ctx), parentRunID); getErr == nil {
			s.publishTaskUpdated(latestParent)
		}
	}
	if res.Retried && !res.Reused && res.Record != nil {
		ws := retriedWS
		if ws == "" {
			ws = normWS
		}
		s.publishDecisionChanged(res.Record.RunID, res.TaskUID, ws, res.Action, res.Decision)
	}
	if parentUpdated || res.Retried || res.Stopped {
		s.notifyWaiters(parentRunID)
	}
	return res, nil
}

func (s *dispatchService) retryTaskLocked(ctx context.Context, normWS string, req taskRetryRequest) (taskRetryResult, bool, string, error) {
	parentRunID := req.ParentRunID

	s.persistMu.Lock()
	defer s.persistMu.Unlock()

	s.mu.Lock()
	stopped := s.stopped
	s.mu.Unlock()
	if stopped {
		return taskRetryResult{}, false, "", rpc.InternalError("服务正在关闭，不接受新的重试")
	}

	parentRec, err := s.d.dispatches.Get(ctx, parentRunID)
	if err != nil {
		return taskRetryResult{}, false, "", mapDispatchGetError(err, parentRunID)
	}
	if err := checkWorkspaceScope(normWS, parentRec.WorkspacePath); err != nil {
		return taskRetryResult{}, false, "", err
	}

	parentFrozen, err := s.readSelection(ctx, parentRunID)
	if err != nil {
		return taskRetryResult{}, false, "", err
	}

	res := taskRetryResult{
		ParentRunID: parentRunID,
		TaskUID:     parentFrozen.TaskUID,
		Attempt:     parentFrozen.Attempt,
	}

	recordStopped := func(r taskRetryResult) (taskRetryResult, bool, string, error) {
		changed, _ := s.updateDispatchTakeoverState(ctx, parentRunID, taskTakeoverState{
			Status:          takeoverStatusStopped,
			Trigger:         req.effectiveTrigger(),
			ReviewID:        req.reviewID,
			Action:          r.Action,
			Reason:          r.Reason,
			StopReason:      r.StopReason,
			EscalationLevel: r.EscalationLevel,
			Counts:          r.Counts,
		})
		return r, changed, parentRec.WorkspacePath, nil
	}

	recordRetried := func(r taskRetryResult) (taskRetryResult, bool, string, error) {
		childID := ""
		if r.Record != nil {
			childID = r.Record.RunID
		}
		changed, _ := s.updateDispatchTakeoverState(ctx, parentRunID, taskTakeoverState{
			Status:          takeoverStatusRetried,
			Trigger:         req.effectiveTrigger(),
			ReviewID:        req.reviewID,
			Action:          r.Action,
			Reason:          r.Reason,
			ChildRunID:      childID,
			EscalationLevel: r.EscalationLevel,
			Counts:          r.Counts,
		})
		return r, changed, parentRec.WorkspacePath, nil
	}

	// 1. 取消优先：用户主动取消的运行一律不自动重跑或接管。
	if parentRec.Status == store.DispatchStatusCancelled {
		res.Action = api.RetryActionAbort
		res.Reason = api.AttributionCancelled
		res.Stopped = true
		res.StopReason = "父运行已取消，取消优先，不自动重试或接管"
		res.CountsTowardSample = false
		return recordStopped(res)
	}

	// 2. 只允许对终态记录发起新尝试。
	if api.TaskStatusActive(parentRec.Status) {
		res.Action = api.RetryActionNone
		res.Stopped = true
		res.StopReason = fmt.Sprintf("父运行仍处于活动状态（%s），只允许对终态记录发起接管", parentRec.Status)
		return res, false, parentRec.WorkspacePath, nil
	}

	// 3. 同一终态重复通知、并发手动重选与恢复至多产生一个子运行：先按 parentRunId 检查既有子运行，再按请求键兜底。
	if childRec, childFrozen, exists, childErr := s.findExistingChildRun(ctx, parentRunID); childErr != nil {
		return taskRetryResult{}, false, "", mapStoreError(childErr)
	} else if exists {
		return recordRetried(s.reuseExistingTakeover(ctx, res, childRec, childFrozen))
	}
	effectiveRequestID := req.RequestID
	if effectiveRequestID == "" {
		effectiveRequestID = retryRequestID(parentRunID)
	}
	if existing, findErr := s.findByRequestKey(ctx, parentRec.WorkspacePath, effectiveRequestID); findErr == nil {
		existingFrozen, _ := s.readSelection(ctx, existing.RunID)
		existingMeta := parseRetryMeta(existing.Metadata)
		if existingFrozen.ParentRunID != parentRunID && existingMeta.ParentRunID != parentRunID {
			return taskRetryResult{}, false, "", rpc.Conflict(fmt.Sprintf("请求键 %s 已用于其他运行 %s", effectiveRequestID, existing.RunID))
		}
		return recordRetried(s.reuseExistingTakeover(ctx, res, existing, existingFrozen))
	} else if !errors.Is(findErr, store.ErrNotFound) {
		return taskRetryResult{}, false, "", mapStoreError(findErr)
	}

	// 4. 历史回填/缺少选型快照的旧记录不得在自动或恢复路径启动任务。
	if req.isAutomatic() && (parentFrozen.SelectionMode == api.SelectionModeLegacy || parentFrozen.Selected == nil) {
		res.Action = api.RetryActionNone
		res.Stopped = true
		res.StopReason = "历史回填记录缺少有效选型快照，不自动接管"
		return recordStopped(res)
	}

	// 5. 读取父运行有效评价（未评价或已撤回时为 nil）。
	var review *store.TaskReview
	if rv, rvErr := s.d.db.TaskReviews().Effective(ctx, parentRunID); rvErr == nil {
		if !rv.Voided {
			rvCopy := rv
			review = &rvCopy
		}
	} else if !errors.Is(rvErr, store.ErrNotFound) {
		return taskRetryResult{}, false, "", mapStoreError(rvErr)
	}

	// 评价触发的自动返工须核对触发评价仍为当前有效主 Agent 评价，防止已被撤回或纠正后误触发。
	if req.trigger == retryTriggerAutoReview {
		if review == nil {
			res.Action = api.RetryActionNone
			res.Stopped = true
			res.StopReason = "触发返工的验收评价已撤回或不存在，停止自动接管"
			return recordStopped(res)
		}
		if review.IsUserCorrection || review.ReviewerKind != api.ReviewerKindMainAgent {
			res.Action = api.RetryActionNone
			res.Stopped = true
			res.StopReason = "当前有效评价为用户纠正或系统记录，不自动触发返工"
			return recordStopped(res)
		}
		if req.reviewID != "" && review.ReviewID != req.reviewID {
			res.Action = api.RetryActionNone
			res.Stopped = true
			res.StopReason = "触发返工的评价已被新修订替换，停止自动接管"
			return recordStopped(res)
		}
	}

	// 6. 归组任务历史，避免与尚存活动运行或更新运行重复执行，并汇总返工/换渠道/升档/总次数、运行链与已改内容。
	lineage, err := s.loadRetryLineage(ctx, parentRec, parentFrozen)
	if err != nil {
		return taskRetryResult{}, false, "", mapStoreError(err)
	}
	res.TaskUID = lineage.TaskUID
	res.Counts = lineage.Counts
	if lineage.ExistingChildRunID != "" {
		childRec, childErr := s.d.dispatches.Get(ctx, lineage.ExistingChildRunID)
		if childErr != nil {
			return taskRetryResult{}, false, "", mapDispatchGetError(childErr, lineage.ExistingChildRunID)
		}
		childFrozen, _ := s.readSelection(ctx, childRec.RunID)
		return recordRetried(s.reuseExistingTakeover(ctx, res, childRec, childFrozen))
	}
	if lineage.ActiveSiblingRunID != "" {
		res.Action = api.RetryActionNone
		res.Stopped = true
		res.StopReason = fmt.Sprintf("同一任务仍有尚存的活动运行（%s），避免重复执行", lineage.ActiveSiblingRunID)
		return recordStopped(res)
	}
	if req.isAutomatic() && lineage.LatestRunID != "" && lineage.LatestRunID != parentRunID {
		res.Action = api.RetryActionNone
		res.Stopped = true
		res.StopReason = fmt.Sprintf("同一任务已有更新的运行（%s），不再对旧运行自动接管", lineage.LatestRunID)
		return recordStopped(res)
	}

	// 7. 按实际原因判定补救动作与是否计入能力样本。
	cls := classifyRetryCause(parentRec, review, req)
	res.Action = cls.action
	res.Reason = cls.responsibility
	res.CountsTowardSample = cls.countsTowardSample

	// 渠道/限流/上游/取消/委派不清/工具故障不减少原模型能力分：
	// 若父运行尚无有效评价且属非模型外部原因，写入一条 grade=N、counts_toward_sample=false 的系统归因。
	if !cls.countsTowardSample && shouldRecordNonModelAttribution(cls.responsibility) && review == nil {
		s.recordNonModelAttribution(ctx, parentRec, cls.responsibility, cls.action, cls.detail)
	}

	if cls.stopped {
		res.Stopped = true
		res.StopReason = cls.stopReason
		return recordStopped(res)
	}

	// 重选仍受重试次数上限约束，策略不可读时使用内置上限。
	policy, err := s.loadCurrentSelectionPolicy(ctx)
	if err != nil || !policy.Enabled {
		policy = api.DefaultSelectionPolicyConfig()
	}
	if req.manual == nil && parentFrozen.ManualOverride && cls.action != api.RetryActionReworkSameTier {
		res.Action, res.Stopped, res.StopReason = api.RetryActionAbort, true, "用户已指定档位，不能自动换档"
		return recordStopped(res)
	}
	if stopReason := checkRetryCaps(policy.Retry, lineage.Counts, cls.action); stopReason != "" {
		res.Action = api.RetryActionAbort
		res.Stopped = true
		res.StopReason = stopReason
		return recordStopped(res)
	}

	// 9. 汇总接力上下文（运行链、已改内容、最新评价与原因）并构造提示词。
	handoffReview := review
	if handoffReview == nil {
		handoffReview = lineage.LatestReview
	}
	unfinished, modifiedFiles := extractUnfinishedAndFiles(parentRec, handoffReview, lineage, req)
	prompt := buildRetryPrompt(parentRec, parentFrozen, handoffReview, lineage, unfinished, modifiedFiles, req, cls)
	if utf8.RuneCountInString(prompt) > api.TaskMaxPromptLen {
		prompt = truncateRunes(prompt, api.TaskMaxPromptLen)
	}
	contract, err := taskExecutorContract(parentRec)
	if err != nil {
		return taskRetryResult{}, false, "", err
	}
	timeout := time.Duration(api.DefaultDispatchTimeoutSec) * time.Second
	timeoutSet := false
	switch {
	case req.TimeoutSec > 0:
		timeout = time.Duration(req.TimeoutSec) * time.Second
		timeoutSet = true
	case parentRec.TimeoutSec > 0:
		timeout = time.Duration(parentRec.TimeoutSec) * time.Second
		timeoutSet = true
	}
	origin := strings.TrimSpace(req.Origin)
	if origin == "" {
		if parentRec.Origin == store.DispatchOriginTool && taskSourceSessionID(parentRec.Metadata) != "" {
			origin = store.DispatchOriginTool
		} else {
			origin = store.DispatchOriginRPC
		}
	}

	plan := dispatchPlan{
		project:      parentRec.WorkspacePath,
		title:        parentRec.Title,
		listID:       parentRec.ListID,
		sliceID:      parentRec.SliceID,
		prompt:       prompt,
		origin:       origin,
		timeout:      timeout,
		timeoutSet:   timeoutSet,
		contract:     contract,
		resultMode:   contract.Mode(),
		resultSchema: contractResultSchema(contract),
	}

	// 10. 按原因执行重选（限流/渠道错误换路不升档，轻修原档，能力不足才按上限升档）。
	snap, escLevel, excludedKeys, excludedPools, stopReason, err := s.selectRetryTask(
		ctx, &plan, policy, parentRec, parentFrozen, lineage, cls, req.manual,
	)
	if err != nil {
		return taskRetryResult{}, false, "", err
	}
	res.EscalationLevel = escLevel
	res.ExcludedKeys = excludedKeys
	res.ExcludedPools = excludedPools
	res.Decision = snap
	if stopReason != "" {
		res.Action = api.RetryActionAbort
		res.Stopped = true
		res.StopReason = stopReason
		return recordStopped(res)
	}

	reviewRefID := ""
	if handoffReview != nil {
		reviewRefID = handoffReview.ReviewID
	}
	metaJSON, err := buildRetryMetadata(
		parentRec.Metadata, parentRunID, cls.action, cls.responsibility,
		escLevel, cls.countsTowardSample, excludedKeys, excludedPools,
		lineage.RunChain, modifiedFiles, reviewRefID, req.effectiveTrigger(),
	)
	if err != nil {
		return taskRetryResult{}, false, "", rpc.InternalError(err.Error())
	}
	plan.metadata = metaJSON

	// 保持任务标识并关联前序运行。
	plan.selection.frozen.TaskUID = lineage.TaskUID
	plan.selection.frozen.ParentRunID = parentRunID
	if plan.selection.frozen.TaskKind == "" {
		if parentRec.ListID != "" {
			plan.selection.frozen.TaskKind = api.TaskKindList
		} else {
			plan.selection.frozen.TaskKind = api.TaskKindStandalone
		}
	}
	if plan.selection.frozen.Delegation != nil {
		plan.selection.frozen.Delegation.Prompt = prompt
		plan.selection.frozen.Delegation.PromptHash = sha256Hex(prompt)
		size := len(prompt)
		plan.selection.frozen.Delegation.PromptBytes = &size
	}

	dreq := dispatchRequest{
		Project:     parentRec.WorkspacePath,
		Title:       plan.title,
		ListID:      plan.listID,
		SliceID:     plan.sliceID,
		TaskID:      plan.sliceID,
		TaskUID:     lineage.TaskUID,
		TaskKind:    plan.selection.frozen.TaskKind,
		ParentRunID: parentRunID,
		Prompt:      prompt,
		RequestID:   effectiveRequestID,
		Origin:      origin,
		Metadata:    metaJSON,
		TimeoutSec:  timeoutSeconds(timeout, timeoutSet),
		ResultMode:  plan.resultMode,
	}
	fingerprint, err := requestFingerprint(dreq)
	if err != nil {
		return taskRetryResult{}, false, "", rpc.InvalidParams(err.Error())
	}

	rec, created, err := s.reserveAndStart(ctx, plan, dreq, fingerprint)
	if err != nil {
		// 若子运行已在预留阶段持久化但启动失败，父运行指向该子运行以免滞留 pending。
		if childRec, childFrozen, exists, findErr := s.findExistingChildRun(ctx, parentRunID); findErr == nil && exists {
			reused := s.reuseExistingTakeover(ctx, res, childRec, childFrozen)
			reused.Reused = false
			_, _ = s.updateDispatchTakeoverState(ctx, parentRunID, taskTakeoverState{
				Status:          takeoverStatusRetried,
				Trigger:         req.effectiveTrigger(),
				ReviewID:        req.reviewID,
				Action:          reused.Action,
				Reason:          reused.Reason,
				ChildRunID:      childRec.RunID,
				EscalationLevel: reused.EscalationLevel,
				Counts:          res.Counts,
			})
		} else {
			_, _ = s.updateDispatchTakeoverState(ctx, parentRunID, taskTakeoverState{
				Status:          takeoverStatusStopped,
				Trigger:         req.effectiveTrigger(),
				ReviewID:        req.reviewID,
				Action:          api.RetryActionAbort,
				Reason:          cls.responsibility,
				StopReason:      "启动接管运行失败：" + err.Error(),
				EscalationLevel: escLevel,
				Counts:          res.Counts,
			})
		}
		return taskRetryResult{}, false, parentRec.WorkspacePath, err
	}
	taskRec := dispatchToTaskRecord(rec, !created)
	s.attachTaskReview(ctx, &taskRec)
	res.Retried = true
	res.Reused = !created
	res.Attempt = rec.Attempt
	res.Record = &taskRec
	res.Decision = rec.Decision
	return recordRetried(res)
}

func (s *dispatchService) reuseExistingTakeover(ctx context.Context, res taskRetryResult, childRec store.Dispatch, childFrozen frozenSelection) taskRetryResult {
	taskRec := toTaskRecord(childRec, readResultJSON(childRec.ResultPath), true)
	taskRec.TaskUID = childFrozen.TaskUID
	taskRec.TaskKind = childFrozen.TaskKind
	taskRec.TaskID = childRec.SliceID
	taskRec.ParentRunID = childFrozen.ParentRunID
	taskRec.Attempt = childFrozen.Attempt
	taskRec.SelectionMode = childFrozen.SelectionMode
	if childFrozen.Selected != nil {
		taskRec.Decision = &childFrozen.SelectionDecisionSnapshot
		taskRec.ModelFamily = childFrozen.Selected.ModelFamily
		taskRec.ModelVersion = childFrozen.Selected.Version
	}
	s.attachTaskReview(ctx, &taskRec)
	if meta := parseRetryMeta(childRec.Metadata); meta.Action != "" {
		res.Action = meta.Action
		res.Reason = meta.Reason
		res.EscalationLevel = meta.EscalationLevel
		res.CountsTowardSample = meta.CountsTowardSample
		res.ExcludedKeys = meta.ExcludedKeys
		res.ExcludedPools = meta.ExcludedPools
	}
	res.Retried = true
	res.Reused = true
	res.Stopped = false
	res.Attempt = childFrozen.Attempt
	res.Record = &taskRec
	res.Decision = taskRec.Decision
	return res
}

// attachTaskReview 为 TaskRecord 补充当前有效评价摘要，保留最新评价与交付状态。
func (s *dispatchService) attachTaskReview(ctx context.Context, item *api.TaskRecord) {
	if s.d == nil || s.d.db == nil || item == nil || item.RunID == "" {
		return
	}
	rv, err := s.d.db.TaskReviews().Effective(ctx, item.RunID)
	if err != nil {
		return
	}
	rec := toReviewRecord(rv)
	item.DeliveryStatus = rec.DeliveryStatus
	item.ReviewStatus = rec.ReviewStatus
	item.ReviewGrade = rec.Grade
	item.LatestReview = &rec
}

// attachDispatchReview 为 DispatchRecord 补充当前有效评价摘要。
func (s *dispatchService) attachDispatchReview(ctx context.Context, item *api.DispatchRecord) {
	if s.d == nil || s.d.db == nil || item == nil || item.RunID == "" {
		return
	}
	rv, err := s.d.db.TaskReviews().Effective(ctx, item.RunID)
	if err != nil {
		return
	}
	rec := toReviewRecord(rv)
	item.DeliveryStatus = rec.DeliveryStatus
	item.ReviewStatus = rec.ReviewStatus
	item.ReviewGrade = rec.Grade
	item.LatestReview = &rec
}

// publishDecisionChanged 在自动接管、恢复或手动重选产生新运行后发布决策与档案变更事件。
func (s *dispatchService) publishDecisionChanged(runID, taskUID, workspacePath, action string, snap *api.SelectionDecisionSnapshot) {
	if s.d == nil || s.d.bus == nil || strings.TrimSpace(runID) == "" {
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

func (s *dispatchService) isStopping() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stopped
}

func (s *dispatchService) isTakeoverInFlight(parentRunID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.takeoverInFlight[parentRunID]
	return ok
}

// prepareTerminalTakeover 在失败终态事务提交后、唤醒等待方前评估是否应进入自动接管：
// 排除用户主动取消、历史回填、服务关闭与已有子运行，记录 pending 状态确保重启可续跑、等待方不提前返回。
func (s *dispatchService) prepareTerminalTakeover(ctx context.Context, rec store.Dispatch, trigger string) bool {
	if s.d == nil || s.selectionDB == nil || s.isStopping() {
		return false
	}
	if rec.Status != store.DispatchStatusFailed && rec.Status != store.DispatchStatusTimeout {
		return false
	}
	frozen, err := s.readSelection(ctx, rec.RunID)
	if err != nil || frozen.SelectionMode == api.SelectionModeLegacy || frozen.Selected == nil {
		return false
	}
	if _, _, exists, findErr := s.findExistingChildRun(ctx, rec.RunID); findErr == nil && exists {
		return false
	}
	if cur := parseTakeoverState(rec.Metadata); (cur.Status == takeoverStatusRetried && cur.ChildRunID != "") ||
		(cur.Status == takeoverStatusStopped && cur.Trigger == trigger) {
		return false
	}
	changed, err := s.updateDispatchTakeoverState(ctx, rec.RunID, taskTakeoverState{
		Status:      takeoverStatusPending,
		Trigger:     trigger,
		RequestedAt: time.Now().UnixMilli(),
	})
	if err != nil {
		s.logger.Warn("记录待接管状态失败", "run", rec.RunID, "trigger", trigger, "err", err)
		return false
	}
	return changed || parseTakeoverState(rec.Metadata).Status == takeoverStatusPending
}

// launchAutoTakeover 异步执行自动接管：按 parentRunId 去重并发协程并纳入 Stop 等待组。
func (s *dispatchService) launchAutoTakeover(req taskRetryRequest) {
	parentRunID := strings.TrimSpace(req.ParentRunID)
	if parentRunID == "" {
		return
	}
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	if s.takeoverInFlight == nil {
		s.takeoverInFlight = make(map[string]struct{})
	}
	if _, busy := s.takeoverInFlight[parentRunID]; busy {
		s.mu.Unlock()
		return
	}
	s.takeoverInFlight[parentRunID] = struct{}{}
	s.takeoverWG.Add(1)
	s.mu.Unlock()

	go func() {
		defer s.takeoverWG.Done()
		defer func() {
			s.mu.Lock()
			delete(s.takeoverInFlight, parentRunID)
			s.mu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), autoTakeoverTimeout)
		defer cancel()
		if _, err := s.executeAutoTakeover(ctx, req); err != nil {
			s.logger.Warn("自动接管任务失败", "parentRunId", parentRunID, "trigger", req.trigger, "err", err)
		}
	}()
}

// executeAutoTakeover 同步执行一次受保护的自动接管（供评价提交后触发与重启恢复调用）：
// 若发生未预期错误且服务未关闭，将父运行从 pending 置为 stopped 并唤醒等待方，避免挂死。
func (s *dispatchService) executeAutoTakeover(ctx context.Context, req taskRetryRequest) (taskRetryResult, error) {
	parentRunID := strings.TrimSpace(req.ParentRunID)
	if parentRunID == "" || s.isStopping() {
		return taskRetryResult{}, nil
	}
	res, err := s.retryTask(ctx, req)
	if err != nil {
		if !s.isStopping() {
			if changed, _ := s.updateDispatchTakeoverState(context.WithoutCancel(ctx), parentRunID, taskTakeoverState{
				Status:     takeoverStatusStopped,
				Trigger:    req.effectiveTrigger(),
				ReviewID:   req.reviewID,
				Action:     api.RetryActionAbort,
				StopReason: "自动接管失败：" + err.Error(),
			}); changed {
				if latest, getErr := s.d.dispatches.Get(context.WithoutCancel(ctx), parentRunID); getErr == nil {
					s.publishTaskUpdated(latest)
				}
			}
			s.notifyWaiters(parentRunID)
		}
		return taskRetryResult{}, err
	}
	return res, nil
}

func dispatchToTaskRecord(d api.DispatchRecord, reused bool) api.TaskRecord {
	return api.TaskRecord{
		RunID:          d.RunID,
		TaskKey:        d.TaskKey,
		WorkspacePath:  d.WorkspacePath,
		ListID:         d.ListID,
		SliceID:        d.SliceID,
		Title:          d.Title,
		Tier:           d.Tier,
		SessionID:      d.SessionID,
		LogPath:        d.LogPath,
		ResultPath:     d.ResultPath,
		Status:         d.Status,
		ExitCode:       d.ExitCode,
		FilesChanged:   d.FilesChanged,
		ResultStatus:   d.ResultStatus,
		ErrorMessage:   d.ErrorMessage,
		StartedAt:      d.StartedAt,
		FinishedAt:     d.FinishedAt,
		ElapsedSec:     d.ElapsedSec,
		ResultJSON:     d.ResultJSON,
		RequestID:      d.RequestID,
		Origin:         d.Origin,
		Executor:       d.Executor,
		Metadata:       d.Metadata,
		Seq:            d.Seq,
		Reused:         reused,
		TaskUID:        d.TaskUID,
		TaskKind:       d.TaskKind,
		TaskID:         d.TaskID,
		ParentRunID:    d.ParentRunID,
		Attempt:        d.Attempt,
		SelectionMode:  d.SelectionMode,
		Decision:       d.Decision,
		DeliveryStatus: d.DeliveryStatus,
		ReviewStatus:   d.ReviewStatus,
		ReviewGrade:    d.ReviewGrade,
		LatestReview:   d.LatestReview,
	}
}

func (s *dispatchService) loadCurrentSelectionPolicy(ctx context.Context) (api.SelectionPolicyConfig, error) {
	version, err := s.d.db.SelectionPolicies().GetPolicy(ctx, 0)
	if err != nil {
		return api.SelectionPolicyConfig{}, mapStoreError(err)
	}
	return decodePolicy(version)
}

// selectRetryTask 执行与原因匹配的重选策略：
// - switch_channel：排除失败渠道/候选，不提高能力门槛；
// - rework_same_tier：保持原档位（若仍就绪）且不提高能力门槛；
// - escalate_tier：仅在能力不足时提高升档级别并校验超额幅度与不自动降级规则。
func (s *dispatchService) selectRetryTask(
	ctx context.Context,
	plan *dispatchPlan,
	policy api.SelectionPolicyConfig,
	parentRec store.Dispatch,
	parentFrozen frozenSelection,
	lineage taskRetryLineage,
	cls retryClassification,
	manual *desktopChoice,
) (*api.SelectionDecisionSnapshot, int, []string, []string, string, error) {
	profiles, err := s.d.db.SelectionPolicies().ListCostProfiles(ctx, 0)
	if err != nil {
		profiles = nil
	}
	candidates, templates, err := s.selectionCatalog(ctx, profiles, policy)
	if err != nil {
		return nil, 0, nil, nil, "", err
	}
	_, records, now, err := s.loadSelectionFeedbackAt(ctx, store.SelectionSampleQuery{})
	if err != nil {
		records = nil
		now = time.Now().UnixMilli()
	}

	facts := retryFacts(parentFrozen, parentRec)
	escLevel := lineage.MaxEscalationLevel
	var excludeKeys []string
	var excludePools []string

	switch cls.action {
	case api.RetryActionSwitchChannel:
		// 限流或渠道异常：不提高能力要求，仅排除已限流/失败渠道与候选。
		excludeKeys = appendUniqueStrings(excludeKeys, lineage.RateLimitedKeys...)
		excludePools = appendUniqueStrings(excludePools, lineage.RateLimitedPools...)
		if parentFrozen.Selected != nil {
			excludeKeys = appendUniqueStrings(excludeKeys, selection.CandidateKeyString(*parentFrozen.Selected))
			if shouldExcludePool(*parentFrozen.Selected) {
				excludePools = appendUniqueStrings(excludePools, selection.CandidatePoolKey(*parentFrozen.Selected, ""))
			}
		}
	case api.RetryActionEscalateTier:
		// 能力不足方可升档，受 MaxEscalations 约束，排除已因能力失败的候选。
		escLevel = lineage.MaxEscalationLevel + 1
		if policy.Retry.MaxEscalations > 0 && escLevel > policy.Retry.MaxEscalations {
			escLevel = policy.Retry.MaxEscalations
		}
		excludeKeys = appendUniqueStrings(excludeKeys, lineage.CapabilityFailedKeys...)
		if parentFrozen.Selected != nil {
			excludeKeys = appendUniqueStrings(excludeKeys, selection.CandidateKeyString(*parentFrozen.Selected))
		}
	case api.RetryActionReworkSameTier:
		// 原档返工：保持当前门槛与原候选。
	}

	result, err := selection.EvaluateWithFeedback(selection.EvaluateRequest{
		Policy:               policy,
		Facts:                facts,
		Candidates:           candidates,
		EscalationLevel:      escLevel,
		ExcludeCandidateKeys: excludeKeys,
		ExcludePools:         excludePools,
		DecidedAt:            now,
		AsOfMs:               now,
	}, records)
	if err != nil {
		return nil, escLevel, excludeKeys, excludePools, "", rpc.InvalidConfig(err.Error())
	}

	snap := result.Snapshot
	snap.TaskUID = lineage.TaskUID

	if manual != nil {
		applyDesktopChoice(&snap, *manual)
	} else {
		switch cls.action {
		case api.RetryActionReworkSameTier:
			if parentFrozen.Selected != nil {
				selected, detail := pickExactCandidate(snap.Candidates, *parentFrozen.Selected)
				if selected == nil {
					snap.Selected, snap.SelectedBaseScore, snap.SelectedDelta, snap.SelectedFinalScore, snap.SelectedCost = nil, nil, nil, nil, nil
					snap.NoCandidateReason = detail
					snap.Reason = detail
					return &snap, escLevel, excludeKeys, excludePools, "原档位当前不可用，无法原档返工：" + detail, nil
				}
				applySelectedCandidate(&snap, selected, "原档返工："+cls.detail)
				if parentFrozen.ManualOverride {
					snap.ManualOverride, snap.SelectionMode = true, parentFrozen.SelectionMode
					snap.Authorized, snap.AuthSource, snap.AuthNote = parentFrozen.Authorized, parentFrozen.AuthSource, parentFrozen.AuthNote
				}
			} else if snap.Selected == nil {
				return &snap, escLevel, excludeKeys, excludePools, "无合格候选可执行返工：" + snap.NoCandidateReason, nil
			}
		case api.RetryActionSwitchChannel:
			if snap.Selected == nil {
				reason := "无可用备用渠道，停止重选"
				if snap.NoCandidateReason != "" {
					reason += "：" + snap.NoCandidateReason
				}
				return &snap, escLevel, excludeKeys, excludePools, reason, nil
			}
			snap.Reason = "限流/渠道异常切换可用渠道（未提高能力要求）：" + snap.Reason
		case api.RetryActionEscalateTier:
			if snap.Selected == nil {
				reason := "无满足升档与超额限制的候选，停止重选"
				if snap.NoCandidateReason != "" {
					reason += "：" + snap.NoCandidateReason
				}
				return &snap, escLevel, excludeKeys, excludePools, reason, nil
			}
			if !policy.Retry.AllowAutoDowngrade && parentFrozen.SelectedFinalScore != nil && snap.SelectedFinalScore != nil {
				if *snap.SelectedFinalScore+retryFloatEpsilon < *parentFrozen.SelectedFinalScore {
					msg := fmt.Sprintf("升档候选得分 %.2f 低于原档 %.2f，策略禁止自动降级", *snap.SelectedFinalScore, *parentFrozen.SelectedFinalScore)
					snap.Selected, snap.SelectedBaseScore, snap.SelectedDelta, snap.SelectedFinalScore, snap.SelectedCost = nil, nil, nil, nil, nil
					snap.NoCandidateReason, snap.Reason = msg, msg
					return &snap, escLevel, excludeKeys, excludePools, msg, nil
				}
			}
			snap.Reason = "能力不足升档重选：" + snap.Reason
		}
	}

	if snap.Selected == nil {
		return &snap, escLevel, excludeKeys, excludePools, firstNonEmptyText(snap.NoCandidateReason, "无合格候选"), nil
	}

	// 严格校验超额幅度上限（相对成本不得超过单任务预算 * (1 + MaxBudgetOverrunRatio) 或基准总量）。
	maxAllowed := effectiveRetryBudgetCap(result.Requirements, policy)
	if snap.SelectedCost != nil && snap.SelectedCost.Amount != nil && *snap.SelectedCost.Amount > maxAllowed+retryFloatEpsilon {
		msg := fmt.Sprintf("候选成本 %.2f 超出策略允许上限 %.2f（超额幅度限制）", *snap.SelectedCost.Amount, maxAllowed)
		snap.Selected, snap.SelectedBaseScore, snap.SelectedDelta, snap.SelectedFinalScore, snap.SelectedCost = nil, nil, nil, nil, nil
		snap.NoCandidateReason, snap.Reason = msg, msg
		return &snap, escLevel, excludeKeys, excludePools, msg, nil
	}

	key := *snap.Selected
	plan.executor, plan.tier, plan.coord = key.Executor, key.TierName, key.Coord
	plan.modelID, plan.reasoning = key.ModelID, key.Reasoning
	if plan.executor == dispatchExecutorSelf {
		plan.modelSource = store.ModelSourceTier
	}
	plan.template = templates[key.Executor]
	plan.logFormat = logFormatOf(plan.template, plan.executor != dispatchExecutorSelf)

	delegation := cloneDelegation(parentFrozen.Delegation)
	delegation.CapturedAt = now
	kind := parentFrozen.TaskKind
	if kind == "" {
		if plan.listID != "" {
			kind = api.TaskKindList
		} else {
			kind = api.TaskKindStandalone
		}
	}
	plan.selection = &taskSelection{
		policy: policy,
		inputs: candidates,
		frozen: frozenSelection{
			SelectionDecisionSnapshot: snap,
			Delegation:                delegation,
			TaskKind:                  kind,
			ParentRunID:               parentRec.RunID,
		},
	}
	if plan.executor != dispatchExecutorSelf {
		plan.selection.frozen.TemplateHash = externalTemplateHash(plan.template)
	}
	return &snap, escLevel, excludeKeys, excludePools, "", nil
}

func effectiveRetryBudgetCap(reqs selection.RequirementBreakdown, policy api.SelectionPolicyConfig) float64 {
	overrun := math.Max(0, policy.Retry.MaxBudgetOverrunRatio)
	capVal := reqs.Budget * (1.0 + overrun)
	if reqs.EscalationCap > 0 && reqs.EscalationCap < capVal {
		capVal = reqs.EscalationCap
	}
	if policy.BaselineTotal > 0 && capVal > policy.BaselineTotal {
		capVal = policy.BaselineTotal
	}
	return capVal
}

func pickExactCandidate(candidates []api.CandidateDecision, want api.ModelCandidateKey) (*api.CandidateDecision, string) {
	wantKey := selection.CandidateKeyString(want)
	var target *api.CandidateDecision
	for i := range candidates {
		if selection.CandidateKeyString(candidates[i].Candidate) == wantKey {
			target = &candidates[i]
			break
		}
	}
	if target == nil && want.Coord != "" {
		for i := range candidates {
			k := candidates[i].Candidate
			if k.Executor == want.Executor && k.TierName == want.TierName && k.Coord == want.Coord &&
				k.Provider == want.Provider && k.AccountID == want.AccountID {
				target = &candidates[i]
				break
			}
		}
	}
	if target == nil {
		return nil, fmt.Sprintf("未在目录中找到原档位 %s", selection.CandidateDisplayName(want))
	}
	if target.Readiness != selection.ReadinessReady {
		return nil, fmt.Sprintf("档位 %s 当前未就绪（%s）", selection.CandidateDisplayName(target.Candidate), target.Readiness)
	}
	for _, r := range target.ExcludedReasons {
		switch r {
		case api.ExclusionReasonNotReady, api.ExclusionReasonDisabled, api.ExclusionReasonStopped,
			api.ExclusionReasonMissingCapability, api.ExclusionReasonExcludedByPolicy, api.ExclusionReasonRateLimited:
			detail := strings.Join(target.ExclusionDetails, "；")
			if detail == "" {
				detail = r
			}
			return nil, detail
		}
	}
	return target, ""
}

func applySelectedCandidate(snap *api.SelectionDecisionSnapshot, c *api.CandidateDecision, reason string) {
	keyCopy := c.Candidate
	costCopy := c.Cost
	snap.Selected = &keyCopy
	snap.SelectedCost = &costCopy
	snap.SelectedBaseScore = c.BaseScore
	snap.SelectedFinalScore = c.FinalScore
	snap.SelectedDelta = nil
	if c.Correction != nil {
		delta := c.Correction.Delta
		snap.SelectedDelta = &delta
	}
	snap.NoCandidateReason = ""
	snap.Reason = reason
}

func shouldExcludePool(k api.ModelCandidateKey) bool {
	return strings.TrimSpace(k.Provider) != "" || strings.TrimSpace(k.AccountID) != ""
}

func retryFacts(parentFrozen frozenSelection, parentRec store.Dispatch) api.TaskFacts {
	if parentFrozen.TaskFactsSnapshot != nil {
		return *parentFrozen.TaskFactsSnapshot
	}
	return api.TaskFacts{
		DelegationNote: parentRec.Title,
	}
}

func cloneDelegation(src *api.DelegationSnapshot) *api.DelegationSnapshot {
	if src == nil {
		return &api.DelegationSnapshot{}
	}
	cp := *src
	cp.TechStack = slices.Clone(src.TechStack)
	cp.FilesScope = slices.Clone(src.FilesScope)
	cp.ReadFiles = slices.Clone(src.ReadFiles)
	cp.Dependencies = slices.Clone(src.Dependencies)
	cp.Acceptance = slices.Clone(src.Acceptance)
	return &cp
}

func checkRetryCaps(policy api.RetryEscalationPolicy, counts taskRetryCounts, action string) string {
	if policy.MaxTotalAttempts > 0 && counts.TotalAttempts >= policy.MaxTotalAttempts {
		return fmt.Sprintf("已达总尝试上限（%d/%d），停止重选", counts.TotalAttempts, policy.MaxTotalAttempts)
	}
	switch action {
	case api.RetryActionReworkSameTier:
		if counts.ReworkSameTier >= policy.MaxReworkSameTier {
			return fmt.Sprintf("已达原档返工上限（%d/%d），停止重选", counts.ReworkSameTier, policy.MaxReworkSameTier)
		}
	case api.RetryActionSwitchChannel:
		if counts.ChannelSwitches >= policy.MaxChannelSwitches {
			return fmt.Sprintf("已达换渠道上限（%d/%d），停止重选", counts.ChannelSwitches, policy.MaxChannelSwitches)
		}
	case api.RetryActionEscalateTier:
		if counts.Escalations >= policy.MaxEscalations {
			return fmt.Sprintf("已达升档上限（%d/%d），停止重选", counts.Escalations, policy.MaxEscalations)
		}
	}
	return ""
}

func classifyRetryCause(parentRec store.Dispatch, review *store.TaskReview, req taskRetryRequest) retryClassification {
	reqAction := strings.ToLower(strings.TrimSpace(req.Action))
	reqResp := strings.ToLower(strings.TrimSpace(req.Responsibility))
	reqReason := strings.TrimSpace(req.Reason)
	errText := strings.TrimSpace(parentRec.ErrorMessage)

	reviewResp := ""
	reviewRem := ""
	reviewGrade := ""
	reviewDelivery := ""
	reviewSummary := ""
	if review != nil {
		reviewResp = strings.ToLower(strings.TrimSpace(review.Responsibility))
		reviewRem = strings.ToLower(strings.TrimSpace(review.Remediation))
		reviewGrade = strings.ToUpper(strings.TrimSpace(review.Grade))
		reviewDelivery = strings.ToLower(strings.TrimSpace(review.DeliveryStatus))
		reviewSummary = strings.TrimSpace(review.Summary)
	}

	// 1. 取消优先与显式终止/人工接管。
	if reqResp == api.AttributionCancelled || reviewResp == api.AttributionCancelled || isCancelSignal(reqReason) {
		return retryClassification{
			action:             api.RetryActionAbort,
			responsibility:     api.AttributionCancelled,
			detail:             firstNonEmptyRetry(reqReason, reviewSummary, "任务已取消"),
			stopReason:         "任务已取消，取消优先，不自动重试或接管",
			stopped:            true,
			countsTowardSample: false,
		}
	}
	if reqAction == api.RetryActionAbort || (reqAction == "" && reviewRem == api.RetryActionAbort) {
		detail := firstNonEmptyRetry(reqReason, reviewSummary, "已按要求终止重试")
		return retryClassification{
			action:             api.RetryActionAbort,
			responsibility:     firstNonEmptyRetry(reqResp, reviewResp, api.AttributionUnknown),
			detail:             detail,
			stopReason:         detail,
			stopped:            true,
			countsTowardSample: false,
		}
	}
	if reqAction == api.RetryActionManualTakeover || (reqAction == "" && reviewRem == api.RetryActionManualTakeover) {
		detail := firstNonEmptyRetry(reqReason, reviewSummary, "已停止自动重选，等待人工接管")
		return retryClassification{
			action:             api.RetryActionManualTakeover,
			responsibility:     firstNonEmptyRetry(reqResp, reviewResp, api.AttributionUnknown),
			detail:             detail,
			stopReason:         detail,
			stopped:            true,
			countsTowardSample: false,
		}
	}

	// 2. 委派不清、需求问题或依赖异常：退回主 Agent，不启动新运行。
	if reqResp == api.AttributionSpec || reqAction == api.RetryActionReturnSpec ||
		(reqAction == "" && (reviewResp == api.AttributionSpec || reviewRem == api.RetryActionReturnSpec)) ||
		isSpecOrDependencyError(reqReason) ||
		(reqAction == "" && review == nil && isSpecOrDependencyError(errText)) {
		detail := firstNonEmptyRetry(reqReason, reviewSummary, errText, "委派说明不清或依赖异常")
		return retryClassification{
			action:             api.RetryActionReturnSpec,
			responsibility:     api.AttributionSpec,
			detail:             detail,
			stopReason:         "委派不清或依赖异常，退回主 Agent 补齐：" + detail,
			stopped:            true,
			countsTowardSample: false,
		}
	}

	// 3. 限流、额度耗尽、账号不可用或上游渠道异常：换路不升档，不减少原模型能力分。
	if reqResp == api.AttributionRateLimit || reqResp == api.AttributionUpstream ||
		reqAction == api.RetryActionSwitchChannel ||
		(reqAction == "" && (reviewResp == api.AttributionRateLimit || reviewResp == api.AttributionUpstream || reviewRem == api.RetryActionSwitchChannel)) ||
		isRateLimitOrChannelError(reqReason) ||
		(reqAction == "" && review == nil && isRateLimitOrChannelError(errText)) {
		resp := api.AttributionRateLimit
		if reqResp == api.AttributionUpstream || (reqResp == "" && reviewResp == api.AttributionUpstream) ||
			(reqResp == "" && reviewResp == "" && (isUpstreamOnlyError(reqReason) || isUpstreamOnlyError(errText))) {
			resp = api.AttributionUpstream
		}
		return retryClassification{
			action:             api.RetryActionSwitchChannel,
			responsibility:     resp,
			detail:             firstNonEmptyRetry(reqReason, reviewSummary, errText, "限流或渠道异常"),
			countsTowardSample: false,
		}
	}

	// 4. 明确要求轻修/原档返工优先于能力升档（避免 partial 交付落 E 级时被误升档）。
	if reqAction == api.RetryActionReworkSameTier || (reqAction == "" && reviewRem == api.RetryActionReworkSameTier) {
		resp := firstNonEmptyRetry(reqResp, reviewResp, api.AttributionModel)
		return retryClassification{
			action:             api.RetryActionReworkSameTier,
			responsibility:     resp,
			detail:             firstNonEmptyRetry(reqReason, reviewSummary, "轻微缺陷或未完全交付，按策略原档返工"),
			countsTowardSample: resp == api.AttributionModel,
		}
	}

	// 5. 能力不足方可升档。
	if reqAction == api.RetryActionEscalateTier ||
		(reqAction == "" && reviewRem == api.RetryActionEscalateTier) ||
		(reqAction == "" && reviewResp == api.AttributionModel && reviewDelivery != api.DeliveryOutcomePartial && (reviewGrade == api.ReviewGradeD || reviewGrade == api.ReviewGradeE)) ||
		isCapabilitySignal(reqReason) ||
		(reqAction == "" && review == nil && isCapabilitySignal(errText)) {
		return retryClassification{
			action:             api.RetryActionEscalateTier,
			responsibility:     api.AttributionModel,
			detail:             firstNonEmptyRetry(reqReason, reviewSummary, errText, "模型能力不足，需要升档重选"),
			countsTowardSample: true,
		}
	}

	// 6. 轻微缺陷（B/C 级或部分交付）：原档返工。
	if reviewGrade == api.ReviewGradeB || reviewGrade == api.ReviewGradeC ||
		reviewDelivery == api.DeliveryOutcomePartial ||
		parentRec.ResultStatus == api.DeliveryOutcomePartial {
		resp := firstNonEmptyRetry(reqResp, reviewResp, api.AttributionModel)
		return retryClassification{
			action:             api.RetryActionReworkSameTier,
			responsibility:     resp,
			detail:             firstNonEmptyRetry(reqReason, reviewSummary, "轻微缺陷或未完全交付，按策略原档返工"),
			countsTowardSample: resp == api.AttributionModel,
		}
	}

	// 7. 工具故障、环境中断或超时：不 penalize 模型能力，允许在返工额度内原档重试。
	if reqResp == api.AttributionTooling || reviewResp == api.AttributionTooling ||
		reqResp == api.AttributionTimeout || reviewResp == api.AttributionTimeout ||
		parentRec.Status == store.DispatchStatusTimeout || strings.Contains(errText, "服务中断") {
		resp := api.AttributionTooling
		if reqResp == api.AttributionTimeout || reviewResp == api.AttributionTimeout || parentRec.Status == store.DispatchStatusTimeout {
			resp = api.AttributionTimeout
		}
		return retryClassification{
			action:             api.RetryActionReworkSameTier,
			responsibility:     resp,
			detail:             firstNonEmptyRetry(reqReason, reviewSummary, errText, "执行超时或环境中断"),
			countsTowardSample: false,
		}
	}

	// 8. 未显式分类的失败：缺省原档重试，不擅自升档。
	if parentRec.Status == store.DispatchStatusFailed {
		return retryClassification{
			action:             api.RetryActionReworkSameTier,
			responsibility:     firstNonEmptyRetry(reqResp, reviewResp, api.AttributionUnknown),
			detail:             firstNonEmptyRetry(reqReason, reviewSummary, errText, "执行失败，按原档重试"),
			countsTowardSample: false,
		}
	}

	// 9. 已完成且无缺陷/返工信号。
	if parentRec.Status == store.DispatchStatusDone && (parentRec.ResultStatus == api.DeliveryOutcomeDone || parentRec.ResultStatus == "") {
		return retryClassification{
			action:             api.RetryActionNone,
			detail:             "任务已完成交付",
			stopReason:         "任务已完成交付，无需重试或重选",
			stopped:            true,
			countsTowardSample: false,
		}
	}

	return retryClassification{
		action:             api.RetryActionReworkSameTier,
		responsibility:     firstNonEmptyRetry(reqResp, reviewResp, api.AttributionUnknown),
		detail:             firstNonEmptyRetry(reqReason, reviewSummary, errText, "按原档重试"),
		countsTowardSample: false,
	}
}

func shouldRecordNonModelAttribution(responsibility string) bool {
	switch responsibility {
	case api.AttributionRateLimit, api.AttributionUpstream, api.AttributionCancelled,
		api.AttributionSpec, api.AttributionTimeout, api.AttributionTooling:
		return true
	default:
		return false
	}
}

// recordNonModelAttribution 为非模型外部原因记录 grade=N、counts_toward_sample=false 的系统归因，
// 保证渠道异常/限流/额度耗尽绝不会减少原模型能力分；幂等键按 parentRunId 固定。
func (s *dispatchService) recordNonModelAttribution(ctx context.Context, parentRec store.Dispatch, responsibility, action, detail string) {
	delivery := api.DeliveryOutcomeFailed
	if parentRec.ResultStatus == api.DeliveryOutcomeBlocked || parentRec.ResultStatus == api.DeliveryOutcomePartial {
		delivery = parentRec.ResultStatus
	}
	_, _, err := s.d.db.TaskReviews().Submit(ctx, store.TaskReviewInput{
		RunID:          parentRec.RunID,
		WorkspacePath:  parentRec.WorkspacePath,
		IdempotencyKey: "retry-attr:" + parentRec.RunID,
		DeliveryStatus: delivery,
		Responsibility: responsibility,
		Remediation:    action,
		ReviewerKind:   api.ReviewerKindSystem,
		ReviewerID:     "task-retry",
		Summary:        detail,
	})
	if err != nil {
		s.logger.Warn("写入非模型归因记录失败", "run", parentRec.RunID, "responsibility", responsibility, "err", err)
	}
}

// findExistingChildRun 检查某条父运行是否已产生过接管/重试子运行（持久化查重，重启后依然幂等）。
func (s *dispatchService) findExistingChildRun(ctx context.Context, parentRunID string) (store.Dispatch, frozenSelection, bool, error) {
	if s.selectionDB == nil || strings.TrimSpace(parentRunID) == "" {
		return store.Dispatch{}, frozenSelection{}, false, nil
	}
	var childRunID string
	err := s.selectionDB.QueryRowContext(ctx,
		`SELECT run_id FROM archive_decisions
		 WHERE revision = 0 AND policy_version <> ''
		   AND json_extract(chosen_json, '$.parentRunId') = ?
		 ORDER BY recorded_at ASC, run_id ASC LIMIT 1`,
		parentRunID).Scan(&childRunID)
	if errors.Is(err, sql.ErrNoRows) {
		err = s.selectionDB.QueryRowContext(ctx,
			`SELECT run_id FROM dispatches
			 WHERE json_extract(metadata, '$.retryParentRunId') = ?
			 ORDER BY started_at ASC, run_id ASC LIMIT 1`,
			parentRunID).Scan(&childRunID)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return store.Dispatch{}, frozenSelection{}, false, nil
	}
	if err != nil {
		return store.Dispatch{}, frozenSelection{}, false, err
	}
	rec, err := s.d.dispatches.Get(ctx, childRunID)
	if err != nil {
		return store.Dispatch{}, frozenSelection{}, false, err
	}
	frozen, err := s.readSelection(ctx, childRunID)
	if err != nil {
		return store.Dispatch{}, frozenSelection{}, false, err
	}
	return rec, frozen, true, nil
}

// resolveRunChainLeaf 沿 parentRunId -> childRunId 链追踪到最新末端运行，并返回途经的完整运行 ID 链。
func (s *dispatchService) resolveRunChainLeaf(ctx context.Context, startRunID string) (store.Dispatch, []string, error) {
	rec, err := s.d.dispatches.Get(ctx, startRunID)
	if err != nil {
		return store.Dispatch{}, nil, err
	}
	chain := []string{rec.RunID}
	seen := map[string]struct{}{rec.RunID: {}}
	cur := rec
	for hop := 0; hop < retryMaxChainHops; hop++ {
		childRec, _, exists, findErr := s.findExistingChildRun(ctx, cur.RunID)
		if findErr != nil || !exists {
			break
		}
		if _, dup := seen[childRec.RunID]; dup {
			break
		}
		seen[childRec.RunID] = struct{}{}
		chain = append(chain, childRec.RunID)
		cur = childRec
	}
	return cur, chain, nil
}

func (s *dispatchService) loadRetryLineage(ctx context.Context, parentRec store.Dispatch, parentFrozen frozenSelection) (taskRetryLineage, error) {
	out := taskRetryLineage{TaskUID: parentFrozen.TaskUID}
	if out.TaskUID == "" {
		tasks, err := s.d.db.Archive().ListTasksByRun(ctx, parentRec.RunID)
		if err != nil {
			return out, err
		}
		if len(tasks) > 0 {
			out.TaskUID = tasks[0].TaskID
		}
	}
	if out.TaskUID == "" || s.selectionDB == nil {
		out.Counts.TotalAttempts = 1
		out.LatestRunID = parentRec.RunID
		out.RunChain = []string{parentRec.RunID}
		return out, nil
	}

	rows, err := s.selectionDB.QueryContext(ctx,
		`SELECT d.run_id, d.status, d.metadata, d.result_path, COALESCE(ad.chosen_json, '')
		 FROM archive_runs ar
		 JOIN dispatches d ON d.run_id = ar.run_id
		 LEFT JOIN archive_decisions ad ON ad.run_id = ar.run_id AND ad.revision = 0 AND ad.policy_version <> ''
		 WHERE ar.task_id = ?
		 ORDER BY ar.started_at ASC, ar.run_id ASC`,
		out.TaskUID)
	if err != nil {
		return out, err
	}
	defer rows.Close()

	for rows.Next() {
		var runID, status, metadata, resultPath, chosenJSON string
		if scanErr := rows.Scan(&runID, &status, &metadata, &resultPath, &chosenJSON); scanErr != nil {
			return out, scanErr
		}
		out.Counts.TotalAttempts++
		out.LatestRunID = runID
		out.RunChain = appendUniqueStrings(out.RunChain, runID)
		if runID != parentRec.RunID && api.TaskStatusActive(status) && out.ActiveSiblingRunID == "" {
			out.ActiveSiblingRunID = runID
		}
		meta := parseRetryMeta(metadata)
		out.ModifiedFiles = appendUniqueStrings(out.ModifiedFiles, meta.ModifiedFiles...)
		if len(meta.Chain) > 0 {
			out.RunChain = appendUniqueStrings(out.RunChain, meta.Chain...)
		}
		if raw := readResultJSON(resultPath); len(raw) > 0 {
			var parsed struct {
				FilesChanged []string `json:"files_changed"`
			}
			if json.Unmarshal(raw, &parsed) == nil {
				out.ModifiedFiles = appendUniqueStrings(out.ModifiedFiles, parsed.FilesChanged...)
			}
		}
		if meta.ParentRunID == parentRec.RunID && out.ExistingChildRunID == "" {
			out.ExistingChildRunID = runID
		}
		if chosenJSON != "" {
			var f frozenSelection
			if json.Unmarshal([]byte(chosenJSON), &f) == nil && f.ParentRunID == parentRec.RunID && out.ExistingChildRunID == "" {
				out.ExistingChildRunID = runID
			}
		}
		switch meta.Action {
		case api.RetryActionReworkSameTier:
			out.Counts.ReworkSameTier++
		case api.RetryActionSwitchChannel:
			out.Counts.ChannelSwitches++
			out.RateLimitedKeys = appendUniqueStrings(out.RateLimitedKeys, meta.ExcludedKeys...)
			out.RateLimitedPools = appendUniqueStrings(out.RateLimitedPools, meta.ExcludedPools...)
		case api.RetryActionEscalateTier:
			out.Counts.Escalations++
			out.CapabilityFailedKeys = appendUniqueStrings(out.CapabilityFailedKeys, meta.ExcludedKeys...)
		}
		if meta.EscalationLevel > out.MaxEscalationLevel {
			out.MaxEscalationLevel = meta.EscalationLevel
		}
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	_ = rows.Close()

	// 收集链上历次有效评价的已改文件，并保留最新一条非撤回评价供多跳接力（如换路后）承接上下文。
	for i := len(out.RunChain) - 1; i >= 0; i-- {
		rv, rvErr := s.d.db.TaskReviews().Effective(ctx, out.RunChain[i])
		if rvErr != nil || rv.Voided {
			continue
		}
		if rv.Evidence != nil {
			out.ModifiedFiles = appendUniqueStrings(out.ModifiedFiles, rv.Evidence.FilesChanged...)
		}
		if out.LatestReview == nil {
			rvCopy := rv
			out.LatestReview = &rvCopy
		}
	}
	if out.Counts.TotalAttempts == 0 {
		out.Counts.TotalAttempts = 1
	}
	if len(out.RunChain) == 0 {
		out.RunChain = []string{parentRec.RunID}
	}
	return out, nil
}

func buildRetryPrompt(
	parentRec store.Dispatch,
	parentFrozen frozenSelection,
	review *store.TaskReview,
	lineage taskRetryLineage,
	unfinished, modified []string,
	req taskRetryRequest,
	cls retryClassification,
) string {
	base := parentRec.Prompt
	if parentFrozen.Delegation != nil && strings.TrimSpace(parentFrozen.Delegation.Prompt) != "" {
		base = parentFrozen.Delegation.Prompt
	}
	if idx := strings.Index(base, retryHandoffMarker); idx >= 0 {
		base = strings.TrimSpace(base[:idx])
	}

	var b strings.Builder
	b.WriteString(strings.TrimSpace(base))
	b.WriteString("\n\n")
	b.WriteString(retryHandoffMarker)
	b.WriteString("\n## 接力与返工上下文\n")
	if len(lineage.RunChain) > 0 {
		b.WriteString("- 运行链：" + strings.Join(lineage.RunChain, " -> ") + "\n")
	}
	b.WriteString(fmt.Sprintf("- 前序运行：%s（status=%s", parentRec.RunID, parentRec.Status))
	if parentRec.ResultStatus != "" {
		b.WriteString(", resultStatus=" + parentRec.ResultStatus)
	}
	if parentRec.ExitCode >= 0 {
		b.WriteString(fmt.Sprintf(", exitCode=%d", parentRec.ExitCode))
	}
	b.WriteString("）\n")
	b.WriteString(fmt.Sprintf("- 本次动作：%s（归因：%s）\n", retryActionLabel(cls.action), cls.responsibility))
	if cls.detail != "" {
		b.WriteString("- 原因说明：" + compactErrorText(cls.detail) + "\n")
	}
	if review != nil {
		b.WriteString(fmt.Sprintf("- 最新评价：%s（runId=%s, grade=%s, delivery=%s, responsibility=%s, remediation=%s）\n",
			review.ReviewID, review.RunID, review.Grade, review.DeliveryStatus, review.Responsibility, review.Remediation))
	}

	summary := strings.TrimSpace(req.Summary)
	if summary == "" && review != nil {
		summary = strings.TrimSpace(review.Summary)
	}
	if summary == "" && parentRec.ErrorMessage != "" {
		summary = compactErrorText(parentRec.ErrorMessage)
	}
	if summary != "" {
		b.WriteString("- 前次结果摘要：" + compactErrorText(summary) + "\n")
	}
	if len(unfinished) > 0 {
		b.WriteString("- 未完成项：\n")
		for _, item := range unfinished {
			b.WriteString("  - " + item + "\n")
		}
	}
	if len(modified) > 0 {
		b.WriteString("- 累计已修改文件范围：\n")
		for _, f := range modified {
			b.WriteString("  - " + f + "\n")
		}
	}
	if extra := strings.TrimSpace(req.ExtraPrompt); extra != "" {
		b.WriteString("- 补充要求：" + extra + "\n")
	}
	return b.String()
}

func extractUnfinishedAndFiles(parentRec store.Dispatch, review *store.TaskReview, lineage taskRetryLineage, req taskRetryRequest) ([]string, []string) {
	unfinished := appendUniqueStrings(nil, req.Unfinished...)
	files := appendUniqueStrings(nil, lineage.ModifiedFiles...)
	files = appendUniqueStrings(files, req.ModifiedFiles...)

	if review != nil {
		for _, c := range review.Criteria {
			if c.Passed != nil && !*c.Passed {
				item := strings.TrimSpace(c.Criterion)
				if c.Note != "" {
					item += "（" + strings.TrimSpace(c.Note) + "）"
				}
				unfinished = appendUniqueStrings(unfinished, item)
			}
		}
		if review.Evidence != nil {
			files = appendUniqueStrings(files, review.Evidence.FilesChanged...)
		}
	}

	if raw := readResultJSON(parentRec.ResultPath); len(raw) > 0 {
		var parsed struct {
			Status       string   `json:"status"`
			FilesChanged []string `json:"files_changed"`
			Notes        string   `json:"notes"`
			Acceptance   []struct {
				Criterion string `json:"criterion"`
				Passed    bool   `json:"passed"`
				Evidence  string `json:"evidence"`
			} `json:"acceptance"`
		}
		if json.Unmarshal(raw, &parsed) == nil {
			files = appendUniqueStrings(files, parsed.FilesChanged...)
			for _, a := range parsed.Acceptance {
				if !a.Passed {
					item := strings.TrimSpace(a.Criterion)
					if ev := strings.TrimSpace(a.Evidence); ev != "" {
						item += "（" + ev + "）"
					}
					unfinished = appendUniqueStrings(unfinished, item)
				}
			}
			if (parsed.Status == api.DeliveryOutcomePartial || parsed.Status == api.DeliveryOutcomeBlocked) && strings.TrimSpace(parsed.Notes) != "" {
				unfinished = appendUniqueStrings(unfinished, strings.TrimSpace(parsed.Notes))
			}
		}
	}
	return unfinished, files
}

func buildRetryMetadata(
	parentMetadata, parentRunID, action, reason string,
	escalationLevel int,
	countsTowardSample bool,
	excludedKeys, excludedPools, runChain, modifiedFiles []string,
	reviewID, trigger string,
) (string, error) {
	obj := map[string]any{
		retryMetaActionKey:             action,
		retryMetaReasonKey:             reason,
		retryMetaParentRunKey:          parentRunID,
		retryMetaEscalationKey:         escalationLevel,
		retryMetaCountsTowardSampleKey: countsTowardSample,
	}
	// 继承父运行的发起会话绑定，避免接管子运行脱离原交互会话的查询、等待与评价范围。
	if sid := taskSourceSessionID(parentMetadata); sid != "" {
		obj[taskMetaParentSessionKey] = sid
	}
	if trigger != "" {
		obj[retryMetaTriggerKey] = trigger
	}
	if reviewID != "" {
		obj[retryMetaReviewIDKey] = reviewID
	}
	if len(excludedKeys) > 0 {
		obj[retryMetaExcludedKeysKey] = excludedKeys
	}
	if len(excludedPools) > 0 {
		obj[retryMetaExcludedPoolsKey] = excludedPools
	}
	if len(runChain) > 0 {
		obj[retryMetaChainKey] = runChain
	}
	if len(modifiedFiles) > 0 {
		files := modifiedFiles
		if len(files) > retryMaxMetaFiles {
			files = files[:retryMaxMetaFiles]
		}
		obj[retryMetaModifiedFilesKey] = files
	}
	raw, err := json.Marshal(obj)
	if err != nil {
		return "", err
	}
	// 超出元数据大小上限时优先缩减文件列表，保留核心溯源与会话归属。
	if len(raw) > api.TaskMaxMetadataBytes {
		delete(obj, retryMetaModifiedFilesKey)
		raw, err = json.Marshal(obj)
		if err != nil {
			return "", err
		}
	}
	return string(raw), nil
}

func parseTakeoverState(raw string) taskTakeoverState {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "{}" {
		return taskTakeoverState{}
	}
	var wrapper struct {
		Takeover taskTakeoverState `json:"takeover"`
	}
	if json.Unmarshal([]byte(trimmed), &wrapper) != nil {
		return taskTakeoverState{}
	}
	return wrapper.Takeover
}

func parseRetryMeta(raw string) taskRetryMeta {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "{}" {
		return taskRetryMeta{}
	}
	var meta taskRetryMeta
	if json.Unmarshal([]byte(trimmed), &meta) != nil {
		return taskRetryMeta{}
	}
	return meta
}

func retryRequestID(parentRunID string) string {
	id := "retry." + strings.TrimSpace(parentRunID)
	if len(id) > api.TaskMaxRequestIDLen {
		return "retry." + sha256Hex(parentRunID)[:32]
	}
	return id
}

func retryActionLabel(action string) string {
	switch action {
	case api.RetryActionReworkSameTier:
		return "原档返工"
	case api.RetryActionSwitchChannel:
		return "换渠道重跑（不升档）"
	case api.RetryActionEscalateTier:
		return "升档重选"
	case api.RetryActionReturnSpec:
		return "退回补充委派"
	case api.RetryActionManualTakeover:
		return "人工接管"
	case api.RetryActionAbort:
		return "停止重试"
	default:
		return action
	}
}

func isCancelSignal(text string) bool {
	return containsAnyFold(text, "cancelled", "canceled", "cancel", "取消")
}

func isRateLimitOrChannelError(text string) bool {
	return containsAnyFold(text,
		"rate_limit", "ratelimit", "rate limit", "too many requests", "429",
		"quota", "insufficient_quota", "exhausted", "limit exceeded",
		"cooldown", "冷却",
		"限流", "额度耗尽", "额度不足", "配额耗尽", "配额不足",
		"upstream", "502", "503", "504", "bad gateway", "service unavailable",
		"401", "403", "unauthorized", "token expired",
		"渠道异常", "渠道不可用", "没有可用账号", "无可用账号", "账号不可用", "账号已禁用", "认证失败", "凭据失效",
		"switch_channel",
	)
}

func isUpstreamOnlyError(text string) bool {
	return containsAnyFold(text,
		"upstream", "502", "503", "504", "bad gateway", "service unavailable", "上游",
		"401", "403", "unauthorized", "token expired",
		"渠道异常", "渠道不可用", "没有可用账号", "无可用账号", "账号不可用", "账号已禁用", "认证失败", "凭据失效",
	)
}

func isSpecOrDependencyError(text string) bool {
	return containsAnyFold(text,
		"委派不清", "需求不清", "规格不清", "范围不清",
		"依赖异常", "缺失依赖", "前置依赖", "前置任务", "依赖未完成",
		"spec_unclear", "ambiguous", "missing dependency", "missing_dependency",
		"return_spec", "dependency error",
	)
}

func isCapabilitySignal(text string) bool {
	return containsAnyFold(text,
		"能力不足", "需要升档", "escalate_tier", "capability insufficient",
		"insufficient capability", "多次失败", "model_capability",
	)
}

func containsAnyFold(text string, keywords ...string) bool {
	lower := strings.ToLower(strings.TrimSpace(text))
	if lower == "" {
		return false
	}
	for _, kw := range keywords {
		if strings.Contains(lower, strings.ToLower(kw)) {
			return true
		}
	}
	return false
}

func appendUniqueStrings(dst []string, items ...string) []string {
	for _, item := range items {
		trimmed := strings.TrimSpace(item)
		if trimmed == "" || slices.Contains(dst, trimmed) {
			continue
		}
		dst = append(dst, trimmed)
	}
	return dst
}

func firstNonEmptyRetry(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func sha256Hex(s string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(s)))
}

func timeoutSeconds(d time.Duration, set bool) int {
	if !set || d <= 0 {
		return 0
	}
	return int(d / time.Second)
}

func truncateRunes(s string, limit int) string {
	if limit <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= limit {
		return s
	}
	return string(r[:limit])
}
