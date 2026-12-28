package daemon

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/cliaccount"
	"github.com/ljx5346-pixel/L-Agent/internal/paths"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// supportedCLIAccountTools 是本期只接入的两个工具；agy 走系统密钥环而非普通文件，不在此列。
var supportedCLIAccountTools = map[string]bool{
	store.CLIAccountToolClaude: true,
	store.CLIAccountToolCodex:  true,
}

// cliAccountService 托管 claude/codex 的登录账号快照与切换。凭证本体经 DPAPI 落盘，
// 数据库只存元信息；切换前聚合检查 dev-pro 下发运行记录与用户手动开的同类工具终端，
// 只要有一处在用就拒绝切换，不做强切。
type cliAccountService struct {
	// 串行访问凭证和元数据，避免切换期间读到中间状态或删除目标快照。
	mu        sync.Mutex
	d         *deps
	logger    *slog.Logger
	creds     store.CredentialStore
	accounts  store.CLIAccountRepo
	terminals *terminalService
}

// newCLIAccountService 创建服务；terminals 用于切换前的终端占用检查。
func newCLIAccountService(d *deps, terminals *terminalService) *cliAccountService {
	return &cliAccountService{
		d:         d,
		logger:    d.logger.With("module", "cli_accounts"),
		creds:     store.NewCredentialStore(paths.Home()),
		accounts:  d.cliAccounts,
		terminals: terminals,
	}
}

func (*cliAccountService) Name() string { return "cli_accounts" }

func (*cliAccountService) Start(context.Context) error { return nil }

func (*cliAccountService) Stop(context.Context) error { return nil }

func (s *cliAccountService) RegisterRPC(r *rpc.Router) {
	rpc.Register(r, api.CLIAccountsList, func(ctx context.Context, _ *rpc.Conn, p api.CLIAccountsListParams) (api.CLIAccountsListResult, error) {
		return s.list(ctx, p)
	})
	rpc.Register(r, api.CLIAccountsSave, func(ctx context.Context, _ *rpc.Conn, p api.CLIAccountsSaveParams) (api.CLIAccountItem, error) {
		return s.save(ctx, p)
	})
	rpc.Register(r, api.CLIAccountsSwitch, func(ctx context.Context, _ *rpc.Conn, p api.CLIAccountsSwitchParams) (api.Empty, error) {
		return api.Empty{}, s.switchAccount(ctx, p)
	})
	rpc.Register(r, api.CLIAccountsDelete, func(ctx context.Context, _ *rpc.Conn, p api.CLIAccountsDeleteParams) (api.Empty, error) {
		return api.Empty{}, s.delete(ctx, p)
	})
}

func (*cliAccountService) checkTool(tool string) error {
	if !supportedCLIAccountTools[tool] {
		return rpc.InvalidParams(fmt.Sprintf("tool 只接受 claude 或 codex，实际为 %q", tool))
	}
	return nil
}

func (s *cliAccountService) list(ctx context.Context, p api.CLIAccountsListParams) (api.CLIAccountsListResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p.Tool != "" {
		if err := s.checkTool(p.Tool); err != nil {
			return api.CLIAccountsListResult{}, err
		}
	}
	rows, err := s.accounts.ListAccounts(ctx, p.Tool)
	if err != nil {
		return api.CLIAccountsListResult{}, mapStoreError(err)
	}
	plans := make(map[string]string)
	if p.Tool == "" || p.Tool == cliaccount.Codex {
		current, err := cliaccount.Backup(cliaccount.Codex)
		if err != nil {
			return api.CLIAccountsListResult{}, rpc.InternalError(err.Error())
		}
		plans = s.matchCodex(rows, current)
	}
	if p.Tool == "" || p.Tool == cliaccount.Claude {
		current, err := cliaccount.Backup(cliaccount.Claude)
		if err != nil {
			if p.Tool == cliaccount.Claude {
				return api.CLIAccountsListResult{}, rpc.InternalError(err.Error())
			}
			s.logger.Warn("读取 claude 当前登录快照失败", "err", err)
		} else {
			s.matchToolAccounts(cliaccount.Claude, rows, current)
		}
	}
	items := make([]api.CLIAccountItem, 0, len(rows))
	for _, a := range rows {
		item := toCLIAccountItem(a)
		item.Plan = plans[a.ID]
		items = append(items, item)
	}
	counts := make(map[string]int)
	for _, item := range items {
		counts[item.Tool]++
	}
	busy := make(map[string]bool)
	for tool, count := range counts {
		if count > 1 {
			busy[tool] = len(s.activeUsers(ctx, tool)) > 0
		}
	}
	return api.CLIAccountsListResult{Items: items, BusyByTool: busy}, nil
}

// 外部登录会使数据库标记过期。重复快照优先选上次切换的标签，其次保留最早的命名账号。
func (s *cliAccountService) matchCodex(rows []store.CLIAccount, current []byte) map[string]string {
	return s.matchToolAccounts(cliaccount.Codex, rows, current)
}

func (s *cliAccountService) matchToolAccounts(tool string, rows []store.CLIAccount, current []byte) map[string]string {
	plans := make(map[string]string)
	selected := -1
	for i, a := range rows {
		if a.Tool != tool {
			continue
		}
		rows[i].IsActive = false
		data, err := s.creds.Load(a.CredentialRef)
		if err != nil {
			continue
		}
		if tool == cliaccount.Codex {
			plans[a.ID] = cliaccount.CodexPlan(data)
		}
		if (selected < 0 || a.IsActive) && cliaccount.SameAccount(tool, current, data) {
			selected = i
		}
	}
	if selected >= 0 {
		rows[selected].IsActive = true
	}
	return plans
}

// save 把该工具当前生效的凭证文件整体快照保存为一个命名账号；同一工具下标签必须唯一。
func (s *cliAccountService) save(ctx context.Context, p api.CLIAccountsSaveParams) (api.CLIAccountItem, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkTool(p.Tool); err != nil {
		return api.CLIAccountItem{}, err
	}
	label := strings.TrimSpace(p.Label)
	if label == "" {
		return api.CLIAccountItem{}, rpc.InvalidParams("label 不能为空")
	}
	data, err := cliaccount.Backup(p.Tool)
	if err != nil {
		return api.CLIAccountItem{}, rpc.InternalError(err.Error())
	}
	if len(data) == 0 {
		return api.CLIAccountItem{}, rpc.InvalidParams(fmt.Sprintf("%s 当前未检测到已登录的凭证文件，无法保存", p.Tool))
	}
	id, err := newCLIAccountID()
	if err != nil {
		return api.CLIAccountItem{}, rpc.InternalError(err.Error())
	}
	ref := store.DefaultCLIAccountCredentialRef(id)
	if err := s.creds.Save(ref, data); err != nil {
		return api.CLIAccountItem{}, rpc.InternalError(fmt.Sprintf("保存凭证快照失败: %v", err))
	}
	acc, err := s.accounts.SaveAccount(ctx, store.CLIAccount{
		ID: id, Tool: p.Tool, Label: label, CredentialRef: ref,
	})
	if err != nil {
		_ = s.creds.Delete(ref)
		return api.CLIAccountItem{}, mapStoreError(err)
	}
	return toCLIAccountItem(acc), nil
}

// switchAccount 是唯一的切换入口：先查占用，再在未存档时自动备份当前凭证，
// 最后整体覆盖写入目标账号并记一条切换日志。
func (s *cliAccountService) switchAccount(ctx context.Context, p api.CLIAccountsSwitchParams) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkTool(p.Tool); err != nil {
		return err
	}
	if strings.TrimSpace(p.TargetID) == "" {
		return rpc.InvalidParams("targetId 不能为空")
	}
	target, err := s.accounts.GetAccount(ctx, p.TargetID)
	if err != nil {
		return mapStoreError(err)
	}
	if target.Tool != p.Tool {
		return rpc.InvalidParams(fmt.Sprintf("账号 %s 不属于工具 %s", p.TargetID, p.Tool))
	}

	if busy := s.activeUsers(ctx, p.Tool); len(busy) > 0 {
		return rpc.InvalidParams(fmt.Sprintf("%s 无法切换账号：%s", p.Tool, strings.Join(busy, "、")))
	}

	fromLabel, err := s.autoBackupCurrentIfUnsaved(ctx, p.Tool)
	if err != nil {
		return rpc.InternalError(fmt.Sprintf("切换前自动备份失败: %v", err))
	}

	data, err := s.creds.Load(target.CredentialRef)
	if err != nil {
		return rpc.InternalError(fmt.Sprintf("读取目标账号凭证失败: %v", err))
	}
	if err := cliaccount.Restore(p.Tool, data); err != nil {
		return rpc.InternalError(fmt.Sprintf("写入目标账号凭证失败: %v", err))
	}
	actual, err := cliaccount.Backup(p.Tool)
	if err != nil || !bytes.Equal(actual, data) {
		return rpc.InternalError("凭证写入后校验失败，请检查是否有其他进程正在更新登录状态")
	}
	if err := s.accounts.SetActive(ctx, p.Tool, target.ID); err != nil {
		return rpc.InternalError(fmt.Sprintf("凭证已写入，更新当前账号标记失败: %v", err))
	}
	if _, err := s.accounts.AppendSwitchLog(ctx, store.CLIAccountSwitchLog{
		Tool: p.Tool, FromLabel: fromLabel, ToLabel: target.Label, Ts: time.Now().UnixMilli(),
	}); err != nil {
		s.logger.Warn("记录账号切换日志失败", "tool", p.Tool, "err", err)
	}
	return nil
}

// autoBackupCurrentIfUnsaved 在当前生效凭证还没有对应账号快照时，先存一份自动备份，
// 防止切换后丢失；返回当前生效账号的标签供切换日志使用，没有可识别的当前账号时返回空串。
func (s *cliAccountService) autoBackupCurrentIfUnsaved(ctx context.Context, tool string) (string, error) {
	current, err := cliaccount.Backup(tool)
	if err != nil || len(current) == 0 {
		return "", err
	}
	rows, err := s.accounts.ListAccounts(ctx, tool)
	if err != nil {
		return "", err
	}
	if tool == cliaccount.Codex || tool == cliaccount.Claude {
		s.matchToolAccounts(tool, rows, current)
	}
	for _, a := range rows {
		if a.IsActive {
			// Codex 可能已轮换令牌，切走前保留最新凭证。
			if tool == cliaccount.Codex {
				if err := s.creds.Save(a.CredentialRef, current); err != nil {
					return "", err
				}
			}
			return a.Label, nil
		}
	}
	label := fmt.Sprintf("切换前自动备份-%s", time.Now().Format("20060102-150405"))
	id, err := newCLIAccountID()
	if err != nil {
		return "", err
	}
	ref := store.DefaultCLIAccountCredentialRef(id)
	if err := s.creds.Save(ref, current); err != nil {
		return "", err
	}
	if _, err := s.accounts.SaveAccount(ctx, store.CLIAccount{
		ID: id, Tool: tool, Label: label, CredentialRef: ref,
	}); err != nil {
		return "", err
	}
	return label, nil
}

// 列表状态只用于提示，写入前须重新检查，避免用户确认期间启动了同类程序。
func (s *cliAccountService) activeUsers(ctx context.Context, tool string) []string {
	var busy []string
	if rows, err := s.d.dispatches.ListRunningAll(ctx); err == nil {
		for _, dsp := range rows {
			if dispatchUsesTool(dsp, tool) {
				busy = append(busy, fmt.Sprintf("下发切片 %s/%s", dsp.ListID, dsp.SliceID))
			}
		}
	} else {
		s.logger.Warn("查询运行中下发记录失败", "tool", tool, "err", err)
		busy = append(busy, "无法确认任务状态")
	}
	if s.terminals != nil {
		busy = append(busy, s.terminals.activeToolUsers(tool)...)
	}
	if running, err := cliProcessRunning(tool); err != nil {
		s.logger.Warn("查询工具进程失败", "tool", tool, "err", err)
		busy = append(busy, "无法确认进程状态")
	} else if running {
		busy = append(busy, tool+".exe 正在运行")
	}
	return busy
}

func (s *cliAccountService) delete(ctx context.Context, p api.CLIAccountsDeleteParams) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	acc, err := s.accounts.GetAccount(ctx, p.ID)
	if err != nil {
		return mapStoreError(err)
	}
	if acc.Tool == cliaccount.Codex || acc.Tool == cliaccount.Claude {
		rows, err := s.accounts.ListAccounts(ctx, acc.Tool)
		if err != nil {
			return mapStoreError(err)
		}
		current, err := cliaccount.Backup(acc.Tool)
		if err != nil {
			return rpc.InternalError(err.Error())
		}
		s.matchToolAccounts(acc.Tool, rows, current)
		for _, a := range rows {
			if a.ID == acc.ID {
				acc = a
				break
			}
		}
	}
	if acc.IsActive {
		return rpc.InvalidParams("当前生效的账号不能删除，请先切到其他账号")
	}
	if err := s.accounts.DeleteAccount(ctx, p.ID); err != nil {
		return mapStoreError(err)
	}
	if err := s.creds.Delete(acc.CredentialRef); err != nil {
		s.logger.Warn("删除凭证快照失败", "id", p.ID, "err", err)
	}
	return nil
}

// checkCLIAccountBinding 核对外部 CLI 执行器是否能确认绑定指定账号。
// 不擅自切换用户全局账号；仅在目标快照与本机当前登录身份一致且无异号任务占用时放行。
// 返回错误文本与日志均不携带任何认证材料。
func checkCLIAccountBinding(ctx context.Context, d *deps, tool, accountID, excludeRunID string) error {
	tool = strings.ToLower(strings.TrimSpace(tool))
	accountID = strings.TrimSpace(accountID)
	if !supportedCLIAccountTools[tool] || !cliaccount.SupportsBinding(tool) {
		return fmt.Errorf("外部执行器 %s 不支持账号绑定（仅支持 claude/codex 核对本机当前登录身份），渠道不可用", tool)
	}
	if d == nil || d.cliAccounts == nil {
		return fmt.Errorf("CLI 账号仓库尚未就绪，无法确认绑定账号，渠道不可用")
	}
	acc, err := d.cliAccounts.GetAccount(ctx, accountID)
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("CLI 账号 %s 不存在或已删除，渠道不可用", accountID)
	}
	if err != nil {
		return fmt.Errorf("查询 CLI 账号 %s 失败，渠道不可用", accountID)
	}
	if !strings.EqualFold(acc.Tool, tool) {
		return fmt.Errorf("CLI 账号 %s 属于 %s，与执行器 %s 不一致，渠道不可用", acc.Label, acc.Tool, tool)
	}
	current, err := cliaccount.Backup(tool)
	if err != nil {
		return fmt.Errorf("读取 %s 当前登录身份失败，无法确认绑定账号 %s，渠道不可用", tool, acc.Label)
	}
	if len(current) == 0 {
		return fmt.Errorf("%s 当前未登录，无法确认绑定账号 %s，渠道不可用", tool, acc.Label)
	}
	snapshot, err := store.NewCredentialStore(paths.Home()).Load(acc.CredentialRef)
	if err != nil || len(snapshot) == 0 {
		return fmt.Errorf("CLI 账号 %s 本地凭据快照缺失或损坏，无法确认绑定，渠道不可用", acc.Label)
	}
	if !cliaccount.SameAccount(tool, current, snapshot) {
		return fmt.Errorf("%s 当前登录身份与绑定账号 %s（%s）不一致，且不擅自切换全局账号，渠道不可用", tool, acc.Label, acc.ID)
	}
	if d.dispatches != nil {
		running, err := d.dispatches.ListRunningAll(ctx)
		if err != nil {
			return fmt.Errorf("无法确认 %s 运行中任务占用状态，拒绝盲目绑定账号 %s，渠道不可用", tool, acc.Label)
		}
		for _, dsp := range running {
			if excludeRunID != "" && dsp.RunID == excludeRunID {
				continue
			}
			if !dispatchUsesTool(dsp, tool) {
				continue
			}
			otherAccount := activeDispatchBoundAccount(ctx, d, dsp.RunID)
			if otherAccount != "" && otherAccount != acc.ID {
				return fmt.Errorf("%s 正被运行中任务 %s（账号 %s）占用，无法绑定账号 %s，渠道不可用", tool, dsp.RunID, otherAccount, acc.Label)
			}
		}
	}
	return nil
}

// activeDispatchBoundAccount 读取运行中任务的原始选型快照里绑定的 accountId；未知时返回空串。
func activeDispatchBoundAccount(ctx context.Context, d *deps, runID string) string {
	if d == nil || d.db == nil || runID == "" {
		return ""
	}
	rows, err := d.db.Archive().ListDecisions(ctx, runID)
	if err != nil {
		return ""
	}
	for _, row := range rows {
		if row.Revision != 0 || row.PolicyVersion == "" {
			continue
		}
		var chosen struct {
			Selected *api.ModelCandidateKey `json:"selected"`
		}
		if json.Unmarshal([]byte(row.ChosenJSON), &chosen) == nil && chosen.Selected != nil {
			return strings.TrimSpace(chosen.Selected.AccountID)
		}
	}
	return ""
}

// dispatchUsesTool 同时兼容新旧下发协议：优先看 executor 字段，其次看 coord 与 tier 首词。
func dispatchUsesTool(dsp store.Dispatch, tool string) bool {
	if strings.EqualFold(strings.TrimSpace(dsp.Executor), tool) {
		return true
	}
	if tierUsesTool(dsp.Coord, tool) {
		return true
	}
	return tierUsesTool(dsp.Tier, tool)
}

// tierUsesTool 判断下发记录的档位坐标首词是否就是这个工具（如 "claude --model ..." 首词 claude）。
func tierUsesTool(tier, tool string) bool {
	tier = strings.TrimSpace(tier)
	if tier == "" {
		return false
	}
	head := strings.Fields(tier)
	if len(head) == 0 {
		return false
	}
	return strings.EqualFold(head[0], tool)
}

func toCLIAccountItem(a store.CLIAccount) api.CLIAccountItem {
	return api.CLIAccountItem{
		ID: a.ID, Tool: a.Tool, Label: a.Label, IsActive: a.IsActive,
		CreatedAt: a.CreatedAt, LastSwitchedAt: a.LastSwitchedAt,
	}
}

// newCLIAccountID 生成账号记录的短随机 ID。
func newCLIAccountID() (string, error) {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("生成 CLI 账号 ID 失败: %w", err)
	}
	return "cli-" + hex.EncodeToString(buf), nil
}
