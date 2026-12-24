// 翻译自 @xmanrui/dsh-im（MIT License, Copyright (c) 2026 xmanrui）的
// src/channels/shared/{harness-client,workspace-session,daily-session,session-reply-recovery,deferred-delivery-coordinator}.mjs。
package weixin

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/ljx5346-pixel/L-Agent/internal/im/weixin/api"
)

// SessionScope 由桥接根据账号及私聊绑定生成。宿主须按此范围核对归属，提交前再次检查 Current，禁止从 RPC 反序列化权限。
type SessionScope struct {
	BotID, Key, Workspace, SessionID string
	// 通过标题、工作区序号或导航环接管会话时，宿主应在绑定事务中复核这两个限制。
	RequireWorkspace, RequireLive bool
	Current                       func() bool
}

// SessionHost 由宿主按账号装配。必需操作为 EnsureRunning、Lookup、Create、Ask。
// Lookup 对不存在的会话返回空 ID，Bind 校验并接管指定会话，绑定表仅由桥接写入。
// Stop 和 Steer 仅操作该私聊发起的轮次，返回 false 必须表示未提交。其余能力缺失时指令显式报错。
type SessionHost struct {
	Version       string
	EnsureRunning func(context.Context) error
	Lookup        func(context.Context, SessionScope) (SessionInfo, error)
	Create        func(context.Context, SessionScope, *ModelSelection, string) (string, error)
	Ask           func(context.Context, SessionScope, Prompt) (Answer, error)
	History       func(context.Context, SessionScope, HistoryQuery) (HistoryPage, error)
	Bind          func(context.Context, SessionScope) (SessionInfo, error)
	Workspaces    func(context.Context, SessionScope) ([]string, error)
	Sessions      func(context.Context, SessionScope) ([]SessionInfo, error)
	Rename        func(context.Context, SessionScope, string) error
	Fork          func(context.Context, SessionScope) (string, error)
	Archive       func(context.Context, SessionScope, bool) error
	Stop          func(context.Context, SessionScope, *DeferredEntry) (bool, error)
	Steer         func(context.Context, SessionScope, string) (bool, error)
	// 仅接收 /clear、/compact、/plan 和 /goal，未注册返回 commands-unavailable。
	Execute     func(context.Context, SessionScope, string) (string, error)
	Models      func(context.Context, SessionScope) (ModelCatalog, error)
	SelectModel func(context.Context, SessionScope, ModelSelection) error
	Presets     func(context.Context, SessionScope) ([]Choice, error)
}

type SessionInfo struct {
	ID, Title, Workspace string
	Archived, Running    bool
}

type Choice struct{ ID, Name, Description string }
type ModelOption struct {
	Provider, Model, Name, DefaultEffort string
	Efforts                              []Choice
}

type ModelCatalog struct {
	Current ModelSelection
	Models  []ModelOption
}

// Prompt 的回调仅在 Ask 返回前有效。宿主应按最后一次进展计算超时，超时返回 harness-reply-timeout 和 Answer 中的恢复游标，保留后台轮次。
type Prompt struct {
	MessageID, Text, SourceGuidance string
	Images                          []api.ArtifactFile
	Files                           []InboundFile
	ReplyTimeout                    time.Duration
	OnUpdate                        func()
	OnInteraction                   func(Interaction) error
	OnResolved                      func(id, outcome string)
}

type Answer struct {
	Text string
	// 仅接受本轮宿主登记并读取的文件快照，微信输入不能指定出站路径。
	Artifacts   []api.ArtifactFile
	PromptRPCID string
	Turn        *int64
	BaselineSeq *int64
	// 仅在宿主能确认请求尚未提交时允许替换损坏的会话。
	NotSubmitted bool
}

type HistoryQuery struct {
	BeforeSeq *int64
	Limit     int
}

type HistoryPage struct {
	Messages []HistoryMessage
	HasMore  bool
}

// HistoryMessage 是宿主归并工具步骤后的用户消息或轮次记录。按 Seq 逆向分页，时间均为 Unix 毫秒。
// 未结束轮次的 Reason 为空。已结束轮次保留失败原因和提示请求标识，以便超时后精确定位。
type HistoryMessage struct {
	Seq, At, StartedAt, EndedAt     int64
	Turn                            *int64
	PromptRPCID, Role, Text, Reason string
	Interrupted                     bool
}

func (b *Bridge) scope(key, id string) SessionScope {
	w := b.work
	bot := b.Config.BotID
	generation, conv, inc := w.GenerationFor(bot), w.ConversationGenerationFor(bot, key), w.IncarnationFor(bot)
	return SessionScope{BotID: bot, Key: key, SessionID: id, Workspace: w.ConversationWorkspaceFor(bot, key), Current: func() bool {
		return b.ctx.Err() == nil && generation == w.GenerationFor(bot) && conv == w.ConversationGenerationFor(bot, key) && inc == w.IncarnationFor(bot)
	}}
}

func staleSession() error {
	return &CodedError{Code: "workspace-session-stale", Message: "工作区已变更。"}
}

func missingSession(err error) bool {
	code := extractErrorCode(err)
	return code == "session-not-found" || code == "session/not-found"
}

func cleanText(s string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if (unicode.IsControl(r) && r != '\n' && r != '\t') || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s))
}

func display(s string) string { return strings.Join(strings.Fields(cleanText(s)), " ") }

func sessionTitle(s string) string {
	// 原渠道的标题预算按 UTF-8 字节计算，省略号也占用预算。
	s = display(s)
	if len(s) <= 60 {
		return s
	}
	n := 60 - len("…")
	for !utf8.RuneStart(s[n]) {
		n--
	}
	return strings.TrimSpace(s[:n]) + "…"
}

func conversationDay(t time.Time) string {
	// 每日换新以本机凌晨四点为界，按日历退一天以兼容夏令时。
	t = t.Local()
	if t.Hour() < 4 {
		t = t.AddDate(0, 0, -1)
	}
	return t.Format("2006-01-02")
}

func (b *Bridge) bind(s SessionScope, id string) error {
	if !validSessionID(id) {
		return errors.New("会话 ID 无效")
	}
	if !s.Current() || b.State.SessionFor(s.Key) != s.SessionID {
		return staleSession()
	}
	if err := b.State.SetSession(s.Key, id); err != nil {
		// 状态存储先更新内存再写盘，写入失败时恢复前一绑定。
		if s.SessionID == "" {
			_ = b.State.ClearSession(s.Key)
		} else {
			_ = b.State.SetSession(s.Key, s.SessionID)
		}
		return err
	}
	return nil
}

func (b *Bridge) recordSession(key, id, title string, userTitle bool, replace int) {
	var n int
	if replace != 0 {
		e, err := b.State.ReplaceSessionRing(key, replace, id, 0)
		if err != nil || e == nil {
			b.Logger.Warn("无法替换微信会话编号")
			return
		}
		n = e.N
		title = e.Title
	} else {
		result, err := b.State.EnsureSessionRing(key, id, EnsureRingOptions{Title: title})
		if err != nil || result == nil {
			b.Logger.Warn("无法登记微信会话编号")
			return
		}
		n = result.Entry.N
		if _, err = b.State.AppendRing(key, n); err != nil {
			b.Logger.Warn("无法更新微信会话访问记录")
		}
	}
	if title != "" && b.host.Rename != nil {
		if err := b.host.Rename(b.ctx, b.scope(key, id), title); err != nil {
			b.Logger.Warn("无法更新微信会话标题")
			return
		}
		if userTitle {
			_, _ = b.State.MarkSessionRingUserTitled(key, n)
		}
	}
}

func (b *Bridge) create(s SessionScope, title string, explicit bool, replace int) (string, error) {
	id, err := b.host.Create(b.ctx, s, b.work.ModelFor(s.BotID), b.work.AgentPresetFor(s.BotID))
	if err != nil {
		return "", err
	}
	if err = b.bind(s, id); err != nil {
		return "", err
	}
	if !explicit {
		if pending, _ := b.State.TakePendingTitle(s.Key); pending != "" {
			title = pending
		}
	}
	b.recordSession(s.Key, id, sessionTitle(title), explicit && title != "", replace)
	return id, nil
}

func (b *Bridge) resolve(m *inbound, unreadable string) (SessionScope, bool, error) {
	// 绑定和命令改绑互斥，等待模型回复时必须释放锁，让 /stop 和交互回复可并行。
	b.binding.Lock()
	defer b.binding.Unlock()
	key := m.key
	id := b.State.SessionFor(key)
	s := b.scope(key, id)
	replacing := id != "" && id == unreadable
	var info SessionInfo
	if id != "" && !replacing {
		var err error
		info, err = b.host.Lookup(b.ctx, s)
		if err != nil && !missingSession(err) {
			return s, false, err
		}
		if info.ID != "" && (info.ID != id || info.Workspace != "" && !strings.EqualFold(filepath.Clean(info.Workspace), filepath.Clean(s.Workspace))) {
			return s, false, &CodedError{Code: "session-binding-changed", Message: "会话不属于当前工作区。"}
		}
	}
	daily := b.Config.DailyNewSessionEnabled()
	last := b.State.LastActiveFor(key)
	now := time.Now()
	rotate := daily && last != nil && last.SessionID == id && info.ID != "" && !info.Running && conversationDay(time.UnixMilli(last.At)) < conversationDay(now)
	if info.ID == "" || info.Archived || rotate {
		title := m.title
		if title == "" {
			title = m.text
		}
		if title == "" && len(m.files) > 0 {
			title = m.files[0].Name
		}
		if title == "" && len(m.images) > 0 {
			title = "[图片]"
		}
		if rotate {
			_, _ = b.State.EnsureSessionRing(key, id, EnsureRingOptions{})
			title = conversationDay(now)[5:] + " " + title
		} else if !m.enhancement.Enabled && m.title == "" {
			title = ""
		}
		var err error
		id, err = b.create(s, title, false, 0)
		if err != nil {
			return s, false, err
		}
	}
	if !s.Current() || b.State.SessionFor(key) != id {
		return s, false, staleSession()
	}
	s.SessionID = id
	if daily {
		if err := b.State.TouchLastActive(key, id, now.UnixMilli()); err != nil {
			return s, false, err
		}
	}
	return s, replacing, nil
}

func (b *Bridge) ask(m *inbound, p Prompt) (Answer, error) {
	unreadable := ""
	for b.ctx.Err() == nil {
		s, replaced, err := b.resolve(m, unreadable)
		if err != nil {
			if extractErrorCode(err) == "workspace-session-stale" {
				continue
			}
			if unreadable == "" && s.SessionID != "" && extractErrorCode(err) == "session-unreadable" {
				unreadable = s.SessionID
				continue
			}
			return Answer{}, err
		}
		if replaced {
			if err = b.send(m.destination, "绑定会话的日志已损坏，已切换到新会话并继续处理本条消息。原会话记录已保留，历史上下文不会自动带入。", false); err != nil {
				return Answer{}, err
			}
		}
		p.OnUpdate = func() { b.resumeTyping(m) }
		p.OnInteraction = func(i Interaction) error { return b.present(m, s.SessionID, i) }
		p.OnResolved = func(id, outcome string) { b.resolved(m.key, id, outcome); b.resumeTyping(m) }
		generationCurrent := s.Current
		s.Current = func() bool { return generationCurrent() && b.State.SessionFor(m.key) == s.SessionID }
		if !s.Current() {
			continue
		}
		answer, err := b.submit(s, p)
		if err == nil {
			return answer, nil
		}
		switch extractErrorCode(err) {
		case "workspace-session-stale":
			if answer.NotSubmitted {
				continue
			}
		case "session-unreadable":
			if unreadable == "" && answer.NotSubmitted {
				unreadable = s.SessionID
				continue
			}
		case "harness-reply-timeout":
			if !answer.NotSubmitted && b.ctx.Err() == nil {
				b.trackDeferred(m, s, answer)
			}
		}
		return Answer{}, err
	}
	return Answer{}, b.ctx.Err()
}

// readHistory 每页复查绑定，避免把其他工作区或切换前的历史回传给当前聊天。
func (b *Bridge) readHistory(ctx context.Context, s SessionScope, size, pages int, stop func([]HistoryMessage) bool) ([]HistoryMessage, bool, error) {
	if b.host.History == nil {
		return nil, false, &CodedError{Code: "harness-api-not-found", Message: "宿主不支持会话历史。"}
	}
	bound := b.State.SessionFor(s.Key)
	var before *int64
	var rows []HistoryMessage
	seen := make(map[int64]HistoryMessage)
	more := false
	for range pages {
		page, err := b.host.History(ctx, s, HistoryQuery{BeforeSeq: before, Limit: size})
		if err != nil {
			return nil, false, err
		}
		if !s.Current() || bound != b.State.SessionFor(s.Key) {
			return nil, false, staleSession()
		}
		start := len(rows)
		for _, row := range page.Messages {
			if old, ok := seen[row.Seq]; ok {
				sameTurn := old.Turn == row.Turn || old.Turn != nil && row.Turn != nil && *old.Turn == *row.Turn
				old.Turn = row.Turn
				if !sameTurn || old != row {
					return nil, false, errors.New("会话历史序号冲突")
				}
				continue
			}
			if row.Seq < 0 || before != nil && row.Seq >= *before {
				return nil, false, errors.New("会话历史游标无效")
			}
			seen[row.Seq] = row
			rows = append(rows, row)
		}
		slices.SortFunc(rows, func(a, c HistoryMessage) int { return cmp.Compare(a.Seq, c.Seq) })
		more = page.HasMore
		if more && len(rows) == start {
			return nil, false, errors.New("会话历史游标未推进")
		}
		if !more || stop(rows) {
			break
		}
		seq := rows[0].Seq
		before = &seq
	}
	return rows, more, nil
}

func (b *Bridge) recoverQuote(ctx context.Context, to string, d api.ReplyReferenceDetails) (*api.LoadedReplyContent, error) {
	q := OutboundTextQuery{ToUserID: to, MessageID: d.MessageID, CreateTimeMs: d.CreateTimeMs, UpdateTimeMs: d.UpdateTimeMs}
	if text := b.State.RecentOutboundTextFor(q); text != "" {
		return &api.LoadedReplyContent{Content: text}, nil
	}
	at, ok := api.WeixinMessageTimestampMs(d.MessageID, 0)
	if !ok {
		at, ok = d.CreateTimeMs.Int64()
	}
	if !ok {
		at, ok = d.UpdateTimeMs.Int64()
	}
	key := "p2p:" + to
	id := b.State.SessionFor(key)
	if !ok || id == "" {
		return nil, nil
	}
	// iLink 与宿主时钟允许相差 15 秒。最多三页，每页一百条，只接受唯一匹配。
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	passed := func(rows []HistoryMessage) bool { return len(rows) > 0 && rows[0].At > 0 && rows[0].At <= at-15000 }
	rows, more, err := b.readHistory(ctx, b.scope(key, id), 100, 3, passed)
	if err != nil || more && !passed(rows) || b.State.SessionFor(key) != id {
		return nil, err
	}
	text := ""
	for _, row := range rows {
		if row.Role != "assistant" || row.Reason != "completed" || strings.TrimSpace(row.Text) == "" {
			continue
		}
		if (row.At >= at-15000 && row.At <= at+15000) || (row.StartedAt > 0 && row.StartedAt <= at+15000 && row.EndedAt >= at-15000) {
			if text != "" {
				return nil, nil
			}
			text = row.Text
		}
	}
	if text == "" {
		return nil, nil
	}
	_ = b.State.RememberOutboundMessage(OutboundMessageInput{ToUserID: to, Text: text, SentAt: at, CompletedAt: at, ProviderMessageIDs: []string{d.MessageID}})
	return &api.LoadedReplyContent{Content: text}, nil
}

// deferredQueue 对同一会话的查询、投递和停止串行化，避免轮询与结束通知同时回传。
type deferredQueue struct {
	mu     sync.Mutex
	timers map[string]*time.Timer
}

func (b *Bridge) trackDeferred(m *inbound, s SessionScope, a Answer) {
	if b.State.SessionFor(m.key) != s.SessionID {
		return
	}
	suffix := "any"
	if a.Turn != nil {
		suffix = fmt.Sprint(*a.Turn)
	}
	e := DeferredEntry{Key: m.key, SessionID: s.SessionID, Target: map[string]any{"toUserId": m.to}, Turn: a.Turn, AfterSeq: -1, LastSeenEndSeq: -1, Status: "pending", CreatedAt: time.Now().UnixMilli()}
	if a.PromptRPCID != "" {
		suffix = a.PromptRPCID
		e.PromptRPCID = &a.PromptRPCID
	}
	if a.BaselineSeq != nil {
		e.AfterSeq = *a.BaselineSeq
	}
	e.ID = m.key + " " + s.SessionID + " " + suffix
	var pending []string
	for _, row := range b.State.DeferredEntries() {
		if row.Key == m.key && row.Status == "pending" {
			if row.ID == e.ID {
				return
			}
			pending = append(pending, row.ID)
		}
	}
	// 原渠道每个聊天最多保留四个待投递任务，优先淘汰最早的。
	if len(pending) >= 4 {
		_ = b.State.RemoveDeferred(pending[0])
	}
	if err := b.State.PutDeferred(e); err != nil {
		b.Logger.Warn("无法保存微信延迟回复")
		return
	}
	b.launch(func() { b.processDeferred(e, false, false) })
}

// ResumeDeferred 在重连后重新查询全部未完成任务，收到轮次结束通知时可传入对应会话 ID 加速投递。
func (b *Bridge) ResumeDeferred(sessionID string) {
	for _, e := range b.State.DeferredEntries() {
		if e.Status == "pending" && (sessionID == "" || e.SessionID == sessionID) {
			b.launch(func() { b.processDeferred(e, false, sessionID != "") })
		}
	}
}

func deferredOutcome(rows []HistoryMessage, e DeferredEntry, more bool) (*int64, string) {
	turn := e.Turn
	if turn == nil && e.PromptRPCID != nil {
		for _, row := range rows {
			if row.PromptRPCID == *e.PromptRPCID && row.Turn != nil {
				turn = row.Turn
				break
			}
		}
	}
	// 旧记录没有提示标识时，只有读到基线后才可选择其后的首个终态。
	if turn == nil && e.PromptRPCID == nil && (!more || len(rows) > 0 && rows[0].Seq <= e.AfterSeq) {
		for _, row := range rows {
			if row.Seq > e.AfterSeq && row.Reason != "" {
				turn = row.Turn
				break
			}
		}
	}
	if turn != nil {
		for _, row := range rows {
			if row.Turn == nil || *row.Turn != *turn || row.Reason == "" {
				continue
			}
			label := "已结束"
			switch row.Reason {
			case "completed":
				if !row.Interrupted && strings.TrimSpace(row.Text) != "" {
					return turn, row.Text
				}
			case "failed", "error":
				label = "任务失败"
			case "stopped":
				label = "已停止"
			case "aborted", "cancelled":
				label = "已中止"
			}
			return turn, "后台任务已结束（" + label + "），没有可推送的最终结果。"
		}
	}
	return turn, ""
}

func (b *Bridge) processDeferred(e DeferredEntry, stop, urgent bool) string {
	value, _ := b.deferred.LoadOrStore(e.SessionID, &deferredQueue{timers: make(map[string]*time.Timer)})
	q := value.(*deferredQueue)
	q.mu.Lock()
	defer q.mu.Unlock()
	if t := q.timers[e.ID]; t != nil {
		t.Stop()
		delete(q.timers, e.ID)
	}
	current := func() bool {
		if b.ctx.Err() != nil {
			return false
		}
		for _, v := range b.State.DeferredEntries() {
			if v.ID == e.ID && v.Status == "pending" {
				e = v
				if b.State.SessionFor(e.Key) == e.SessionID {
					return true
				}
				_ = b.State.RemoveDeferred(e.ID)
				break
			}
		}
		return false
	}
	if !current() {
		return ""
	}
	to, _ := e.Target["toUserId"].(string)
	if allowed, _ := b.policy(to); !allowed || to == "" || e.Key != "p2p:"+to {
		return "unavailable"
	}
	schedule := func(delay time.Duration) {
		if b.ctx.Err() == nil {
			snapshot := e
			q.timers[e.ID] = time.AfterFunc(delay, func() { b.launch(func() { b.processDeferred(snapshot, false, false) }) })
		}
	}
	// 历史回溯限制为 30 秒、20 页，每页 100 条，避免重连后扫描失控。
	ctx, cancel := context.WithTimeout(b.ctx, 30*time.Second)
	defer cancel()
	s := b.scope(e.Key, e.SessionID)
	rows, more, err := b.readHistory(ctx, s, 100, 20, func(rows []HistoryMessage) bool { _, text := deferredOutcome(rows, e, true); return text != "" })
	if !current() {
		return ""
	}
	if missingSession(err) {
		_ = b.State.RemoveDeferred(e.ID)
		return ""
	}
	if err != nil {
		schedule(30 * time.Second)
		return "unavailable"
	}
	turn, text := deferredOutcome(rows, e, more)
	if text == "" {
		if turn != nil && e.Turn == nil {
			e.Turn = turn
			_, _ = b.State.PatchDeferred(e.ID, DeferredPatch{Turn: turn})
		}
		if stop || urgent {
			schedule(time.Second)
		} else {
			schedule(30 * time.Second)
		}
		if stop {
			if b.host.Stop != nil && (e.Turn != nil || e.PromptRPCID != nil) {
				if ok, err := b.host.Stop(b.ctx, s, &e); err == nil && ok {
					return "stopped"
				}
			}
			return "unavailable"
		}
		return ""
	}
	if err = b.send(destination{to: to}, text, false); err == nil {
		_ = b.State.RemoveDeferred(e.ID)
		return ""
	}
	if b.ctx.Err() != nil {
		return ""
	}
	// 可能已送达时不可重发。明确失败最多尝试三次，间隔一秒、两秒。
	attempts := e.Attempts + 1
	status := "pending"
	patch := DeferredPatch{Attempts: &attempts, Status: &status}
	if extractErrorCode(err) == "channel-delivery-uncertain" {
		unknown := "unknown"
		status = "failed"
		patch.DeliveryOutcome = &unknown
	} else if attempts >= 3 {
		status = "failed"
	}
	if _, err := b.State.PatchDeferred(e.ID, patch); err == nil && status == "pending" {
		schedule(time.Second << (attempts - 1))
	}
	return "unavailable"
}
