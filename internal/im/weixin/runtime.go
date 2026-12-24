// 翻译自 @xmanrui/dsh-im（MIT License, Copyright (c) 2026 xmanrui）的
// src/channels/weixin/weixin-runtime.mjs、weixin-bridge.mjs 与 src/channels/shared/connection-test.mjs。
package weixin

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/im/weixin/api"
)

// MessageBridge 的 Accept 按批内顺序登记消息，耗时处理由桥接层排队。
// Close 停止接收，WaitForIdle 在账号状态被替换或清理前等候在途处理结束。
type MessageBridge interface {
	Accept(*api.InboundMessage) error
	Close()
	WaitForIdle()
}

type BridgeStatus struct {
	MessagesReceived int64
	MessagesReplied  int64
	MessagesRejected int64
	// 时间均为 Unix 毫秒，零值表示尚无此类事件。
	LastMessageAt    int64
	LastReplyAt      int64
	LastRejectedAt   int64
	LastMessageError *MessageFailure
}

// BridgeContext 仅供宿主在一次连接内构造桥接，策略按消息读取。
// UpdateStatus 回调只修改统计与消息错误，不在锁内做 I/O。
type BridgeContext struct {
	API                *api.Client
	Config             AccountConfig
	Token              string `json:"-"`
	State              *StateStore
	Logger             Logger
	AccessPolicy       func() *AccessPolicy
	ContextEnhancement func() ContextEnhancementConfig
	ReplyTimeout       time.Duration
	MaxMessageChars    int
	UpdateStatus       func(func(*BridgeStatus))
}

type RuntimeOptions struct {
	API                *api.Client
	Config             AccountConfig
	Token              string `json:"-"`
	State              *StateStore
	EnsureRunning      func(context.Context) error
	CreateBridge       func(context.Context, BridgeContext) (MessageBridge, error)
	AccessPolicy       func() *AccessPolicy
	ContextEnhancement func() ContextEnhancementConfig
	Logger             Logger
	Diagnostics        *WeixinDiagnostics
	ReplyTimeout       time.Duration
	MaxMessageChars    int
	// nil 沿用 iLink 启动退避，空切片表示只尝试一次。
	StartRetryDelays []time.Duration
}

type RuntimeStatus struct {
	BridgeStatus
	StartedAt             string
	Ready                 bool
	WeixinConnectionState string
	HarnessReachable      bool
	// 最近一次成功启动或轮询的 Unix 毫秒时间。
	LastCheckedAt   int64
	LastError       string
	ConnectionError *PublicError
	Warnings        []*PublicError
}

// Runtime 独占一个账号连接。启停串行化，状态锁仅保护快照，避免网络等待阻塞状态查询。
type Runtime struct {
	opts      RuntimeOptions
	lifecycle sync.Mutex
	mu        sync.RWMutex
	status    RuntimeStatus
	run       *runtimeConnection
}

type runtimeConnection struct {
	ctx    context.Context
	cancel context.CancelFunc
	bridge MessageBridge
	done   chan struct{}
}

func NewRuntime(opts RuntimeOptions) (*Runtime, error) {
	if opts.API == nil || opts.Config.BotID == "" || strings.TrimSpace(opts.Token) == "" || opts.State == nil || opts.EnsureRunning == nil || opts.CreateBridge == nil {
		return nil, errors.New("微信连接缺少账号、凭据、API、宿主、状态或桥接工厂")
	}
	opts.Config = opts.Config.clone()
	opts.Logger = ensureLogger(opts.Logger)
	if opts.Diagnostics == nil {
		opts.Diagnostics = NewWeixinDiagnostics(DiagnosticsOptions{Logger: opts.Logger})
	}
	// 原渠道默认等候回复十分钟，启动瞬时故障最多再试三次。
	if opts.ReplyTimeout == 0 {
		opts.ReplyTimeout = 10 * time.Minute
	}
	if opts.MaxMessageChars <= 0 {
		opts.MaxMessageChars = api.DefaultWeixinMaxMessageChars
	}
	if opts.StartRetryDelays == nil {
		opts.StartRetryDelays = []time.Duration{250 * time.Millisecond, time.Second, 3 * time.Second}
	} else {
		opts.StartRetryDelays = slices.Clone(opts.StartRetryDelays)
	}
	for _, delay := range opts.StartRetryDelays {
		if delay < 0 {
			return nil, errors.New("微信连接启动重试间隔不能为负数")
		}
	}
	return &Runtime{opts: opts, status: RuntimeStatus{WeixinConnectionState: "idle"}}, nil
}

func (r *Runtime) Status() RuntimeStatus {
	r.mu.RLock()
	defer r.mu.RUnlock()
	s := r.status
	s.LastMessageError = s.LastMessageError.Clone()
	s.ConnectionError = s.ConnectionError.Clone()
	return s
}

func (r *Runtime) updateBridgeStatus(update func(*BridgeStatus)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	update(&r.status.BridgeStatus)
}

func (r *Runtime) Start(ctx context.Context, diagnostic DiagnosticContext) (RuntimeStatus, error) {
	r.lifecycle.Lock()
	defer r.lifecycle.Unlock()
	if current := r.Status(); current.Ready && r.run != nil {
		return current, nil
	}
	r.stop()
	r.mu.Lock()
	r.status.StartedAt = nowISOString()
	r.status.WeixinConnectionState = "connecting"
	r.status.ConnectionError = nil
	r.status.LastError = ""
	r.mu.Unlock()

	if err := r.start(ctx, diagnostic); err != nil {
		r.mu.Lock()
		r.status.WeixinConnectionState = "failed"
		r.mu.Unlock()
		return r.Status(), err
	}
	return r.Status(), nil
}

func (r *Runtime) start(ctx context.Context, diagnostic DiagnosticContext) error {
	o := r.opts
	if err := o.EnsureRunning(ctx); err != nil {
		code := extractErrorCode(err)
		if !strings.HasPrefix(code, "harness-") || !KnownWeixinErrorCode(code) {
			code = "harness-check-unknown-failed"
		}
		return WeixinStageError(code, err, "harness.check")
	}
	r.mu.Lock()
	r.status.HarnessReachable = true
	r.mu.Unlock()
	if err := o.State.BindContextTokens(o.Token); err != nil {
		return err
	}
	if err := r.notifyStart(ctx, diagnostic); err != nil {
		return err
	}

	// 扫码或重连请求结束后，长轮询继续运行，直到该账号显式停止。
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	bridge, err := o.CreateBridge(runCtx, BridgeContext{
		API: o.API, Config: o.Config.clone(), Token: o.Token, State: o.State, Logger: o.Logger,
		AccessPolicy: o.AccessPolicy, ContextEnhancement: o.ContextEnhancement,
		ReplyTimeout: o.ReplyTimeout, MaxMessageChars: o.MaxMessageChars, UpdateStatus: r.updateBridgeStatus,
	})
	if err != nil || bridge == nil {
		cancel()
		r.notifyStop()
		if err == nil {
			err = errors.New("微信消息桥接未初始化")
		}
		return err
	}
	run := &runtimeConnection{ctx: runCtx, cancel: cancel, bridge: bridge, done: make(chan struct{})}
	r.mu.Lock()
	r.run = run
	r.connectedLocked()
	r.mu.Unlock()
	go r.monitor(run)
	return nil
}

func (r *Runtime) connectedLocked() {
	r.status.Ready = true
	r.status.WeixinConnectionState = "connected"
	r.status.LastCheckedAt = time.Now().UnixMilli()
	r.status.LastError = ""
	r.status.ConnectionError = nil
}

func retryableStartError(err error) bool {
	var e *api.WeixinApiError
	if !errors.As(err, &e) {
		return false
	}
	return e.Code == "network-error" || e.Code == "timeout" ||
		e.Code == "http-error" && (e.Status == 408 || e.Status == 425 || e.Status == 429 || e.Status >= 500)
}

func waitRetry(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (r *Runtime) notifyStart(ctx context.Context, diagnostic DiagnosticContext) error {
	o := r.opts
	diagnostic.BotID, diagnostic.Stage = o.Config.BotID, "connection.start"
	diagnostic.Warning, diagnostic.Automatic = true, true
	for attempt := 0; ; attempt++ {
		_, err := o.API.NotifyStart(ctx, api.NotifyRequest{BaseURL: o.Config.BaseURL, Token: o.Token})
		if err == nil || attempt >= len(o.StartRetryDelays) || !retryableStartError(err) {
			return err
		}
		o.Diagnostics.Report(err, diagnostic)
		if err := waitRetry(ctx, o.StartRetryDelays[attempt]); err != nil {
			return err
		}
	}
}

// OrderWeixinMessages 只在整批可比较时排序，优先用序号，其次用创建时间，等值保留到达顺序。
func OrderWeixinMessages(messages []api.InboundMessage) []api.InboundMessage {
	if len(messages) < 2 {
		return messages
	}
	type position struct {
		index int
		value float64
	}
	order := make([]position, len(messages))
	for _, field := range []func(*api.InboundMessage) api.Scalar{
		func(m *api.InboundMessage) api.Scalar { return m.Seq },
		func(m *api.InboundMessage) api.Scalar { return m.CreateTimeMs },
	} {
		valid := true
		for i := range messages {
			value, ok := field(&messages[i]).Float64()
			if !ok {
				valid = false
				break
			}
			order[i] = position{i, value}
		}
		if valid {
			slices.SortStableFunc(order, func(a, b position) int {
				return cmp.Compare(a.value, b.value)
			})
			out := make([]api.InboundMessage, len(messages))
			for i, pos := range order {
				out[i] = messages[pos.index]
			}
			return out
		}
	}
	return messages
}

func (r *Runtime) monitor(run *runtimeConnection) {
	defer close(run.done)
	o := r.opts
	failures := 0
	for run.ctx.Err() == nil {
		resp, err := o.API.GetUpdates(run.ctx, api.GetUpdatesRequest{
			BaseURL: o.Config.BaseURL, Token: o.Token, GetUpdatesBuf: o.State.GetUpdatesBuf(),
		})
		if run.ctx.Err() != nil {
			return
		}
		if err == nil {
			if provider := api.RejectedProviderResponse(&resp.Errcode, &resp.Ret); provider != "" {
				code := "updates-rejected"
				// iLink 的 -14 表示登录凭据失效，重试同一凭据不能恢复。
				if provider == "-14" {
					code = "stale-token"
				}
				err = &api.WeixinApiError{Code: code, Message: weixinErrorMessages[code], ProviderCode: provider}
			}
		}
		if err == nil {
			failures = 0
			r.mu.Lock()
			r.connectedLocked()
			r.mu.Unlock()
			batch := OrderWeixinMessages(resp.Msgs)
			for i := range batch {
				if run.ctx.Err() != nil {
					return
				}
				// 每条消息独立入队，业务处理失败不计为轮询断线。
				if acceptErr := run.bridge.Accept(&batch[i]); acceptErr != nil && run.ctx.Err() == nil {
					o.Logger.Error("[dsh-weixin] 消息处理失败", "botId", o.Config.BotID, "code", safeFailureReason(extractErrorCode(acceptErr)))
				}
			}
			if resp.GetUpdatesBuf != "" && run.ctx.Err() == nil {
				err = o.State.SetGetUpdatesBuf(resp.GetUpdatesBuf)
			}
		}
		if err == nil || run.ctx.Err() != nil {
			continue
		}
		failures++
		failure := o.Diagnostics.Report(err, DiagnosticContext{
			Operation: "connection.monitor", Stage: "connection.poll", BotID: o.Config.BotID, Automatic: true, Warning: true,
		})
		// 原渠道在第 1、2 次失败后分别等待 2、4 秒，连续第 3 次失败交给重连流程。
		terminal := failure.Code == "stale-token" || failures >= 3
		r.mu.Lock()
		r.status.LastError = failure.PublicError.Message
		if terminal {
			r.status.Ready = false
			r.status.WeixinConnectionState = "failed"
			r.status.ConnectionError = failure.PublicError
		}
		r.mu.Unlock()
		if terminal || waitRetry(run.ctx, 2*time.Second<<(failures-1)) != nil {
			return
		}
	}
}

func (r *Runtime) Stop() RuntimeStatus {
	r.lifecycle.Lock()
	defer r.lifecycle.Unlock()
	return r.stop()
}

func (r *Runtime) stop() RuntimeStatus {
	r.mu.Lock()
	run := r.run
	r.run = nil
	r.status.Ready = false
	r.mu.Unlock()
	var warning *PublicError
	if run != nil {
		run.cancel()
		run.bridge.Close()
		<-run.done
		run.bridge.WaitForIdle()
		warning = r.notifyStop()
	}
	r.mu.Lock()
	r.status.WeixinConnectionState = "idle"
	r.status.Ready = false
	r.mu.Unlock()
	s := r.Status()
	if warning != nil {
		s.Warnings = []*PublicError{warning}
	}
	return s
}

func (r *Runtime) notifyStop() *PublicError {
	o := r.opts
	// 停止通知沿用 iLink 的十秒控制请求时限，不能复用已取消的轮询上下文。
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := o.API.NotifyStop(ctx, api.NotifyRequest{BaseURL: o.Config.BaseURL, Token: o.Token})
	if err == nil {
		return nil
	}
	return o.Diagnostics.Report(err, DiagnosticContext{
		Operation: "connection.close", Stage: "connection.stop", Code: "connection-stop-failed", BotID: o.Config.BotID, Warning: true,
	}).PublicError
}

func testTargetUnavailable() error {
	return &CodedError{Code: "test-target-unavailable", Message: "微信机器人尚未收到可用于测试的私聊消息。"}
}

func (r *Runtime) SendConnectionTest(text string) error {
	to := ""
	if target := r.opts.State.ConnectionTestTarget(); target != nil {
		to = strings.TrimSpace(target.ToUserID)
	}
	if to == "" {
		to = strings.TrimSpace(r.opts.Config.OwnerUserID)
	}
	if to == "" {
		return testTargetUnavailable()
	}
	r.mu.RLock()
	run, ready := r.run, r.status.Ready
	r.mu.RUnlock()
	if !ready || run == nil {
		return testTargetUnavailable()
	}
	return r.sendTrackedText(run.ctx, to, text, text, 0, 1)
}

// sendTrackedText 与主动发送共用引用索引，发送成功后仅清除此前的微信文本发送错误。
func (r *Runtime) sendTrackedText(ctx context.Context, to, text, fullText string, index, count int) error {
	o := r.opts
	start := time.Now().UnixMilli()
	token := o.State.ContextTokenFor(to)
	res, err := o.API.SendText(ctx, api.SendTextRequest{
		BaseURL: o.Config.BaseURL, Token: o.Token, ToUserID: to, Text: text, ContextToken: token,
	})
	if err != nil {
		if ctx.Err() != nil {
			return err
		}
		wrapped := WeixinSendError(err, SendDiagnosticParams{
			BaseURL: o.Config.BaseURL, Text: fullText, Chunk: text, ChunkIndex: index, ChunkCount: count,
			MaxMessageChars: o.MaxMessageChars, ContextToken: token,
		})
		f := ClassifyMessageFailure(ChannelDeliveryFailure(wrapped, api.ErrorCode(err) != "send-rejected"), WeixinSendFailureOptions(wrapped, true))
		r.updateBridgeStatus(func(s *BridgeStatus) { s.LastMessageError = f })
		o.Logger.Warn(fmt.Sprintf("[dsh-weixin] 主动消息发送失败 [%s] %s", f.ReferenceID, f.Message))
		return wrapped
	}
	r.updateBridgeStatus(func(s *BridgeStatus) {
		if s.LastMessageError != nil && s.LastMessageError.Reason == "WEIXIN_SEND_FAILED" {
			s.LastMessageError = nil
		}
	})
	if err := o.State.RememberOutboundMessage(OutboundMessageInput{
		ToUserID: to, Text: text, SentAt: start, CompletedAt: time.Now().UnixMilli(), ProviderMessageIDs: res.ProviderMessageIDs,
	}); err != nil {
		o.Logger.Warn("[dsh-weixin] 无法保存出站消息引用", "botId", o.Config.BotID)
	}
	return nil
}
