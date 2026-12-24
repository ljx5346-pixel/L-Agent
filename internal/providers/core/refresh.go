// 静默续期调度器、同账号并发合并（singleflight）与失败指数退避。
//
// 部分设计与实现翻译/借鉴自 JetHub（MIT License, Copyright (c) 2026 Jet）：
// refresh.ts、refresh-scheduler.ts、refresh-failure.ts。
package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// 缺省续期调度参数，与 JetHub refresh.ts / refresh-scheduler.ts 保持同口径。
const (
	// DefaultRefreshLeadWindow 在凭据到期前提前 1 小时触发静默续期。
	DefaultRefreshLeadWindow = time.Hour
	// DefaultRefreshScanInterval 后台巡检周期默认 10 分钟。
	DefaultRefreshScanInterval = 10 * time.Minute
	// DefaultRefreshBaseBackoff 临时失败首次退避 1 分钟，逐次指数翻倍。
	DefaultRefreshBaseBackoff = time.Minute
	// DefaultRefreshMaxBackoff 指数退避上限 30 分钟。
	DefaultRefreshMaxBackoff = 30 * time.Minute
	// DefaultRefreshCallTimeout 单次上游续期调用超时上限。
	DefaultRefreshCallTimeout = 60 * time.Second
)

// RefreshOutcome 是单次账号续期的执行结果摘要。
type RefreshOutcome struct {
	AccountID string
	Provider  string
	Status    string // ok、failed、skipped
	Message   string
	ExpiresAt int64
	Terminal  bool
	Err       error
}

// RefreshAllSummary 是批量续期的统计结果。
type RefreshAllSummary struct {
	Total     int
	Succeeded int
	Failed    int
	Skipped   int
}

// RefreshSchedulerOptions 配置静默续期调度器行为。
type RefreshSchedulerOptions struct {
	ScanInterval time.Duration
	LeadWindow   time.Duration
	BaseBackoff  time.Duration
	MaxBackoff   time.Duration
	CallTimeout  time.Duration
	Now          func() time.Time
	// OnLog 可选内部诊断日志回调。
	OnLog func(level, msg string)
}

type accountBackoffState struct {
	streak      int
	nextRetryAt time.Time
	terminal    bool
}

type refreshFlight struct {
	done    chan struct{}
	outcome RefreshOutcome
}

// ProviderLookup 按渠道标识查找已注册的 Provider 实例，由 Registry 满足。
type ProviderLookup interface {
	Get(provider string) (Provider, bool)
}

// RefreshScheduler 后台定时扫描即将到期的可续期账号，自动触发 Provider.Refresh，
// 并将同一账号的并发续期请求通过 singleflight 合并为单次刷新，避免令牌互踢。
type RefreshScheduler struct {
	pool     *Pool
	lookup   ProviderLookup
	interval time.Duration
	lead     time.Duration
	baseWait time.Duration
	maxWait  time.Duration
	timeout  time.Duration
	now      func() time.Time
	onLog    func(level, msg string)

	mu       sync.Mutex
	started  bool
	cancel   context.CancelFunc
	wg       sync.WaitGroup
	wakeCh   chan struct{}
	flights  map[string]*refreshFlight
	backoffs map[string]*accountBackoffState
	scanning atomic.Bool
}

// NewRefreshScheduler 创建静默续期调度器。
func NewRefreshScheduler(pool *Pool, lookup ProviderLookup, opts RefreshSchedulerOptions) *RefreshScheduler {
	interval := opts.ScanInterval
	if interval <= 0 {
		interval = DefaultRefreshScanInterval
	}
	lead := opts.LeadWindow
	if lead <= 0 {
		lead = DefaultRefreshLeadWindow
	}
	baseWait := opts.BaseBackoff
	if baseWait <= 0 {
		baseWait = DefaultRefreshBaseBackoff
	}
	maxWait := opts.MaxBackoff
	if maxWait <= 0 {
		maxWait = DefaultRefreshMaxBackoff
	}
	if maxWait < baseWait {
		maxWait = baseWait
	}
	timeout := opts.CallTimeout
	if timeout <= 0 {
		timeout = DefaultRefreshCallTimeout
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &RefreshScheduler{
		pool:     pool,
		lookup:   lookup,
		interval: interval,
		lead:     lead,
		baseWait: baseWait,
		maxWait:  maxWait,
		timeout:  timeout,
		now:      nowFn,
		onLog:    opts.OnLog,
		wakeCh:   make(chan struct{}, 1),
		flights:  make(map[string]*refreshFlight),
		backoffs: make(map[string]*accountBackoffState),
	}
}

// Start 无条件武装后台定时巡检（即使冷启动时账号池为空，也保持武装等待首账号入库），
// 启动后立即执行一轮巡检。重复调用幂等。
func (s *RefreshScheduler) Start(ctx context.Context) {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	s.started = true
	s.wg.Add(1)
	s.mu.Unlock()

	s.log("info", fmt.Sprintf("静默续期调度器已武装（巡检间隔 %s，提前窗口 %s）", s.interval, s.lead))

	go func() {
		defer s.wg.Done()
		s.scanSafely(runCtx)
		ticker := time.NewTicker(s.interval)
		defer ticker.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-ticker.C:
				s.scanSafely(runCtx)
			case <-s.wakeCh:
				s.scanSafely(runCtx)
			}
		}
	}()
}

// Stop 停止后台续期调度并等待正在进行的巡检退出。
func (s *RefreshScheduler) Stop() {
	s.mu.Lock()
	if !s.started {
		s.mu.Unlock()
		return
	}
	cancel := s.cancel
	s.cancel = nil
	s.started = false
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	s.wg.Wait()
}

// IsRunning 报告调度器是否已武装运行。
func (s *RefreshScheduler) IsRunning() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.started
}

// NotifyAccountAdded 在新账号入库或重登完成后清除该账号退避并唤醒一次轻量检查。
func (s *RefreshScheduler) NotifyAccountAdded(accountID string) {
	if accountID != "" {
		s.ResetAccountBackoff(accountID)
	}
	select {
	case s.wakeCh <- struct{}{}:
	default:
	}
}

// ResetAccountBackoff 清除账号的退避计数与终态停止标记（用户重新登录后调用）。
func (s *RefreshScheduler) ResetAccountBackoff(accountID string) {
	s.mu.Lock()
	delete(s.backoffs, accountID)
	s.mu.Unlock()
}

// ScanOnce 扫描全部可续期且处于提前窗口（或已过期）的账号并依次刷新。
// 已标记 reauth_required、永久锁定或仍处于退避冷却期内的账号会被跳过。
func (s *RefreshScheduler) ScanOnce(ctx context.Context) RefreshAllSummary {
	var summary RefreshAllSummary
	accounts, err := s.pool.ListAccounts(ctx, "")
	if err != nil {
		s.log("warn", fmt.Sprintf("续期巡检读取账号列表失败: %v", err))
		return summary
	}
	now := s.now()
	leadDeadlineMs := now.Add(s.lead).UnixMilli()

	for _, acc := range accounts {
		if ctx.Err() != nil {
			break
		}
		if !s.isDueForScheduledRefresh(acc, now, leadDeadlineMs) {
			continue
		}
		summary.Total++
		outcome := s.RefreshAccount(ctx, acc.ID)
		switch outcome.Status {
		case LogStatusOK:
			summary.Succeeded++
		case LogStatusSkipped:
			summary.Skipped++
		default:
			summary.Failed++
		}
	}
	return summary
}

// RefreshAll 手动触发指定渠道（provider 为空时为全部渠道）的批量续期。
// 跳过不可续期、永久锁定与需重登的账号；逐账号串行执行以防集中触发上游风控。
func (s *RefreshScheduler) RefreshAll(ctx context.Context, provider string) RefreshAllSummary {
	var summary RefreshAllSummary
	accounts, err := s.pool.ListAccounts(ctx, provider)
	if err != nil {
		s.log("warn", fmt.Sprintf("批量续期读取账号列表失败: %v", err))
		return summary
	}
	for _, acc := range accounts {
		if ctx.Err() != nil {
			break
		}
		summary.Total++
		if !acc.Refreshable || acc.Status == AccountStatusReauthRequired || acc.Status == AccountStatusLocked {
			summary.Skipped++
			continue
		}
		// 手动批量续期绕过临时退避窗口，但不绕过 reauth_required。
		outcome := s.RefreshAccount(ctx, acc.ID)
		switch outcome.Status {
		case LogStatusOK:
			summary.Succeeded++
		case LogStatusSkipped:
			summary.Skipped++
		default:
			summary.Failed++
		}
	}
	return summary
}

// RefreshAccount 对指定账号执行一次续期。
// 同一 accountID 的并发调用通过 singleflight 合并为单次上游刷新，避免轮换型 refresh_token 互踢。
func (s *RefreshScheduler) RefreshAccount(ctx context.Context, accountID string) RefreshOutcome {
	s.mu.Lock()
	if fl, exists := s.flights[accountID]; exists {
		s.mu.Unlock()
		select {
		case <-fl.done:
			return fl.outcome
		case <-ctx.Done():
			return RefreshOutcome{
				AccountID: accountID,
				Status:    LogStatusFailed,
				Message:   "等待续期被取消",
				Err:       ctx.Err(),
			}
		}
	}
	fl := &refreshFlight{done: make(chan struct{})}
	s.flights[accountID] = fl
	s.mu.Unlock()

	go func() {
		defer close(fl.done)
		// 合并后的单次续期使用独立超时上下文，避免单个调用方取消导致其它共享等待者失败。
		callCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.timeout)
		defer cancel()

		outcome := s.doRefreshAccount(callCtx, accountID)
		fl.outcome = outcome

		s.mu.Lock()
		delete(s.flights, accountID)
		s.mu.Unlock()
	}()

	select {
	case <-fl.done:
		return fl.outcome
	case <-ctx.Done():
		return RefreshOutcome{
			AccountID: accountID,
			Status:    LogStatusFailed,
			Message:   "续期请求已取消",
			Err:       ctx.Err(),
		}
	}
}

func (s *RefreshScheduler) scanSafely(ctx context.Context) {
	// 防重入闸门：上一轮巡检尚未完成时跳过本轮，避免叠加刷新。
	if !s.scanning.CompareAndSwap(false, true) {
		s.log("warn", "上一轮静默续期巡检尚未结束，跳过本轮")
		return
	}
	defer s.scanning.Store(false)
	s.ScanOnce(ctx)
}

func (s *RefreshScheduler) isDueForScheduledRefresh(acc store.ProviderAccount, now time.Time, leadDeadlineMs int64) bool {
	if !acc.Refreshable {
		return false
	}
	if acc.Status == AccountStatusReauthRequired || acc.Status == AccountStatusLocked {
		return false
	}
	if s.lookup != nil {
		if _, ok := s.lookup.Get(acc.Provider); !ok {
			return false
		}
	}
	s.mu.Lock()
	bs := s.backoffs[acc.ID]
	inBackoff := bs != nil && (bs.terminal || now.Before(bs.nextRetryAt))
	s.mu.Unlock()
	if inBackoff {
		return false
	}
	// 已过期或距到期不足提前窗口，均触发续期；ExpiresAt==0 表示永久或未知到期时间，不主动空转。
	if acc.Status == AccountStatusExpired {
		return true
	}
	return acc.ExpiresAt > 0 && acc.ExpiresAt <= leadDeadlineMs
}

func (s *RefreshScheduler) doRefreshAccount(ctx context.Context, accountID string) RefreshOutcome {
	acc, err := s.pool.GetAccount(ctx, accountID)
	if err != nil {
		return RefreshOutcome{
			AccountID: accountID,
			Status:    LogStatusFailed,
			Message:   FriendlyHintOf(err),
			Err:       err,
		}
	}
	if !acc.Refreshable {
		msg := "该账号不支持静默续期"
		s.pool.RecordRefreshLog(ctx, store.RefreshLog{
			Provider:  acc.Provider,
			AccountID: acc.ID,
			Action:    ActionRefresh,
			Status:    LogStatusSkipped,
			Summary:   msg,
		})
		return RefreshOutcome{
			AccountID: acc.ID,
			Provider:  acc.Provider,
			Status:    LogStatusSkipped,
			Message:   msg,
			ExpiresAt: acc.ExpiresAt,
		}
	}
	if s.lookup == nil {
		err := &ProviderError{
			Kind:         ErrProviderNotFound,
			Provider:     acc.Provider,
			AccountID:    acc.ID,
			Message:      "渠道注册表未初始化",
			FriendlyHint: "渠道注册表未就绪，暂时无法续期",
		}
		return RefreshOutcome{AccountID: acc.ID, Provider: acc.Provider, Status: LogStatusFailed, Message: err.FriendlyHint, Err: err}
	}
	prov, ok := s.lookup.Get(acc.Provider)
	if !ok {
		msg := fmt.Sprintf("渠道 %s 尚未注册适配器", DefaultDisplayName(acc.Provider))
		s.pool.RecordRefreshLog(ctx, store.RefreshLog{
			Provider:  acc.Provider,
			AccountID: acc.ID,
			Action:    ActionRefresh,
			Status:    LogStatusSkipped,
			Summary:   msg,
		})
		return RefreshOutcome{
			AccountID: acc.ID,
			Provider:  acc.Provider,
			Status:    LogStatusSkipped,
			Message:   msg,
			ExpiresAt: acc.ExpiresAt,
		}
	}

	cred, err := s.pool.LoadCredential(acc)
	if err != nil {
		hint := "本地加密凭据缺失或解密失败，请重新登录该账号"
		st := AccountStatusReauthRequired
		_, _ = s.pool.UpdateAccount(ctx, acc.ID, store.AccountPatch{
			Status:    &st,
			LastError: &hint,
		})
		s.markTerminalBackoff(acc.ID)
		s.pool.RecordRefreshLog(ctx, store.RefreshLog{
			Provider:  acc.Provider,
			AccountID: acc.ID,
			Action:    ActionRefresh,
			Status:    LogStatusFailed,
			Summary:   hint,
			Detail:    err.Error(),
		})
		return RefreshOutcome{
			AccountID: acc.ID,
			Provider:  acc.Provider,
			Status:    LogStatusFailed,
			Message:   hint,
			Terminal:  true,
			Err:       NewAuthExpiredError(acc.Provider, acc.ID, "", hint, err),
		}
	}

	prevStatus := acc.Status
	refreshing := AccountStatusRefreshing
	_, _ = s.pool.UpdateAccount(ctx, acc.ID, store.AccountPatch{Status: &refreshing})

	res, err := prov.Refresh(ctx, acc, cred)
	if err != nil {
		return s.handleRefreshError(ctx, acc, prevStatus, err)
	}

	nowMs := s.now().UnixMilli()
	if res != nil && len(res.Credential) > 0 {
		if saveErr := s.pool.SaveCredential(acc, res.Credential); saveErr != nil {
			return s.handleRefreshError(ctx, acc, prevStatus, fmt.Errorf("写入刷新后凭据失败: %w", saveErr))
		}
	}

	nextStatus := AccountStatusOK
	if !acc.Enabled {
		nextStatus = AccountStatusDisabled
	}
	emptyErr := ""
	patch := store.AccountPatch{
		Status:        &nextStatus,
		LastError:     &emptyErr,
		LastRefreshAt: &nowMs,
	}
	expiresAt := acc.ExpiresAt
	if res != nil {
		if res.ExpiresAt > 0 {
			expiresAt = res.ExpiresAt
			patch.ExpiresAt = &expiresAt
		}
		if res.Refreshable != nil {
			patch.Refreshable = res.Refreshable
		}
		if res.Nickname != "" {
			nick := res.Nickname
			patch.Nickname = &nick
		}
		if res.Quota != nil {
			res.Quota.Normalize(nowMs)
			if raw, mErr := json.Marshal(res.Quota); mErr == nil {
				patch.Quota = raw
			}
		}
		if len(res.Meta) > 0 {
			patch.Meta = res.Meta
		}
	}
	_, _ = s.pool.UpdateAccount(ctx, acc.ID, patch)
	s.ResetAccountBackoff(acc.ID)

	summary := "静默续期成功"
	if expiresAt > 0 {
		summary = fmt.Sprintf("静默续期成功，新到期时间 %s", time.UnixMilli(expiresAt).Format("2006-01-02 15:04"))
	}
	s.pool.RecordRefreshLog(ctx, store.RefreshLog{
		Provider:  acc.Provider,
		AccountID: acc.ID,
		Action:    ActionRefresh,
		Status:    LogStatusOK,
		Summary:   summary,
	})
	return RefreshOutcome{
		AccountID: acc.ID,
		Provider:  acc.Provider,
		Status:    LogStatusOK,
		Message:   summary,
		ExpiresAt: expiresAt,
	}
}

func (s *RefreshScheduler) handleRefreshError(ctx context.Context, acc store.ProviderAccount, prevStatus string, err error) RefreshOutcome {
	hint := FriendlyHintOf(err)
	now := s.now()

	if IsTerminalRefreshFailure(err) {
		st := AccountStatusReauthRequired
		if hint == "" || hint == err.Error() {
			hint = "刷新令牌已失效，请在渠道中心重新登录该账号"
		}
		_, _ = s.pool.UpdateAccount(ctx, acc.ID, store.AccountPatch{
			Status:    &st,
			LastError: &hint,
		})
		s.markTerminalBackoff(acc.ID)
		s.pool.RecordRefreshLog(ctx, store.RefreshLog{
			Provider:  acc.Provider,
			AccountID: acc.ID,
			Action:    ActionRefresh,
			Status:    LogStatusFailed,
			Summary:   "续期失败，需重新登录：" + hint,
			Detail:    err.Error(),
		})
		return RefreshOutcome{
			AccountID: acc.ID,
			Provider:  acc.Provider,
			Status:    LogStatusFailed,
			Message:   hint,
			ExpiresAt: acc.ExpiresAt,
			Terminal:  true,
			Err:       err,
		}
	}

	// 临时故障：指数退避重试，保留账号可恢复状态，不把健康账号标死。
	wait, streak := s.recordTransientFailure(acc.ID, now, err)
	restoredStatus := prevStatus
	if restoredStatus == "" || restoredStatus == AccountStatusRefreshing {
		if !acc.Enabled {
			restoredStatus = AccountStatusDisabled
		} else if acc.ExpiresAt > 0 && now.UnixMilli() >= acc.ExpiresAt {
			restoredStatus = AccountStatusExpired
		} else {
			restoredStatus = AccountStatusOK
		}
	}
	_, _ = s.pool.UpdateAccount(ctx, acc.ID, store.AccountPatch{
		Status:    &restoredStatus,
		LastError: &hint,
	})
	summary := fmt.Sprintf("临时续期失败（第 %d 次），%s 后重试：%s", streak, formatDurationZh(wait), hint)
	s.pool.RecordRefreshLog(ctx, store.RefreshLog{
		Provider:  acc.Provider,
		AccountID: acc.ID,
		Action:    ActionRefresh,
		Status:    LogStatusFailed,
		Summary:   summary,
		Detail:    err.Error(),
	})
	return RefreshOutcome{
		AccountID: acc.ID,
		Provider:  acc.Provider,
		Status:    LogStatusFailed,
		Message:   summary,
		ExpiresAt: acc.ExpiresAt,
		Err:       err,
	}
}

func (s *RefreshScheduler) markTerminalBackoff(accountID string) {
	s.mu.Lock()
	s.backoffs[accountID] = &accountBackoffState{terminal: true}
	s.mu.Unlock()
}

func (s *RefreshScheduler) recordTransientFailure(accountID string, now time.Time, err error) (time.Duration, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.backoffs[accountID]
	if !ok {
		st = &accountBackoffState{}
		s.backoffs[accountID] = st
	}
	st.terminal = false
	st.streak++

	wait := s.baseWait
	for i := 1; i < st.streak; i++ {
		wait *= 2
		if wait >= s.maxWait {
			wait = s.maxWait
			break
		}
	}
	if ra := RetryAfterOf(err); ra > wait {
		wait = ra
		if wait > s.maxWait {
			wait = s.maxWait
		}
	}
	if errors.Is(err, context.Canceled) {
		wait = s.baseWait
	}
	st.nextRetryAt = now.Add(wait)
	return wait, st.streak
}

func (s *RefreshScheduler) log(level, msg string) {
	if s.onLog != nil {
		s.onLog(level, msg)
	}
}
