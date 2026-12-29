package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/executor"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
	"github.com/ljx5346-pixel/L-Agent/internal/selection"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// normalizeResultContract 校验结果模式与自定义 JSON Schema 并编译结果契约。
// 空模式按文本处理；提供 resultSchema 但未给模式时按 json_schema 处理；
// 未知模式返回 -32054，非法自定义约束返回参数错误，二者都在发起模型调用前拒绝。
func normalizeResultContract(mode string, schema json.RawMessage) (*executor.ResultContract, error) {
	trimmed := strings.ToLower(strings.TrimSpace(mode))
	hasSchema := len(bytes.TrimSpace(schema)) > 0
	if hasSchema {
		if trimmed == "" {
			trimmed = api.TaskResultModeJSONSchema
		} else if trimmed != api.TaskResultModeJSONSchema {
			return nil, rpc.InvalidParams(fmt.Sprintf("结果模式 %s 不接受 resultSchema，只有 json_schema 模式可以附带自定义约束", trimmed))
		}
	}
	if trimmed == "" {
		trimmed = api.TaskResultModeText
	}
	switch trimmed {
	case api.TaskResultModeText, api.TaskResultModeDevPro, api.TaskResultModeJSONSchema:
	default:
		return nil, rpc.ResultModeUnsupported("结果模式 " + trimmed + " 不受支持，只接受 text、dev-pro 或 json_schema")
	}
	if len(bytes.TrimSpace(schema)) > api.TaskMaxResultSchemaBytes {
		return nil, rpc.InvalidParams(fmt.Sprintf("resultSchema 超过 %d 字节上限", api.TaskMaxResultSchemaBytes))
	}
	contract, err := executor.ParseResultContract(trimmed, schema)
	if err != nil {
		if errors.Is(err, executor.ErrInvalidContract) {
			return nil, rpc.InvalidParams(err.Error())
		}
		return nil, rpc.InvalidParams(err.Error())
	}
	return contract, nil
}

// storedResultContract 从持久化记录恢复结果契约；旧记录未保存结果模式时按 dev-pro 六字段处理。
func storedResultContract(mode, schema string) (*executor.ResultContract, error) {
	trimmed := strings.TrimSpace(mode)
	if trimmed == "" {
		trimmed = api.TaskResultModeDevPro
	}
	return normalizeResultContract(trimmed, json.RawMessage(schema))
}

// contractResultSchema 返回需要随任务记录持久化的自定义 JSON Schema 文本；其他模式为空串。
func contractResultSchema(contract *executor.ResultContract) string {
	if contract == nil || contract.Mode() != executor.ResultModeJSONSchema {
		return ""
	}
	return string(contract.SchemaJSON())
}

// persistSelection 优先原子保存完整证据，归档故障时单独受理下发，后续按运行号补录。
func (s *dispatchService) persistSelection(ctx context.Context, rec *store.Dispatch, selected *taskSelection) error {
	original := selected.frozen.TaskUID
	err := s.persistWithArchive(ctx, rec, selected)
	if err == nil || ctx.Err() != nil || errors.Is(err, store.ErrConflict) || errors.Is(err, store.ErrInvalidConfig) {
		return err
	}
	// 既有身份和父子关系必须先核实，不能跳过跨项目校验或重复接管。
	if (original != "" || selected.frozen.ParentRunID != "") && selected.frozen.Attempt == 0 {
		return err
	}
	s.logger.Warn("档案写入失败，单独保存下发记录", "run", rec.RunID, "err", err)
	saved, created, saveErr := s.d.dispatches.CreateTask(ctx, *rec)
	if saveErr != nil {
		return saveErr
	}
	if !created {
		return store.ErrConflict
	}
	*rec = saved
	selected.frozen.TaskUID = original
	selected.frozen.Attempt = 0
	return nil
}

func (s *dispatchService) persistWithArchive(ctx context.Context, rec *store.Dispatch, selected *taskSelection) error {
	tx, err := s.selectionDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	f := &selected.frozen
	f.RunID, f.DecisionID = rec.RunID, rec.RunID
	if err := bindArchiveTask(ctx, tx, rec, f); err != nil {
		return err
	}
	err = tx.QueryRowContext(ctx, `INSERT INTO dispatches
		(run_id, task_key, workspace_path, list_id, slice_id, title, tier, log_path, result_path, status,
		 started_at, request_id, request_fingerprint, origin, executor, metadata, prompt, coord, timeout_sec,
		 result_mode, result_schema, model_source, model_id, reasoning, seq)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,
		 (SELECT COALESCE(MAX(seq),0)+1 FROM dispatches WHERE workspace_path=?)) RETURNING seq`,
		rec.RunID, rec.TaskKey, rec.WorkspacePath, rec.ListID, rec.SliceID, rec.Title, rec.Tier, rec.LogPath, rec.ResultPath, rec.Status,
		rec.StartedAt, rec.RequestID, rec.RequestFingerprint, rec.Origin, rec.Executor, rec.Metadata, rec.Prompt, rec.Coord, rec.TimeoutSec,
		rec.ResultMode, rec.ResultSchema, rec.ModelSource, rec.ModelID, rec.Reasoning, rec.WorkspacePath).Scan(&rec.Seq)
	if err != nil {
		return fmt.Errorf("写入下发记录: %w", err)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO archive_runs
		(task_id,run_id,request_id,request_fingerprint,executor,tier,coord,model_source,model_id,reasoning,status,started_at,recorded_at,updated_at)
		SELECT ?,run_id,request_id,request_fingerprint,executor,tier,coord,model_source,model_id,reasoning,status,started_at,started_at,started_at
		FROM dispatches WHERE run_id=?`, f.TaskUID, rec.RunID)
	if err != nil {
		return fmt.Errorf("写入运行档案: %w", err)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO archive_invocations
		(task_id,run_id,request_id,source_path,prompt,tier,executor,coord,recorded_at) VALUES(?,?,?,?,?,?,?,?,?)`,
		f.TaskUID, rec.RunID, rec.RequestID, firstNonEmptyText(f.Delegation.PromptFile, f.Delegation.DetailFile), rec.Prompt, rec.Tier, rec.Executor, rec.Coord, rec.StartedAt)
	if err != nil {
		return fmt.Errorf("写入委派档案: %w", err)
	}

	// 保留原始分项输入以支持历史模拟，评价只引用当时参与计算的版本。
	evidence := selectionEvidence{Inputs: selected.inputs, Corrections: make(map[string]*api.ScoreCorrectionDetail)}
	for _, c := range f.Candidates {
		if c.Correction != nil {
			evidence.Corrections[selection.CandidateKeyString(c.Candidate)] = c.Correction
		}
	}
	values := []any{f.TaskUID, rec.RunID, f.PolicyVersion}
	for _, v := range []any{selected.policy, f.Candidates, evidence, f, f.SelectedCost} {
		raw, err := json.Marshal(v)
		if err != nil {
			return err
		}
		values = append(values, string(raw))
	}
	values = append(values, f.ManualOverride, f.Reason, f.DecidedAt, rec.StartedAt)
	_, err = tx.ExecContext(ctx, `INSERT INTO archive_decisions
		(task_id,run_id,policy_version,policy_json,candidates_json,sample_json,chosen_json,cost_json,manual_override,reason,decided_at,recorded_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`, values...)
	if err != nil {
		return fmt.Errorf("写入选型快照: %w", err)
	}
	return tx.Commit()
}

type selectionEvidence struct {
	Inputs      []selection.CandidateInput            `json:"inputs"`
	Corrections map[string]*api.ScoreCorrectionDetail `json:"corrections"`
}

var errChildRunExists = fmt.Errorf("%w: 父运行已存在接管子运行", store.ErrConflict)

func bindArchiveTask(ctx context.Context, tx *sql.Tx, rec *store.Dispatch, f *frozenSelection) error {
	standalone := f.TaskKind == api.TaskKindStandalone
	no, tag := rec.SliceID, "list"
	if standalone {
		// 无清单且未指定任务身份时，即使正文完全相同也按独立任务归档。
		tag, no = "task", "run-"+rec.RunID
	}
	if f.ParentRunID != "" {
		// 事务内做父运行单子运行兜底检查，确保并发自动、手动重选或恢复至多产生一个子运行。
		var existingChild string
		childErr := tx.QueryRowContext(ctx, `SELECT run_id FROM archive_decisions
			WHERE revision=0 AND policy_version<>'' AND json_extract(chosen_json,'$.parentRunId')=?
			ORDER BY recorded_at ASC, run_id ASC LIMIT 1`, f.ParentRunID).Scan(&existingChild)
		if childErr == nil && existingChild != "" {
			return fmt.Errorf("%w: 父运行 %s 已有子运行 %s", errChildRunExists, f.ParentRunID, existingChild)
		}
		if childErr != nil && !errors.Is(childErr, sql.ErrNoRows) {
			return childErr
		}
		childErr = tx.QueryRowContext(ctx, `SELECT run_id FROM dispatches
			WHERE json_extract(metadata,'$.retryParentRunId')=?
			ORDER BY started_at ASC, run_id ASC LIMIT 1`, f.ParentRunID).Scan(&existingChild)
		if childErr == nil && existingChild != "" {
			return fmt.Errorf("%w: 父运行 %s 已有子运行 %s", errChildRunExists, f.ParentRunID, existingChild)
		}
		if childErr != nil && !errors.Is(childErr, sql.ErrNoRows) {
			return childErr
		}
	}
	if f.ParentRunID != "" || standalone && f.TaskUID != "" {
		var uid string
		err := tx.QueryRowContext(ctx, `SELECT task_id,task_no FROM archive_tasks WHERE workspace_path=? AND list_id=? AND standalone=?
			AND (? OR task_no=?) AND task_id=CASE WHEN ?='' THEN ? ELSE (SELECT task_id FROM archive_runs WHERE run_id=?) END`,
			rec.WorkspacePath, rec.ListID, standalone, standalone, no, f.ParentRunID, f.TaskUID, f.ParentRunID).Scan(&uid, &no)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: 未找到同工作区的任务或父运行", store.ErrInvalidConfig)
		}
		if err != nil {
			return err
		}
		if f.TaskUID != "" && uid != f.TaskUID {
			return fmt.Errorf("%w: 父运行与任务不一致", store.ErrInvalidConfig)
		}
		f.TaskUID = uid
	}
	// 与 store 的历史回填使用相同的任务键算法，工作区大小写差异由唯一索引合并。
	sum := sha256.Sum256([]byte(strings.Join([]string{tag, rec.WorkspacePath, rec.ListID, no}, "\n")))
	var category, stack, version string
	if f.TaskFactsSnapshot != nil {
		category = f.TaskFactsSnapshot.Category
		stack = strings.Join(f.TaskFactsSnapshot.TechStack, ",")
	}
	if f.Selected != nil {
		version = f.Selected.Version
	}
	var id string
	err := tx.QueryRowContext(ctx, `INSERT INTO archive_tasks
		(task_id,workspace_path,list_id,task_no,title,standalone,category,stack,version,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT DO UPDATE SET title=excluded.title,
		category=excluded.category,stack=excluded.stack,version=excluded.version,updated_at=excluded.updated_at
		RETURNING task_id`, "tk-"+hex.EncodeToString(sum[:12]), rec.WorkspacePath, rec.ListID, no, rec.Title, standalone,
		category, stack, version, rec.StartedAt, rec.StartedAt).Scan(&id)
	if err != nil {
		return err
	}
	if f.TaskUID != "" && id != f.TaskUID {
		return fmt.Errorf("%w: taskUid 与任务身份不一致", store.ErrInvalidConfig)
	}
	f.TaskUID = id
	if standalone {
		rec.TaskKey = id
	}
	return tx.QueryRowContext(ctx, `SELECT COUNT(*)+1 FROM archive_runs WHERE task_id=?`, id).Scan(&f.Attempt)
}

// syncArchiveStatus 仅刷新运行投影，决策和委派原文始终不变。空运行号用于启动时补齐中断窗口内的漏写。
func (s *dispatchService) syncArchiveStatus(ctx context.Context, runID string) error {
	_, err := s.selectionDB.ExecContext(ctx, `UPDATE archive_runs AS a SET
		status=d.status,result_status=d.result_status,exit_code=d.exit_code,files_changed=d.files_changed,
		error_message=d.error_message,finished_at=d.finished_at,elapsed_sec=d.elapsed_sec,updated_at=?
		FROM dispatches AS d WHERE a.run_id=d.run_id AND (?='' OR a.run_id=?)
		AND a.status IN ('queued','running') AND a.status<>d.status`, time.Now().UnixMilli(), runID, runID)
	return err
}

// archiveFinished 在通知等待方之前同步终态，确保随后提交的评价能读取实际运行结果。
func (s *dispatchService) archiveFinished(runID string) {
	if err := s.syncArchiveStatus(context.Background(), runID); err != nil {
		s.logger.Error("同步任务档案终态失败", "run", runID, "err", err)
	}
}

// updateDispatchTakeoverState 在不覆盖已有元数据键（含 parentSessionId 与重试溯源键）的前提下，
// 原子更新指定运行的 metadata.takeover 状态；已产生子运行的 retried 状态不会被 pending 或 stopped 覆盖。
func (s *dispatchService) updateDispatchTakeoverState(ctx context.Context, runID string, state taskTakeoverState) (bool, error) {
	if s.selectionDB == nil || strings.TrimSpace(runID) == "" {
		return false, nil
	}
	tx, err := s.selectionDB.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	var rawMeta string
	if err := tx.QueryRowContext(ctx, `SELECT metadata FROM dispatches WHERE run_id=?`, runID).Scan(&rawMeta); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	obj := make(map[string]json.RawMessage)
	if trimmed := strings.TrimSpace(rawMeta); trimmed != "" && trimmed != "{}" {
		if json.Unmarshal([]byte(trimmed), &obj) != nil {
			obj = make(map[string]json.RawMessage)
		}
	}

	var existing taskTakeoverState
	if rawCur, ok := obj[retryMetaTakeoverKey]; ok {
		_ = json.Unmarshal(rawCur, &existing)
	}
	// 单调状态保护：已产生子运行的 retried 状态不得退回 pending 或被覆盖为 stopped。
	if existing.Status == takeoverStatusRetried && existing.ChildRunID != "" {
		if state.Status == takeoverStatusPending || state.Status == takeoverStatusStopped {
			return false, nil
		}
		if state.Status == takeoverStatusRetried && state.ChildRunID == existing.ChildRunID {
			return false, nil
		}
	}
	if state.Status == takeoverStatusPending {
		if existing.Status == takeoverStatusPending {
			if existing.RequestedAt > 0 && state.RequestedAt == 0 {
				state.RequestedAt = existing.RequestedAt
			}
			if existing.Trigger == state.Trigger && existing.ReviewID == state.ReviewID {
				return false, nil
			}
		}
		// 同一触发源已判定停机时，重复通知不得将其重新置回 pending。
		if existing.Status == takeoverStatusStopped && existing.Trigger == state.Trigger && existing.ReviewID == state.ReviewID {
			return false, nil
		}
	}

	now := time.Now().UnixMilli()
	if state.RequestedAt == 0 {
		if existing.RequestedAt > 0 {
			state.RequestedAt = existing.RequestedAt
		} else {
			state.RequestedAt = now
		}
	}
	if state.UpdatedAt == 0 {
		state.UpdatedAt = now
	}
	if state.StopReason != "" {
		state.StopReason = compactErrorText(state.StopReason)
	}
	encoded, err := json.Marshal(state)
	if err != nil {
		return false, err
	}
	obj[retryMetaTakeoverKey] = encoded
	updatedMeta, err := json.Marshal(obj)
	if err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE dispatches SET metadata=? WHERE run_id=?`, string(updatedMeta), runID); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// listPendingTakeoverRunIDs 查询所有仍处于 pending 接管状态的运行标识，供重启恢复未完成的接管。
func (s *dispatchService) listPendingTakeoverRunIDs(ctx context.Context) ([]string, error) {
	if s.selectionDB == nil {
		return nil, nil
	}
	rows, err := s.selectionDB.QueryContext(ctx,
		`SELECT run_id FROM dispatches
		 WHERE json_extract(metadata, '$.takeover.status') = ?
		 ORDER BY started_at ASC, run_id ASC`,
		takeoverStatusPending)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if scanErr := rows.Scan(&id); scanErr != nil {
			return nil, scanErr
		}
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			ids = append(ids, trimmed)
		}
	}
	return ids, rows.Err()
}
