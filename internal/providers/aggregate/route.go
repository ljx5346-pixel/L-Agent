// 聚合选路与故障转移：单次 Stream 调用按候选顺序逐个尝试，遇到可恢复错误顺延到下一个候选，
// 并记录路由追踪供诊断。
//
// 翻译/借鉴自 JetHub（MIT License, Copyright (c) 2026 Jet）的 aggregate-adapter.ts、
// dead-model-store.ts 与 aggregate-trace.ts。
package aggregate

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/llm"
	"github.com/ljx5346-pixel/L-Agent/internal/providers/core"
)

// ResolveModelName 剥掉模型名里的聚合路由前缀，返回逻辑模型键；未带前缀时原样返回。
func ResolveModelName(model string) string {
	name := strings.TrimSpace(model)
	if lower := strings.ToLower(name); strings.HasPrefix(lower, RoutePrefix+"/") {
		return name[len(RoutePrefix)+1:]
	}
	return name
}

// Stream 按候选顺序尝试发起一次流式对话，返回成功的流与本次路由落点。
// model 可以带 aggregate/ 前缀，也可以直接写逻辑模型键。
func (e *Engine) Stream(ctx context.Context, model string, req llm.ChatRequest) (llm.Stream, *Route, error) {
	requested := strings.TrimSpace(model)
	key := ResolveModelName(requested)
	if key == "" {
		return nil, nil, fmt.Errorf("%w: 模型名不能为空", ErrModelNotFound)
	}

	trace := RouteTrace{Requested: requested, LogicalModel: key, StartedAt: e.now().UnixMilli()}
	started := e.now()

	if retry, ok := ctx.Value(retryKey{}).(streamRetry); ok && retry.trace.Requested == requested && canResetOutput(ctx) {
		if retry.delay > 0 {
			select {
			case <-ctx.Done():
				return nil, nil, ctx.Err()
			case <-time.After(retry.delay):
			}
		}
		return e.streamCandidates(ctx, req, retry.trace, retry.remaining, time.UnixMilli(retry.trace.StartedAt))
	}
	models, err := e.ListModels(ctx)
	if err != nil {
		trace.Err = err.Error()
		trace.DurationMs = e.now().Sub(started).Milliseconds()
		e.recordTrace(trace)
		return nil, nil, err
	}

	var candidates []Candidate
	var dropped []string
	poolSize := 0
	now := e.now()
	var rejected, defaultRejected, unavailable int
	found := false
	for _, m := range models {
		if m.ID == key {
			found = true
			poolSize = len(m.Candidates)
			for _, c := range m.Candidates {
				switch c.State {
				case StateAllowed:
					if why := exclusionReason(c, IsAutoModel(key) && e.pool.IsTargetCoolingDown(candidateKey(c.Provider, c.RealID), now)); why != "" {
						unavailable++
						// 「谁被剔除、为什么」是排障最关键的一类事件：四条成因对外表现相同。
						traceEvent("unavailable", map[string]any{"model": key, "provider": c.Provider, "realId": c.RealID, "why": why})
						dropped = append(dropped, candidateLabel(c))
						continue
					}
					candidates = append(candidates, c)
				case StateRejected:
					rejected++
					traceEvent("unavailable", map[string]any{"model": key, "provider": c.Provider, "realId": c.RealID, "why": "用户在聚合面板拒绝该候选"})
					dropped = append(dropped, candidateLabel(c))
				default:
					defaultRejected++
					traceEvent("unavailable", map[string]any{"model": key, "provider": c.Provider, "realId": c.RealID, "why": "渠道无可用额度依据，默认不参与轮换"})
					dropped = append(dropped, candidateLabel(c))
				}
			}
			break
		}
	}
	if !found {
		err := fmt.Errorf("%w: %s", ErrModelNotFound, key)
		trace.Err = err.Error()
		trace.DurationMs = e.now().Sub(started).Milliseconds()
		e.recordTrace(trace)
		return nil, nil, err
	}
	if len(candidates) == 0 {
		// 三种成因对外表现相同，必须在文案里区分：用户拒绝过的候选要回聚合面板重新放开，
		// 而默认不参与的候选是渠道没有额度依据，提示用户先补额度或手工打开。
		var reason string
		switch {
		case unavailable > 0:
			reason = fmt.Sprintf("%d 个参与轮换的候选当前不可用", unavailable)
		case rejected > 0 && defaultRejected > 0:
			reason = fmt.Sprintf("其中 %d 个被拒绝、%d 个因渠道无可用额度默认不参与", rejected, defaultRejected)
		case rejected > 0:
			reason = fmt.Sprintf("%d 个候选全部被拒绝", rejected)
		default:
			reason = fmt.Sprintf("%d 个候选因渠道无可用额度默认不参与", defaultRejected)
		}
		err := fmt.Errorf("%w: %s（%s），请在聚合路由中放开至少一个候选", ErrNoCandidate, key, reason)
		trace.Err = err.Error()
		trace.DurationMs = e.now().Sub(started).Milliseconds()
		e.recordTrace(trace)
		return nil, nil, err
	}

	if slices.ContainsFunc(req.Messages, func(m llm.Message) bool { return len(m.Images) > 0 }) {
		before := len(candidates)
		candidates = slices.DeleteFunc(candidates, func(c Candidate) bool { return c.textOnly })
		if len(candidates) == 0 {
			return nil, nil, fmt.Errorf("%w: %s 的候选均不支持图片", ErrNoCandidate, key)
		}
		if len(candidates) != before {
			traceEvent("unavailable", map[string]any{"model": key, "why": fmt.Sprintf("带图请求，剔除 %d 个纯文本候选", before-len(candidates))})
		}
	}
	// JetHub 用最长具名模型的候选数限制 auto，避免一次请求遍历整个目录。
	if IsAutoModel(key) {
		limit := 1
		for _, model := range models {
			if !IsAutoModel(model.ID) {
				limit = max(limit, len(model.Candidates))
			}
		}
		if len(candidates) > limit {
			traceEvent("unavailable", map[string]any{"model": key, "why": fmt.Sprintf("auto 候选数受最长具名模型限制，截断掉 %d 个", len(candidates)-limit)})
		}
		candidates = candidates[:min(limit, len(candidates))]
	}
	order := make([]string, 0, len(candidates))
	for _, c := range candidates {
		order = append(order, candidateLabel(c)+"@"+traceExpiry(c.expiryAt))
	}
	// 排障：一次重算的最终候选序（含被剔除的数量与每条的折算到期）。
	traceEvent("rank", map[string]any{"model": key, "pool": poolSize, "order": order, "dropped": dropped})
	owner, _ := ctx.Value(taskOwnerKey{}).(string)
	if owner != "" {
		before := make([]string, 0, len(candidates))
		for _, c := range candidates {
			before = append(before, c.Provider)
		}
		e.arrangeTasks(ctx, owner, candidates)
		after := make([]string, 0, len(candidates))
		for _, c := range candidates {
			after = append(after, c.Provider)
		}
		traceEvent("arrange", map[string]any{"owner": owner, "before": before, "after": after})
	}
	return e.streamCandidates(ctx, req, trace, candidates, started)
}

// candidateLabel 是追踪里标识一个候选的短串：<渠道>:<真实模型 ID>。
func candidateLabel(c Candidate) string { return c.Provider + ":" + c.RealID }

// exclusionReason 给出候选不可路由的中文原因，可路由时返回空串。
// 与 canRoute 逐格同构：门控已由调用方判过 State，这里只看账号可用性与折算结果。
func exclusionReason(c Candidate, coolingDown bool) string {
	switch {
	case !c.Available:
		// 对照 JetHub aggregate-adapter.ts:2473 的 why 文案。
		return "账号池无可用账号（限流标记/未启用/无凭据）"
	case c.expiryAt == ExpiryUnusable:
		return "临期折算不可用（未接入临期折算或额度已尽）"
	case coolingDown:
		return "该模型处于零输出冷却期"
	}
	return ""
}

type retryKey struct{}

// 网关的 Chat 和 Responses 都继承 net/http 的请求上下文。HTTP 响应写出后无法像
// 进程内执行器那样通过 EventReset 撤回，不能保留或消费换源候选。
func canResetOutput(ctx context.Context) bool {
	return ctx.Value(http.ServerContextKey) == nil
}

type streamRetry struct {
	trace     RouteTrace
	remaining []Candidate
	delay     time.Duration
}

// RetryContext 只供能撤回未完成输出的调用方在同一步内使用。已发布的追踪不能原地改写。
func (r *Route) RetryContext(ctx context.Context, cause error) (context.Context, bool) {
	if r == nil || len(r.candidates) == 0 || !canResetOutput(ctx) || requestAborted(ctx, cause) {
		return ctx, false
	}
	trace := r.Trace
	retry := streamRetry{remaining: r.candidates[1:]}
	if len(retry.remaining) == 0 {
		if classifyFailure(failureOf(cause)) != "retry" {
			return ctx, false
		}
		// 无备选时按 DSH 的请求恢复默认值处理传输故障，最多重试 5 次，500 毫秒起翻倍并抖动 ±10%。
		var networkErr net.Error
		if !errors.As(cause, &networkErr) && !core.IsTransientNetwork(cause) && !errors.Is(cause, io.ErrUnexpectedEOF) {
			return ctx, false
		}
		retries := 0
		for i := len(trace.Entries) - 2; i >= 0; i-- {
			entry := trace.Entries[i]
			if entry.Provider != r.Provider || entry.Model != r.Model {
				break
			}
			retries++
		}
		if retries >= 5 {
			return ctx, false
		}
		retry.remaining = r.candidates
		retry.delay = time.Duration(float64(500*time.Millisecond<<retries) * (0.9 + 0.2*rand.Float64()))
	}
	trace.Entries = slices.Clone(trace.Entries)
	last := &trace.Entries[len(trace.Entries)-1]
	last.Err = cause.Error()
	last.Recoverable = true
	trace.Provider, trace.Model, trace.AccountID = "", "", ""
	retry.trace = trace
	return context.WithValue(ctx, retryKey{}, retry), true
}

func (e *Engine) streamCandidates(ctx context.Context, req llm.ChatRequest, trace RouteTrace, candidates []Candidate, started time.Time) (llm.Stream, *Route, error) {
	requested, key := trace.Requested, trace.LogicalModel
	owner, _ := ctx.Value(taskOwnerKey{}).(string)
	attempts := trace.Entries
	var lastErr error
	for i, cand := range candidates {
		if err := ctx.Err(); err != nil {
			lastErr = err
			break
		}
		entry := TraceEntry{Attempt: len(attempts) + 1, Provider: cand.Provider, Model: cand.RealID, At: e.now().UnixMilli()}
		attemptStart := e.now()
		index := i + 1
		// 单次尝试的落点：模型、owner、序号、渠道、真实模型 ID（对照 JetHub aggregate-adapter.ts:3170）。
		traceEvent("attempt", map[string]any{"model": key, "owner": owner, "index": index, "provider": cand.Provider, "realId": cand.RealID})
		// 每次请求开始刷新占用时间：长流式请求期间不刷新会被其它任务按 5 分钟超时误判失效。
		e.owners.touch(owner, leaseRequestStreaming, attemptStart)

		stream, resolved, err := e.attempt(ctx, cand, req)
		if err != nil {
			// 该候选已放弃（换源或放弃重试）：记 failed/aborted，此后该单元在他人看来不计入占用，
			// 其它任务可以优先用它（见 taskOwners.expire）。
			e.owners.touch(owner, requestStateOf(ctx, err), e.now())
		}
		entry.DurationMs = e.now().Sub(attemptStart).Milliseconds()
		if err != nil {
			entry.Err = err.Error()
			entry.Recoverable = !requestAborted(ctx, err)
			attempts = append(attempts, entry)
			lastErr = err
			// 单次尝试失败：字段与 JetHub aggregate-adapter.ts:3340 对应，错误文本先脱敏。
			// 这里的失败都发生在拿到可见输出之前（emitted 恒为 false），
			// 首字之后的失败走 RetryContext 的独立记录。
			traceEvent("fail", map[string]any{
				"model":    key,
				"owner":    owner,
				"index":    index,
				"provider": cand.Provider,
				"emitted":  false,
				"error":    redact(failureOf(err).code + " " + err.Error()),
			})
			if !entry.Recoverable {
				if ctx.Err() != nil {
					lastErr = ctx.Err()
				}
				break
			}
			continue
		}

		entry.AccountID = resolved.Account.ID
		attempts = append(attempts, entry)
		trace.Entries = attempts
		trace.Provider = cand.Provider
		trace.Model = cand.RealID
		trace.AccountID = resolved.Account.ID
		trace.DurationMs = e.now().Sub(started).Milliseconds()
		e.recordTrace(trace)
		route := &Route{
			Requested:     requested,
			LogicalModel:  key,
			ContextWindow: cand.contextWindow,
			Provider:      cand.Provider,
			Model:         cand.RealID,
			AccountID:     resolved.Account.ID,
			Trace:         trace,
		}
		if canResetOutput(ctx) {
			route.candidates = candidates[i:]
		}
		return stream, route, nil
	}

	trace.Entries = attempts
	trace.DurationMs = e.now().Sub(started).Milliseconds()
	if lastErr == nil {
		lastErr = fmt.Errorf("%w: %s", ErrNoCandidate, key)
	}
	trace.Err = lastErr.Error()
	e.recordTrace(trace)
	return nil, nil, &RouteError{Model: key, Attempts: attempts, Last: lastErr}
}

// StreamDirect 直接经指定渠道与真实模型 ID 发起一次流式对话，不走聚合归并。
// 供网关解析 <provider>/<model> 形式的模型名时使用。
func (e *Engine) StreamDirect(ctx context.Context, provider, modelID string, req llm.ChatRequest) (llm.Stream, *Route, error) {
	requested := candidateKey(provider, modelID)
	trace := RouteTrace{Requested: requested, StartedAt: e.now().UnixMilli()}
	started := e.now()

	prov, ok := e.registry.Get(provider)
	if !ok {
		err := fmt.Errorf("%w: %s", core.ErrProviderNotFound, provider)
		trace.Err = err.Error()
		trace.DurationMs = e.now().Sub(started).Milliseconds()
		e.recordTrace(trace)
		return nil, nil, err
	}

	cand := Candidate{Provider: provider, RealID: modelID, State: StateAllowed}
	entry := TraceEntry{Attempt: 1, Provider: provider, Model: modelID, At: e.now().UnixMilli()}
	attemptStart := e.now()

	stream, resolved, err := e.attemptProvider(ctx, prov, cand, req, nil)
	entry.DurationMs = e.now().Sub(attemptStart).Milliseconds()
	if err != nil {
		if resolved != nil && !requestAborted(ctx, err) {
			e.markFailure(ctx, resolved.Account.ID, cand, err, failureOf(err))
		}
		entry.Err = err.Error()
		entry.Recoverable = ctx.Err() == nil
		trace.Entries = []TraceEntry{entry}
		trace.DurationMs = e.now().Sub(started).Milliseconds()
		trace.Err = err.Error()
		e.recordTrace(trace)
		return nil, nil, err
	}

	entry.AccountID = resolved.Account.ID
	trace.Entries = []TraceEntry{entry}
	trace.Provider = provider
	trace.Model = modelID
	trace.AccountID = resolved.Account.ID
	trace.DurationMs = e.now().Sub(started).Milliseconds()
	e.recordTrace(trace)
	return stream, &Route{
		Requested: requested,
		Provider:  provider,
		Model:     modelID,
		AccountID: resolved.Account.ID,
		Trace:     trace,
	}, nil
}

// 网关以 499 报告客户端已断开，此时没有接收下一候选输出的调用方。
func requestAborted(ctx context.Context, err error) bool {
	return ctx.Err() != nil || errors.Is(err, context.Canceled) || candidateStatus(err) == 499
}

func candidateStatus(err error) int {
	var pe *core.ProviderError
	var ae *llm.APIError
	if errors.As(err, &pe) && pe.StatusCode != 0 {
		return pe.StatusCode
	}
	if errors.As(err, &ae) {
		return ae.StatusCode
	}
	return 0
}

type failureInfo struct {
	code   string
	status int
	// 仅用于死模型证据，不能参与退避分档。
	message string
}

type failureFields struct {
	Code    string
	Status  int
	Failure struct{ Status int }
	Message string
}

// 渠道哨兵表示适配器已归类的错误，未归类的报文只提取结构化字段。
func failureOf(err error) failureInfo {
	f := failureInfo{status: candidateStatus(err), message: err.Error()}
	var pe *core.ProviderError
	var ae *llm.APIError
	var body string
	if errors.As(err, &pe) {
		body = pe.Message
		f.code = pe.OAuthError
	}
	if errors.As(err, &ae) {
		body = ae.Body
		f.message = ae.Summary
	}
	if strings.HasPrefix(strings.TrimSpace(body), "{") {
		// SSE 在缺少 message 时可能把原始 JSON 当作摘要，不能将遥测字段当作下架证据或写入原因。
		if ae == nil || strings.HasPrefix(strings.TrimSpace(f.message), "{") {
			f.message = ""
		}
		var envelope struct {
			failureFields
			Error json.RawMessage
		}
		if json.Unmarshal([]byte(body), &envelope) == nil {
			var nested failureFields
			if len(envelope.Error) > 0 {
				if envelope.Error[0] == '"' {
					_ = json.Unmarshal(envelope.Error, &nested.Message)
				} else {
					_ = json.Unmarshal(envelope.Error, &nested)
				}
			}
			f.code = cmp.Or(nested.Code, envelope.Code, f.code)
			f.status = cmp.Or(nested.Failure.Status, envelope.Failure.Status, nested.Status, envelope.Status, f.status)
			f.message = cmp.Or(nested.Message, envelope.Message, f.message)
		}
	}
	switch {
	case core.IsQuotaExhausted(err):
		f.code = "QUOTA_EXCEEDED"
	case core.IsAuthExpired(err) && f.code != "MISSING_CREDENTIAL":
		f.code = "AUTH"
	case core.IsRateLimited(err) && f.code == "":
		f.code = "RATE_LIMIT"
	}
	return f
}

func (f failureInfo) quotaExhausted() bool {
	return f.code == "QUOTA_EXCEEDED" || f.code == "QUOTA" || f.code == "ACCOUNT_QUOTA"
}

func classifyFailure(f failureInfo) string {
	if f.quotaExhausted() {
		return "switch"
	}
	switch f.code {
	case "MISSING_CREDENTIAL", "QUEUE":
		return "switch"
	case "AUTH":
		if f.status == 401 {
			return "switch"
		}
		return "retry"
	case "ABORTED", "CONTEXT_WINDOW_EXCEEDED", "UNSUPPORTED_CONTENT", "UNSUPPORTED_REASONING_EFFORT", "INVALID_REQUEST", "BAD_REQUEST":
		return "no-retry"
	}
	switch f.status {
	case 400, 404, 405, 413, 422:
		return "no-retry"
	}
	return "retry"
}

// RetryOptions 仅影响本次请求首个可见事件前的同候选退避。窗口从首次失败算起，
// JetHub 默认 10 秒窗口、1 秒起翻倍，显式传零窗口可禁用退避。
type RetryOptions struct {
	Window     *time.Duration
	BaseDelay  time.Duration
	RetryClock RetryClock
}

// RetryClock 的两个操作应使用同一时间基准，避免模拟睡眠消耗真实重试窗口。
type RetryClock struct {
	Now   func() time.Time
	Sleep func(context.Context, time.Duration) error
}

type retryOptionsKey struct{}

func WithRetryOptions(ctx context.Context, opts RetryOptions) context.Context {
	return context.WithValue(ctx, retryOptionsKey{}, opts)
}

func sleepRetry(ctx context.Context, delay time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(delay):
		return nil
	}
}

func (e *Engine) attempt(ctx context.Context, cand Candidate, req llm.ChatRequest) (llm.Stream, *core.ResolvedAccount, error) {
	prov, ok := e.registry.Get(cand.Provider)
	if !ok {
		return nil, nil, fmt.Errorf("%w: %s", core.ErrProviderNotFound, cand.Provider)
	}
	if req.ReasoningEffort != "" {
		outcome, applied := TranslateReasoningEffort(req.ReasoningEffort, cand.efforts)
		if outcome == "unexpressible" {
			// 若调用方显式要求关闭思考（none/off），而目标渠道未在档位表声明 off，
			// 仍向下游透传 "off"，避免下游把空串当成「未指定」而自动补回默认 high 档。
			if rank, ok := ReasoningRankOf(strings.ToLower(strings.TrimSpace(req.ReasoningEffort))); ok && rank == 0 {
				req.ReasoningEffort = "off"
			} else {
				req.ReasoningEffort = ""
			}
		} else {
			req.ReasoningEffort = applied
		}
	}
	exhausted := make(map[string]struct{})
	opts, _ := ctx.Value(retryOptionsKey{}).(RetryOptions)
	window := 10 * time.Second
	if opts.Window != nil && *opts.Window >= 0 {
		window = *opts.Window
	}
	base := opts.BaseDelay
	if base <= 0 {
		base = time.Second
	}
	clock := opts.RetryClock
	if clock.Now == nil {
		clock.Now = e.now
	}
	if clock.Sleep == nil {
		clock.Sleep = sleepRetry
	}
	var firstFailure time.Time
	delay := base
	var quotaErr error
	attempts := 0
	for {
		stream, resolved, err := e.attemptProvider(ctx, prov, cand, req, exhausted)
		if err == nil || requestAborted(ctx, err) {
			return stream, resolved, err
		}
		// 同一真实模型的耗尽记录只约束本次选号，不波及该渠道的其它模型。
		if resolved == nil {
			if quotaErr != nil {
				return nil, nil, quotaErr
			}
			return nil, nil, err
		}
		failure := failureOf(err)
		now := clock.Now()
		if delay == base {
			firstFailure = now
		}
		elapsedMs := now.Sub(firstFailure).Milliseconds()
		errorSummary := redact(failure.code + " " + err.Error())
		if classifyFailure(failure) == "retry" && delay > 0 && delay <= window-now.Sub(firstFailure) {
			attempts++
			// 同候选重试：与 JetHub aggregate-adapter.ts:3372 的字段一一对应。
			traceEvent("retry", map[string]any{
				"model":     cand.RealID,
				"provider":  cand.Provider,
				"attempt":   attempts,
				"elapsedMs": elapsedMs,
				"error":     errorSummary,
			})
			if err := clock.Sleep(ctx, delay); err != nil {
				return nil, nil, err
			}
			if err := ctx.Err(); err != nil {
				return nil, nil, err
			}
			delay *= 2
			continue
		}
		if classifyFailure(failure) == "retry" {
			// 重试窗口用尽（或退避已禁用）仍失败：放弃该候选，交给上层换源。
			traceEvent("retry-exhausted", map[string]any{
				"model":     cand.RealID,
				"provider":  cand.Provider,
				"attempt":   attempts,
				"elapsedMs": elapsedMs,
				"error":     errorSummary,
			})
		}
		// 同候选退避期间写库会让并发请求跳过仍在重试的账号或模型。
		e.markFailure(ctx, resolved.Account.ID, cand, err, failure)
		if failure.quotaExhausted() {
			exhausted[resolved.Account.ID] = struct{}{}
			// 该账号额度已耗尽，它在本渠道的占用不再有用，按单元放掉让别人也能跳过它。
			e.owners.releaseUnit(cand.Provider, resolved.Account.ID)
			quotaErr = err
			delay = base
			continue
		}
		return nil, nil, err
	}
}

func (e *Engine) attemptProvider(
	ctx context.Context,
	prov core.Provider,
	cand Candidate,
	req llm.ChatRequest,
	excluded map[string]struct{},
) (llm.Stream, *core.ResolvedAccount, error) {
	allowed, err := e.pool.FilterModels(ctx, cand.Provider, []core.ModelInfo{{ID: cand.RealID}})
	if err != nil {
		return nil, nil, err
	}
	if len(allowed) == 0 {
		return nil, nil, fmt.Errorf("%w: %s/%s", ErrModelNotFound, cand.Provider, cand.RealID)
	}
	opts := core.ResolveOptions{
		Provider:          cand.Provider,
		ModelID:           cand.RealID,
		IsFreeModel:       cand.Free,
		ExcludeAccountIDs: excluded,
	}
	owner, _ := ctx.Value(taskOwnerKey{}).(string)
	// 每个候选都按占用校正：首轮 attempt 的 excluded 为 nil 也要挂载，
	// 否则首次选号不校正占用、不预占（对照 JetHub「每个候选都按占用校正」）。
	if owner != "" {
		opts.PickAccount = func(ids []string) int { return e.owners.pick(owner, cand.Provider, ids, e.now()) }
	}
	resolved, err := e.pool.ResolveAccount(ctx, opts)
	if err != nil {
		return nil, nil, err
	}
	lease := resolved.Lease

	forwarded := req
	forwarded.Model = cand.RealID

	stream, err := prov.Stream(ctx, resolved.Account, resolved.Credential, forwarded)
	if err == nil {
		// 首个内容块交付后，只有能撤回增量的调用方才可发起换源。
		var pending []llm.StreamEvent
		for {
			var ev llm.StreamEvent
			ev, err = stream.Next()
			if err != nil && !errors.Is(err, io.EOF) {
				_ = stream.Close()
				break
			}
			if err == nil {
				pending = append(pending, ev)
				if !isVisibleContentEvent(ev.Type) {
					continue
				}
			}
			// 空流也交由守卫判定零输出，先回放用量，再交付已读到的 EOF。
			if owner != "" {
				switch {
				case err == nil:
					// 读到首个可见内容：本轮已在当前渠道产出，记 ended 并放掉其它渠道的占用
					// （含预占未用上的与先前失败候选的）。占用本身保留，正常完成不释放。
					e.owners.touch(owner, leaseRequestEnded, e.now())
					e.owners.releaseOtherProviders(owner, cand.Provider)
				case errors.Is(err, io.EOF):
					// 预读就读尽且无可见内容：候选正常结束，交守卫判零输出。
					e.owners.touch(owner, leaseRequestEnded, e.now())
				default:
					// 预读阶段就失败：记 failed/aborted，该单元在他人看来不计入占用。
					e.owners.touch(owner, requestStateOf(ctx, err), e.now())
				}
			}
			inner := &routedStream{
				inner: stream, pending: pending, eof: err != nil, release: lease.Release,
				// 预读已读到 EOF 或失败时上游流已结束，Close 不再按中止记状态。
				finished: err != nil,
				onEnd: func() {
					if owner != "" {
						// 候选流正常读尽：记 ended（占用保留 —— 轮次正常完成不释放）。
						e.owners.touch(owner, leaseRequestEnded, e.now())
					}
				},
				onAbort: func() {
					if owner != "" {
						// 调用方未读尽就关流：按中止记，该单元在他人看来不计入占用。
						e.owners.touch(owner, leaseRequestAborted, e.now())
					}
				},
				onError: func(err error) {
					if owner != "" {
						e.owners.touch(owner, requestStateOf(ctx, err), e.now())
					}
					if !requestAborted(ctx, err) {
						e.markFailure(ctx, resolved.Account.ID, cand, err, failureOf(err))
					}
				},
			}
			return e.wrapGuardStream(inner, cand.Provider, cand.RealID), resolved, nil
		}
	}
	lease.Release()
	return nil, resolved, err
}

func (e *Engine) wrapGuardStream(inner llm.Stream, provider, modelID string) llm.Stream {
	return newGuardStream(inner, func() {
		now := e.now()
		e.pool.NoteZeroOutput(candidateKey(provider, modelID), now, zeroOutputCooldown)
		e.recordTrace(RouteTrace{
			Requested: provider + "/" + modelID,
			Provider:  provider,
			Model:     modelID,
			Err:       ErrZeroOutput.Error(),
			StartedAt: now.UnixMilli(),
		})
	})
}

// done 结束路由预读，但不代表用户得到了正文或工具调用，后者由守卫单独判定。
func isVisibleContentEvent(eventType string) bool {
	switch eventType {
	case llm.EventTextDelta, llm.EventReasoningDelta, llm.EventToolCallStart, llm.EventToolCallDelta, llm.EventDone:
		return true
	default:
		return false
	}
}

var (
	// 账号问题可能同时提及模型，误判会把整个渠道的该模型隐藏 30 天。
	accountProblem = regexp.MustCompile(`(?i)\brate\s*-?\s*limit\b|\btoo\s+many\s+requests\b|\b(?:quota|insufficient|forbidden)\b|\bunauthor|\binvalid\s+(?:token|api\s*key|credential)|` +
		`\b(?:token|session|credential|key|auth|lease)\s+(?:has\s+|hasn'?t\s+|is\s+|was\s+)?expired\b|\bexpired\s+(?:token|session|credential|key|auth)\b|限流|限速|额度|余额|积分|排队|繁忙|未登录|认证|鉴权|凭据`)
	modelGone = regexp.MustCompile(`(?i)\b(?:unknown|no\s+such|nonexistent)\s+model\b|\bhas\s+no\s+provider\s+supported\b`)
	// 遥测字段名及逗号后仍有其它字段的日志不能证明模型下架。
	modelGoneCode = regexp.MustCompile(`(?i)\bmodel[_-]not[_-]found\b\s*['"]?\s*(?:[.!;?)}\]]|$)`)
	// JetHub 允许 64 位带点和斜杠的模型 ID，只在每个 ID 紧邻的后文查找下架语义，避免跨句误判。
	modelSubject = regexp.MustCompile(`(?i)(?:\bmodel\b|模型)[\s"'\x60,]*`)
	modelToken   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,63}`)
	goneTail     = regexp.MustCompile(`(?i)^["'\x60]?[\s,]*(?:(?:does\s*not|doesn'?t)\s+(?:exist|found)\b|not\s+(?:found|exist)\b|不存在|未找到|未上线|已下线|已下架)`)
)

func matchesGonePhrase(message string) bool {
	if modelGone.MatchString(message) || modelGoneCode.MatchString(message) {
		return true
	}
	for _, subject := range modelSubject.FindAllStringIndex(message, -1) {
		tail := message[subject[1]:]
		if goneTail.MatchString(tail) {
			return true
		}
		if id := modelToken.FindString(tail); id != "" && goneTail.MatchString(tail[len(id):]) {
			return true
		}
	}
	return false
}

func (e *Engine) markDeadModel(ctx context.Context, cand Candidate, failure failureInfo) {
	switch failure.code {
	case "AUTH", "QUOTA_EXCEEDED", "QUOTA", "ACCOUNT_QUOTA", "RATE_LIMIT", "MISSING_CREDENTIAL", "PERMISSION_DENIED":
		return
	}
	message := failure.message
	if accountProblem.MatchString(message) || (!matchesGonePhrase(message) && !modelGoneCode.MatchString(failure.code)) {
		return
	}
	// 遮蔽至少 24 位的疑似凭据并限制为 300 字，与路由追踪共用同一实现（trace.go 的 redact）。
	_ = e.pool.MarkModelDead(ctx, cand.Provider, cand.RealID, redact(cmp.Or(message, failure.code)))
}

func (e *Engine) markFailure(ctx context.Context, accountID string, cand Candidate, err error, failure failureInfo) {
	if core.IsAccountLocked(err) {
		_, _ = e.pool.MarkAccountLocked(ctx, accountID, core.FriendlyHintOf(err))
		return
	}
	if !core.IsRateLimited(err) && failure.code != "RATE_LIMIT" && !failure.quotaExhausted() {
		e.markDeadModel(ctx, cand, failure)
		return
	}
	resetAt := core.ResetAtOf(err)
	if failure.quotaExhausted() {
		if resetAt <= 0 {
			// 额度耗尽且未给出重置时刻时，冷却到下一个 UTC+8 零点，避免当天反复命中。
			resetAt = core.NextUTC8DayStart(e.now()).UnixMilli()
		}
		_ = e.pool.MarkQuotaExhausted(ctx, accountID, cand.RealID, resetAt)
		return
	}
	if resetAt <= 0 {
		resetAt = e.now().Add(time.Minute).UnixMilli()
	}
	_ = e.pool.MarkRateLimited(ctx, accountID, cand.RealID, resetAt)
}

// routedStream 把预读事件缓存在前，保证调用方按原顺序读到完整流；流关闭或读尽时归还并发租约。
type routedStream struct {
	inner    llm.Stream
	pending  []llm.StreamEvent
	eof      bool
	release  func()
	released bool
	// finished 表示上游流已读尽（EOF）或出错，Close 时不再按中止记占用状态。
	finished bool
	onEnd    func()
	onAbort  func()
	onError  func(error)
}

func (s *routedStream) Next() (llm.StreamEvent, error) {
	if len(s.pending) > 0 {
		ev := s.pending[0]
		s.pending = s.pending[1:]
		return ev, nil
	}
	if s.eof {
		s.finished = true
		s.releaseLease()
		return llm.StreamEvent{}, io.EOF
	}
	ev, err := s.inner.Next()
	if err != nil {
		s.finished = true
		if errors.Is(err, io.EOF) {
			if s.onEnd != nil {
				s.onEnd()
			}
		} else if s.onError != nil {
			s.onError(err)
		}
		s.releaseLease()
		return ev, err
	}
	// 收到结束事件即视为本轮已正常收尾：调用方常在 EventDone 后就关流，不再读到 EOF。
	if ev.Type == llm.EventDone {
		s.finished = true
	}
	return ev, nil
}

func (s *routedStream) Close() error {
	// 未读尽就关闭：本轮未走到正常结束，按中止记占用状态。
	if s.onAbort != nil && !s.finished {
		s.onAbort()
	}
	s.releaseLease()
	return s.inner.Close()
}

func (s *routedStream) releaseLease() {
	if s.released {
		return
	}
	s.released = true
	if s.release != nil {
		s.release()
	}
}

// recordTrace 保存路由追踪并通知回调；回调异常不得影响推理。
func (e *Engine) recordTrace(trace RouteTrace) {
	e.mu.Lock()
	e.traces = append([]RouteTrace{trace}, e.traces...)
	if len(e.traces) > e.traceLimit {
		e.traces = e.traces[:e.traceLimit]
	}
	cb := e.onTrace
	e.mu.Unlock()
	if cb != nil {
		cb(trace)
	}
}

// ProviderEnabled 供网关判断渠道是否启用；未落库的渠道按支持列表视为启用。
func (e *Engine) ProviderEnabled(ctx context.Context, provider string) (bool, error) {
	return e.pool.IsProviderEnabled(ctx, provider)
}

// ProviderModels 返回指定渠道的模型目录（带缓存），供网关汇总 <provider>/<model> 列表。
func (e *Engine) ProviderModels(ctx context.Context, provider string) (ProviderCatalog, error) {
	prov, ok := e.registry.Get(provider)
	if !ok {
		return ProviderCatalog{}, fmt.Errorf("%w: %s", core.ErrProviderNotFound, provider)
	}
	return e.providerCatalog(ctx, prov, false), nil
}
