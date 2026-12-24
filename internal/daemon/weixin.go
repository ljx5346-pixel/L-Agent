// daemon 级微信渠道服务：装配 weixin.Controller、DPAPI 凭据适配、会话宿主、RPC 接口与状态栏数据源。
//
// 翻译自 @xmanrui/dsh-im（MIT License, Copyright (c) 2026 xmanrui）的
// src/channels/weixin/weixin-controller.mjs 与 src/channels/weixin/harness-client.mjs。
package daemon

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/approval"
	"github.com/ljx5346-pixel/L-Agent/internal/buildinfo"
	"github.com/ljx5346-pixel/L-Agent/internal/im/weixin"
	wxapi "github.com/ljx5346-pixel/L-Agent/internal/im/weixin/api"
	"github.com/ljx5346-pixel/L-Agent/internal/paths"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
	"github.com/ljx5346-pixel/L-Agent/internal/session"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

const (
	weixinDirName               = "im/weixin"
	weixinConfigFileName        = "config.json"
	weixinWorkspacesFileName    = "workspaces.json"
	weixinMaxDiagnosticEntries  = 100
	weixinWatchIntervalIdle     = 2 * time.Second
	weixinWatchIntervalActive   = 500 * time.Millisecond
	weixinDefaultHistoryLimit   = 20
	weixinMaxHistoryLimit       = 100
	weixinDefaultReplyTimeout   = 10 * time.Minute
	weixinPresetDefault         = "default"
	weixinPresetMainAgent       = "main-agent"
)

// weixinCredentialStore 把 store.CredentialStore（DPAPI）适配到 weixin.CredentialStore。
// token 仅以密文落盘于 <HOME>/credentials，缺失时返回空串与 nil。
type weixinCredentialStore struct {
	inner store.CredentialStore
}

func (s *weixinCredentialStore) Resolve(ref string) (string, error) {
	raw, err := s.inner.Load(ref)
	if err != nil {
		if errors.Is(err, store.ErrCredentialNotFound) {
			return "", nil
		}
		return "", err
	}
	return strings.TrimSpace(string(raw)), nil
}

func (s *weixinCredentialStore) Set(ref, value string) error {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return s.inner.Delete(ref)
	}
	return s.inner.Save(ref, []byte(trimmed))
}

func (s *weixinCredentialStore) Unset(ref string) error {
	return s.inner.Delete(ref)
}

// weixinLogger 同时把微信日志转交 slog 并保留脱敏后的近期诊断条目供界面查询。
type weixinLogger struct {
	base *slog.Logger

	mu      sync.Mutex
	entries []api.WeixinDiagnosticEntry
}

func newWeixinLogger(base *slog.Logger) *weixinLogger {
	return &weixinLogger{base: base}
}

func (l *weixinLogger) record(level, msg string, args ...any) {
	botID := ""
	for i := 0; i+1 < len(args); i += 2 {
		if k, ok := args[i].(string); ok && k == "botId" {
			if v, ok := args[i+1].(string); ok {
				botID = v
			}
		}
	}
	entry := api.WeixinDiagnosticEntry{
		At:      time.Now().UnixMilli(),
		Level:   level,
		BotID:   botID,
		Message: msg,
	}
	l.mu.Lock()
	l.entries = append(l.entries, entry)
	if len(l.entries) > weixinMaxDiagnosticEntries {
		l.entries = append([]api.WeixinDiagnosticEntry(nil), l.entries[len(l.entries)-weixinMaxDiagnosticEntries:]...)
	}
	l.mu.Unlock()
}

func (l *weixinLogger) snapshot(botID string, limit int) []api.WeixinDiagnosticEntry {
	if limit <= 0 || limit > weixinMaxDiagnosticEntries {
		limit = weixinMaxDiagnosticEntries
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]api.WeixinDiagnosticEntry, 0, len(l.entries))
	for i := len(l.entries) - 1; i >= 0 && len(out) < limit; i-- {
		e := l.entries[i]
		if botID != "" && e.BotID != "" && e.BotID != botID {
			continue
		}
		out = append(out, e)
	}
	return out
}

func (l *weixinLogger) Error(msg string, args ...any) {
	l.record("error", msg, args...)
	l.base.Error(msg, args...)
}

func (l *weixinLogger) Warn(msg string, args ...any) {
	l.record("warn", msg, args...)
	l.base.Warn(msg, args...)
}

func (l *weixinLogger) Info(msg string, args ...any) {
	l.record("info", msg, args...)
	l.base.Info(msg, args...)
}

func (l *weixinLogger) Debug(msg string, args ...any) {
	l.base.Debug(msg, args...)
}

type weixinActiveRun struct {
	key string
	run *sessionRun
}

type weixinService struct {
	d        *deps
	logger   *slog.Logger
	wxLog    *weixinLogger
	status   *statusService
	sessions *sessionService

	mu          sync.Mutex
	rootDir     string
	configStore *weixin.ConfigStore
	workspaces  *weixin.WorkspaceStore
	states      map[string]*weixin.StateStore
	ctrl        *weixin.Controller
	lastTest    *api.WeixinTestMessage
	activeRuns  map[string]weixinActiveRun
	stopCtx     context.Context
	stopCancel  context.CancelFunc
	wg          sync.WaitGroup
	stopped     bool
}

func newWeixinService(d *deps, status *statusService, sessions *sessionService) *weixinService {
	log := d.logger.With("module", "weixin")
	return &weixinService{
		d:          d,
		logger:     log,
		wxLog:      newWeixinLogger(log),
		status:     status,
		sessions:   sessions,
		states:     make(map[string]*weixin.StateStore),
		activeRuns: make(map[string]weixinActiveRun),
	}
}

func (*weixinService) Name() string { return "weixin" }

func (s *weixinService) defaultWorkspace(ctx context.Context) string {
	if items, err := s.d.workspaces.List(ctx); err == nil {
		for _, item := range items {
			if info, statErr := os.Stat(item.Path); statErr == nil && info.IsDir() {
				return item.Path
			}
		}
	}
	return paths.Home()
}

func (s *weixinService) stateStoreFor(botID string) (*weixin.StateStore, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st, ok := s.states[botID]; ok {
		return st, nil
	}
	dir := filepath.Join(s.rootDir, "accounts", botID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	st := weixin.NewStateStore(filepath.Join(dir, "state.json"))
	if _, err := st.Load(); err != nil {
		return nil, err
	}
	s.states[botID] = st
	return st, nil
}

func (s *weixinService) deleteStateFor(cfg weixin.AccountConfig) error {
	s.mu.Lock()
	st := s.states[cfg.BotID]
	delete(s.states, cfg.BotID)
	rootDir := s.rootDir
	s.mu.Unlock()
	if st == nil {
		st = weixin.NewStateStore(filepath.Join(rootDir, "accounts", cfg.BotID, "state.json"))
	}
	return st.Remove()
}

func (s *weixinService) Start(ctx context.Context) error {
	rootDir := filepath.Join(paths.Home(), filepath.FromSlash(weixinDirName))
	if err := os.MkdirAll(rootDir, 0o700); err != nil {
		return fmt.Errorf("创建微信数据目录失败：%w", err)
	}

	cfgStore := weixin.NewConfigStore(filepath.Join(rootDir, weixinConfigFileName))
	if _, err := cfgStore.Load(); err != nil {
		return fmt.Errorf("加载微信账号配置失败：%w", err)
	}

	wsStore := weixin.NewWorkspaceStore(filepath.Join(rootDir, weixinWorkspacesFileName), s.defaultWorkspace(ctx))
	if _, err := wsStore.Load(); err != nil {
		return fmt.Errorf("加载微信工作区配置失败：%w", err)
	}

	apiClient := wxapi.NewClient(wxapi.ClientOptions{})
	diag := weixin.NewWeixinDiagnostics(weixin.DiagnosticsOptions{Logger: s.wxLog})
	creds := &weixinCredentialStore{inner: store.NewCredentialStore(paths.Home())}

	stopCtx, stopCancel := context.WithCancel(context.Background())

	s.mu.Lock()
	s.rootDir = rootDir
	s.configStore = cfgStore
	s.workspaces = wsStore
	s.stopCtx = stopCtx
	s.stopCancel = stopCancel
	s.stopped = false
	s.mu.Unlock()

	ctrl, err := weixin.NewController(weixin.ControllerOptions{
		API:         apiClient,
		Credentials: creds,
		ConfigStore: cfgStore,
		Workspaces:  wsStore,
		Logger:      s.wxLog,
		Diagnostics: diag,
		DeleteState: s.deleteStateFor,
		CreateRuntime: func(cfg weixin.AccountConfig, token string) (*weixin.Runtime, error) {
			st, err := s.stateStoreFor(cfg.BotID)
			if err != nil {
				return nil, err
			}
			_ = wsStore.Ensure(cfg.BotID, weixin.WorkspaceEnsureOptions{})
			host := s.newSessionHost()
			return weixin.NewRuntime(weixin.RuntimeOptions{
				API:           apiClient,
				Config:        cfg,
				Token:         token,
				State:         st,
				EnsureRunning: host.EnsureRunning,
				AccessPolicy: func() *weixin.AccessPolicy {
					return wsStore.AccessPolicyFor(cfg.BotID)
				},
				ContextEnhancement: func() weixin.ContextEnhancementConfig {
					return wsStore.ContextEnhancementFor(cfg.BotID)
				},
				CreateBridge: func(runCtx context.Context, bc weixin.BridgeContext) (weixin.MessageBridge, error) {
					return weixin.NewBridge(runCtx, bc, wsStore, host)
				},
				Logger:       s.wxLog,
				Diagnostics:  diag,
				ReplyTimeout: weixinDefaultReplyTimeout,
			})
		},
	})
	if err != nil {
		stopCancel()
		return fmt.Errorf("初始化微信账号控制器失败：%w", err)
	}

	s.mu.Lock()
	s.ctrl = ctrl
	s.mu.Unlock()

	if s.status != nil {
		s.status.RegisterSource(s)
		s.status.NotifyChanged()
	}

	// 异步恢复已绑定账号与监听状态变化，避免启动阻塞或关闭时遗留轮询。
	s.wg.Add(2)
	go func() {
		defer s.wg.Done()
		ctrl.Initialize(stopCtx)
		if stopCtx.Err() == nil {
			s.publishChanged()
		}
	}()
	go func() {
		defer s.wg.Done()
		s.watchStatus(stopCtx, ctrl)
	}()

	return nil
}

func (s *weixinService) Stop(ctx context.Context) error {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return nil
	}
	s.stopped = true
	cancel := s.stopCancel
	ctrl := s.ctrl
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if ctrl != nil {
		ctrl.Close()
	}

	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
	return nil
}

// watchStatus 在存在扫码绑定尝试时高频检测状态变化，空闲时低频检查后台重连与统计变化。
func (s *weixinService) watchStatus(ctx context.Context, ctrl *weixin.Controller) {
	last := ctrl.Status()
	lastRev := last.Revision
	lastState := last.State
	lastConnected := last.Totals.Connected
	lastConfigured := last.Totals.Configured
	lastMsgSig := messageStatsSignature(last)

	for {
		interval := weixinWatchIntervalIdle
		if last.Provisioning != nil {
			interval = weixinWatchIntervalActive
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		cur := ctrl.Status()
		msgSig := messageStatsSignature(cur)
		if cur.Revision != lastRev || cur.State != lastState ||
			cur.Totals.Connected != lastConnected || cur.Totals.Configured != lastConfigured ||
			msgSig != lastMsgSig {
			lastRev = cur.Revision
			lastState = cur.State
			lastConnected = cur.Totals.Connected
			lastConfigured = cur.Totals.Configured
			lastMsgSig = msgSig
			s.publishChanged()
		}
		last = cur
	}
}

func messageStatsSignature(st weixin.ControllerStatus) string {
	var b strings.Builder
	for _, bot := range st.Bots {
		fmt.Fprintf(&b, "%s:%d:%d:%s;", bot.BotID, bot.Stats.MessagesReceived, bot.Stats.MessagesReplied, bot.State)
	}
	return b.String()
}

// Fields 实现 StatusSource，接管 services.go 占位数据源中的 weixin 项。
func (s *weixinService) Fields() []api.StatusField {
	s.mu.Lock()
	ctrl := s.ctrl
	s.mu.Unlock()
	if ctrl == nil {
		return []api.StatusField{{Key: statusFieldWeixin, Label: "微信", Value: "未初始化"}}
	}
	st := ctrl.Status()
	value := "未绑定"
	level := ""
	switch {
	case st.Provisioning != nil:
		value = "绑定中"
		level = statusLevelWarn
	case st.Totals.Configured == 0:
		value = "未绑定"
		level = ""
	case st.Totals.Connected == st.Totals.Configured:
		value = fmt.Sprintf("已连接 %d", st.Totals.Connected)
		level = statusLevelOK
	case st.Totals.Connected > 0:
		value = fmt.Sprintf("%d/%d 在线", st.Totals.Connected, st.Totals.Configured)
		level = statusLevelWarn
	default:
		value = "离线"
		for _, bot := range st.Bots {
			if bot.State == "error" {
				level = statusLevelErr
				break
			}
		}
	}
	return []api.StatusField{{Key: statusFieldWeixin, Label: "微信", Value: value, Level: level}}
}

func (s *weixinService) publishChanged() {
	snap := s.snapshot()
	s.d.bus.Publish(api.TopicWeixinChanged, snap)
	if s.status != nil {
		s.status.NotifyChanged()
	}
}

func (s *weixinService) controller() (*weixin.Controller, *weixin.WorkspaceStore, *weixin.ConfigStore, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctrl == nil || s.workspaces == nil || s.configStore == nil {
		return nil, nil, nil, rpc.InternalError("微信服务尚未启动")
	}
	return s.ctrl, s.workspaces, s.configStore, nil
}

func (s *weixinService) snapshot(warnings ...*weixin.PublicError) api.WeixinSnapshot {
	s.mu.Lock()
	ctrl := s.ctrl
	ws := s.workspaces
	lastTest := s.lastTest
	s.mu.Unlock()

	snap := api.WeixinSnapshot{
		SchemaVersion:      1,
		State:              "disconnected",
		Bots:               []api.WeixinBotSnapshot{},
		TestMessage:        lastTest,
		AgentPresetCatalog: weixinPresetChoices(),
		ModelCatalog:       s.weixinModelCatalog(context.Background()),
	}
	if ctrl == nil {
		return snap
	}

	st := ctrl.Status()
	snap.SchemaVersion = st.SchemaVersion
	snap.Revision = st.Revision
	snap.State = st.State
	snap.Totals = api.WeixinSnapshotTotals{
		Configured: st.Totals.Configured,
		Connected:  st.Totals.Connected,
	}
	snap.Provisioning = toAPIProvisioning(st.Provisioning)

	allWarnings := append([]*weixin.PublicError(nil), st.Warnings...)
	allWarnings = append(allWarnings, warnings...)
	for _, w := range allWarnings {
		if pub := toAPIPublicError(w); pub != nil {
			snap.Warnings = append(snap.Warnings, *pub)
		}
		if len(snap.Warnings) >= 8 {
			break
		}
	}

	snap.Bots = make([]api.WeixinBotSnapshot, 0, len(st.Bots))
	for _, b := range st.Bots {
		item := api.WeixinBotSnapshot{
			BotID:      b.BotID,
			State:      b.State,
			Connected:  b.Connected,
			Configured: b.Configured,
			Bot: api.WeixinBotIdentityInfo{
				Name:            b.Bot.Name,
				AccountIDMasked: b.Bot.AccountIDMasked,
			},
			Health: api.WeixinBotHealth{
				Status:        b.Health.Status,
				Summary:       b.Health.Summary,
				LastCheckedAt: b.Health.LastCheckedAt,
			},
			Stats: api.WeixinBotStats{
				MessagesReceived: b.Stats.MessagesReceived,
				MessagesReplied:  b.Stats.MessagesReplied,
			},
			LastMessageError: toAPIMessageFailure(b.LastMessageError),
			Error:            toAPIPublicError(b.Error),
		}
		if ws != nil {
			item.Workspace = ws.WorkspaceFor(b.BotID)
			item.Model = toAPIModelSelection(ws.ModelFor(b.BotID))
			item.AgentPreset = ws.AgentPresetFor(b.BotID)
			item.BusyMessageMode = ws.BusyMessageModeFor(b.BotID)
			item.ContextEnhancement = toAPIContextEnhancement(ws.ContextEnhancementFor(b.BotID))
			item.AccessPolicy = toAPIAccessPolicy(ws.AccessPolicyFor(b.BotID))
			item.Bot.Alias = ws.AliasFor(b.BotID)
		}
		if item.BusyMessageMode == "" {
			item.BusyMessageMode = weixin.BusyMessageModeQueue
		}
		snap.Bots = append(snap.Bots, item)
	}
	return snap
}

func (s *weixinService) RegisterRPC(r *rpc.Router) {
	rpc.Register(r, api.WeixinStatus, func(context.Context, *rpc.Conn, api.Empty) (api.WeixinSnapshot, error) {
		return s.snapshot(), nil
	})

	rpc.Register(r, api.WeixinProvisionBegin, func(ctx context.Context, _ *rpc.Conn, _ api.Empty) (api.WeixinProvisioning, error) {
		ctrl, _, _, err := s.controller()
		if err != nil {
			return api.WeixinProvisioning{}, err
		}
		attempt, err := ctrl.StartProvisioning(ctx)
		s.publishChanged()
		if err != nil {
			return api.WeixinProvisioning{}, mapWeixinRPCError(err)
		}
		return *toAPIProvisioning(attempt), nil
	})

	rpc.Register(r, api.WeixinProvisionPoll, func(_ context.Context, _ *rpc.Conn, p api.WeixinAttemptParams) (api.WeixinProvisioningResult, error) {
		ctrl, _, _, err := s.controller()
		if err != nil {
			return api.WeixinProvisioningResult{}, err
		}
		attempt := ctrl.RegistrationStatus(strings.TrimSpace(p.AttemptID))
		return api.WeixinProvisioningResult{Provisioning: toAPIProvisioning(attempt)}, nil
	})

	rpc.Register(r, api.WeixinProvisionVerify, func(_ context.Context, _ *rpc.Conn, p api.WeixinVerifyParams) (api.WeixinProvisioning, error) {
		ctrl, _, _, err := s.controller()
		if err != nil {
			return api.WeixinProvisioning{}, err
		}
		// 配对码只经内存传递给等待中的轮询协程，严禁落盘或记日志。
		attempt, err := ctrl.SubmitVerification(strings.TrimSpace(p.AttemptID), p.VerifyCode)
		if err != nil {
			return api.WeixinProvisioning{}, mapWeixinRPCError(err)
		}
		s.publishChanged()
		return *toAPIProvisioning(attempt), nil
	})

	rpc.Register(r, api.WeixinProvisionCancel, func(_ context.Context, _ *rpc.Conn, p api.WeixinAttemptParams) (api.WeixinProvisioningResult, error) {
		ctrl, _, _, err := s.controller()
		if err != nil {
			return api.WeixinProvisioningResult{}, err
		}
		attempt := ctrl.CancelProvisioning(strings.TrimSpace(p.AttemptID))
		s.publishChanged()
		return api.WeixinProvisioningResult{Provisioning: toAPIProvisioning(attempt)}, nil
	})

	rpc.Register(r, api.WeixinBotReconnect, func(ctx context.Context, _ *rpc.Conn, p api.WeixinBotParams) (api.WeixinSnapshot, error) {
		ctrl, _, _, err := s.controller()
		if err != nil {
			return api.WeixinSnapshot{}, err
		}
		if _, err := ctrl.ReconnectBot(ctx, strings.TrimSpace(p.BotID)); err != nil {
			s.publishChanged()
			return api.WeixinSnapshot{}, mapWeixinRPCError(err)
		}
		s.publishChanged()
		return s.snapshot(), nil
	})

	rpc.Register(r, api.WeixinBotTest, func(_ context.Context, _ *rpc.Conn, p api.WeixinBotParams) (api.WeixinTestMessage, error) {
		ctrl, _, _, err := s.controller()
		if err != nil {
			return api.WeixinTestMessage{}, err
		}
		res := ctrl.SendConnectionTest(strings.TrimSpace(p.BotID))
		out := api.WeixinTestMessage{
			Sent:  res.Sent,
			Code:  res.Code,
			Error: toAPIPublicError(res.Error),
		}
		s.mu.Lock()
		cp := out
		s.lastTest = &cp
		s.mu.Unlock()
		s.publishChanged()
		return out, nil
	})

	rpc.Register(r, api.WeixinBotDelete, func(_ context.Context, _ *rpc.Conn, p api.WeixinBotParams) (api.WeixinSnapshot, error) {
		ctrl, _, _, err := s.controller()
		if err != nil {
			return api.WeixinSnapshot{}, err
		}
		st, err := ctrl.DeleteBot(strings.TrimSpace(p.BotID))
		s.publishChanged()
		if err != nil {
			return api.WeixinSnapshot{}, mapWeixinRPCError(err)
		}
		return s.snapshot(st.Warnings...), nil
	})

	rpc.Register(r, api.WeixinBotSetWorkspace, func(_ context.Context, _ *rpc.Conn, p api.WeixinSetWorkspaceParams) (api.WeixinSnapshot, error) {
		_, ws, cfgStore, err := s.controller()
		if err != nil {
			return api.WeixinSnapshot{}, err
		}
		botID := strings.TrimSpace(p.BotID)
		if cfgStore.Get(botID) == nil {
			return api.WeixinSnapshot{}, rpc.NewError(api.ErrWeixinBotNotFound, "未找到对应的微信机器人")
		}
		_ = ws.Ensure(botID, weixin.WorkspaceEnsureOptions{})
		clearSessions := func() error {
			st, err := s.stateStoreFor(botID)
			if err != nil {
				return err
			}
			return st.ClearSessions()
		}
		if _, err := ws.SetWorkspace(botID, p.Workspace, clearSessions); err != nil {
			return api.WeixinSnapshot{}, mapWeixinRPCError(err)
		}
		s.publishChanged()
		return s.snapshot(), nil
	})

	rpc.Register(r, api.WeixinBotSetModel, func(_ context.Context, _ *rpc.Conn, p api.WeixinSetModelParams) (api.WeixinSnapshot, error) {
		_, ws, cfgStore, err := s.controller()
		if err != nil {
			return api.WeixinSnapshot{}, err
		}
		botID := strings.TrimSpace(p.BotID)
		if cfgStore.Get(botID) == nil {
			return api.WeixinSnapshot{}, rpc.NewError(api.ErrWeixinBotNotFound, "未找到对应的微信机器人")
		}
		_ = ws.Ensure(botID, weixin.WorkspaceEnsureOptions{})
		if err := ws.SetModel(botID, fromAPIModelSelection(p.Model)); err != nil {
			return api.WeixinSnapshot{}, mapWeixinRPCError(err)
		}
		s.publishChanged()
		return s.snapshot(), nil
	})

	rpc.Register(r, api.WeixinBotSetAgentPreset, func(_ context.Context, _ *rpc.Conn, p api.WeixinSetAgentPresetParams) (api.WeixinSnapshot, error) {
		_, ws, cfgStore, err := s.controller()
		if err != nil {
			return api.WeixinSnapshot{}, err
		}
		botID := strings.TrimSpace(p.BotID)
		if cfgStore.Get(botID) == nil {
			return api.WeixinSnapshot{}, rpc.NewError(api.ErrWeixinBotNotFound, "未找到对应的微信机器人")
		}
		_ = ws.Ensure(botID, weixin.WorkspaceEnsureOptions{})
		if err := ws.SetAgentPreset(botID, p.AgentPreset); err != nil {
			return api.WeixinSnapshot{}, mapWeixinRPCError(err)
		}
		s.publishChanged()
		return s.snapshot(), nil
	})

	rpc.Register(r, api.WeixinBotSetContextEnhancement, func(_ context.Context, _ *rpc.Conn, p api.WeixinSetContextEnhancementParams) (api.WeixinSnapshot, error) {
		_, ws, cfgStore, err := s.controller()
		if err != nil {
			return api.WeixinSnapshot{}, err
		}
		botID := strings.TrimSpace(p.BotID)
		if cfgStore.Get(botID) == nil {
			return api.WeixinSnapshot{}, rpc.NewError(api.ErrWeixinBotNotFound, "未找到对应的微信机器人")
		}
		_ = ws.Ensure(botID, weixin.WorkspaceEnsureOptions{})
		if _, err := ws.SetContextEnhancement(botID, fromAPIContextEnhancement(p.ContextEnhancement)); err != nil {
			return api.WeixinSnapshot{}, mapWeixinRPCError(err)
		}
		s.publishChanged()
		return s.snapshot(), nil
	})

	rpc.Register(r, api.WeixinBotSetBusyMessageMode, func(_ context.Context, _ *rpc.Conn, p api.WeixinSetBusyMessageModeParams) (api.WeixinSnapshot, error) {
		_, ws, cfgStore, err := s.controller()
		if err != nil {
			return api.WeixinSnapshot{}, err
		}
		botID := strings.TrimSpace(p.BotID)
		if cfgStore.Get(botID) == nil {
			return api.WeixinSnapshot{}, rpc.NewError(api.ErrWeixinBotNotFound, "未找到对应的微信机器人")
		}
		_ = ws.Ensure(botID, weixin.WorkspaceEnsureOptions{})
		if _, err := ws.SetBusyMessageMode(botID, p.BusyMessageMode); err != nil {
			return api.WeixinSnapshot{}, mapWeixinRPCError(err)
		}
		s.publishChanged()
		return s.snapshot(), nil
	})

	rpc.Register(r, api.WeixinBotSetAccessPolicy, func(_ context.Context, _ *rpc.Conn, p api.WeixinSetAccessPolicyParams) (api.WeixinSnapshot, error) {
		_, ws, cfgStore, err := s.controller()
		if err != nil {
			return api.WeixinSnapshot{}, err
		}
		botID := strings.TrimSpace(p.BotID)
		if cfgStore.Get(botID) == nil {
			return api.WeixinSnapshot{}, rpc.NewError(api.ErrWeixinBotNotFound, "未找到对应的微信机器人")
		}
		_ = ws.Ensure(botID, weixin.WorkspaceEnsureOptions{})
		if _, err := ws.SetAccessPolicy(botID, fromAPIAccessPolicy(p.AccessPolicy)); err != nil {
			return api.WeixinSnapshot{}, mapWeixinRPCError(err)
		}
		s.publishChanged()
		return s.snapshot(), nil
	})

	rpc.Register(r, api.WeixinBotSetAlias, func(_ context.Context, _ *rpc.Conn, p api.WeixinSetAliasParams) (api.WeixinSnapshot, error) {
		_, ws, cfgStore, err := s.controller()
		if err != nil {
			return api.WeixinSnapshot{}, err
		}
		botID := strings.TrimSpace(p.BotID)
		if cfgStore.Get(botID) == nil {
			return api.WeixinSnapshot{}, rpc.NewError(api.ErrWeixinBotNotFound, "未找到对应的微信机器人")
		}
		_ = ws.Ensure(botID, weixin.WorkspaceEnsureOptions{})
		if _, err := ws.SetAlias(botID, p.Alias); err != nil {
			return api.WeixinSnapshot{}, mapWeixinRPCError(err)
		}
		s.publishChanged()
		return s.snapshot(), nil
	})

	rpc.Register(r, api.WeixinDiagnostics, func(_ context.Context, _ *rpc.Conn, p api.WeixinDiagnosticsParams) (api.WeixinDiagnosticsResult, error) {
		snap := s.snapshot()
		botID := strings.TrimSpace(p.BotID)
		bots := snap.Bots
		if botID != "" {
			filtered := make([]api.WeixinBotSnapshot, 0, 1)
			for _, b := range snap.Bots {
				if b.BotID == botID {
					filtered = append(filtered, b)
				}
			}
			bots = filtered
		}
		return api.WeixinDiagnosticsResult{
			Bots:    bots,
			Entries: s.wxLog.snapshot(botID, p.Limit),
		}, nil
	})

	rpc.Register(r, api.WeixinSend, func(ctx context.Context, _ *rpc.Conn, p api.WeixinSendParams) (api.WeixinSendResult, error) {
		return s.sendProactive(ctx, p)
	})
}

// ---------- 主动发送（供 myagent im send 调用） ----------

type weixinContactCandidate struct {
	Name     string
	Aliases  []string
	Channel  string
	BotID    string
	TargetID string
}

func (c weixinContactCandidate) keys() []string {
	out := make([]string, 0, 1+len(c.Aliases))
	if strings.TrimSpace(c.Name) != "" {
		out = append(out, strings.TrimSpace(c.Name))
	}
	for _, a := range c.Aliases {
		if trimmed := strings.TrimSpace(a); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func (s *weixinService) sendProactive(ctx context.Context, p api.WeixinSendParams) (api.WeixinSendResult, error) {
	query := strings.TrimSpace(p.Query)
	if query == "" {
		return api.WeixinSendResult{}, rpc.InvalidParams("联系人姓名或别名不能为空")
	}
	if strings.TrimSpace(p.Text) == "" {
		return api.WeixinSendResult{}, rpc.InvalidParams("消息正文不能为空")
	}
	format := strings.ToLower(strings.TrimSpace(p.Format))
	if format == "" {
		format = api.WeixinFormatPlain
	}
	if format != api.WeixinFormatPlain && format != api.WeixinFormatMarkdown {
		return api.WeixinSendResult{}, rpc.InvalidParams(fmt.Sprintf("format 只接受 plain 或 markdown，实际为 %q", p.Format))
	}

	ctrl, ws, cfgStore, err := s.controller()
	if err != nil {
		return api.WeixinSendResult{}, err
	}

	candidates, err := s.listContactCandidates(ctx, ws, cfgStore)
	if err != nil {
		return api.WeixinSendResult{}, rpc.NewError(api.ErrWeixinError, fmt.Sprintf("读取通讯录失败：%v", err))
	}
	matched := matchWeixinContacts(candidates, query)
	if len(matched) == 0 {
		return api.WeixinSendResult{}, rpc.NewError(api.ErrWeixinTargetNotFound, fmt.Sprintf("未找到联系人：%s", query))
	}
	if len(matched) > 1 {
		names := make([]string, 0, len(matched))
		for _, m := range matched {
			names = append(names, m.Name)
		}
		return api.WeixinSendResult{}, rpc.NewError(api.ErrWeixinTargetAmbiguous, fmt.Sprintf("匹配到多个联系人（%s）：%s", query, strings.Join(names, "、")))
	}

	chosen := matched[0]
	botCfg := cfgStore.Get(chosen.BotID)
	if botCfg == nil {
		return api.WeixinSendResult{}, rpc.NewError(api.ErrWeixinBotNotFound, fmt.Sprintf("联系人「%s」对应的微信机器人未配置：%s", chosen.Name, chosen.BotID))
	}

	target, ok := resolveDeliveryTarget(ws, *botCfg, chosen)
	if !ok {
		return api.WeixinSendResult{}, rpc.NewError(api.ErrWeixinTargetNotFound, fmt.Sprintf("未找到联系人「%s」的可用投递目标", chosen.Name))
	}

	sendErr := ctrl.WithRuntime(chosen.BotID, func(rt *weixin.Runtime) error {
		return rt.SendProactiveText(ctx, target, p.Text, format)
	})
	if sendErr != nil {
		code := weixinErrorCode(sendErr)
		if code == "bot-not-connected" {
			return api.WeixinSendResult{}, rpc.NewError(api.ErrWeixinNotConnected, "微信机器人当前离线，请在桌面端恢复连接后重试")
		}
		if code == "workspace-bot-not-found" {
			return api.WeixinSendResult{}, rpc.NewError(api.ErrWeixinBotNotFound, sendErr.Error())
		}
		return api.WeixinSendResult{}, rpc.NewError(api.ErrWeixinDeliveryFailed, sendErr.Error())
	}

	return api.WeixinSendResult{
		Sent:     true,
		Name:     chosen.Name,
		BotID:    chosen.BotID,
		TargetID: chosen.TargetID,
	}, nil
}

func (s *weixinService) listContactCandidates(ctx context.Context, ws *weixin.WorkspaceStore, cfgStore *weixin.ConfigStore) ([]weixinContactCandidate, error) {
	var out []weixinContactCandidate
	seen := make(map[string]struct{})

	records, err := s.d.providers.ListImportedContacts(ctx)
	if err != nil {
		return nil, err
	}
	for _, rec := range records {
		if !rec.Enabled {
			continue
		}
		var payload struct {
			Name     string   `json:"name"`
			Aliases  []string `json:"aliases"`
			Channel  string   `json:"channel"`
			BotID    string   `json:"botId"`
			TargetID string   `json:"targetId"`
		}
		if err := json.Unmarshal(rec.PayloadJSON, &payload); err != nil {
			continue
		}
		ch := strings.TrimSpace(payload.Channel)
		if ch != "" && !strings.EqualFold(ch, "weixin") {
			continue
		}
		botID := strings.TrimSpace(payload.BotID)
		targetID := strings.TrimSpace(payload.TargetID)
		name := strings.TrimSpace(payload.Name)
		if name == "" {
			name = strings.TrimSpace(rec.Name)
		}
		if botID == "" || targetID == "" || name == "" {
			continue
		}
		key := botID + "\x00" + targetID
		seen[key] = struct{}{}
		out = append(out, weixinContactCandidate{
			Name:     name,
			Aliases:  payload.Aliases,
			Channel:  "weixin",
			BotID:    botID,
			TargetID: targetID,
		})
	}

	for _, cfg := range cfgStore.List() {
		targets, err := ws.ListDeliveryTargets(cfg.BotID)
		if err != nil {
			continue
		}
		for _, t := range targets {
			key := cfg.BotID + "\x00" + t.TargetID
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			name := strings.TrimSpace(t.Name)
			if name == "" {
				name = t.TargetID
			}
			out = append(out, weixinContactCandidate{
				Name:     name,
				Channel:  "weixin",
				BotID:    cfg.BotID,
				TargetID: t.TargetID,
			})
		}
	}
	return out, nil
}

func matchWeixinContacts(candidates []weixinContactCandidate, query string) []weixinContactCandidate {
	q := strings.ToLower(strings.TrimSpace(query))
	var exact, partial []weixinContactCandidate
	for _, c := range candidates {
		keys := c.keys()
		isExact := false
		isPartial := false
		for _, k := range keys {
			kl := strings.ToLower(k)
			if kl == q {
				isExact = true
				break
			}
			if strings.Contains(kl, q) {
				isPartial = true
			}
		}
		if isExact {
			exact = append(exact, c)
		} else if isPartial {
			partial = append(partial, c)
		}
	}
	if len(exact) > 0 {
		return exact
	}
	return partial
}

func resolveDeliveryTarget(ws *weixin.WorkspaceStore, cfg weixin.AccountConfig, c weixinContactCandidate) (weixin.DeliveryTarget, bool) {
	targets, err := ws.ListDeliveryTargets(cfg.BotID)
	if err == nil {
		for _, t := range targets {
			if t.TargetID == c.TargetID {
				return t, true
			}
			if to, _ := t.Route["toUserId"].(string); to != "" && to == c.TargetID {
				return t, true
			}
		}
	}
	if c.TargetID != "" && c.TargetID == cfg.OwnerUserID {
		return weixin.DeliveryTarget{
			TargetID: c.TargetID,
			Name:     c.Name,
			Kind:     "user",
			Route:    map[string]any{"toUserId": cfg.OwnerUserID},
		}, true
	}
	return weixin.DeliveryTarget{}, false
}

// ---------- SessionHost 适配（承接 harness-client.mjs） ----------

func (s *weixinService) newSessionHost() weixin.SessionHost {
	return weixin.SessionHost{
		Version: buildinfo.Version,
		EnsureRunning: func(context.Context) error {
			if s.sessions == nil {
				return &weixin.CodedError{Code: "harness-connect-failed", Message: "会话服务尚未就绪"}
			}
			s.sessions.mu.Lock()
			stopped := s.sessions.stopped
			s.sessions.mu.Unlock()
			if stopped {
				return &weixin.CodedError{Code: "harness-connect-failed", Message: "会话服务正在关闭"}
			}
			return nil
		},
		Lookup:      s.hostLookup,
		Create:      s.hostCreate,
		Ask:         s.hostAsk,
		History:     s.hostHistory,
		Bind:        s.hostBind,
		Workspaces:  s.hostWorkspaces,
		Sessions:    s.hostSessions,
		Rename:      s.hostRename,
		Fork:        s.hostFork,
		Stop:        s.hostStop,
		Models:      s.hostModels,
		SelectModel: s.hostSelectModel,
		Presets:     s.hostPresets,
	}
}

func sameWorkspace(a, b string) bool {
	if strings.TrimSpace(a) == "" || strings.TrimSpace(b) == "" {
		return false
	}
	return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
}

func (s *weixinService) hostLookup(ctx context.Context, scope weixin.SessionScope) (weixin.SessionInfo, error) {
	if strings.TrimSpace(scope.SessionID) == "" {
		return weixin.SessionInfo{}, nil
	}
	row, err := s.d.sessions.Get(ctx, scope.SessionID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return weixin.SessionInfo{}, &weixin.CodedError{Code: "session-not-found", Message: "会话不存在"}
		}
		return weixin.SessionInfo{}, err
	}
	return weixin.SessionInfo{
		ID:        row.ID,
		Title:     row.Title,
		Workspace: row.WorkspacePath,
		Running:   s.sessions.run(row.ID) != nil,
	}, nil
}

func (s *weixinService) hostBind(ctx context.Context, scope weixin.SessionScope) (weixin.SessionInfo, error) {
	if scope.Current != nil && !scope.Current() {
		return weixin.SessionInfo{}, &weixin.CodedError{Code: "workspace-session-stale", Message: "工作区已变更。"}
	}
	row, err := s.d.sessions.Get(ctx, scope.SessionID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return weixin.SessionInfo{}, &weixin.CodedError{Code: "session-not-found", Message: "会话不存在"}
		}
		return weixin.SessionInfo{}, err
	}
	if scope.RequireWorkspace && scope.Workspace != "" && !sameWorkspace(row.WorkspacePath, scope.Workspace) {
		return weixin.SessionInfo{}, &weixin.CodedError{Code: "session-binding-changed", Message: "会话不属于当前工作区。"}
	}
	return weixin.SessionInfo{
		ID:        row.ID,
		Title:     row.Title,
		Workspace: row.WorkspacePath,
		Running:   s.sessions.run(row.ID) != nil,
	}, nil
}

func (s *weixinService) hostCreate(ctx context.Context, scope weixin.SessionScope, model *weixin.ModelSelection, preset string) (string, error) {
	if scope.Current != nil && !scope.Current() {
		return "", &weixin.CodedError{Code: "workspace-session-stale", Message: "工作区已变更。"}
	}
	wsPath := strings.TrimSpace(scope.Workspace)
	if wsPath == "" {
		wsPath = s.defaultWorkspace(ctx)
	}
	params := api.SessionCreateParams{
		WorkspacePath: wsPath,
		Mode:          api.SessionModeInteractive,
		MainAgent:     strings.EqualFold(strings.TrimSpace(preset), weixinPresetMainAgent),
	}
	if model != nil && strings.TrimSpace(model.Provider) != "" && strings.TrimSpace(model.Model) != "" {
		source, modelID, tier, reasoning := toMyAgentModelCoords(*model)
		params.ModelSource = source
		params.ModelID = modelID
		params.Tier = tier
		params.Reasoning = reasoning
	}
	created, err := s.sessions.createSession(ctx, params)
	if err != nil {
		return "", err
	}
	return created.ID, nil
}

func (s *weixinService) hostAsk(ctx context.Context, scope weixin.SessionScope, prompt weixin.Prompt) (weixin.Answer, error) {
	if scope.Current != nil && !scope.Current() {
		return weixin.Answer{NotSubmitted: true}, &weixin.CodedError{Code: "workspace-session-stale", Message: "工作区已变更。"}
	}
	row, err := s.d.sessions.Get(ctx, scope.SessionID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return weixin.Answer{NotSubmitted: true}, &weixin.CodedError{Code: "session-not-found", Message: "会话不存在"}
		}
		return weixin.Answer{NotSubmitted: true}, err
	}
	if scope.Workspace != "" && !sameWorkspace(row.WorkspacePath, scope.Workspace) {
		return weixin.Answer{NotSubmitted: true}, &weixin.CodedError{Code: "session-binding-changed", Message: "会话不属于当前工作区。"}
	}
	if s.sessions.run(row.ID) != nil {
		return weixin.Answer{NotSubmitted: true}, &weixin.CodedError{Code: "session-busy", Message: "当前会话正在处理上一条消息"}
	}

	input := prompt.Text
	if guidance := strings.TrimSpace(prompt.SourceGuidance); guidance != "" {
		if strings.TrimSpace(input) != "" {
			input = guidance + "\n\n" + input
		} else {
			input = guidance
		}
	}

	var attachInputs []api.AttachmentInput
	for _, img := range prompt.Images {
		attachInputs = append(attachInputs, api.AttachmentInput{
			Name:       img.FileName,
			MediaType:  img.MediaType,
			DataBase64: base64.StdEncoding.EncodeToString(img.Bytes),
		})
	}
	attachments, err := saveSessionAttachments(row.ID, attachInputs)
	if err != nil {
		return weixin.Answer{NotSubmitted: true}, err
	}

	baselineSeq := row.EventCount
	// 微信触发的会话默认按架构设计表 11-1 采用 allowlist 审批策略。
	run, err := s.sessions.beginRun(s.sessions.backgroundContext(), row, approval.PolicyAllowlist, nil)
	if err != nil {
		cleanupSavedAttachments(row.ID, attachments)
		return weixin.Answer{NotSubmitted: true}, err
	}

	s.mu.Lock()
	s.activeRuns[row.ID] = weixinActiveRun{key: scope.Key, run: run}
	s.mu.Unlock()

	var askActive atomic.Bool
	askActive.Store(true)

	sub := s.d.bus.Subscribe([]string{api.TopicSessionApproval, api.TopicSessionQuestion})
	idleTimeout := prompt.ReplyTimeout
	if idleTimeout <= 0 {
		idleTimeout = weixinDefaultReplyTimeout
	}
	activityCh := make(chan struct{}, 1)
	run.setActivity(func(activitySignal) {
		if askActive.Load() && prompt.OnUpdate != nil {
			prompt.OnUpdate()
		}
		select {
		case activityCh <- struct{}{}:
		default:
		}
	})

	type turnOutcome struct {
		text string
		err  error
	}
	done := make(chan turnOutcome, 1)
	go func() {
		defer func() {
			s.mu.Lock()
			if cur, ok := s.activeRuns[row.ID]; ok && cur.run == run {
				delete(s.activeRuns, row.ID)
			}
			s.mu.Unlock()
			s.sessions.endRun(run)
		}()
		text, runErr := s.sessions.execute(run, row, input, attachments)
		done <- turnOutcome{text: firstNonEmptyText(text, lastAssistantText(run.currentLog())), err: runErr}
	}()

	defer func() {
		askActive.Store(false)
		run.setActivity(nil)
		sub.Cancel()
	}()

	// 转发审批与提问事件至微信桥接。
	go func() {
		for ev := range sub.Events() {
			if !askActive.Load() || prompt.OnInteraction == nil {
				continue
			}
			switch ev.Topic {
			case api.TopicSessionApproval:
				var payload api.SessionApprovalEvent
				if json.Unmarshal(ev.Data, &payload) != nil || payload.SessionID != row.ID {
					continue
				}
				req := payload.ApprovalRequest
				inter := weixin.Interaction{
					ID:        req.RequestID,
					SessionID: row.ID,
					Kind:      "approval",
					ToolName:  req.Tool,
					Reason:    req.Summary,
					Respond: func(_ context.Context, resp weixin.InteractionResponse) error {
						decision := api.ApprovalDeny
						if resp.Outcome == "allowed-once" {
							decision = api.ApprovalAllow
						}
						if !run.resolveApproval(req.RequestID, decision) {
							return errors.New("审批请求已失效")
						}
						if askActive.Load() && prompt.OnResolved != nil {
							prompt.OnResolved(req.RequestID, resp.Outcome)
						}
						return nil
					},
					Withdraw: func(context.Context) error {
						run.resolveApproval(req.RequestID, api.ApprovalDeny)
						return nil
					},
				}
				inter.ToolCall.ID = req.RequestID
				inter.ToolCall.Name = req.Tool
				inter.ToolCall.Arguments = req.Command
				_ = prompt.OnInteraction(inter)
			case api.TopicSessionQuestion:
				var payload api.SessionQuestionEvent
				if json.Unmarshal(ev.Data, &payload) != nil || payload.SessionID != row.ID {
					continue
				}
				req := payload.QuestionRequest
				choices := make([]weixin.Choice, 0, len(req.Options))
				for i, opt := range req.Options {
					choices = append(choices, weixin.Choice{ID: fmt.Sprint(i + 1), Name: opt})
				}
				inter := weixin.Interaction{
					ID:        req.RequestID,
					SessionID: row.ID,
					Kind:      "question",
					Questions: []weixin.Question{{ID: req.RequestID, Text: req.Question, Options: choices}},
					Respond: func(_ context.Context, resp weixin.InteractionResponse) error {
						var ans string
						if len(resp.Answers) > 0 {
							if resp.Answers[0].Custom != "" {
								ans = resp.Answers[0].Custom
							} else {
								ans = strings.Join(resp.Answers[0].Selected, ", ")
							}
						}
						if !run.resolveQuestion(req.RequestID, ans) {
							return errors.New("提问请求已失效")
						}
						if askActive.Load() && prompt.OnResolved != nil {
							prompt.OnResolved(req.RequestID, resp.Outcome)
						}
						return nil
					},
					Withdraw: func(context.Context) error {
						run.resolveQuestion(req.RequestID, "")
						return nil
					},
				}
				_ = prompt.OnInteraction(inter)
			}
		}
	}()

	timer := time.NewTimer(idleTimeout)
	defer timer.Stop()

	resetTimer := func() {
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(idleTimeout)
	}

	for {
		select {
		case res := <-done:
			if res.err != nil && strings.TrimSpace(res.text) == "" {
				return weixin.Answer{BaselineSeq: &baselineSeq}, res.err
			}
			return weixin.Answer{Text: res.text, BaselineSeq: &baselineSeq}, nil
		case <-activityCh:
			resetTimer()
		case <-timer.C:
			// 超时返回恢复游标，后台轮次保持运行。
			return weixin.Answer{BaselineSeq: &baselineSeq}, &weixin.CodedError{
				Code:    "harness-reply-timeout",
				Message: "等待会话回复超时",
			}
		case <-ctx.Done():
			run.cancel()
			return weixin.Answer{BaselineSeq: &baselineSeq}, ctx.Err()
		}
	}
}

func (s *weixinService) hostHistory(ctx context.Context, scope weixin.SessionScope, query weixin.HistoryQuery) (weixin.HistoryPage, error) {
	row, err := s.d.sessions.Get(ctx, scope.SessionID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return weixin.HistoryPage{}, &weixin.CodedError{Code: "session-not-found", Message: "会话不存在"}
		}
		return weixin.HistoryPage{}, err
	}
	if scope.Workspace != "" && !sameWorkspace(row.WorkspacePath, scope.Workspace) {
		return weixin.HistoryPage{}, &weixin.CodedError{Code: "session-binding-changed", Message: "会话不属于当前工作区。"}
	}

	var events []session.Event
	if run := s.sessions.run(row.ID); run != nil {
		if log := run.currentLog(); log != nil {
			events = log.Events(0)
		}
	}
	if events == nil {
		log, openErr := session.OpenInDir(session.SessionsDir(), row.ID)
		if openErr != nil {
			return weixin.HistoryPage{}, &weixin.CodedError{Code: "session-unreadable", Message: "会话日志无法读取", Cause: openErr}
		}
		events = log.Events(0)
		_ = log.Close()
	}

	messages := buildWeixinHistoryMessages(events)
	var eligible []weixin.HistoryMessage
	for _, msg := range messages {
		if query.BeforeSeq != nil && msg.Seq >= *query.BeforeSeq {
			continue
		}
		eligible = append(eligible, msg)
	}

	limit := query.Limit
	if limit <= 0 {
		limit = weixinDefaultHistoryLimit
	}
	if limit > weixinMaxHistoryLimit {
		limit = weixinMaxHistoryLimit
	}
	hasMore := len(eligible) > limit
	if hasMore {
		eligible = eligible[len(eligible)-limit:]
	}
	return weixin.HistoryPage{
		Messages: eligible,
		HasMore:  hasMore,
	}, nil
}

func buildWeixinHistoryMessages(events []session.Event) []weixin.HistoryMessage {
	var out []weixin.HistoryMessage
	var turnNum int64
	var turnStart int64
	var lastAssistant string
	for _, ev := range events {
		switch ev.Type {
		case session.EventTurnStart:
			turnNum++
			turnStart = ev.TS
			lastAssistant = ""
		case session.EventUserMessage:
			var msg session.UserMessage
			if ev.DecodeData(&msg) != nil {
				continue
			}
			var tPtr *int64
			if turnNum > 0 {
				t := turnNum
				tPtr = &t
			}
			out = append(out, weixin.HistoryMessage{
				Seq:  ev.Seq,
				At:   ev.TS,
				Turn: tPtr,
				Role: "user",
				Text: msg.Content,
			})
		case session.EventAssistantMessage:
			var msg session.AssistantMessage
			if ev.DecodeData(&msg) != nil {
				continue
			}
			if strings.TrimSpace(msg.Content) != "" {
				lastAssistant = msg.Content
			}
		case session.EventTurnEnd:
			var end session.TurnEnd
			if ev.DecodeData(&end) != nil {
				continue
			}
			var tPtr *int64
			if turnNum > 0 {
				t := turnNum
				tPtr = &t
			}
			out = append(out, weixin.HistoryMessage{
				Seq:         ev.Seq,
				At:          ev.TS,
				StartedAt:   turnStart,
				EndedAt:     ev.TS,
				Turn:        tPtr,
				Role:        "assistant",
				Text:        lastAssistant,
				Reason:      end.Reason,
				Interrupted: end.Reason == session.TurnReasonCancelled,
			})
			lastAssistant = ""
		}
	}
	return out
}

func (s *weixinService) hostWorkspaces(ctx context.Context, _ weixin.SessionScope) ([]string, error) {
	items, err := s.d.workspaces.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		out = append(out, item.Path)
	}
	return out, nil
}

func (s *weixinService) hostSessions(ctx context.Context, scope weixin.SessionScope) ([]weixin.SessionInfo, error) {
	wsPath := strings.TrimSpace(scope.Workspace)
	if wsPath == "" {
		return nil, nil
	}
	items, err := s.d.sessions.ListByWorkspace(ctx, wsPath, store.SessionQuery{})
	if err != nil {
		return nil, err
	}
	out := make([]weixin.SessionInfo, 0, len(items))
	for _, item := range items {
		if item.Mode == store.SessionModeSubagent {
			continue
		}
		out = append(out, weixin.SessionInfo{
			ID:        item.ID,
			Title:     item.Title,
			Workspace: item.WorkspacePath,
			Running:   s.sessions.run(item.ID) != nil,
		})
	}
	return out, nil
}

func (s *weixinService) hostRename(ctx context.Context, scope weixin.SessionScope, title string) error {
	if scope.Current != nil && !scope.Current() {
		return &weixin.CodedError{Code: "workspace-session-stale", Message: "工作区已变更。"}
	}
	row, err := s.d.sessions.Get(ctx, scope.SessionID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return &weixin.CodedError{Code: "session-not-found", Message: "会话不存在"}
		}
		return err
	}
	if scope.Workspace != "" && !sameWorkspace(row.WorkspacePath, scope.Workspace) {
		return &weixin.CodedError{Code: "session-binding-changed", Message: "会话不属于当前工作区。"}
	}
	if err := s.d.sessions.UpdateTitle(ctx, row.ID, title); err != nil {
		return err
	}
	s.sessions.publishUpdated(ctx, row.ID)
	return nil
}

func (s *weixinService) hostFork(ctx context.Context, scope weixin.SessionScope) (string, error) {
	if scope.Current != nil && !scope.Current() {
		return "", &weixin.CodedError{Code: "workspace-session-stale", Message: "工作区已变更。"}
	}
	meta, err := s.sessions.forkSession(ctx, api.SessionForkParams{ID: scope.SessionID})
	if err != nil {
		return "", err
	}
	return meta.ID, nil
}

func (s *weixinService) hostStop(_ context.Context, scope weixin.SessionScope, _ *weixin.DeferredEntry) (bool, error) {
	s.mu.Lock()
	active, ok := s.activeRuns[scope.SessionID]
	s.mu.Unlock()
	if !ok || active.key != scope.Key || active.run == nil {
		return false, nil
	}
	active.run.cancel()
	return true, nil
}

func (s *weixinService) hostModels(ctx context.Context, scope weixin.SessionScope) (weixin.ModelCatalog, error) {
	res := weixin.ModelCatalog{
		Models: s.toWeixinModelOptions(ctx),
	}
	if strings.TrimSpace(scope.SessionID) != "" {
		if row, err := s.d.sessions.Get(ctx, scope.SessionID); err == nil {
			res.Current = fromSessionModelCoords(row)
		}
	}
	return res, nil
}

func (s *weixinService) hostSelectModel(ctx context.Context, scope weixin.SessionScope, sel weixin.ModelSelection) error {
	if scope.Current != nil && !scope.Current() {
		return &weixin.CodedError{Code: "workspace-session-stale", Message: "工作区已变更。"}
	}
	source, modelID, tier, reasoning := toMyAgentModelCoords(sel)
	if source == api.ModelSourceTier {
		return s.sessions.setTier(ctx, api.SessionSetTierParams{
			ID:   scope.SessionID,
			Tier: tier,
		})
	}
	return s.sessions.setModel(ctx, api.SessionSetModelParams{
		ID:          scope.SessionID,
		ModelSource: source,
		ModelID:     modelID,
		Reasoning:   reasoning,
	})
}

func (s *weixinService) hostPresets(_ context.Context, _ weixin.SessionScope) ([]weixin.Choice, error) {
	choices := weixinPresetChoices()
	out := make([]weixin.Choice, 0, len(choices))
	for _, c := range choices {
		out = append(out, weixin.Choice{ID: c.ID, Name: c.Name, Description: c.Description})
	}
	return out, nil
}

// ---------- 类型与错误映射辅助 ----------

func weixinPresetChoices() []api.WeixinChoice {
	return []api.WeixinChoice{
		{ID: weixinPresetDefault, Name: "通用交互会话", Description: "标准 MyAgent 交互会话"},
		{ID: weixinPresetMainAgent, Name: "主 Agent 编排", Description: "注入默认技能与工具"},
	}
}

func (s *weixinService) weixinModelCatalog(ctx context.Context) []api.WeixinModelCatalogItem {
	opts := s.toWeixinModelOptions(ctx)
	out := make([]api.WeixinModelCatalogItem, 0, len(opts))
	for _, o := range opts {
		efforts := make([]api.WeixinChoice, 0, len(o.Efforts))
		for _, e := range o.Efforts {
			efforts = append(efforts, api.WeixinChoice{ID: e.ID, Name: e.Name, Description: e.Description})
		}
		out = append(out, api.WeixinModelCatalogItem{
			Provider:      o.Provider,
			Model:         o.Model,
			Name:          o.Name,
			DefaultEffort: o.DefaultEffort,
			Efforts:       efforts,
		})
	}
	return out
}

func (s *weixinService) toWeixinModelOptions(ctx context.Context) []weixin.ModelOption {
	if s.sessions == nil {
		return nil
	}
	efforts := []weixin.Choice{
		{ID: "low", Name: "low"},
		{ID: "medium", Name: "medium"},
		{ID: "high", Name: "high"},
		{ID: "max", Name: "max"},
	}
	var out []weixin.ModelOption
	for _, tier := range s.sessions.tiers().Items {
		out = append(out, weixin.ModelOption{
			Provider:      "tier",
			Model:         tier.Name,
			Name:          "档位：" + tier.Name,
			DefaultEffort: tier.Reasoning,
			Efforts:       efforts,
		})
	}
	models, err := s.sessions.sessionModels(ctx)
	if err != nil {
		return out
	}
	for _, m := range models.Aggregate {
		_, model, ok := strings.Cut(m.ID, "/")
		if !ok {
			model = m.ID
		}
		out = append(out, weixin.ModelOption{
			Provider: "aggregate",
			Model:    model,
			Name:     firstNonEmptyText(m.Name, m.ID),
			Efforts:  efforts,
		})
	}
	for _, p := range models.Providers {
		for _, m := range p.Models {
			_, model, ok := strings.Cut(m.ID, "/")
			if !ok {
				model = m.ID
			}
			out = append(out, weixin.ModelOption{
				Provider: p.Provider,
				Model:    model,
				Name:     firstNonEmptyText(m.Name, m.ID),
				Efforts:  efforts,
			})
		}
	}
	for _, o := range models.Official {
		for _, m := range o.Models {
			provider, model, ok := strings.Cut(m.ID, "/")
			if !ok {
				continue
			}
			out = append(out, weixin.ModelOption{
				Provider: provider,
				Model:    model,
				Name:     firstNonEmptyText(m.Name, m.ID),
				Efforts:  efforts,
			})
		}
	}
	return out
}

func toMyAgentModelCoords(sel weixin.ModelSelection) (source, modelID, tier, reasoning string) {
	provider := strings.TrimSpace(sel.Provider)
	model := strings.TrimSpace(sel.Model)
	reasoning = strings.TrimSpace(sel.ReasoningEffort)
	switch {
	case strings.EqualFold(provider, "tier"):
		return api.ModelSourceTier, "", model, reasoning
	case strings.EqualFold(provider, "aggregate"):
		return api.ModelSourceAggregate, "aggregate/" + model, "", reasoning
	case strings.HasPrefix(provider, "official:"):
		return api.ModelSourceOfficial, provider + "/" + model, "", reasoning
	default:
		return api.ModelSourceProvider, provider + "/" + model, "", reasoning
	}
}

func fromSessionModelCoords(row store.Session) weixin.ModelSelection {
	switch row.ModelSource {
	case store.ModelSourceAggregate:
		_, model, ok := strings.Cut(row.ModelID, "/")
		if !ok {
			model = row.ModelID
		}
		return weixin.ModelSelection{Provider: "aggregate", Model: model, ReasoningEffort: row.Reasoning}
	case store.ModelSourceOfficial, store.ModelSourceProvider:
		provider, model, ok := strings.Cut(row.ModelID, "/")
		if !ok {
			return weixin.ModelSelection{Provider: row.ModelSource, Model: row.ModelID, ReasoningEffort: row.Reasoning}
		}
		return weixin.ModelSelection{Provider: provider, Model: model, ReasoningEffort: row.Reasoning}
	default:
		return weixin.ModelSelection{Provider: "tier", Model: row.Tier, ReasoningEffort: row.Reasoning}
	}
}

func toAPIProvisioning(p *weixin.ProvisioningAttempt) *api.WeixinProvisioning {
	if p == nil {
		return nil
	}
	return &api.WeixinProvisioning{
		AttemptID:            p.AttemptID,
		Status:               p.Status,
		VerificationURL:      p.VerificationURL,
		ExpiresAt:            p.ExpiresAt,
		PollIntervalMs:       p.PollIntervalMs,
		VerificationRequired: p.VerificationRequired,
		BotID:                p.BotID,
		AlreadyConnected:     p.AlreadyConnected,
		Error:                toAPIPublicError(p.Error),
	}
}

func toAPIPublicError(e *weixin.PublicError) *api.WeixinPublicError {
	if e == nil {
		return nil
	}
	return &api.WeixinPublicError{
		Code:    e.Code,
		Message: e.Message,
		Details: toDetailsMap(e.Details),
	}
}

func toAPIMessageFailure(f *weixin.MessageFailure) *api.WeixinMessageFailure {
	if f == nil {
		return nil
	}
	return &api.WeixinMessageFailure{
		Code:        f.Code,
		Reason:      f.Reason,
		Message:     f.Message,
		ReferenceID: f.ReferenceID,
		At:          f.At,
		Details:     toDetailsMap(f.Details),
	}
}

func toDetailsMap(d *weixin.DiagnosticDetails) map[string]any {
	if d == nil {
		return nil
	}
	raw, err := json.Marshal(d)
	if err != nil {
		return nil
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil || len(out) == 0 {
		return nil
	}
	return out
}

func toAPIModelSelection(m *weixin.ModelSelection) *api.WeixinModelSelection {
	if m == nil {
		return nil
	}
	return &api.WeixinModelSelection{
		Provider:        m.Provider,
		Model:           m.Model,
		ReasoningEffort: m.ReasoningEffort,
	}
}

func fromAPIModelSelection(m *api.WeixinModelSelection) *weixin.ModelSelection {
	if m == nil {
		return nil
	}
	return &weixin.ModelSelection{
		Provider:        m.Provider,
		Model:           m.Model,
		ReasoningEffort: m.ReasoningEffort,
	}
}

func toAPIContextEnhancement(c weixin.ContextEnhancementConfig) api.WeixinContextEnhancementConfig {
	return api.WeixinContextEnhancementConfig{
		Direct: api.WeixinContextEnhancementScope{
			Enabled:  c.Direct.Enabled,
			Fields:   slices.Clone(c.Direct.Fields),
			Guidance: c.Direct.Guidance,
		},
		Group: api.WeixinContextEnhancementScope{
			Enabled:  c.Group.Enabled,
			Fields:   slices.Clone(c.Group.Fields),
			Guidance: c.Group.Guidance,
		},
	}
}

func fromAPIContextEnhancement(c api.WeixinContextEnhancementConfig) weixin.ContextEnhancementConfig {
	return weixin.ContextEnhancementConfig{
		Direct: weixin.ContextEnhancementScope{
			Enabled:  c.Direct.Enabled,
			Fields:   slices.Clone(c.Direct.Fields),
			Guidance: c.Direct.Guidance,
		},
		Group: weixin.ContextEnhancementScope{
			Enabled:  c.Group.Enabled,
			Fields:   slices.Clone(c.Group.Fields),
			Guidance: c.Group.Guidance,
		},
	}
}

func toAPIAccessPolicy(p *weixin.AccessPolicy) *api.WeixinAccessPolicy {
	if p == nil {
		return nil
	}
	convScope := func(sc weixin.AccessPolicyScope) api.WeixinAccessPolicyScope {
		overrides := make([]api.WeixinAccessPolicyUser, len(sc.Open.CommandPermissionOverrides))
		for i, u := range sc.Open.CommandPermissionOverrides {
			overrides[i] = api.WeixinAccessPolicyUser{ID: u.ID, CanExecuteCommands: u.CanExecuteCommands}
		}
		users := make([]api.WeixinAccessPolicyUser, len(sc.Allowlist.Users))
		for i, u := range sc.Allowlist.Users {
			users[i] = api.WeixinAccessPolicyUser{ID: u.ID, CanExecuteCommands: u.CanExecuteCommands}
		}
		return api.WeixinAccessPolicyScope{
			Mode: sc.Mode,
			Open: api.WeixinAccessPolicyOpen{
				DefaultCanExecuteCommands:  sc.Open.DefaultCanExecuteCommands,
				CommandPermissionOverrides: overrides,
			},
			Allowlist: api.WeixinAccessPolicyAllowlist{Users: users},
		}
	}
	return &api.WeixinAccessPolicy{
		Direct: convScope(p.Direct),
		Group:  convScope(p.Group),
	}
}

func fromAPIAccessPolicy(p api.WeixinAccessPolicy) weixin.AccessPolicy {
	convScope := func(sc api.WeixinAccessPolicyScope) weixin.AccessPolicyScope {
		overrides := make([]weixin.AccessPolicyUser, len(sc.Open.CommandPermissionOverrides))
		for i, u := range sc.Open.CommandPermissionOverrides {
			overrides[i] = weixin.AccessPolicyUser{ID: u.ID, CanExecuteCommands: u.CanExecuteCommands}
		}
		users := make([]weixin.AccessPolicyUser, len(sc.Allowlist.Users))
		for i, u := range sc.Allowlist.Users {
			users[i] = weixin.AccessPolicyUser{ID: u.ID, CanExecuteCommands: u.CanExecuteCommands}
		}
		return weixin.AccessPolicyScope{
			Mode: sc.Mode,
			Open: weixin.AccessPolicyOpen{
				DefaultCanExecuteCommands:  sc.Open.DefaultCanExecuteCommands,
				CommandPermissionOverrides: overrides,
			},
			Allowlist: weixin.AccessPolicyAllowlist{Users: users},
		}
	}
	return weixin.AccessPolicy{
		Direct: convScope(p.Direct),
		Group:  convScope(p.Group),
	}
}

func weixinErrorCode(err error) string {
	var coded *weixin.CodedError
	if errors.As(err, &coded) && coded.Code != "" {
		return coded.Code
	}
	var reported *weixin.ReportedError
	if errors.As(err, &reported) && reported.Code != "" {
		return reported.Code
	}
	return ""
}

func mapWeixinRPCError(err error) error {
	if err == nil {
		return nil
	}
	var rpcErr *rpc.Error
	if errors.As(err, &rpcErr) {
		return err
	}
	code := weixinErrorCode(err)
	switch code {
	case "workspace-bot-not-found", "unknown-bot":
		return rpc.NewError(api.ErrWeixinBotNotFound, err.Error())
	case "provision-attempt-not-found", "provision-state-invalid":
		return rpc.NewError(api.ErrWeixinInvalidState, err.Error())
	case "bot-not-connected":
		return rpc.NewError(api.ErrWeixinNotConnected, err.Error())
	}
	return rpc.NewError(api.ErrWeixinError, err.Error())
}
