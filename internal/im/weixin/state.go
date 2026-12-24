// 微信单账号状态持久化（state.json）：覆盖会话绑定、会话导航环、上下文令牌、
// 长轮询进度游标、已读去重、近期出站消息引用索引、延迟投递队列与连接测试目标记忆。
//
// 翻译自 @xmanrui/dsh-im（MIT License, Copyright (c) 2026 xmanrui）的
// src/channels/weixin/state-store.mjs、src/channels/shared/deferred-state.mjs、
// src/channels/shared/session-ring-support.mjs、src/channels/shared/session-ring.mjs 与
// src/channels/shared/connection-test.mjs。
package weixin

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/big"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/im/weixin/api"
)

const (
	WeixinRecentOutboundLimit            = 200
	WeixinRecentOutboundTTLMs            = 30 * 24 * 60 * 60 * 1000
	WeixinRecentOutboundTextLimit        = 8000
	WeixinRecentOutboundMatchToleranceMs = 15000

	weixinContextTokenLimit  = 1000
	weixinSeenMessageIDLimit = 1000
)

var (
	sha256HexPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)
	digitsSeqPattern = regexp.MustCompile(`^\d+$`)
)

// ContextTokenEntry 记录某个私聊用户最近一次下发的 iLink context_token 及其时序水位。
type ContextTokenEntry struct {
	Token         string  `json:"token"`
	Seq           *string `json:"seq"`
	MessageTimeMs *int64  `json:"messageTimeMs"`
	ReceivedAt    *int64  `json:"receivedAt"`
}

type orderedContextTokens struct {
	CredentialHash string
	Order          []string
	Users          map[string]ContextTokenEntry
}

func (c *orderedContextTokens) clone() *orderedContextTokens {
	if c == nil {
		return nil
	}
	users := make(map[string]ContextTokenEntry, len(c.Users))
	for k, v := range c.Users {
		cp := v
		if v.Seq != nil {
			s := *v.Seq
			cp.Seq = &s
		}
		if v.MessageTimeMs != nil {
			t := *v.MessageTimeMs
			cp.MessageTimeMs = &t
		}
		if v.ReceivedAt != nil {
			r := *v.ReceivedAt
			cp.ReceivedAt = &r
		}
		users[k] = cp
	}
	return &orderedContextTokens{
		CredentialHash: c.CredentialHash,
		Order:          append([]string(nil), c.Order...),
		Users:          users,
	}
}

func (c orderedContextTokens) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteString(`{"credentialHash":`)
	hashBytes, err := json.Marshal(c.CredentialHash)
	if err != nil {
		return nil, err
	}
	buf.Write(hashBytes)
	buf.WriteString(`,"users":{`)
	written := 0
	for _, userID := range c.Order {
		entry, ok := c.Users[userID]
		if !ok {
			continue
		}
		if written > 0 {
			buf.WriteByte(',')
		}
		keyBytes, err := json.Marshal(userID)
		if err != nil {
			return nil, err
		}
		valBytes, err := json.Marshal(entry)
		if err != nil {
			return nil, err
		}
		buf.Write(keyBytes)
		buf.WriteByte(':')
		buf.Write(valBytes)
		written++
	}
	buf.WriteString(`}}`)
	return buf.Bytes(), nil
}

func parseOrderedContextTokens(raw json.RawMessage) *orderedContextTokens {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil
	}
	var outer struct {
		CredentialHash string          `json:"credentialHash"`
		Users          json.RawMessage `json:"users"`
	}
	if err := json.Unmarshal(trimmed, &outer); err != nil {
		return nil
	}
	if !sha256HexPattern.MatchString(outer.CredentialHash) {
		return nil
	}

	out := &orderedContextTokens{
		CredentialHash: outer.CredentialHash,
		Users:          make(map[string]ContextTokenEntry),
	}
	usersTrimmed := bytes.TrimSpace(outer.Users)
	if len(usersTrimmed) == 0 || usersTrimmed[0] != '{' {
		return out
	}

	dec := json.NewDecoder(bytes.NewReader(usersTrimmed))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return out
	}

	type kv struct {
		key   string
		entry ContextTokenEntry
	}
	var pairs []kv
	for dec.More() {
		kTok, err := dec.Token()
		if err != nil {
			break
		}
		userID, ok := kTok.(string)
		if !ok {
			break
		}
		var rawEntry struct {
			Token         string     `json:"token"`
			Seq           api.Scalar `json:"seq"`
			MessageTimeMs api.Scalar `json:"messageTimeMs"`
			ReceivedAt    api.Scalar `json:"receivedAt"`
		}
		if err := dec.Decode(&rawEntry); err != nil {
			// 单个用户的旧格式记录不影响后续用户恢复。
			var mismatch *json.UnmarshalTypeError
			if errors.As(err, &mismatch) {
				continue
			}
			break
		}
		if strings.TrimSpace(userID) == "" || strings.TrimSpace(rawEntry.Token) == "" {
			continue
		}
		pairs = append(pairs, kv{
			key: userID,
			entry: ContextTokenEntry{
				Token:         rawEntry.Token,
				Seq:           normalizeSequenceScalar(rawEntry.Seq),
				MessageTimeMs: normalizeTimestampScalar(rawEntry.MessageTimeMs),
				ReceivedAt:    normalizeTimestampScalar(rawEntry.ReceivedAt),
			},
		})
	}
	if len(pairs) > weixinContextTokenLimit {
		pairs = pairs[len(pairs)-weixinContextTokenLimit:]
	}
	for _, p := range pairs {
		if _, exists := out.Users[p.key]; !exists {
			out.Order = append(out.Order, p.key)
		}
		out.Users[p.key] = p.entry
	}
	return out
}

func normalizeSequenceScalar(s api.Scalar) *string {
	if !s.Set || s.IsNull {
		return nil
	}
	raw := strings.TrimSpace(s.String())
	if !digitsSeqPattern.MatchString(raw) {
		return nil
	}
	n, ok := new(big.Int).SetString(raw, 10)
	if !ok {
		return nil
	}
	canonical := n.String()
	return &canonical
}

func normalizeSequenceString(raw string) *string {
	text := strings.TrimSpace(raw)
	if !digitsSeqPattern.MatchString(text) {
		return nil
	}
	n, ok := new(big.Int).SetString(text, 10)
	if !ok {
		return nil
	}
	canonical := n.String()
	return &canonical
}

func normalizeTimestampScalar(s api.Scalar) *int64 {
	f, ok := s.Float64()
	if !ok || f < 0 {
		return nil
	}
	ts := int64(f)
	return &ts
}

// RecentOutboundMessage 记录最近发送成功的出站文本消息，用于微信一级引用回查。
type RecentOutboundMessage struct {
	ToUserID           string   `json:"toUserId"`
	Text               string   `json:"text"`
	SentAt             int64    `json:"sentAt"`
	CompletedAt        int64    `json:"completedAt"`
	ProviderMessageIDs []string `json:"providerMessageIds"`
}

func (m RecentOutboundMessage) clone() RecentOutboundMessage {
	ids := make([]string, len(m.ProviderMessageIDs))
	copy(ids, m.ProviderMessageIDs)
	return RecentOutboundMessage{
		ToUserID:           m.ToUserID,
		Text:               m.Text,
		SentAt:             m.SentAt,
		CompletedAt:        m.CompletedAt,
		ProviderMessageIDs: ids,
	}
}

// OutboundMessageInput 是记录出站文本消息时的输入参数。
type OutboundMessageInput struct {
	ToUserID           string
	Text               string
	SentAt             int64
	CompletedAt        int64
	ProviderMessageIDs []string
}

// OutboundTextQuery 是按引用消息 ID 或时间戳匹配近期出站文本的查询参数。
type OutboundTextQuery struct {
	ToUserID     string
	MessageID    string
	CreateTimeMs api.Scalar
	UpdateTimeMs api.Scalar
	NowMs        int64
}

func normalizeProviderMessageIDs(ids []string) []string {
	if len(ids) == 0 {
		return []string{}
	}
	seen := make(map[string]struct{}, len(ids))
	out := make([]string, 0, len(ids))
	for _, raw := range ids {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		if _, dup := seen[s]; dup {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}

func normalizeOutboundEntry(in OutboundMessageInput) (*RecentOutboundMessage, bool) {
	toUserID := strings.TrimSpace(in.ToUserID)
	trimmedText := strings.TrimSpace(in.Text)
	if toUserID == "" || trimmedText == "" || in.SentAt < 0 {
		return nil, false
	}
	completedAt := in.CompletedAt
	if completedAt < in.SentAt {
		completedAt = in.SentAt
	}
	return &RecentOutboundMessage{
		ToUserID:           toUserID,
		Text:               truncateRunes(trimmedText, WeixinRecentOutboundTextLimit),
		SentAt:             in.SentAt,
		CompletedAt:        completedAt,
		ProviderMessageIDs: normalizeProviderMessageIDs(in.ProviderMessageIDs),
	}, true
}

func filterRecentOutboundMessages(entries []RecentOutboundMessage, nowMs int64) []RecentOutboundMessage {
	if nowMs <= 0 {
		nowMs = time.Now().UnixMilli()
	}
	cutoff := nowMs - WeixinRecentOutboundTTLMs
	out := make([]RecentOutboundMessage, 0, len(entries))
	for _, e := range entries {
		norm, ok := normalizeOutboundEntry(OutboundMessageInput{
			ToUserID:           e.ToUserID,
			Text:               e.Text,
			SentAt:             e.SentAt,
			CompletedAt:        e.CompletedAt,
			ProviderMessageIDs: e.ProviderMessageIDs,
		})
		if !ok || norm.CompletedAt < cutoff {
			continue
		}
		out = append(out, *norm)
	}
	if len(out) > WeixinRecentOutboundLimit {
		out = out[len(out)-WeixinRecentOutboundLimit:]
	}
	return out
}

// LastActiveEntry 记录会话最近一次活跃的时间戳与绑定的 Session ID（供每日新建对话判断）。
type LastActiveEntry struct {
	SessionID string `json:"sessionId"`
	At        int64  `json:"at"`
}

// DeferredEntry 表示持久化的延迟回复投递条目（对齐 deferred-state.mjs / deferred-delivery.mjs）。
type DeferredEntry struct {
	ID               string         `json:"id"`
	Key              string         `json:"key"`
	ChatID           *string        `json:"chatId"`
	Target           map[string]any `json:"target,omitempty"`
	ReplyToMessageID *string        `json:"replyToMessageId"`
	SessionID        string         `json:"sessionId"`
	PromptRPCID      *string        `json:"promptRpcId"`
	Turn             *int64         `json:"turn"`
	AfterSeq         int64          `json:"afterSeq"`
	LastSeenEndSeq   int64          `json:"lastSeenEndSeq"`
	Attempts         int            `json:"attempts"`
	Status           string         `json:"status"`
	DeliveryOutcome  string         `json:"deliveryOutcome,omitempty"`
	CreatedAt        int64          `json:"createdAt"`
}

func (e DeferredEntry) valid() bool {
	return e.ID != "" && e.Key != "" && e.SessionID != "" && (e.Status == "pending" || e.Status == "failed")
}

func (e DeferredEntry) clone() DeferredEntry {
	cp := e
	if e.ChatID != nil {
		v := *e.ChatID
		cp.ChatID = &v
	}
	if e.Target != nil {
		cp.Target = cloneMapAny(e.Target)
	}
	if e.ReplyToMessageID != nil {
		v := *e.ReplyToMessageID
		cp.ReplyToMessageID = &v
	}
	if e.PromptRPCID != nil {
		v := *e.PromptRPCID
		cp.PromptRPCID = &v
	}
	if e.Turn != nil {
		v := *e.Turn
		cp.Turn = &v
	}
	return cp
}

// DeferredPatch 描述对单条延迟投递记录的部分字段更新。
type DeferredPatch struct {
	Turn            *int64
	LastSeenEndSeq  *int64
	Attempts        *int
	Status          *string
	DeliveryOutcome *string
}

// SessionRingEntry 表示会话导航环中的单个槽位。
type SessionRingEntry struct {
	N          int    `json:"n"`
	SessionID  string `json:"sessionId"`
	Title      string `json:"title,omitempty"`
	UserTitled bool   `json:"userTitled,omitempty"`
	LastSeenAt *int64 `json:"lastSeenAt,omitempty"`
}

func (e SessionRingEntry) clone() SessionRingEntry {
	cp := e
	if e.LastSeenAt != nil {
		v := *e.LastSeenAt
		cp.LastSeenAt = &v
	}
	return cp
}

// SessionRing 表示单个聊天（conversationKey）的会话导航环（/ls、/go、/prev、/next、/drop、/title）。
type SessionRing struct {
	Next       int                `json:"next"`
	Entries    []SessionRingEntry `json:"entries"`
	Visits     []int              `json:"visits"`
	VisitIndex int                `json:"visitIndex"`
}

// NewEmptySessionRing 创建初始空导航环。
func NewEmptySessionRing() SessionRing {
	return SessionRing{
		Next:       1,
		Entries:    []SessionRingEntry{},
		Visits:     []int{},
		VisitIndex: -1,
	}
}

func (r SessionRing) clone() SessionRing {
	entries := make([]SessionRingEntry, len(r.Entries))
	for i, e := range r.Entries {
		entries[i] = e.clone()
	}
	visits := make([]int, len(r.Visits))
	copy(visits, r.Visits)
	return SessionRing{
		Next:       r.Next,
		Entries:    entries,
		Visits:     visits,
		VisitIndex: r.VisitIndex,
	}
}

func normalizeSessionRing(raw SessionRing) SessionRing {
	ring := NewEmptySessionRing()
	if raw.Next >= 1 {
		ring.Next = raw.Next
	}
	for _, item := range raw.Entries {
		if item.N < 1 || item.SessionID == "" {
			continue
		}
		entry := SessionRingEntry{
			N:          item.N,
			SessionID:  item.SessionID,
			Title:      item.Title,
			UserTitled: item.UserTitled,
		}
		if item.LastSeenAt != nil {
			v := *item.LastSeenAt
			entry.LastSeenAt = &v
		}
		ring.Entries = append(ring.Entries, entry)
	}
	sort.Slice(ring.Entries, func(i, j int) bool {
		return ring.Entries[i].N < ring.Entries[j].N
	})
	for _, v := range raw.Visits {
		if v >= 1 {
			ring.Visits = append(ring.Visits, v)
		}
	}
	ring.VisitIndex = raw.VisitIndex
	if ring.VisitIndex < -1 || ring.VisitIndex >= len(ring.Visits) {
		ring.VisitIndex = -1
	}
	return ring
}

// SessionRingBackTarget 返回 /prev 将跳转到的序号（位于起点时返回 nil）。
func SessionRingBackTarget(ring *SessionRing) *int {
	if ring == nil || ring.VisitIndex <= 0 || ring.VisitIndex-1 >= len(ring.Visits) {
		return nil
	}
	v := ring.Visits[ring.VisitIndex-1]
	return &v
}

// SessionRingForwardTarget 返回 /next 将跳转到的序号（位于末尾时返回 nil）。
func SessionRingForwardTarget(ring *SessionRing) *int {
	if ring == nil || ring.VisitIndex < 0 || ring.VisitIndex >= len(ring.Visits)-1 {
		return nil
	}
	v := ring.Visits[ring.VisitIndex+1]
	return &v
}

// EnsureRingOptions 配置绑定会话写入导航环时的可选标题与活跃时间。
type EnsureRingOptions struct {
	Title      string
	LastSeenAt int64
}

// EnsureRingResult 返回导航环登记结果及是否为首次分配序号。
type EnsureRingResult struct {
	Entry   SessionRingEntry
	Created bool
}

// RememberContextTokenParams 是写入单用户上下文令牌的参数。
type RememberContextTokenParams struct {
	UserID        string
	ContextToken  string
	Seq           api.Scalar
	MessageTimeMs *int64
}

// ConnectionTestTarget 表示内存中记住的最近一次连接测试私聊目标。
type ConnectionTestTarget struct {
	ToUserID string `json:"toUserId"`
}

// StateSnapshot 表示剥离敏感 contextTokens 后的状态快照。
type StateSnapshot struct {
	Version                int                        `json:"version"`
	Sessions               map[string]string          `json:"sessions"`
	Deferred               map[string][]DeferredEntry `json:"deferred,omitempty"`
	SeenMessageIDs         []string                   `json:"seenMessageIds"`
	GetUpdatesBuf          string                     `json:"getUpdatesBuf"`
	RecentOutboundMessages []RecentOutboundMessage    `json:"recentOutboundMessages"`
	LastActive             map[string]LastActiveEntry `json:"lastActive,omitempty"`
	Rings                  map[string]SessionRing     `json:"rings,omitempty"`
	PendingTitles          map[string]string          `json:"pendingTitles,omitempty"`
}

type persistedState struct {
	Version                int                        `json:"version"`
	Sessions               map[string]string          `json:"sessions"`
	Deferred               map[string][]DeferredEntry `json:"deferred,omitempty"`
	SeenMessageIDs         []string                   `json:"seenMessageIds"`
	GetUpdatesBuf          string                     `json:"getUpdatesBuf"`
	RecentOutboundMessages []RecentOutboundMessage    `json:"recentOutboundMessages"`
	ContextTokens          *orderedContextTokens      `json:"contextTokens,omitempty"`
	LastActive             map[string]LastActiveEntry `json:"lastActive,omitempty"`
	Rings                  map[string]SessionRing     `json:"rings,omitempty"`
	PendingTitles          map[string]string          `json:"pendingTitles,omitempty"`
}

func newEmptyPersistedState() persistedState {
	return persistedState{
		Version:                1,
		Sessions:               make(map[string]string),
		SeenMessageIDs:         []string{},
		GetUpdatesBuf:          "",
		RecentOutboundMessages: []RecentOutboundMessage{},
	}
}

// StateStore 管理单个微信账号（accounts/<botId>/state.json）的运行期与持久化状态。
type StateStore struct {
	path string

	mu         sync.Mutex
	state      persistedState
	testTarget *ConnectionTestTarget
}

// NewStateStore 创建指定状态文件路径的微信账号状态存储。
func NewStateStore(path string) *StateStore {
	return &StateStore{
		path:  path,
		state: newEmptyPersistedState(),
	}
}

// Load 加载并清洗账号状态文件；若文件尚不存在，按原版行为初始化空状态并立即落盘。
func (s *StateStore) Load() (*StateStore, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	data, err := os.ReadFile(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			s.state = newEmptyPersistedState()
			if pErr := s.persistLocked(); pErr != nil {
				return nil, pErr
			}
			return s, nil
		}
		return nil, WeixinStageError("account-state-read-failed", err, "")
	}
	norm, err := parseAndNormalizeState(data)
	if err != nil {
		return nil, WeixinStageError("account-state-read-failed", err, "")
	}
	s.state = norm
	return s, nil
}

func parseAndNormalizeState(data []byte) (persistedState, error) {
	var probe any
	if err := json.Unmarshal(data, &probe); err != nil {
		return persistedState{}, err
	}
	out := newEmptyPersistedState()
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return out, nil
	}
	var raw struct {
		Sessions               map[string]any             `json:"sessions"`
		Deferred               map[string][]DeferredEntry `json:"deferred"`
		SeenMessageIDs         []any                      `json:"seenMessageIds"`
		GetUpdatesBuf          any                        `json:"getUpdatesBuf"`
		RecentOutboundMessages []RecentOutboundMessage    `json:"recentOutboundMessages"`
		ContextTokens          json.RawMessage            `json:"contextTokens"`
		LastActive             map[string]struct {
			SessionID string     `json:"sessionId"`
			At        api.Scalar `json:"at"`
		} `json:"lastActive"`
		Rings         map[string]SessionRing `json:"rings"`
		PendingTitles map[string]any         `json:"pendingTitles"`
	}
	if err := json.Unmarshal(trimmed, &raw); err != nil {
		// 类型不符时解码器仍会保留其余有效字段，不能连带丢弃游标和会话绑定。
		var mismatch *json.UnmarshalTypeError
		if !errors.As(err, &mismatch) {
			return out, err
		}
	}

	for k, v := range raw.Sessions {
		if sid, ok := v.(string); ok && sid != "" {
			out.Sessions[k] = sid
		}
	}
	if len(raw.Deferred) > 0 {
		def := make(map[string][]DeferredEntry)
		for k, rows := range raw.Deferred {
			var validRows []DeferredEntry
			for _, row := range rows {
				if row.valid() && row.Key == k {
					validRows = append(validRows, row.clone())
				}
			}
			if len(validRows) > 0 {
				def[k] = validRows
			}
		}
		if len(def) > 0 {
			out.Deferred = def
		}
	}
	for _, item := range raw.SeenMessageIDs {
		if id, ok := item.(string); ok {
			out.SeenMessageIDs = append(out.SeenMessageIDs, id)
		}
	}
	if len(out.SeenMessageIDs) > weixinSeenMessageIDLimit {
		out.SeenMessageIDs = out.SeenMessageIDs[len(out.SeenMessageIDs)-weixinSeenMessageIDLimit:]
	}
	if bufStr, ok := raw.GetUpdatesBuf.(string); ok {
		out.GetUpdatesBuf = bufStr
	}
	out.RecentOutboundMessages = filterRecentOutboundMessages(raw.RecentOutboundMessages, time.Now().UnixMilli())
	if len(raw.ContextTokens) > 0 {
		out.ContextTokens = parseOrderedContextTokens(raw.ContextTokens)
	}
	if len(raw.LastActive) > 0 {
		la := make(map[string]LastActiveEntry)
		for k, entry := range raw.LastActive {
			sid := strings.TrimSpace(entry.SessionID)
			ts := normalizeTimestampScalar(entry.At)
			if sid != "" && ts != nil {
				la[k] = LastActiveEntry{SessionID: sid, At: *ts}
			}
		}
		if len(la) > 0 {
			out.LastActive = la
		}
	}
	if len(raw.Rings) > 0 {
		rings := make(map[string]SessionRing)
		for k, r := range raw.Rings {
			if k == "" {
				continue
			}
			nr := normalizeSessionRing(r)
			if len(nr.Entries) > 0 || len(nr.Visits) > 0 {
				rings[k] = nr
			}
		}
		if len(rings) > 0 {
			out.Rings = rings
		}
	}
	if len(raw.PendingTitles) > 0 {
		titles := make(map[string]string)
		for k, v := range raw.PendingTitles {
			if t, ok := v.(string); ok && k != "" && strings.TrimSpace(t) != "" {
				titles[k] = t
			}
		}
		if len(titles) > 0 {
			out.PendingTitles = titles
		}
	}
	return out, nil
}

func (s *StateStore) persistLocked() error {
	if err := writeAtomicJSON(s.path, s.state); err != nil {
		return WeixinStageError("account-state-write-failed", err, "")
	}
	return nil
}

// Remove 删除磁盘上的状态文件并清空内存状态与连接测试目标。
func (s *StateStore) Remove() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.Remove(s.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return WeixinStageError("account-state-cleanup-failed", err, "")
	}
	s.state = newEmptyPersistedState()
	s.testTarget = nil
	return nil
}

// Snapshot 返回剥离 contextTokens 后的深拷贝状态快照。
func (s *StateStore) Snapshot() StateSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()

	sessions := make(map[string]string, len(s.state.Sessions))
	for k, v := range s.state.Sessions {
		sessions[k] = v
	}
	var deferred map[string][]DeferredEntry
	if len(s.state.Deferred) > 0 {
		deferred = make(map[string][]DeferredEntry, len(s.state.Deferred))
		for k, rows := range s.state.Deferred {
			cpRows := make([]DeferredEntry, len(rows))
			for i, r := range rows {
				cpRows[i] = r.clone()
			}
			deferred[k] = cpRows
		}
	}
	seen := make([]string, len(s.state.SeenMessageIDs))
	copy(seen, s.state.SeenMessageIDs)
	recent := make([]RecentOutboundMessage, len(s.state.RecentOutboundMessages))
	for i, m := range s.state.RecentOutboundMessages {
		recent[i] = m.clone()
	}
	var lastActive map[string]LastActiveEntry
	if len(s.state.LastActive) > 0 {
		lastActive = make(map[string]LastActiveEntry, len(s.state.LastActive))
		for k, v := range s.state.LastActive {
			lastActive[k] = v
		}
	}
	var rings map[string]SessionRing
	if len(s.state.Rings) > 0 {
		rings = make(map[string]SessionRing, len(s.state.Rings))
		for k, r := range s.state.Rings {
			rings[k] = r.clone()
		}
	}
	var pendingTitles map[string]string
	if len(s.state.PendingTitles) > 0 {
		pendingTitles = make(map[string]string, len(s.state.PendingTitles))
		for k, v := range s.state.PendingTitles {
			pendingTitles[k] = v
		}
	}
	return StateSnapshot{
		Version:                s.state.Version,
		Sessions:               sessions,
		Deferred:               deferred,
		SeenMessageIDs:         seen,
		GetUpdatesBuf:          s.state.GetUpdatesBuf,
		RecentOutboundMessages: recent,
		LastActive:             lastActive,
		Rings:                  rings,
		PendingTitles:          pendingTitles,
	}
}

// BindContextTokens 将上下文令牌池与当前登录凭据哈希绑定；换号或重绑产生新 token 时自动清空旧池。
func (s *StateStore) BindContextTokens(token string) error {
	sum := sha256.Sum256([]byte(token))
	credHash := hex.EncodeToString(sum[:])

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.ContextTokens != nil && s.state.ContextTokens.CredentialHash == credHash {
		return nil
	}
	s.state.ContextTokens = &orderedContextTokens{
		CredentialHash: credHash,
		Users:          make(map[string]ContextTokenEntry),
	}
	return s.persistLocked()
}

// ContextTokenFor 查询指定私聊用户缓存的 context_token。
func (s *StateStore) ContextTokenFor(userID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.ContextTokens == nil {
		return ""
	}
	return s.state.ContextTokens.Users[userID].Token
}

// RememberContextToken 按时序单调规则更新用户的 context_token（迟到或重复批次不会覆盖更新的令牌）。
func (s *StateStore) RememberContextToken(params RememberContextTokenParams) error {
	uid := strings.TrimSpace(params.UserID)
	tok := strings.TrimSpace(params.ContextToken)
	if uid == "" || tok == "" {
		return nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.ContextTokens == nil {
		return nil
	}

	nextSeq := normalizeSequenceScalar(params.Seq)
	var nextMsgTime *int64
	if params.MessageTimeMs != nil && *params.MessageTimeMs >= 0 {
		v := *params.MessageTimeMs
		nextMsgTime = &v
	}
	nowMs := time.Now().UnixMilli()
	next := ContextTokenEntry{
		Token:         params.ContextToken,
		Seq:           nextSeq,
		MessageTimeMs: nextMsgTime,
		ReceivedAt:    &nowMs,
	}

	if prev, exists := s.state.ContextTokens.Users[uid]; exists {
		if prev.Seq != nil && next.Seq != nil {
			prevBig, ok1 := new(big.Int).SetString(*prev.Seq, 10)
			nextBig, ok2 := new(big.Int).SetString(*next.Seq, 10)
			if ok1 && ok2 && nextBig.Cmp(prevBig) <= 0 {
				return nil
			}
		}
		if prev.MessageTimeMs != nil && next.MessageTimeMs != nil && *next.MessageTimeMs < *prev.MessageTimeMs {
			return nil
		}
	}

	order := s.state.ContextTokens.Order[:0]
	for _, k := range s.state.ContextTokens.Order {
		if k != uid {
			order = append(order, k)
		}
	}
	order = append(order, uid)
	s.state.ContextTokens.Users[uid] = next
	if len(order) > weixinContextTokenLimit {
		evict := order[0]
		order = order[1:]
		delete(s.state.ContextTokens.Users, evict)
	}
	s.state.ContextTokens.Order = order
	return s.persistLocked()
}

// SessionFor 查询会话键当前绑定的 Session ID。
func (s *StateStore) SessionFor(key string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.Sessions[key]
}

// SetSession 绑定会话键到指定 Session ID 并持久化。
func (s *StateStore) SetSession(key, sessionID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Sessions == nil {
		s.state.Sessions = make(map[string]string)
	}
	s.state.Sessions[key] = sessionID
	return s.persistLocked()
}

// ClearSession 解除单个会话键的 Session 绑定并持久化。
func (s *StateStore) ClearSession(key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.state.Sessions, key)
	return s.persistLocked()
}

// ClearSessions 清空该账号下全部会话绑定并持久化。
func (s *StateStore) ClearSessions() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state.Sessions = make(map[string]string)
	return s.persistLocked()
}

// LastActiveFor 返回该聊天上一条消息的活跃时间与所用 Session（供每日新建对话使用）。
func (s *StateStore) LastActiveFor(key string) *LastActiveEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.LastActive == nil {
		return nil
	}
	entry, ok := s.state.LastActive[key]
	if !ok {
		return nil
	}
	cp := entry
	return &cp
}

// TouchLastActive 更新该聊天最近一次活跃的 Session 与毫秒时间戳。
func (s *StateStore) TouchLastActive(key, sessionID string, atMs int64) error {
	if atMs <= 0 {
		atMs = time.Now().UnixMilli()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.LastActive == nil {
		s.state.LastActive = make(map[string]LastActiveEntry)
	}
	s.state.LastActive[key] = LastActiveEntry{
		SessionID: sessionID,
		At:        atMs,
	}
	return s.persistLocked()
}

// HasSeen 判断指定入站消息 ID 是否已处理。
func (s *StateStore) HasSeen(messageID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range s.state.SeenMessageIDs {
		if id == messageID {
			return true
		}
	}
	return false
}

// MarkSeen 将消息 ID 记入最近 1,000 条去重窗口并持久化。
func (s *StateStore) MarkSeen(messageID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range s.state.SeenMessageIDs {
		if id == messageID {
			return nil
		}
	}
	s.state.SeenMessageIDs = append(s.state.SeenMessageIDs, messageID)
	if len(s.state.SeenMessageIDs) > weixinSeenMessageIDLimit {
		s.state.SeenMessageIDs = s.state.SeenMessageIDs[len(s.state.SeenMessageIDs)-weixinSeenMessageIDLimit:]
	}
	return s.persistLocked()
}

// GetUpdatesBuf 读取当前保存的长轮询同步游标。
func (s *StateStore) GetUpdatesBuf() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.GetUpdatesBuf
}

// SetGetUpdatesBuf 更新长轮询同步游标（值未变化时不重复落盘）。
func (s *StateStore) SetGetUpdatesBuf(value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if value == s.state.GetUpdatesBuf {
		return nil
	}
	s.state.GetUpdatesBuf = value
	return s.persistLocked()
}

// RememberOutboundMessage 记录最近发送成功的出站消息，供引用回复精确/时间窗口匹配。
func (s *StateStore) RememberOutboundMessage(in OutboundMessageInput) error {
	nowMs := time.Now().UnixMilli()
	if in.SentAt == 0 {
		in.SentAt = nowMs
	}
	if in.CompletedAt == 0 {
		in.CompletedAt = nowMs
	}
	entry, ok := normalizeOutboundEntry(in)
	if !ok {
		return errors.New("Invalid Weixin outbound message")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	combined := make([]RecentOutboundMessage, 0, len(s.state.RecentOutboundMessages)+1)
	combined = append(combined, s.state.RecentOutboundMessages...)
	combined = append(combined, *entry)
	s.state.RecentOutboundMessages = filterRecentOutboundMessages(combined, nowMs)
	return s.persistLocked()
}

// RecentOutboundTextFor 根据被引用消息 ID 或时间戳容差匹配近期出站文本。
func (s *StateStore) RecentOutboundTextFor(q OutboundTextQuery) string {
	recipient := strings.TrimSpace(q.ToUserID)
	if recipient == "" {
		return ""
	}
	nowMs := q.NowMs
	if nowMs <= 0 {
		nowMs = time.Now().UnixMilli()
	}

	s.mu.Lock()
	activeAll := filterRecentOutboundMessages(s.state.RecentOutboundMessages, nowMs)
	s.mu.Unlock()

	var active []RecentOutboundMessage
	for _, entry := range activeAll {
		if entry.ToUserID == recipient {
			active = append(active, entry)
		}
	}
	if len(active) == 0 {
		return ""
	}

	quotedID := strings.TrimSpace(q.MessageID)
	if quotedID != "" {
		var exact []RecentOutboundMessage
		for _, entry := range active {
			for _, pid := range entry.ProviderMessageIDs {
				if pid == quotedID {
					exact = append(exact, entry)
					break
				}
			}
		}
		if len(exact) == 1 {
			return exact[0].Text
		}
		if len(exact) > 1 {
			return ""
		}
	}

	var quotedTimes []int64
	if ts := normalizeTimestampScalar(q.CreateTimeMs); ts != nil {
		quotedTimes = append(quotedTimes, *ts)
	}
	if ts := normalizeTimestampScalar(q.UpdateTimeMs); ts != nil {
		quotedTimes = append(quotedTimes, *ts)
	}
	if ts, ok := api.WeixinMessageTimestampMs(quotedID, nowMs); ok {
		quotedTimes = append(quotedTimes, ts)
	}
	if len(quotedTimes) == 0 {
		return ""
	}

	var candidates []RecentOutboundMessage
	for _, entry := range active {
		minAt := entry.SentAt - WeixinRecentOutboundMatchToleranceMs
		maxAt := entry.CompletedAt + WeixinRecentOutboundMatchToleranceMs
		for _, qt := range quotedTimes {
			if qt >= minAt && qt <= maxAt {
				candidates = append(candidates, entry)
				break
			}
		}
	}
	if len(candidates) == 1 {
		return candidates[0].Text
	}
	return ""
}

// DeferredEntries 返回所有有效的延迟投递记录拷贝。
func (s *StateStore) DeferredEntries() []DeferredEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []DeferredEntry
	for _, rows := range s.state.Deferred {
		for _, r := range rows {
			if r.valid() {
				out = append(out, r.clone())
			}
		}
	}
	return out
}

// PutDeferred 新增或覆盖单条延迟投递记录并持久化。
func (s *StateStore) PutDeferred(entry DeferredEntry) error {
	if !entry.valid() {
		return errors.New("Invalid deferred delivery entry")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Deferred == nil {
		s.state.Deferred = make(map[string][]DeferredEntry)
	}
	list := append([]DeferredEntry(nil), s.state.Deferred[entry.Key]...)
	replaced := false
	for i, cand := range list {
		if cand.ID == entry.ID {
			list[i] = entry.clone()
			replaced = true
			break
		}
	}
	if !replaced {
		list = append(list, entry.clone())
	}
	s.state.Deferred[entry.Key] = list
	return s.persistLocked()
}

// PatchDeferred 按 ID 部分更新延迟投递记录并持久化。
func (s *StateStore) PatchDeferred(id string, patch DeferredPatch) (*DeferredEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, rows := range s.state.Deferred {
		for i, cand := range rows {
			if cand.ID != id {
				continue
			}
			next := cand.clone()
			if patch.Turn != nil {
				v := *patch.Turn
				next.Turn = &v
			}
			if patch.LastSeenEndSeq != nil {
				next.LastSeenEndSeq = *patch.LastSeenEndSeq
			}
			if patch.Attempts != nil {
				next.Attempts = *patch.Attempts
			}
			if patch.Status != nil {
				next.Status = *patch.Status
			}
			if patch.DeliveryOutcome != nil {
				next.DeliveryOutcome = *patch.DeliveryOutcome
			}
			if !next.valid() {
				return nil, errors.New("Invalid deferred delivery entry")
			}
			updatedRows := append([]DeferredEntry(nil), rows...)
			updatedRows[i] = next
			s.state.Deferred[key] = updatedRows
			if err := s.persistLocked(); err != nil {
				return nil, err
			}
			cp := next.clone()
			return &cp, nil
		}
	}
	return nil, nil
}

// RemoveDeferred 按 ID 移除单条延迟投递记录并持久化。
func (s *StateStore) RemoveDeferred(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, rows := range s.state.Deferred {
		kept := make([]DeferredEntry, 0, len(rows))
		removed := false
		for _, cand := range rows {
			if cand.ID == id {
				removed = true
				continue
			}
			kept = append(kept, cand)
		}
		if !removed {
			continue
		}
		if len(kept) > 0 {
			s.state.Deferred[key] = kept
		} else {
			delete(s.state.Deferred, key)
			if len(s.state.Deferred) == 0 {
				s.state.Deferred = nil
			}
		}
		return s.persistLocked()
	}
	return nil
}

// RingFor 读取单个聊天的会话导航环深拷贝（不存在时返回 nil，只读不写盘）。
func (s *StateStore) RingFor(key string) *SessionRing {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Rings == nil {
		return nil
	}
	ring, ok := s.state.Rings[key]
	if !ok {
		return nil
	}
	cp := ring.clone()
	return &cp
}

// EnsureSessionRing 在导航环中登记或刷新绑定的 Session（用户手动标题不会被自动标题覆盖）。
func (s *StateStore) EnsureSessionRing(key, sessionID string, opts EnsureRingOptions) (*EnsureRingResult, error) {
	if key == "" || sessionID == "" {
		return nil, nil
	}
	at := opts.LastSeenAt
	if at <= 0 {
		at = time.Now().UnixMilli()
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Rings == nil {
		s.state.Rings = make(map[string]SessionRing)
	}
	ring, ok := s.state.Rings[key]
	if !ok {
		ring = NewEmptySessionRing()
	}

	for i := range ring.Entries {
		if ring.Entries[i].SessionID == sessionID {
			atCopy := at
			ring.Entries[i].LastSeenAt = &atCopy
			if opts.Title != "" && !ring.Entries[i].UserTitled {
				ring.Entries[i].Title = opts.Title
			}
			s.state.Rings[key] = ring
			if err := s.persistLocked(); err != nil {
				return nil, err
			}
			return &EnsureRingResult{Entry: ring.Entries[i].clone(), Created: false}, nil
		}
	}

	atCopy := at
	entry := SessionRingEntry{
		N:          ring.Next,
		SessionID:  sessionID,
		Title:      opts.Title,
		LastSeenAt: &atCopy,
	}
	ring.Next++
	ring.Entries = append(ring.Entries, entry)
	s.state.Rings[key] = ring
	if err := s.persistLocked(); err != nil {
		return nil, err
	}
	return &EnsureRingResult{Entry: entry.clone(), Created: true}, nil
}

// DropSessionRing 按序号移除导航环中的一个条目（保留空洞，序号不复用）。
func (s *StateStore) DropSessionRing(key string, n int) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Rings == nil {
		return false, nil
	}
	ring, ok := s.state.Rings[key]
	if !ok {
		return false, nil
	}
	idx := -1
	for i, e := range ring.Entries {
		if e.N == n {
			idx = i
			break
		}
	}
	if idx < 0 {
		return false, nil
	}
	ring.Entries = append(ring.Entries[:idx], ring.Entries[idx+1:]...)
	vIdx := -1
	for i, v := range ring.Visits {
		if v == n {
			vIdx = i
			break
		}
	}
	if vIdx >= 0 {
		ring.Visits = append(ring.Visits[:vIdx], ring.Visits[vIdx+1:]...)
		if vIdx < ring.VisitIndex {
			ring.VisitIndex--
		} else if vIdx == ring.VisitIndex && ring.VisitIndex >= len(ring.Visits) {
			ring.VisitIndex = len(ring.Visits) - 1
		}
	}
	if ring.VisitIndex < -1 {
		ring.VisitIndex = -1
	}
	if ring.VisitIndex >= len(ring.Visits) {
		ring.VisitIndex = len(ring.Visits) - 1
	}
	s.state.Rings[key] = ring
	if err := s.persistLocked(); err != nil {
		return false, err
	}
	return true, nil
}

// DropSessionRingAllExcept 移除除 keepN 之外的所有导航环条目，返回移除数量。
func (s *StateStore) DropSessionRingAllExcept(key string, keepN int) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Rings == nil {
		return 0, nil
	}
	ring, ok := s.state.Rings[key]
	if !ok {
		return 0, nil
	}
	var kept *SessionRingEntry
	for i := range ring.Entries {
		if ring.Entries[i].N == keepN {
			kept = &ring.Entries[i]
			break
		}
	}
	if kept == nil {
		return 0, nil
	}
	removed := len(ring.Entries) - 1
	ring.Entries = []SessionRingEntry{kept.clone()}
	ring.Visits = []int{keepN}
	ring.VisitIndex = 0
	s.state.Rings[key] = ring
	if removed > 0 {
		if err := s.persistLocked(); err != nil {
			return 0, err
		}
	}
	return removed, nil
}

// RenameSessionRing 原地重命名导航环中的指定条目。
func (s *StateStore) RenameSessionRing(key string, n int, title string) (*SessionRingEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Rings == nil {
		return nil, nil
	}
	ring, ok := s.state.Rings[key]
	if !ok {
		return nil, nil
	}
	for i := range ring.Entries {
		if ring.Entries[i].N == n {
			ring.Entries[i].Title = title
			s.state.Rings[key] = ring
			if err := s.persistLocked(); err != nil {
				return nil, err
			}
			cp := ring.Entries[i].clone()
			return &cp, nil
		}
	}
	return nil, nil
}

// NavigateRing 执行 /go 跳转：截断前进栈并定位到序号 n。
func (s *StateStore) NavigateRing(key string, n int) (*int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Rings == nil {
		return nil, nil
	}
	ring, ok := s.state.Rings[key]
	if !ok {
		return nil, nil
	}
	idx := -1
	for i, v := range ring.Visits {
		if v == n {
			idx = i
			break
		}
	}
	if idx >= 0 {
		ring.Visits = ring.Visits[:idx+1]
		ring.VisitIndex = idx
	} else {
		if ring.VisitIndex >= 0 && ring.VisitIndex+1 <= len(ring.Visits) {
			ring.Visits = ring.Visits[:ring.VisitIndex+1]
		}
		ring.Visits = append(ring.Visits, n)
		ring.VisitIndex = len(ring.Visits) - 1
	}
	s.state.Rings[key] = ring
	if err := s.persistLocked(); err != nil {
		return nil, err
	}
	out := n
	return &out, nil
}

// StepRingTo 提交 /prev 或 /next 游标移动而不截断访问栈。
func (s *StateStore) StepRingTo(key string, n int) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Rings == nil {
		return -1, nil
	}
	ring, ok := s.state.Rings[key]
	if !ok {
		return -1, nil
	}
	idx := -1
	for i, v := range ring.Visits {
		if v == n {
			idx = i
			break
		}
	}
	if idx >= 0 {
		ring.VisitIndex = idx
	}
	s.state.Rings[key] = ring
	if err := s.persistLocked(); err != nil {
		return -1, err
	}
	return idx, nil
}

// AppendRing 将序号 n 追加到访问栈末尾（若已存在则移至末尾，不截断前进历史）。
func (s *StateStore) AppendRing(key string, n int) (*int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Rings == nil {
		return nil, nil
	}
	ring, ok := s.state.Rings[key]
	if !ok {
		return nil, nil
	}
	for i, v := range ring.Visits {
		if v == n {
			ring.Visits = append(ring.Visits[:i], ring.Visits[i+1:]...)
			break
		}
	}
	ring.Visits = append(ring.Visits, n)
	ring.VisitIndex = len(ring.Visits) - 1
	s.state.Rings[key] = ring
	if err := s.persistLocked(); err != nil {
		return nil, err
	}
	out := n
	return &out, nil
}

// MarkSessionRingUserTitled 标记指定条目已由用户显式命名，阻止自动标题覆盖。
func (s *StateStore) MarkSessionRingUserTitled(key string, n int) (*SessionRingEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Rings == nil {
		return nil, nil
	}
	ring, ok := s.state.Rings[key]
	if !ok {
		return nil, nil
	}
	for i := range ring.Entries {
		if ring.Entries[i].N == n {
			ring.Entries[i].UserTitled = true
			s.state.Rings[key] = ring
			if err := s.persistLocked(); err != nil {
				return nil, err
			}
			cp := ring.Entries[i].clone()
			return &cp, nil
		}
	}
	return nil, nil
}

// ReplaceSessionRing 原地替换指定序号条目的 Session ID（/reset 保留原槽位与标题）。
func (s *StateStore) ReplaceSessionRing(key string, n int, sessionID string, nowMs int64) (*SessionRingEntry, error) {
	if nowMs <= 0 {
		nowMs = time.Now().UnixMilli()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Rings == nil {
		return nil, nil
	}
	ring, ok := s.state.Rings[key]
	if !ok {
		return nil, nil
	}
	for i := range ring.Entries {
		if ring.Entries[i].N == n {
			atCopy := nowMs
			ring.Entries[i].SessionID = sessionID
			ring.Entries[i].LastSeenAt = &atCopy
			s.state.Rings[key] = ring
			if err := s.persistLocked(); err != nil {
				return nil, err
			}
			cp := ring.Entries[i].clone()
			return &cp, nil
		}
	}
	return nil, nil
}

// SetPendingTitle 暂存绑定 Session 前由用户预先设置的会话标题。
func (s *StateStore) SetPendingTitle(key, title string) (string, error) {
	if key == "" || strings.TrimSpace(title) == "" {
		return "", nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.PendingTitles == nil {
		s.state.PendingTitles = make(map[string]string)
	}
	s.state.PendingTitles[key] = title
	if err := s.persistLocked(); err != nil {
		return "", err
	}
	return title, nil
}

// TakePendingTitle 读取并清除指定聊天的待应用标题。
func (s *StateStore) TakePendingTitle(key string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.state.PendingTitles) == 0 {
		return "", nil
	}
	title, exists := s.state.PendingTitles[key]
	if !exists {
		return "", nil
	}
	delete(s.state.PendingTitles, key)
	if len(s.state.PendingTitles) == 0 {
		s.state.PendingTitles = nil
	}
	if err := s.persistLocked(); err != nil {
		return "", err
	}
	return title, nil
}

// RememberConnectionTestTarget 在内存中记住可用于连接测试的私聊用户目标（不落盘）。
func (s *StateStore) RememberConnectionTestTarget(target ConnectionTestTarget) bool {
	uid := strings.TrimSpace(target.ToUserID)
	if uid == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.testTarget = &ConnectionTestTarget{ToUserID: uid}
	return true
}

// ConnectionTestTarget 读取内存中记住的连接测试私聊目标拷贝。
func (s *StateStore) ConnectionTestTarget() *ConnectionTestTarget {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.testTarget == nil {
		return nil
	}
	cp := *s.testTarget
	return &cp
}
