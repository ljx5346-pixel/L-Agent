// 翻译自 @xmanrui/dsh-im（MIT License, Copyright (c) 2026 xmanrui）的
// src/channels/weixin/weixin-controller.mjs 与 src/channels/shared/connection-test.mjs。
package weixin

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/ljx5346-pixel/L-Agent/internal/im/weixin/api"
)

// CredentialStore 由宿主提供，引用只来自已校验的账号配置或 iLink 确认的身份。
// Resolve 在凭据不存在时返回空字符串与 nil。
type CredentialStore interface {
	Resolve(ref string) (string, error)
	Set(ref, value string) error
	Unset(ref string) error
}

type ControllerOptions struct {
	API         *api.Client
	Credentials CredentialStore
	// 宿主先加载配置和工作区，构造运行时时按账号加载对应的 StateStore。
	ConfigStore   *ConfigStore
	Workspaces    *WorkspaceStore
	CreateRuntime func(config AccountConfig, token string) (*Runtime, error)
	// 自定义状态路径或缓存 StateStore 时，由宿主清理同一个实例。
	DeleteState func(config AccountConfig) error
	Logger      Logger
	Diagnostics *WeixinDiagnostics
}

type ProvisioningAttempt struct {
	AttemptID       string `json:"attemptId"`
	Status          string `json:"status"`
	VerificationURL string `json:"verificationUrl,omitempty"`
	// 二维码失效的 Unix 毫秒时间。
	ExpiresAt            int64        `json:"expiresAt"`
	PollIntervalMs       int          `json:"pollIntervalMs"`
	VerificationRequired bool         `json:"verificationRequired,omitempty"`
	BotID                string       `json:"botId,omitempty"`
	AlreadyConnected     bool         `json:"alreadyConnected,omitempty"`
	Error                *PublicError `json:"error,omitempty"`
}

type loginAttempt struct {
	view   ProvisioningAttempt
	ctx    context.Context
	cancel context.CancelFunc
	verify chan string
	done   chan struct{}
}

func (a *loginAttempt) snapshot() *ProvisioningAttempt {
	if a == nil {
		return nil
	}
	view := a.view
	view.Error = view.Error.Clone()
	view.VerificationRequired = view.Status == "needs_verification"
	return &view
}

type BotStatus struct {
	BotID      string `json:"botId"`
	State      string `json:"state"`
	Connected  bool   `json:"connected"`
	Configured bool   `json:"configured"`
	Bot        struct {
		Name            string `json:"name"`
		AccountIDMasked string `json:"accountIdMasked"`
	} `json:"bot"`
	Health struct {
		Status        string `json:"status"`
		Summary       string `json:"summary"`
		LastCheckedAt *int64 `json:"lastCheckedAt"`
	} `json:"health"`
	Stats struct {
		MessagesReceived int64 `json:"messagesReceived"`
		MessagesReplied  int64 `json:"messagesReplied"`
	} `json:"stats"`
	LastMessageError *MessageFailure `json:"lastMessageError"`
	Error            *PublicError    `json:"error"`
}

type ControllerStatus struct {
	SchemaVersion int         `json:"schemaVersion"`
	Revision      uint64      `json:"revision"`
	State         string      `json:"state"`
	Bots          []BotStatus `json:"bots"`
	Totals        struct {
		Configured int `json:"configured"`
		Connected  int `json:"connected"`
	} `json:"totals"`
	Provisioning *ProvisioningAttempt `json:"provisioning,omitempty"`
	Warnings     []*PublicError       `json:"warnings,omitempty"`
}

// Controller 由一个宿主独占。mu 保护账号索引与扫码快照，远程调用和回滚都在锁外执行。
// 同一账号串行切换连接，不阻塞其他账号收发或停止。
type Controller struct {
	opts        ControllerOptions
	diagnostics *WeixinDiagnostics
	mu          sync.Mutex
	runtimes    map[string]*Runtime
	failures    map[string]*PublicError
	transitions map[string]chan struct{}
	revision    uint64
	closed      bool
	closeDone   chan struct{}

	replaceMu sync.Mutex
	active    *loginAttempt
	attempts  map[string]*loginAttempt
	history   []string
}

var errControllerClosed = errors.New("微信账号控制器已关闭")

func NewController(opts ControllerOptions) (*Controller, error) {
	if opts.API == nil || opts.Credentials == nil || opts.ConfigStore == nil || opts.CreateRuntime == nil {
		return nil, errors.New("微信账号控制器缺少 API、宿主凭据、配置或运行时工厂")
	}
	if opts.Diagnostics == nil {
		opts.Diagnostics = NewWeixinDiagnostics(DiagnosticsOptions{Logger: opts.Logger})
	}
	if opts.Workspaces != nil {
		opts.ConfigStore.SetRemoveObserver(opts.Workspaces.RemoveBot)
	}
	if opts.DeleteState == nil {
		root := filepath.Dir(opts.ConfigStore.path)
		opts.DeleteState = func(config AccountConfig) error {
			return NewStateStore(filepath.Join(root, "accounts", config.BotID, "state.json")).Remove()
		}
	}
	return &Controller{
		opts: opts, diagnostics: opts.Diagnostics, closeDone: make(chan struct{}),
		runtimes: make(map[string]*Runtime), failures: make(map[string]*PublicError),
		transitions: make(map[string]chan struct{}), attempts: make(map[string]*loginAttempt),
	}, nil
}

func (c *Controller) withBotTransition(id string, operation func() error) error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return errControllerClosed
	}
	prev := c.transitions[id]
	done := make(chan struct{})
	c.transitions[id] = done
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		if c.transitions[id] == done {
			delete(c.transitions, id)
		}
		close(done)
		c.mu.Unlock()
	}()
	if prev != nil {
		<-prev
		c.mu.Lock()
		closed := c.closed
		c.mu.Unlock()
		if closed {
			return errControllerClosed
		}
	}
	return operation()
}

func (c *Controller) runtimeFor(id string) *Runtime {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.runtimes[id]
}

func (c *Controller) recordConnection(id string, failure *PublicError) {
	c.mu.Lock()
	if failure != nil {
		c.failures[id] = failure.Clone()
	} else {
		delete(c.failures, id)
	}
	c.revision++
	c.mu.Unlock()
	if failure == nil {
		c.diagnostics.Clear(id)
	}
}

func (c *Controller) Initialize(ctx context.Context) ControllerStatus {
	for _, config := range c.opts.ConfigStore.List() {
		if ctx.Err() != nil {
			break
		}
		// 单个账号的错误已保存在快照中，继续恢复余下账号。
		if err := c.connect(ctx, config.BotID, true); errors.Is(err, errControllerClosed) {
			break
		}
	}
	return c.Status()
}

func (c *Controller) ReportRestoreFailure(err error) {
	for _, cfg := range c.opts.ConfigStore.List() {
		if rt := c.runtimeFor(cfg.BotID); rt != nil && rt.Status().Ready {
			continue
		}
		failure := c.diagnostics.Report(err, DiagnosticContext{
			Operation: "connection.restore", Stage: "harness.check", Code: "harness-check-unknown-failed",
			BotID: cfg.BotID, Automatic: true,
		})
		c.recordConnection(cfg.BotID, failure.PublicError)
	}
}

func (c *Controller) ReconnectBot(ctx context.Context, id string) (ControllerStatus, error) {
	err := c.connect(ctx, id, false)
	return c.Status(), err
}

func (c *Controller) connect(ctx context.Context, id string, restore bool) error {
	return c.withBotTransition(id, func() error {
		cfg := c.opts.ConfigStore.Get(id)
		if cfg == nil {
			if restore {
				return nil
			}
			return WeixinStageError("workspace-bot-not-found", nil, "connection.start")
		}
		d := DiagnosticContext{BotID: id, Operation: "bot.reconnect", Stage: "connection.start"}
		if restore {
			if rt := c.runtimeFor(id); rt != nil && rt.Status().Ready {
				return nil
			}
			d.Operation, d.Automatic = "connection.restore", true
		}
		token, err := c.resolveToken(cfg.TokenRef)
		if err == nil && token == "" {
			err = WeixinStageError("missing-token", nil, "")
		}
		if err == nil {
			err = c.startRuntime(ctx, *cfg, token, d)
		}
		if err != nil {
			failure := c.diagnostics.Report(err, d)
			c.recordConnection(id, failure.PublicError)
			return failure
		}
		c.recordConnection(id, nil)
		return nil
	})
}

func (c *Controller) resolveToken(ref string) (string, error) {
	token, err := c.opts.Credentials.Resolve(ref)
	if err != nil {
		return "", WeixinStageError("credential-read-failed", err, "")
	}
	return strings.TrimSpace(token), nil
}

func (c *Controller) writeCredential(ref, value string) error {
	var err error
	code := "credential-save-failed"
	if value == "" {
		code = "credential-remove-failed"
		err = c.opts.Credentials.Unset(ref)
	} else {
		err = c.opts.Credentials.Set(ref, value)
	}
	if err == nil {
		return nil
	}
	// 宿主可额外区分只读来源与一般写失败，查询失败时保留原始原因。
	if source, ok := c.opts.Credentials.(interface{ Writable(string) (bool, error) }); ok {
		if writable, checkErr := source.Writable(ref); checkErr == nil && !writable {
			err = &CodedError{Code: "read-only", Cause: err}
		}
	}
	return WeixinStageError(code, err, "")
}

func (c *Controller) startRuntime(ctx context.Context, cfg AccountConfig, token string, d DiagnosticContext) error {
	c.stopRuntime(cfg.BotID)
	rt, err := c.opts.CreateRuntime(cfg, token)
	stage := "runtime-prepare-failed"
	if err == nil && rt == nil {
		err = errors.New("微信账号运行时未初始化")
	}
	if err == nil {
		stage = "connection-start-failed"
		d.BotID = cfg.BotID
		_, err = rt.Start(ctx, d)
		if err != nil {
			rt.Stop()
		}
	}
	if err != nil {
		if KnownWeixinErrorCode(extractErrorCode(err)) {
			return err
		}
		return WeixinStageError(stage, err, "")
	}
	c.mu.Lock()
	c.runtimes[cfg.BotID] = rt
	c.mu.Unlock()
	return nil
}

func (c *Controller) stopRuntime(id string) []*PublicError {
	c.mu.Lock()
	rt := c.runtimes[id]
	delete(c.runtimes, id)
	c.mu.Unlock()
	if rt == nil {
		return nil
	}
	return rt.Stop().Warnings
}

// WithRuntime 供宿主桥接在一次账号操作内完成主动发送，回调不得重入同账号切换或留存连接。
func (c *Controller) WithRuntime(id string, send func(*Runtime) error) error {
	return c.withBotTransition(id, func() error {
		if c.opts.ConfigStore.Get(id) == nil {
			return WeixinStageError("workspace-bot-not-found", nil, "message.send")
		}
		rt := c.runtimeFor(id)
		if rt == nil || !rt.Status().Ready {
			return &CodedError{Code: "bot-not-connected", Message: "微信连接当前离线"}
		}
		return send(rt)
	})
}

type ConnectionTestResult struct {
	Sent  bool         `json:"sent"`
	Code  string       `json:"code,omitempty"`
	Error *PublicError `json:"error,omitempty"`
}

func (c *Controller) SendConnectionTest(id string) ConnectionTestResult {
	err := c.WithRuntime(id, func(rt *Runtime) error {
		name := MaskWeixinAccountID(rt.opts.Config.AccountID)
		return rt.SendConnectionTest(fmt.Sprintf("✅ DeepSeek Harness 连接测试成功\n这条消息由「IM机器人」设置页中的“微信机器人（%s）”机器人卡片发出。", name))
	})
	if err == nil {
		return ConnectionTestResult{Sent: true}
	}
	switch extractErrorCode(err) {
	case "test-target-unavailable", "bot-not-connected":
		return ConnectionTestResult{Code: "test-target-unavailable"}
	}
	failure := c.diagnostics.Report(err, DiagnosticContext{Operation: "connection.test", Stage: "connection.test", BotID: id})
	return ConnectionTestResult{Code: "test-message-failed", Error: failure.PublicError}
}

func (c *Controller) Status() ControllerStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	configs := c.opts.ConfigStore.List()
	s := ControllerStatus{
		SchemaVersion: 1, Revision: c.revision, Provisioning: c.active.snapshot(),
		Bots: make([]BotStatus, 0, len(configs)),
	}
	s.Totals.Configured = len(configs)
	for _, cfg := range configs {
		var rt RuntimeStatus
		if current := c.runtimes[cfg.BotID]; current != nil {
			rt = current.Status()
		}
		bot := BotStatus{BotID: cfg.BotID, Configured: true, LastMessageError: PublicMessageFailure(rt.LastMessageError)}
		bot.Bot.Name = "微信机器人"
		bot.Bot.AccountIDMasked = MaskWeixinAccountID(cfg.AccountID)
		bot.Stats.MessagesReceived, bot.Stats.MessagesReplied = rt.MessagesReceived, rt.MessagesReplied
		if rt.LastCheckedAt > 0 {
			bot.Health.LastCheckedAt = &rt.LastCheckedAt
		}
		bot.Health.Status, bot.Health.Summary = "offline", "微信连接当前离线"
		bot.Connected = rt.Ready && rt.WeixinConnectionState == "connected" && rt.HarnessReachable
		if !bot.Connected {
			bot.Error = c.failures[cfg.BotID].Clone()
			if bot.Error == nil {
				bot.Error = rt.ConnectionError
			}
		}
		switch {
		case bot.Connected:
			bot.State = "connected"
			bot.Health.Status, bot.Health.Summary = "healthy", "微信消息长轮询运行正常"
			s.Totals.Connected++
		case rt.WeixinConnectionState == "connecting":
			bot.State = "connecting"
		case c.failures[cfg.BotID] != nil || rt.WeixinConnectionState == "failed":
			bot.State = "error"
			bot.Health.Status, bot.Health.Summary = "error", "微信连接未就绪，插件会自动重试"
			if bot.Error == nil {
				bot.Error = &PublicError{Code: "connection-failed", Message: "微信连接未就绪，插件会自动重试。"}
			}
		default:
			bot.State = "offline"
		}
		s.Bots = append(s.Bots, bot)
	}
	switch {
	case s.Provisioning != nil:
		s.State = "provisioning"
	case s.Totals.Configured == 0:
		s.State = "disconnected"
	case s.Totals.Connected == s.Totals.Configured:
		s.State = "connected"
	case s.Totals.Connected > 0:
		s.State = "degraded"
	default:
		s.State = "offline"
	}
	return s
}

func (c *Controller) Close() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		<-c.closeDone
		return
	}
	c.closed = true
	active := c.active
	if active != nil {
		active.cancel()
	}
	var pending []chan struct{}
	for _, done := range c.transitions {
		pending = append(pending, done)
	}
	c.mu.Unlock()

	// 关闭入口后等待既有切换和扫码回滚，避免漏停刚恢复的连接。
	if active != nil {
		<-active.done
	}
	for _, done := range pending {
		<-done
	}
	c.mu.Lock()
	ids := make([]string, 0, len(c.runtimes))
	for id := range c.runtimes {
		ids = append(ids, id)
	}
	c.mu.Unlock()
	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Go(func() { c.stopRuntime(id) })
	}
	wg.Wait()
	c.diagnostics.Clear()
	close(c.closeDone)
}

// iLink 每次发码有效五分钟，管理端每秒读取一次，最多保留最近十六次尝试。
const qrLifetime = 5 * time.Minute

var verificationPattern = regexp.MustCompile(`^[0-9]{4,8}$`)

func (c *Controller) newAttempt() (*loginAttempt, error) {
	// 仅换码串行，申请二维码的网络请求可由下一次换码或关闭打断。
	c.replaceMu.Lock()
	defer c.replaceMu.Unlock()
	c.mu.Lock()
	if old := c.active; old != nil {
		old.cancel()
		c.mu.Unlock()
		<-old.done
		c.mu.Lock()
	}
	defer c.mu.Unlock()
	if c.closed {
		return nil, errControllerClosed
	}
	ctx, cancel := context.WithCancel(context.Background())
	a := &loginAttempt{
		ctx: ctx, cancel: cancel, done: make(chan struct{}), verify: make(chan string, 1),
		view: ProvisioningAttempt{
			AttemptID: uuid.NewString(), Status: "starting", PollIntervalMs: 1000,
			ExpiresAt: time.Now().Add(qrLifetime).UnixMilli(),
		},
	}
	c.active = a
	c.attempts[a.view.AttemptID] = a
	c.history = append(c.history, a.view.AttemptID)
	if len(c.history) > 16 {
		delete(c.attempts, c.history[0])
		c.history = c.history[1:]
	}
	c.revision++
	return a, nil
}

func (c *Controller) StartProvisioning(ctx context.Context) (*ProvisioningAttempt, error) {
	a, err := c.newAttempt()
	if err != nil {
		return nil, err
	}
	// 仅申请阶段跟随调用方撤销，返回扫码地址后的轮询归控制器管理。
	detach := context.AfterFunc(ctx, a.cancel)
	configs := c.opts.ConfigStore.List()
	// iLink 仅接受最近十个本地凭据，个别读取失败不妨碍其他账号扫码。
	var tokens []string
	for _, cfg := range configs[max(0, len(configs)-10):] {
		if a.ctx.Err() != nil {
			break
		}
		token, readErr := c.resolveToken(cfg.TokenRef)
		if readErr != nil {
			c.diagnostics.Report(readErr, DiagnosticContext{Operation: "provision.begin", BotID: cfg.BotID, Warning: true})
		} else if token != "" {
			tokens = append(tokens, token)
		}
	}
	login, err := c.opts.API.BeginLogin(a.ctx, api.BeginLoginRequest{LocalTokens: tokens})
	if !detach() || ctx.Err() != nil {
		a.cancel()
	}
	var failure *ReportedError
	if err != nil && a.ctx.Err() == nil {
		failure = c.diagnostics.Report(err, DiagnosticContext{Operation: "provision.begin", Stage: "qr.begin", Code: "qr-start-failed"})
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if a.ctx.Err() != nil || c.active != a {
		c.finishLocked(a, "cancelled", nil)
		return nil, context.Canceled
	}
	if failure != nil {
		c.finishLocked(a, "failed", failure.PublicError)
		return nil, failure
	}
	a.view.Status = "pending"
	a.view.VerificationURL = login.QRCodeURL
	expires := time.Now().Add(qrLifetime)
	a.view.ExpiresAt = expires.UnixMilli()
	c.revision++
	go c.pollLogin(a, login.QRCode, expires)
	return a.snapshot(), nil
}

func (c *Controller) RegistrationStatus(attemptID string) *ProvisioningAttempt {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.attempts[attemptID].snapshot()
}

func (c *Controller) SubmitVerification(attemptID, code string) (*ProvisioningAttempt, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	a := c.attempts[attemptID]
	if a == nil {
		return nil, WeixinStageError("provision-attempt-not-found", nil, "qr.verify")
	}
	if c.active != a || a.ctx.Err() != nil || a.view.Status != "needs_verification" || time.Now().UnixMilli() >= a.view.ExpiresAt {
		return nil, WeixinStageError("provision-state-invalid", nil, "qr.verify")
	}
	code = strings.TrimSpace(code)
	if !verificationPattern.MatchString(code) {
		return nil, errors.New("配对码必须为 4 至 8 位数字")
	}
	// 只允许等待中的轮询取一次，不把配对码放入快照、持久化状态或诊断。
	a.verify <- code
	a.view.Status = "scanned"
	c.revision++
	return a.snapshot(), nil
}

func (c *Controller) CancelProvisioning(attemptID string) *ProvisioningAttempt {
	c.mu.Lock()
	a := c.attempts[attemptID]
	if a != nil && a == c.active {
		a.cancel()
		c.mu.Unlock()
		<-a.done
		c.mu.Lock()
	}
	defer c.mu.Unlock()
	return a.snapshot()
}

func (c *Controller) finishLocked(a *loginAttempt, state string, failure *PublicError) {
	if c.active != a {
		return
	}
	if a.ctx.Err() != nil {
		state = "cancelled"
		failure = &PublicError{Code: "cancelled", Message: "扫码绑定已取消。"}
	} else if state == "expired" {
		failure = &PublicError{Code: "expired", Message: "二维码已过期，请重新生成。"}
	}
	a.view.Status, a.view.Error = state, failure
	c.active = nil
	a.cancel()
	a.verify = nil
	c.revision++
	close(a.done)
}

func loginBaseURL(value, fallback string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		value = fallback
	} else if !strings.Contains(value, "://") {
		value = "https://" + value
	}
	return api.NormalizeWeixinApiBaseURL(value)
}

func (c *Controller) pollLogin(a *loginAttempt, qr string, expires time.Time) {
	// 等待配对码时也要遵守二维码期限。已确认的账号激活仅受显式取消约束。
	ctx, cancel := context.WithDeadline(a.ctx, expires)
	defer cancel()
	req := api.PollLoginRequest{QRCode: qr, BaseURL: api.WeixinQRBaseURL}
	stage := "qr.poll"
	var err error
	for ctx.Err() == nil {
		var response *api.PollLoginResponse
		response, err = c.opts.API.PollLogin(ctx, req)
		if err != nil || ctx.Err() != nil {
			break
		}
		c.mu.Lock()
		if c.active != a || a.ctx.Err() != nil {
			c.mu.Unlock()
			break
		}
		switch response.Status {
		case api.LoginStatusWait:
			a.view.Status = "pending"
		case api.LoginStatusScaned:
			req.VerifyCode = ""
			a.view.Status = "scanned"
		case api.LoginStatusNeedVerifyCode:
			req.VerifyCode = ""
			a.view.Status = "needs_verification"
			c.revision++
			c.mu.Unlock()
			select {
			case req.VerifyCode = <-a.verify:
			case <-ctx.Done():
			}
			continue
		case api.LoginStatusVerifyCodeBlocked:
			c.finishLocked(a, "failed", &PublicError{Code: "verification-blocked", Message: "配对码多次错误，请重新生成二维码。"})
			c.mu.Unlock()
			return
		case api.LoginStatusExpired:
			c.finishLocked(a, "expired", nil)
			c.mu.Unlock()
			return
		case api.LoginStatusScanedButRedirect:
			req.BaseURL, err = loginBaseURL(response.RedirectHost, req.BaseURL)
			a.view.Status = "scanned"
		case api.LoginStatusBindedRedirect:
			c.existingLoginLocked(a)
			c.mu.Unlock()
			return
		case api.LoginStatusConfirmed:
			token := strings.TrimSpace(response.BotToken)
			account := strings.TrimSpace(response.ILinkBotID)
			owner := strings.TrimSpace(response.ILinkUserID)
			if token == "" || account == "" || owner == "" {
				err = WeixinStageError("incomplete-login", nil, "qr.poll")
				break
			}
			a.view.Status, stage = "connecting", "activation"
			c.revision++
			c.mu.Unlock()
			var base string
			base, err = loginBaseURL(response.BaseURL, req.BaseURL)
			if err == nil {
				err = c.activate(a, account, owner, base, token)
			}
			if err == nil {
				return
			}
			c.failLogin(a, err, stage)
			return
		default:
			err = WeixinStageError("invalid-login-status", nil, "qr.poll")
		}
		c.revision++
		c.mu.Unlock()
		if err != nil {
			break
		}
	}
	if ctx.Err() != nil {
		c.mu.Lock()
		c.finishLocked(a, "expired", nil)
		c.mu.Unlock()
		return
	}
	c.failLogin(a, err, stage)
}

func (c *Controller) failLogin(a *loginAttempt, err error, stage string) {
	var failure *PublicError
	if a.ctx.Err() == nil {
		failure = c.diagnostics.Report(err, DiagnosticContext{
			Operation: "provision.poll", Stage: stage, Code: "activation-unknown-failed",
		}).PublicError
	}
	c.mu.Lock()
	c.finishLocked(a, "failed", failure)
	c.mu.Unlock()
}

func (c *Controller) existingLoginLocked(a *loginAttempt) {
	// 已绑定重定向不携带账号凭据，原渠道优先选择在线账号，否则使用第一条本机配置。
	configs := c.opts.ConfigStore.List()
	if len(configs) == 0 {
		c.finishLocked(a, "failed", &PublicError{Code: "already-bound", Message: "该微信账号已绑定，但本机没有可恢复的凭据。"})
		return
	}
	a.view.BotID, a.view.AlreadyConnected = configs[0].BotID, true
	for _, cfg := range configs {
		if rt := c.runtimes[cfg.BotID]; rt != nil && rt.Status().Ready {
			a.view.BotID = cfg.BotID
			break
		}
	}
	c.finishLocked(a, "connected", nil)
}

func (c *Controller) activate(a *loginAttempt, account, owner, base, token string) error {
	identity, err := DeriveWeixinBotIdentity(account)
	if err != nil {
		return err
	}
	id := identity.BotID
	return c.withBotTransition(id, func() error {
		if err := a.ctx.Err(); err != nil {
			return err
		}
		// 排到本账号时再读取回滚基线，避免恢复已被上一项操作删除的账号。
		previous := c.opts.ConfigStore.GetByAccountID(account)
		oldToken, err := c.resolveToken(identity.TokenRef)
		if err != nil {
			return err
		}
		now := nowISOString()
		cfg := AccountConfig{
			BotID: id, TokenRef: identity.TokenRef, AccountID: account, OwnerUserID: owner,
			BaseURL: base, CreatedAt: now, ConnectedAt: &now,
		}
		if previous != nil {
			cfg.CreatedAt = previous.CreatedAt
		}
		d := DiagnosticContext{Operation: "provision.poll", BotID: id, Stage: "activation", Code: "activation-unknown-failed"}
		if err = c.writeCredential(identity.TokenRef, token); err == nil && a.ctx.Err() == nil {
			if _, err = c.opts.ConfigStore.Save(cfg); err != nil {
				err = WeixinStageError("account-config-save-failed", err, "")
			}
		}
		if err == nil && a.ctx.Err() == nil {
			err = c.startRuntime(a.ctx, cfg, token, d)
		}
		// 提交与取消共用同一把锁，取消先到时须恢复登录前的配置和连接。
		c.mu.Lock()
		if err == nil && c.active == a && a.ctx.Err() == nil {
			delete(c.failures, id)
			a.view.BotID = id
			c.finishLocked(a, "connected", nil)
			c.mu.Unlock()
			return nil
		}
		c.mu.Unlock()

		var failure *ReportedError
		if a.ctx.Err() != nil {
			d.Operation = "provision.cancel"
		} else {
			failure = c.diagnostics.Report(err, d)
		}
		c.stopRuntime(id)
		var restoreErrors []error
		if previous != nil {
			_, saveErr := c.opts.ConfigStore.Save(*previous)
			restoreErrors = append(restoreErrors, saveErr)
		} else if c.opts.ConfigStore.Get(id) != nil {
			removed, removeErr := c.opts.ConfigStore.Remove(id)
			restoreErrors = append(restoreErrors, removeErr)
			if removed != nil {
				restoreErrors = append(restoreErrors, c.opts.DeleteState(cfg))
			}
		}
		c.rollback(d, failure, identity.TokenRef, oldToken, previous, restoreErrors)
		if failure == nil {
			return context.Canceled
		}
		return failure
	})
}

// rollback 即使其中一步失败也继续恢复其余资源，诊断通过父参考号关联原操作。
func (c *Controller) rollback(d DiagnosticContext, failure *ReportedError, ref, token string, previous *AccountConfig, restoreErrors []error) {
	outcome := "succeeded"
	if token != "" || d.Operation != "bot.delete" {
		restoreErrors = append(restoreErrors, c.writeCredential(ref, token))
	} else {
		outcome = "unknown"
	}
	if previous != nil && token != "" {
		restoreErrors = append(restoreErrors, c.startRuntime(context.Background(), *previous, token, d))
		if rt := c.runtimeFor(previous.BotID); rt == nil || !rt.Status().Ready {
			outcome = "unknown"
		}
	}
	warn := DiagnosticContext{Operation: d.Operation, BotID: d.BotID, Warning: true}
	if failure != nil && failure.PublicError.Details != nil {
		warn.ParentReferenceID = failure.PublicError.Details.ReferenceID
	}
	for _, err := range restoreErrors {
		if err != nil {
			outcome = "failed"
			c.diagnostics.Report(WeixinStageError("rollback-failed", err, ""), warn)
		}
	}
	if failure != nil {
		c.diagnostics.Outcome(failure, outcome)
	}
}

func (c *Controller) DeleteBot(id string) (ControllerStatus, error) {
	var warnings []*PublicError
	err := c.withBotTransition(id, func() error {
		cfg := c.opts.ConfigStore.Get(id)
		if cfg == nil {
			return WeixinStageError("workspace-bot-not-found", nil, "account.remove")
		}
		d := DiagnosticContext{Operation: "bot.delete", BotID: id}
		warn := func(err error) {
			ctx := d
			ctx.Warning = true
			warnings = append(warnings, c.diagnostics.Report(err, ctx).PublicError)
		}
		token, err := c.resolveToken(cfg.TokenRef)
		if err != nil {
			warn(err)
		}
		warnings = append(warnings, c.stopRuntime(id)...)
		err = c.writeCredential(cfg.TokenRef, "")
		if err == nil {
			removed, removeErr := c.opts.ConfigStore.Remove(id)
			if removeErr != nil {
				// 观察器在账号配置落盘后才执行，其失败不能使已删除的账号重新上线。
				if removed != nil {
					warn(WeixinStageError("workspace-cleanup-failed", removeErr, ""))
				} else {
					err = WeixinStageError("account-config-remove-failed", removeErr, "")
				}
			}
		}
		if err != nil {
			failure := c.diagnostics.Report(err, d)
			c.rollback(d, failure, cfg.TokenRef, token, cfg, nil)
			return failure
		}
		if err := c.opts.DeleteState(*cfg); err != nil {
			warn(WeixinStageError("account-state-cleanup-failed", err, ""))
		}
		c.recordConnection(id, nil)
		return nil
	})
	status := c.Status()
	status.Warnings = warnings
	return status, err
}
