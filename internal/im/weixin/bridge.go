// 翻译自 @xmanrui/dsh-im（MIT License, Copyright (c) 2026 xmanrui）的
// src/channels/weixin/weixin-bridge.mjs 与 shared/{busy-message-dispatcher,batch-input,harness-approval,harness-question}.mjs。
package weixin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"github.com/ljx5346-pixel/L-Agent/internal/im/weixin/api"
)

// Bridge 只服务一次账号连接。登记顺序与轮询顺序一致，慢请求按私聊排队，控制和交互回复可越过正在运行的轮次。
type Bridge struct {
	BridgeContext
	ctx      context.Context
	cancel   context.CancelFunc
	host     SessionHost
	work     *WorkspaceStore
	binding  sync.Mutex
	mu       sync.Mutex
	tasks    sync.WaitGroup
	accepted map[string]bool
	chats    map[string]*chat
	presets  map[string]presetSnapshot
	deferred sync.Map
	typing   typingState
}

type chat struct {
	route, tail, fast chan struct{}
	queued            int
	batch             []string
	submitting        bool
	question          *pending
	approvals         []*pending
	resolvedUntil     time.Time
}

func (c *chat) waiting() bool { return c.question != nil || len(c.approvals) > 0 }

type destination struct{ to, token, run string }
type inbound struct {
	destination
	id, key, botID, text, cmd, arg, title      string
	sentAt                                     *int64
	enhancement                                ContextEnhancementScope
	images                                     []api.ImageSource
	files                                      []api.FileSource
	quote                                      *api.ReplyReference
	chat                                       *chat
	denied, batch, plain, busy, waiting, steer bool
	queued, recorded                           bool
}

func NewBridge(ctx context.Context, c BridgeContext, w *WorkspaceStore, h SessionHost) (*Bridge, error) {
	if c.API == nil || c.State == nil || w == nil || c.Config.OwnerUserID == "" || c.Config.BotID == "" || c.Config.BaseURL == "" || c.Token == "" || h.EnsureRunning == nil || h.Lookup == nil || h.Create == nil || h.Ask == nil {
		return nil, errors.New("微信桥接缺少账号凭据、工作区或宿主会话操作")
	}
	if c.ReplyTimeout == 0 {
		c.ReplyTimeout = 10 * time.Minute
	}
	if c.MaxMessageChars <= 0 {
		c.MaxMessageChars = api.DefaultWeixinMaxMessageChars
	}
	if c.UpdateStatus == nil {
		c.UpdateStatus = func(func(*BridgeStatus)) {}
	}
	c.Logger = ensureLogger(c.Logger)
	run, cancel := context.WithCancel(ctx)
	b := &Bridge{BridgeContext: c, ctx: run, cancel: cancel, host: h, work: w, accepted: map[string]bool{}, chats: map[string]*chat{}, presets: map[string]presetSnapshot{}}
	b.ResumeDeferred("")
	return b, nil
}

func (b *Bridge) launch(f func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.ctx.Err() == nil {
		b.tasks.Go(f)
	}
}

func (b *Bridge) Close() {
	b.cancel()
	b.stopTyping()
	b.mu.Lock()
	var keys []string
	for k, c := range b.chats {
		if c.waiting() {
			keys = append(keys, k)
		}
	}
	b.mu.Unlock()
	for _, key := range keys {
		b.closeInteractions(key)
	}
	b.deferred.Range(func(_, value any) bool {
		q := value.(*deferredQueue)
		q.mu.Lock()
		for _, timer := range q.timers {
			timer.Stop()
		}
		q.mu.Unlock()
		return true
	})
}

func (b *Bridge) WaitForIdle() { b.tasks.Wait() }

func (b *Bridge) policy(sender string) (bool, bool) {
	// 微信扫码所有者由服务端账号配置确定。未接入策略时只允许所有者，策略缺失时其他人一律拒绝。
	if sender == b.Config.OwnerUserID {
		return true, true
	}
	if b.AccessPolicy == nil {
		return false, false
	}
	p := b.AccessPolicy()
	return EvaluateAccessPolicy(p, "direct", sender, false).Allowed, EvaluateAccessPolicy(p, "direct", sender, true).Allowed
}

func (b *Bridge) Accept(raw *api.InboundMessage) error {
	if raw == nil || raw.MessageType == 2 || b.ctx.Err() != nil {
		return nil
	}
	id, to := api.WeixinMessageID(raw), strings.TrimSpace(raw.FromUserID)
	if id == "" || to == "" {
		return nil
	}
	m := &inbound{id: id, key: "p2p:" + to, destination: destination{to, strings.TrimSpace(raw.ContextToken), strings.TrimSpace(raw.RunID)}, text: strings.TrimSpace(api.ExtractWeixinText(raw))}
	m.botID = b.Config.BotID
	m.cmd, m.arg = parseCommand(m.text)
	allowed, commands := b.policy(to)
	// 登记与占位在同一临界区完成，防止一批内的重复 ID 在落盘之前被再次排队。
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.ctx.Err() != nil || b.accepted[id] || b.State.HasSeen(id) {
		return nil
	}
	b.accepted[id] = true
	if !allowed || m.cmd != "" && !commands {
		m.denied = !allowed
		b.runLocked(m, nil, func() error {
			if !allowed {
				b.UpdateStatus(func(s *BridgeStatus) { s.MessagesRejected++; s.LastRejectedAt = time.Now().UnixMilli() })
				return nil
			}
			if err := b.send(m.destination, "你可以发送普通消息，但没有执行命令的权限。请联系管理员为你开启微信私聊命令权限后重试。", true); err != nil {
				return err
			}
			b.replied(false)
			return nil
		})
		return nil
	}
	if b.ContextEnhancement != nil {
		m.enhancement = b.ContextEnhancement().Clone().Direct
	}
	m.sentAt = normalizeTimestampScalar(raw.CreateTimeMs)
	if m.sentAt == nil {
		if at, ok := api.WeixinMessageTimestampMs(id, 0); ok {
			m.sentAt = &at
		}
	}
	if to == b.Config.OwnerUserID {
		b.State.RememberConnectionTestTarget(ConnectionTestTarget{ToUserID: to})
	}
	if err := b.State.RememberContextToken(RememberContextTokenParams{UserID: to, ContextToken: m.token, Seq: raw.Seq, MessageTimeMs: m.sentAt}); err != nil {
		b.Logger.Warn("微信会话上下文未能保存")
	}
	m.images = b.API.InboundImages(raw)
	m.files = b.API.InboundFiles(raw)
	m.quote = api.ExtractWeixinReplyReference(raw, &api.ReplyReferenceOptions{
		ResolveContent: func(d api.ReplyReferenceDetails) string {
			return b.State.RecentOutboundTextFor(OutboundTextQuery{ToUserID: to, MessageID: d.MessageID, CreateTimeMs: d.CreateTimeMs, UpdateTimeMs: d.UpdateTimeMs})
		},
		LoadContent: func(ctx context.Context, d api.ReplyReferenceDetails) (*api.LoadedReplyContent, error) {
			return b.recoverQuote(ctx, to, d)
		},
	})
	m.plain = m.quote == nil && m.text != "" && !slices.ContainsFunc(raw.ItemList, func(i api.MessageItem) bool { return i.Type != api.ItemTypeText || i.TextItem == nil })
	c := b.chats[m.key]
	if c == nil {
		c = &chat{}
		b.chats[m.key] = c
	}
	m.chat = c
	m.waiting = c.waiting()
	m.busy = c.queued > 0 || c.batch != nil
	if handled, msg := m.handleBatch(); handled {
		b.runLocked(m, &c.fast, func() error { return b.outOfBand(m, msg) })
		return nil
	}
	if fastCommand(m.cmd) {
		tail := &c.fast
		// 停止和纠偏不能因前一条历史查询仍在等待宿主而错过当前轮次。
		if m.cmd == "stop" || m.cmd == "steer" {
			tail = nil
		}
		b.runLocked(m, tail, func() error { return b.command(m) })
		return nil
	}
	if !m.batch {
		if p, notice := b.claim(m); p != nil || notice != "" {
			b.runLocked(m, nil, func() error {
				if notice != "" {
					return b.send(m.destination, notice, true)
				}
				return b.answerInteraction(m, p)
			})
			return nil
		}
	}
	m.steer = !m.batch && commands && m.cmd == "" && m.plain && !c.waiting() && b.host.Steer != nil && b.work.BusyMessageModeFor(b.Config.BotID) == BusyMessageModeSteer
	b.enqueueLocked(m)
	return nil
}

func (b *Bridge) runLocked(m *inbound, tail *chan struct{}, f func() error) {
	var prev, done chan struct{}
	if tail != nil {
		prev = *tail
		done = make(chan struct{})
		*tail = done
	}
	b.tasks.Go(func() {
		defer func() {
			b.mu.Lock()
			delete(b.accepted, m.id)
			if done != nil {
				close(done)
				if *tail == done {
					*tail = nil
				}
			}
			b.mu.Unlock()
		}()
		if prev != nil {
			<-prev
		}
		if b.ctx.Err() != nil {
			return
		}
		if !m.queued {
			b.received(m)
			b.markSeen(m)
		}
		if err := f(); err != nil {
			b.failure(m, err)
		}
	})
}

func (b *Bridge) received(m *inbound) {
	if !m.denied && !m.recorded {
		b.UpdateStatus(func(s *BridgeStatus) {
			s.MessagesReceived++
			s.LastMessageAt = time.Now().UnixMilli()
		})
	}
}

func (b *Bridge) markSeen(m *inbound) {
	if m.recorded {
		return
	}
	m.recorded = true
	if err := b.State.MarkSeen(m.id); err != nil {
		b.Logger.Warn("微信消息去重状态写入失败")
	}
}

func (b *Bridge) enqueueLocked(m *inbound) {
	c := m.chat
	m.queued = true
	// 纠偏尝试只串行化分派阶段。预留 FIFO 位置，提交结果不确定时不再转为新提问。
	prior, route := c.route, make(chan struct{})
	c.route = route
	c.queued++
	for j, source := range m.files {
		// 微信 CDN 链接可能在排队期间过期，原生文件接收后即预取。
		if m.cmd != "" {
			break
		}
		done := make(chan struct{})
		var data []byte
		var err error
		b.tasks.Go(func() { defer close(done); data, err = source.Load(b.ctx) })
		m.files[j].Load = func(ctx context.Context) ([]byte, error) {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-done:
				return data, err
			}
		}
	}
	b.runLocked(m, nil, func() error {
		if prior != nil {
			// 关闭时前序任务可能尚未开始就退出，不能只等待其路由信号。
			select {
			case <-prior:
			case <-b.ctx.Done():
				return nil
			}
		}
		if m.steer {
			b.mu.Lock()
			waiting := c.waiting()
			b.mu.Unlock()
			id := b.State.SessionFor(m.key)
			if !waiting && id != "" {
				b.received(m)
				b.markSeen(m)
				ok, err := b.host.Steer(b.ctx, b.scope(m.key, id), m.enhance(m.text))
				if ok || err != nil {
					b.mu.Lock()
					c.queued--
					close(route)
					b.mu.Unlock()
					return err
				}
			}
		}
		b.mu.Lock()
		prev, done := c.tail, make(chan struct{})
		c.tail = done
		close(route)
		b.mu.Unlock()
		defer func() {
			b.mu.Lock()
			c.queued--
			if c.tail == done {
				c.tail = nil
			}
			close(done)
			b.mu.Unlock()
		}()
		if prev != nil {
			if !m.batch {
				b.launch(func() { _ = b.outOfBand(m, "已排队，等待前序消息处理。") })
			}
			<-prev
		}
		if b.ctx.Err() != nil {
			return nil
		}
		b.received(m)
		if m.cmd != "" {
			err := b.command(m)
			if err == nil {
				b.markSeen(m)
			}
			return err
		}
		return b.prompt(m)
	})
}

func (b *Bridge) prompt(m *inbound) error {
	if m.text == "" && len(m.images)+len(m.files) == 0 && m.quote == nil {
		err := b.send(m.destination, "目前支持文字、图片、文件，以及微信已转成文字的语音消息。", true)
		if err == nil {
			b.markSeen(m)
		}
		return err
	}
	b.startTyping(m.destination)
	p, err := b.prepare(m)
	var a Answer
	if err == nil {
		// 进入宿主前记录，避免超时或渠道回执丢失导致重复提交。
		b.markSeen(m)
		a, err = b.ask(m, p)
	}
	if m.batch {
		b.mu.Lock()
		m.chat.submitting = false
		if err == nil || extractErrorCode(err) == "turn-stopped" {
			m.chat.batch = nil
		}
		b.mu.Unlock()
	}
	b.stopTyping()
	b.closeInteractions(m.key)
	if err != nil {
		return err
	}
	return b.deliver(m, a)
}

func (m *inbound) handleBatch() (bool, string) {
	c := m.chat
	batchCmd := m.cmd == "batch" || m.cmd == "send" || m.cmd == "cancel"
	if !batchCmd && (c.batch == nil || c.submitting) {
		return false, ""
	}
	if batchCmd && m.arg != "" {
		return true, "用法：/" + m.cmd + "（不带参数）"
	}
	if c.submitting {
		switch m.cmd {
		case "cancel":
			return true, "批量内容已经提交，无法取消。如需停止当前任务，请发送 /stop。"
		case "send":
			return true, "当前批次正在提交，请勿重复发送 /send。"
		default:
			return true, "当前批次正在提交，请等待处理完成后再开启新批次。"
		}
	}
	if c.batch == nil {
		switch m.cmd {
		case "cancel":
			return true, "当前没有正在进行的批量输入。"
		case "send":
			return true, "当前没有待提交的批量内容，请先发送 /batch。"
		}
		if m.busy || m.waiting {
			return true, "当前聊天有正在运行的任务、待回答问题或待审批请求。请先完成当前交互或发送 /stop，再使用 /batch。"
		}
		if !m.plain {
			return true, "批量输入命令仅支持纯文字，请移除图片、文件或引用消息后重试。"
		}
		c.batch = []string{}
		return true, "已进入批量输入模式，最多可发送 10 条文字。\n完成后发送 /send，取消请发送 /cancel。"
	}
	n := len(c.batch)
	switch m.cmd {
	case "batch":
		return true, fmt.Sprintf("当前已处于批量输入模式，已收集 %d/10 条。请发送 /send 提交或 /cancel 取消。", n)
	case "cancel":
		c.batch = nil
		return true, fmt.Sprintf("已取消批量输入，共丢弃 %d 条消息。", n)
	case "send":
		if n == 0 {
			return true, "当前批次还没有内容，请先发送文字，或使用 /cancel 取消。"
		}
		var prompt strings.Builder
		prompt.WriteString("以下是用户通过批量输入模式发送的多条内容，请按顺序作为同一次输入统一处理。")
		for i, s := range c.batch {
			fmt.Fprintf(&prompt, "\n\n[消息 %d]\n%s", i+1, s)
		}
		m.text, m.title, m.cmd = prompt.String(), c.batch[0], ""
		m.images, m.files, m.quote = nil, nil, nil
		m.batch, c.submitting = true, true
		return false, ""
	}
	if !m.plain {
		return true, "批量输入模式目前仅支持文字，不支持图片、文件或引用消息，这条消息未收录。"
	}
	if strings.HasPrefix(m.text, "/") {
		return true, "当前正在批量输入，请先发送 /send 提交或 /cancel 取消。"
	}
	// 微信私聊的批量输入最多十条，满额后保留本批等待显式提交。
	if n >= 10 {
		return true, "当前批次已满，这条消息未收录。请先发送 /send 提交或 /cancel 取消。"
	}
	c.batch = append(c.batch, m.text)
	if n == 9 {
		return true, "已收集 10/10 条，当前批次已满，请发送 /send 提交或 /cancel 取消。"
	}
	return true, ""
}

// Interaction 的审批详情必须来自宿主记录的工具调用。审批请求与调用记录分别提供标识，避免仅凭提示文本授权。
type Interaction struct {
	ID, SessionID, Kind      string
	Recovered                bool
	Questions                []Question
	CallID, ToolName, Reason string
	ToolCall                 struct{ ID, Name, Arguments string }
	Respond                  func(context.Context, InteractionResponse) error
	Withdraw                 func(context.Context) error
}

type Question struct {
	ID, Header, Text, Detail string
	Options                  []Choice
	MultiSelect              bool
}

type QuestionAnswer struct {
	ID       string
	Selected []string
	Custom   string
}

type InteractionResponse struct {
	// 审批只允许 allowed-once 或 rejected，未回答的问题关闭时使用 cancelled。
	Outcome string
	Answers []QuestionAnswer
}

type pending struct {
	Interaction
	dst                               destination
	text                              string
	answers                           []QuestionAnswer
	shown, showing, claiming, expired bool
	timer                             *time.Timer
	retry                             int
}

const approvalHint = "请精准回复「批准」或「拒绝」（也支持：同意 / 不同意 / yes / no）。"
const alreadyResolved = "该审批已处理，无需再次回复。"
const questionResolved = "这个问题已在其他客户端处理，无需再次回答。"

func approvalDecision(text string) string {
	switch strings.ToLower(text) {
	case "批准", "同意", "yes":
		return "allowed-once"
	case "拒绝", "不同意", "no":
		return "rejected"
	}
	return ""
}

func approvalText(i Interaction) string {
	if i.CallID == "" || i.ToolName == "" || i.ToolCall.ID != i.CallID || i.ToolCall.Name != i.ToolName {
		return ""
	}
	args := cleanText(i.ToolCall.Arguments)
	if i.ToolCall.Arguments == "" {
		args = "{}"
	}
	var pretty bytes.Buffer
	if json.Indent(&pretty, []byte(args), "", "  ") == nil {
		args = pretty.String()
	}
	// 工具参数必须完整展示，超过原版 6000 个 UTF-16 单元时拒绝，不能截断后请求授权。
	if args == "" || len(utf16.Encode([]rune(args))) > 6000 {
		return ""
	}
	text := "MyAgent 需要你的审批：\n\n工具：" + display(i.ToolName) + "\n操作参数：\n" + args
	if i.Reason != "" {
		text += "\n原因：" + cleanText(i.Reason)
	}
	return text + "\n\n" + approvalHint
}

func questionText(q Question, n, total int) string {
	title := "MyAgent 需要你补充信息"
	if total > 1 {
		title += fmt.Sprintf("（%d/%d）", n, total)
	}
	lines := []string{title + "："}
	for _, s := range []string{q.Header, q.Text, q.Detail} {
		if s != "" {
			lines = append(lines, "", s)
		}
	}
	if len(q.Options) == 0 {
		return strings.Join(lines, "\n") + "\n\n请直接回复你的答案。"
	}
	for j, o := range q.Options {
		text := fmt.Sprintf("%d. %s", j+1, o.Name)
		if o.Description != "" {
			text += " — " + o.Description
		}
		lines = append(lines, text)
	}
	if q.MultiSelect {
		lines = append(lines, "", "请回复选项序号或文字，多选用逗号分隔，也可补充其他内容。")
	} else {
		lines = append(lines, "", "请回复一个选项序号或文字，也可直接输入其他答案。")
	}
	return strings.Join(lines, "\n")
}

func questionAnswer(q Question, text string) QuestionAnswer {
	a := QuestionAnswer{ID: q.ID, Selected: []string{}}
	label := func(token string) string {
		if n := number(token); n > 0 && n <= len(q.Options) {
			return q.Options[n-1].Name
		}
		for _, o := range q.Options {
			if o.Name == token {
				return token
			}
		}
		return ""
	}
	if name := label(text); name != "" {
		a.Selected = append(a.Selected, name)
		return a
	}
	if !q.MultiSelect || len(q.Options) == 0 {
		a.Custom = text
		return a
	}
	var custom []string
	for _, v := range strings.FieldsFunc(text, func(r rune) bool { return strings.ContainsRune(",，、;；\n", r) }) {
		v = strings.TrimSpace(v)
		if name := label(v); name != "" {
			if !slices.Contains(a.Selected, name) {
				a.Selected = append(a.Selected, name)
			}
		} else if v != "" {
			custom = append(custom, v)
		}
	}
	a.Custom = strings.Join(custom, "、")
	return a
}

func cancelInteraction(i Interaction) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if i.Withdraw != nil {
		return i.Withdraw(ctx)
	}
	outcome := "cancelled"
	if i.Kind == "approval" {
		outcome = "rejected"
	}
	return i.Respond(ctx, InteractionResponse{Outcome: outcome})
}

func (b *Bridge) present(m *inbound, session string, i Interaction) error {
	if i.ID == "" || session == "" || i.SessionID != session || i.Respond == nil {
		return errors.New("无效的微信交互请求")
	}
	p := &pending{Interaction: i, dst: m.destination}
	if i.Recovered {
		if err := cancelInteraction(i); err != nil {
			return err
		}
		if i.Kind == "question" {
			return b.send(m.destination, "检测到这个会话中遗留的待回答问题，已安全取消并继续处理你刚才的消息。", true)
		}
		return nil
	}
	switch i.Kind {
	case "approval":
		p.text = approvalText(i)
		if p.text == "" {
			if err := cancelInteraction(i); err != nil {
				return err
			}
			return b.send(m.destination, "无法完整展示这次操作，已安全拒绝此次审批。", true)
		}
	case "question":
		if len(i.Questions) == 0 {
			return cancelInteraction(i)
		}
		p.text = questionText(i.Questions[0], 1, len(i.Questions))
	default:
		return errors.New("不支持的微信交互类型")
	}
	b.mu.Lock()
	c := m.chat
	if b.ctx.Err() != nil || b.State.SessionFor(m.key) != session {
		b.mu.Unlock()
		return cancelInteraction(i)
	}
	if c.question != nil && c.question.ID == i.ID {
		existing := c.question
		b.mu.Unlock()
		return b.show(m.key, existing)
	}
	for _, existing := range c.approvals {
		if existing.ID == i.ID {
			b.mu.Unlock()
			return b.show(m.key, existing)
		}
	}
	if i.Kind == "question" {
		if c.question != nil {
			b.mu.Unlock()
			return cancelInteraction(i)
		}
		c.question = p
	} else {
		c.approvals = append(c.approvals, p)
		// 每个审批从请求到达起计时一小时，排队期间也可能过期。
		p.timer = time.AfterFunc(time.Hour, func() { b.launch(func() { b.expireApproval(m.key, p) }) })
		if len(c.approvals) > 1 {
			b.mu.Unlock()
			return nil
		}
	}
	b.mu.Unlock()
	return b.show(m.key, p)
}

func (b *Bridge) show(key string, p *pending) error {
	b.mu.Lock()
	c := b.chats[key]
	if p.shown || p.showing || p.expired || c.question != p && (len(c.approvals) == 0 || c.approvals[0] != p) {
		b.mu.Unlock()
		return nil
	}
	dst, text := p.dst, p.text
	p.showing = true
	b.mu.Unlock()
	var err error
	if ok, _ := b.policy(dst.to); !ok || b.State.SessionFor(key) != p.SessionID {
		err = errors.New("微信交互目标已失效")
	} else {
		err = b.send(dst, text, true)
	}
	b.mu.Lock()
	p.showing = false
	p.shown = err == nil
	p.claiming = false
	b.mu.Unlock()
	return err
}

// claim 在接收时锁定问题或审批，不能把问题的 yes 当作批准，也不能批准尚未完整展示的操作。
func (b *Bridge) claim(m *inbound) (*pending, string) {
	c := m.chat
	if p := c.question; p != nil {
		if p.showing {
			return nil, "问题正在发送，请稍候再回答。"
		}
		if p.claiming {
			return nil, ""
		}
		if m.text == "" || len(m.images)+len(m.files) > 0 {
			return nil, "请用文字回答当前问题。"
		}
		p.claiming = true
		return p, ""
	}
	decision := approvalDecision(m.text)
	if len(c.approvals) == 0 {
		if decision != "" && time.Now().Before(c.resolvedUntil) {
			return nil, alreadyResolved
		}
		return nil, ""
	}
	p := c.approvals[0]
	if p.expired {
		return nil, "审批已超时，正在自动拒绝，但暂未得到确认，稍后会自动重试。"
	}
	if p.claiming {
		return nil, "审批决定正在提交，请稍候。"
	}
	if !p.shown && !p.showing {
		p.claiming = true
		return p, ""
	}
	if !p.shown || decision == "" || len(m.images)+len(m.files) > 0 {
		return nil, approvalHint
	}
	p.claiming = true
	return p, ""
}

func (b *Bridge) answerInteraction(m *inbound, p *pending) error {
	b.mu.Lock()
	c := m.chat
	response := InteractionResponse{}
	if p.Kind == "question" {
		if c.question != p {
			b.mu.Unlock()
			return b.send(m.destination, questionResolved, true)
		}
		p.dst = m.destination
		if !p.shown {
			b.mu.Unlock()
			return b.show(m.key, p)
		}
		answer := questionAnswer(p.Questions[len(p.answers)], m.text)
		response.Answers = append(p.answers, answer)
		if n := len(response.Answers); n < len(p.Questions) {
			p.answers = response.Answers
			p.text = questionText(p.Questions[n], n+1, len(p.Questions))
			p.shown = false
			b.mu.Unlock()
			return b.show(m.key, p)
		}
	} else {
		if len(c.approvals) == 0 || c.approvals[0] != p {
			b.mu.Unlock()
			return b.send(m.destination, alreadyResolved, true)
		}
		p.dst = m.destination
		if !p.shown {
			b.mu.Unlock()
			return b.show(m.key, p)
		}
		response.Outcome = approvalDecision(m.text)
	}
	b.mu.Unlock()
	if ok, _ := b.policy(m.to); !ok || b.State.SessionFor(m.key) != p.SessionID {
		_ = cancelInteraction(p.Interaction)
		b.resolved(m.key, p.ID, "unavailable")
		return nil
	}
	err := p.Respond(b.ctx, response)
	if err == nil {
		b.resolved(m.key, p.ID, response.Outcome)
		return nil
	}
	if extractErrorCode(err) == "interaction-not-pending" {
		b.resolved(m.key, p.ID, "resolved")
		if p.Kind == "question" {
			return b.send(m.destination, questionResolved, true)
		}
		return nil
	}
	b.mu.Lock()
	p.claiming = false
	expired := p.expired
	b.mu.Unlock()
	if expired {
		b.expireApproval(m.key, p)
		return nil
	}
	msg := "审批提交失败，请重新回复「批准」或「拒绝」。"
	if p.Kind == "question" {
		msg = "回答提交失败，请重新发送当前问题的答案。"
	}
	return b.send(m.destination, msg, true)
}

func (b *Bridge) expireApproval(key string, p *pending) {
	b.mu.Lock()
	if !slices.Contains(b.chats[key].approvals, p) {
		b.mu.Unlock()
		return
	}
	p.expired = true
	if p.claiming {
		b.mu.Unlock()
		return
	}
	b.mu.Unlock()
	// 跨端审批超时必须明确拒绝，撤回微信展示仍会让桌面端审批保持挂起。
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	err := p.Respond(ctx, InteractionResponse{Outcome: "rejected"})
	cancel()
	if err == nil || extractErrorCode(err) == "interaction-not-pending" {
		b.resolved(key, p.ID, "expired")
		return
	}
	b.mu.Lock()
	if !slices.Contains(b.chats[key].approvals, p) {
		b.mu.Unlock()
		return
	}
	// 拒绝未获确认时按三十秒起指数退避，最长五分钟，期间不再接受批准。
	delay := min(30*time.Second<<min(p.retry, 4), 5*time.Minute)
	p.retry++
	notify := p.retry == 1 && p.shown
	dst := p.dst
	p.timer = time.AfterFunc(delay, func() { b.launch(func() { b.expireApproval(key, p) }) })
	b.mu.Unlock()
	if notify {
		_ = b.send(dst, "审批已超时，正在自动拒绝，但暂未得到确认，稍后会自动重试。", true)
	}
}

func (b *Bridge) resolved(key, id, outcome string) {
	b.mu.Lock()
	c := b.chats[key]
	if c.question != nil && c.question.ID == id {
		c.question = nil
		b.mu.Unlock()
		return
	}
	idx := slices.IndexFunc(c.approvals, func(p *pending) bool { return p.ID == id })
	if idx < 0 {
		b.mu.Unlock()
		return
	}
	p := c.approvals[idx]
	if p.expired && outcome == "rejected" {
		outcome = "expired"
	}
	p.timer.Stop()
	c.approvals = slices.Delete(c.approvals, idx, idx+1)
	c.resolvedUntil = time.Now().Add(5 * time.Minute)
	var next *pending
	if idx == 0 && len(c.approvals) > 0 {
		next = c.approvals[0]
	}
	shown, dst := p.shown, p.dst
	b.mu.Unlock()
	if shown {
		msg := map[string]string{"expired": "审批已超时，已自动拒绝此次操作。", "allowed-once": "已批准，仅对本次操作有效。", "rejected": "已拒绝此次操作。", "unavailable": "机器人端无法处理这次审批，请到桌面端查看。"}[outcome]
		if msg == "" {
			msg = alreadyResolved
		}
		_ = b.send(dst, msg, true)
	}
	if next != nil {
		if err := b.show(key, next); err != nil {
			b.Logger.Warn("微信审批展示失败")
		}
	}
}

func (b *Bridge) closeInteractions(key string) {
	b.mu.Lock()
	c := b.chats[key]
	items := c.approvals
	for _, p := range items {
		p.timer.Stop()
	}
	if len(items) > 0 {
		c.resolvedUntil = time.Now().Add(5 * time.Minute)
	}
	if c.question != nil {
		items = append(items, c.question)
	}
	c.approvals = nil
	c.question = nil
	b.mu.Unlock()
	for _, p := range items {
		if err := cancelInteraction(p.Interaction); err != nil && extractErrorCode(err) != "interaction-not-pending" {
			b.Logger.Warn("微信交互取消失败")
		}
	}
}

// PresentSessionSyncApproval 供宿主同步其他客户端发起的审批。接收人与当前会话必须仍然绑定，宿主结束时通过 completion 退役该请求。
func (r *Runtime) PresentSessionSyncApproval(target DeliveryTarget, i Interaction, completion <-chan string) (bool, error) {
	run, to, err := r.proactive(target)
	if err != nil {
		return false, err
	}
	b, ok := run.bridge.(*Bridge)
	if !ok || i.Kind != "approval" || i.ID == "" || i.SessionID == "" || completion == nil {
		return false, nil
	}
	key := "p2p:" + to
	if allowed, _ := b.policy(to); !allowed || b.State.SessionFor(key) != i.SessionID {
		return false, nil
	}
	b.mu.Lock()
	if b.ctx.Err() != nil {
		b.mu.Unlock()
		return false, nil
	}
	c := b.chats[key]
	if c == nil {
		c = &chat{}
		b.chats[key] = c
	}
	b.mu.Unlock()
	m := &inbound{key: key, destination: destination{to: to}, chat: c}
	if err = b.present(m, i.SessionID, i); err != nil {
		if i.Withdraw != nil {
			_ = cancelInteraction(i)
		}
		b.resolved(key, i.ID, "unavailable")
		return false, err
	}
	b.mu.Lock()
	present := slices.ContainsFunc(c.approvals, func(p *pending) bool { return p.ID == i.ID })
	b.mu.Unlock()
	if present {
		b.launch(func() {
			select {
			case outcome := <-completion:
				b.resolved(key, i.ID, outcome)
			case <-b.ctx.Done():
			}
		})
	}
	return present, nil
}
