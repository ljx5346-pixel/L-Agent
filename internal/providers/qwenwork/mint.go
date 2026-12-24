// 会话密钥（desktop-session）的换取、缓存与状态机。
//
// 翻译自 JetHub（MIT License, Copyright (c) 2026 Jet）的 src/qwenwork-mint.ts。
//
// 协议（取证自官方客户端 QoderWork 2.0.1 逆向 + 真机实测）：
//
//	① POST {gateway}/api/desktop-sessions，Bearer = **账号**凭据，body `{}`
//	   ⇒ HTTP 201 {access_token, base_url, expires_at_ms, session_id, ttl_ms}
//	② POST {base_url}/v1/chat/completions，Bearer = **会话密钥**
//
// 四条不能省的约束：
//   - `base_url` 由服务端下发（实测 api9.qwenwork.cn），**不得写死**；只校验是 https
//     且可被 URL 解析，不限定域名（域名会随服务端调度变）。会话密钥会被发往该地址，
//     故只接受 https，防止被降级成明文。
//   - 过期时刻用 `now + ttl_ms`（相对量）而不是 `expires_at_ms`（绝对量）：本机时钟与
//     服务端有偏差时，绝对量会让「刚换到的密钥」立刻被判成已过期，于是每个请求都重换。
//     `ttl_ms` 缺席才退回绝对量。
//   - 寿命过半时提前续换；续换失败**继续用旧密钥**，并在 30 秒内不再发起续换
//     （否则一个抖动的网关会让每个请求都先撞一次失败）。
//   - 同账号并发合并成一次 mint，且被合并的 mint **不绑定任何调用方的取消信号**：
//     否则第一个调用方中止会连带打死其余等待者。
package qwenwork

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/providers/core"
)

// 会话密钥状态机的参数。
const (
	// renewRetryBackoff 是提前续换失败后不再尝试的冷却时长（官方 30 秒）。
	renewRetryBackoff = 30 * time.Second
	// mintTimeout 是单次 mint 的网络预算（不绑调用方信号）。
	mintTimeout = 20 * time.Second
	// sessionSafetyMargin 是「距过期不足该余量即视为不可用」的上限；
	// ttl 很短时取 ttl 的 10%。
	sessionSafetyMargin = 120 * time.Second
)

// qwenworkSession 是一把会话密钥。
type qwenworkSession struct {
	// Token 是会话密钥（sk-mm-v1.…）；敏感，不得进日志与错误信息。
	Token string
	// BaseURL 是服务端下发的推理基址（无尾斜杠），已校验为 https。
	BaseURL   string
	MintedAt  int64
	ExpiresAt int64
	TTLMs     int64
	SessionID string
}

// sessionManager 是会话密钥管理器，每个 Provider 实例一个。
type sessionManager struct {
	now func() time.Time

	mu       sync.Mutex
	cache    map[string]qwenworkSession
	renewAt  map[string]int64 // key → 「此刻前不再发起提前续换」的毫秒时刻
	inflight map[string]*mintFlight
}

// mintFlight 表示一次正在进行的 mint，供并发调用方合并等待。
type mintFlight struct {
	done    chan struct{}
	session qwenworkSession
	err     error
}

// newSessionManager 创建会话密钥管理器。
func newSessionManager(now func() time.Time) *sessionManager {
	if now == nil {
		now = time.Now
	}
	return &sessionManager{
		now:      now,
		cache:    make(map[string]qwenworkSession),
		renewAt:  make(map[string]int64),
		inflight: make(map[string]*mintFlight),
	}
}

// sessionKeyOf 返回缓存键：**按账号身份**。
//
// 优先 uid（续期不变），缺则退回 access_token 的哈希（续期后会变 ⇒ 换新键，旧条目由
// 过期清理回收）。不能用「池当前默认账号 id」：续期后可能选到另一个账号，用它做键
// 会把 A 的密钥配给 B 的凭据。
func sessionKeyOf(cred qwenworkCredential) string {
	if uid := strings.TrimSpace(cred.UID); uid != "" {
		return "uid:" + uid
	}
	sum := sha256.Sum256([]byte(cred.bearerToken()))
	return "tok:" + hex.EncodeToString(sum[:])[:16]
}

// get 取一把可用的会话密钥。
//
// 状态机（按 key）：
//   - 无缓存 / 距过期不足安全余量 ⇒ 必需 mint（失败直接抛）；
//   - 缓存可用但寿命已过半 ⇒ 提前续换：成功换新；失败继续用旧的，并 30 秒内不再试；
//   - 否则直接用缓存。
func (m *sessionManager) get(
	ctx context.Context,
	p *Provider,
	key string,
	cred qwenworkCredential,
) (qwenworkSession, error) {
	nowMs := m.now().UnixMilli()

	m.mu.Lock()
	cached, ok := m.cache[key]
	m.mu.Unlock()

	if ok && m.usable(cached, nowMs) {
		halfLife := cached.MintedAt + cached.TTLMs/2
		if nowMs < halfLife || m.renewBlockedUntil(key) > nowMs {
			return cached, nil
		}
		renewed, err := m.mintShared(ctx, p, key, cred)
		if err != nil {
			if ctx.Err() != nil {
				return qwenworkSession{}, err
			}
			m.blockRenew(key, m.now().UnixMilli()+renewRetryBackoff.Milliseconds())
			return cached, nil
		}
		return renewed, nil
	}
	return m.mintShared(ctx, p, key, cred)
}

// invalidate 作废缓存。
//
// 传 failedToken 时**仅当缓存里仍是那把密钥**才删：并发请求里别人已换好新密钥时，
// 「用旧密钥失败」的这一路不能把它误删。
func (m *sessionManager) invalidate(key, failedToken string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cached, ok := m.cache[key]
	if !ok {
		return
	}
	if failedToken != "" && cached.Token != failedToken {
		return
	}
	delete(m.cache, key)
	delete(m.renewAt, key)
}

// mintShared 同 key 并发合并成一次 mint。
//
// 合并后的 mint 使用独立的超时上下文（不绑调用方信号）：第一个调用方中止只影响它
// 自己的等待，其余等待者仍能拿到结果。
func (m *sessionManager) mintShared(
	ctx context.Context,
	p *Provider,
	key string,
	cred qwenworkCredential,
) (qwenworkSession, error) {
	m.mu.Lock()
	if flight, ok := m.inflight[key]; ok {
		m.mu.Unlock()
		select {
		case <-flight.done:
			return flight.session, flight.err
		case <-ctx.Done():
			return qwenworkSession{}, ctx.Err()
		}
	}
	flight := &mintFlight{done: make(chan struct{})}
	m.inflight[key] = flight
	m.mu.Unlock()

	mintCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), mintTimeout)
	session, err := p.mintSession(mintCtx, cred)
	cancel()

	flight.session = session
	flight.err = err

	m.mu.Lock()
	delete(m.inflight, key)
	if err == nil {
		m.cache[key] = session
		delete(m.renewAt, key)
		m.pruneLocked(m.now().UnixMilli())
	}
	m.mu.Unlock()
	close(flight.done)

	if err != nil {
		return qwenworkSession{}, err
	}
	return session, nil
}

// usable 判断会话密钥是否仍可用（留安全余量）。
func (m *sessionManager) usable(session qwenworkSession, nowMs int64) bool {
	margin := sessionSafetyMargin.Milliseconds()
	if tenth := session.TTLMs / 10; tenth < margin {
		margin = tenth
	}
	return session.ExpiresAt-margin > nowMs
}

// renewBlockedUntil 返回该 key 的续换冷却截止时刻。
func (m *sessionManager) renewBlockedUntil(key string) int64 {
	m.mu.Lock()
	until := m.renewAt[key]
	m.mu.Unlock()
	return until
}

// blockRenew 设置续换冷却截止时刻。
func (m *sessionManager) blockRenew(key string, untilMs int64) {
	m.mu.Lock()
	m.renewAt[key] = untilMs
	m.mu.Unlock()
}

// pruneLocked 清理已过期条目（键随续期换新会累积）。
func (m *sessionManager) pruneLocked(nowMs int64) {
	for key, session := range m.cache {
		if session.ExpiresAt <= nowMs {
			delete(m.cache, key)
			delete(m.renewAt, key)
		}
	}
}

// mintSession 真发一次 mint 请求。
func (p *Provider) mintSession(ctx context.Context, cred qwenworkCredential) (qwenworkSession, error) {
	resp, err := p.postJSON(ctx, gatewayBase+mintPath, []byte("{}"), map[string]string{
		"Authorization": "Bearer " + cred.bearerToken(),
	})
	if err != nil {
		return qwenworkSession{}, err
	}
	if resp.Status == 402 {
		return qwenworkSession{}, core.NewQuotaExhaustedError(providerID, "", "", 0,
			"千问办公额度已耗尽，请在渠道中心查看积分", nil)
	}
	if resp.Status == 401 || resp.Status == 403 {
		return qwenworkSession{}, core.NewAuthExpiredError(providerID, "", "",
			"账号凭据被拒绝，请在渠道中心重新登录该账号", errors.New(truncateText(resp.Body, 200)))
	}
	if resp.Status == 429 {
		return qwenworkSession{}, core.NewRateLimitError(providerID, "", 0, 0,
			"换取会话密钥触发限流，请稍后重试", nil)
	}
	if resp.Status < 200 || resp.Status >= 300 {
		return qwenworkSession{}, core.NewTransientNetworkError(providerID, resp.Status, false,
			"换取会话密钥失败："+redactSecrets(truncateText(resp.Body, 300)), nil)
	}
	return parseMintResponse(resp.Body, p.now().UnixMilli())
}

// parseMintResponse 解析并校验 mint 响应。
//
// 形状不对时抛错误但**不带响应体**：响应里含会话密钥，把它塞进错误信息会让密钥
// 顺着日志与界面外泄。
func parseMintResponse(body json.RawMessage, nowMs int64) (qwenworkSession, error) {
	bad := func(why string) error {
		return core.NewTransientNetworkError(providerID, 0, false,
			"千问办公会话密钥响应不合法（"+why+"）", nil)
	}
	var record struct {
		AccessToken string   `json:"access_token"`
		BaseURL     string   `json:"base_url"`
		ExpiresAtMs *float64 `json:"expires_at_ms"`
		SessionID   string   `json:"session_id"`
		TTLMs       *float64 `json:"ttl_ms"`
	}
	if err := json.Unmarshal(body, &record); err != nil {
		return qwenworkSession{}, bad("不是 JSON 对象")
	}
	token := strings.TrimSpace(record.AccessToken)
	if token == "" {
		return qwenworkSession{}, bad("缺少 access_token")
	}
	rawBase := strings.TrimSpace(record.BaseURL)
	if rawBase == "" {
		return qwenworkSession{}, bad("缺少 base_url")
	}
	parsed, err := url.Parse(rawBase)
	if err != nil {
		return qwenworkSession{}, bad("base_url 不是合法 URL")
	}
	// 会话密钥会被发往这个地址：只接受 https，防止被降级成明文。
	if parsed.Scheme != "https" {
		return qwenworkSession{}, bad("base_url 不是 https")
	}
	if strings.TrimSpace(record.SessionID) == "" {
		return qwenworkSession{}, bad("缺少 session_id")
	}

	var ttlMs int64
	switch {
	case record.TTLMs != nil && *record.TTLMs > 0:
		ttlMs = int64(*record.TTLMs)
	case record.ExpiresAtMs != nil:
		ttlMs = int64(*record.ExpiresAtMs) - nowMs
	}
	if ttlMs <= 0 {
		return qwenworkSession{}, bad("缺少有效期")
	}

	baseURL := parsed.Scheme + "://" + parsed.Host + strings.TrimRight(parsed.Path, "/")
	return qwenworkSession{
		Token:     token,
		BaseURL:   baseURL,
		MintedAt:  nowMs,
		ExpiresAt: nowMs + ttlMs,
		TTLMs:     ttlMs,
		SessionID: record.SessionID,
	}, nil
}

// describeSessionFailure 把会话/推理失败归成渠道标准错误（带友好中文提示）。
func describeSessionFailure(status int, body []byte, modelID string) error {
	detail := redactSecrets(truncateText(body, 300))
	lower := strings.ToLower(detail)
	switch {
	case status == 401 || status == 403:
		return core.NewAuthExpiredError(providerID, "", "",
			"千问办公拒绝了本次请求，正在尝试刷新会话密钥或续期账号", errors.New(detail))
	case status == 402 || strings.Contains(lower, "quota") || strings.Contains(lower, "insufficient"):
		return core.NewQuotaExhaustedError(providerID, "", modelID, 0,
			"千问办公额度已耗尽，请等待重置或切换其它账号", errors.New(detail))
	case status == 429 || strings.Contains(lower, "rate_limit"):
		return core.NewRateLimitError(providerID, modelID, 0, 0,
			"请求触发短时限流（实测约 33 秒恢复），正在同账号退避重试", errors.New(detail))
	case status >= 500:
		return core.NewTransientNetworkError(providerID, status, false,
			"千问办公服务暂时不可用，系统将自动退避重试", errors.New(detail))
	default:
		return core.NewTransientNetworkError(providerID, status, false,
			fmt.Sprintf("请求被千问办公拒绝（HTTP %d：%s）", status, detail), errors.New(detail))
	}
}
