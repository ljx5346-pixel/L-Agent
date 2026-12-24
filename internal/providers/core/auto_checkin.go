// 每日首次启动自动签到调度器与当日记录持久化。
//
// 翻译/借鉴自 JetHub（MIT License, Copyright (c) 2026 Jet）的 src/auto-checkin.ts：
// daemon 启动延迟 30 秒后检查 UTC+8 当日是否已签到，未签到且开关打开时串行对
// 已启用且未排除的支持签到渠道执行签到，并持久化当日记录避免重复触发；
// 没有任何成功证据时不记日期，允许后续重试。
package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// DefaultAutoCheckinDelay 是启动后延迟多久再尝试自动签到。
const DefaultAutoCheckinDelay = 30 * time.Second

// DefaultAutoCheckinRetryDelay 是自动签到失败后的重试间隔。
const DefaultAutoCheckinRetryDelay = 30 * time.Minute

// autoCheckinDelayEnv 是覆盖启动延迟毫秒数的环境变量，0 为合法值（立刻执行）。
const autoCheckinDelayEnv = "DSH_JET_HUB_AUTO_CHECKIN_DELAY_MS"

// AutoCheckinChannel 是单个渠道的签到结果摘要。
type AutoCheckinChannel struct {
	Provider string `json:"provider"`
	Text     string `json:"text"`
}

// AutoCheckinDoc 是持久化的自动签到当日记录。
type AutoCheckinDoc struct {
	// LastDate 是上次成功处理自动签到的 UTC+8 日期（YYYY-MM-DD）。
	LastDate string `json:"lastDate"`
	// LastResult 是上次结果的中文摘要。
	LastResult string `json:"lastResult"`
	// LastAt 是上次成功处理的 Unix 毫秒时间。
	LastAt int64 `json:"lastAt"`
	// Channels 是逐渠道结果摘要。
	Channels []AutoCheckinChannel `json:"channels"`
}

// AutoCheckinOutcome 是单渠道自动签到的结果摘要。
type AutoCheckinOutcome struct {
	// Success 表示本渠道至少有一个账号领取成功或已领取，能证明今日已被处理。
	Success bool
	// Text 是面向用户的中文短摘要。
	Text string
}

// AutoCheckinOptions 配置自动签到调度器。
type AutoCheckinOptions struct {
	// StatePath 是当日记录 JSON 文件路径；为空时只保留在内存中。
	StatePath string
	// Delay 是启动后延迟；零值取环境变量 DSH_JET_HUB_AUTO_CHECKIN_DELAY_MS，否则 30 秒。
	Delay time.Duration
	// RetryDelay 是失败后的重试间隔；非正数取 30 分钟。
	RetryDelay time.Duration
	// Now 可注入时钟，缺省 time.Now。
	Now func() time.Time
	// Enabled 返回自动签到总开关（默认开启）。
	Enabled func() bool
	// Excluded 返回用户按渠道排除自动签到的列表。
	Excluded func() []string
	// ListProviders 返回候选渠道（调用方已按已启用与支持签到过滤）。
	ListProviders func(ctx context.Context) ([]string, error)
	// Claim 对单个渠道执行一次签到。
	Claim func(ctx context.Context, provider string) AutoCheckinOutcome
	// Log 可选日志回调。
	Log func(level, message string)
}

// AutoCheckinScheduler 是每日自动签到执行体。
type AutoCheckinScheduler struct {
	opts AutoCheckinOptions

	mu      sync.Mutex
	doc     AutoCheckinDoc
	loaded  bool
	running bool
	cancel  context.CancelFunc
	wg      sync.WaitGroup
}

// NewAutoCheckinScheduler 创建自动签到调度器。
func NewAutoCheckinScheduler(opts AutoCheckinOptions) *AutoCheckinScheduler {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.RetryDelay <= 0 {
		opts.RetryDelay = DefaultAutoCheckinRetryDelay
	}
	return &AutoCheckinScheduler{opts: opts}
}

// delay 解析生效的启动延迟：环境变量优先（0 合法），否则取 Options.Delay，最后默认 30 秒。
func (s *AutoCheckinScheduler) delay() time.Duration {
	if raw := strings.TrimSpace(os.Getenv(autoCheckinDelayEnv)); raw != "" {
		if ms, err := parseInt64(raw); err == nil && ms >= 0 {
			return time.Duration(ms) * time.Millisecond
		}
	}
	if s.opts.Delay > 0 {
		return s.opts.Delay
	}
	return DefaultAutoCheckinDelay
}

func parseInt64(raw string) (int64, error) {
	var value int64
	_, err := fmt.Sscanf(raw, "%d", &value)
	return value, err
}

// State 返回当前内存中的当日记录副本。
func (s *AutoCheckinScheduler) State() AutoCheckinDoc {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureLoadedLocked()
	out := s.doc
	out.Channels = append([]AutoCheckinChannel(nil), s.doc.Channels...)
	return out
}

func (s *AutoCheckinScheduler) ensureLoadedLocked() {
	if s.loaded {
		return
	}
	s.loaded = true
	s.doc = AutoCheckinDoc{}
	if s.opts.StatePath == "" {
		return
	}
	raw, err := os.ReadFile(s.opts.StatePath)
	if err != nil {
		return
	}
	var doc AutoCheckinDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return
	}
	s.doc = sanitizeAutoCheckinDoc(doc)
}

func sanitizeAutoCheckinDoc(doc AutoCheckinDoc) AutoCheckinDoc {
	out := AutoCheckinDoc{
		LastDate:   strings.TrimSpace(doc.LastDate),
		LastResult: strings.TrimSpace(doc.LastResult),
		LastAt:     doc.LastAt,
		Channels:   make([]AutoCheckinChannel, 0, len(doc.Channels)),
	}
	for _, ch := range doc.Channels {
		provider := strings.TrimSpace(ch.Provider)
		if provider == "" {
			continue
		}
		out.Channels = append(out.Channels, AutoCheckinChannel{Provider: provider, Text: ch.Text})
		if len(out.Channels) >= 24 {
			break
		}
	}
	return out
}

func (s *AutoCheckinScheduler) saveLocked() error {
	if s.opts.StatePath == "" {
		return nil
	}
	raw, err := json.MarshalIndent(s.doc, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.opts.StatePath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(s.opts.StatePath)+".*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Rename(name, s.opts.StatePath); err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}

func (s *AutoCheckinScheduler) log(level, msg string) {
	if s.opts.Log != nil {
		s.opts.Log(level, msg)
	}
}

// Start 启动延迟任务；调用立即返回，不阻塞 daemon 启动。重复调用幂等。
func (s *AutoCheckinScheduler) Start(ctx context.Context) {
	s.mu.Lock()
	if s.cancel != nil {
		s.mu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	s.mu.Unlock()

	delay := s.delay()
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-runCtx.Done():
			return
		case <-timer.C:
		}
		s.loop(runCtx)
	}()
}

// loop 首次尝试后按需在失败时继续重试，直到成功或上下文取消。
func (s *AutoCheckinScheduler) loop(ctx context.Context) {
	for {
		done, retry := s.runIfDue(ctx)
		if done || !retry || ctx.Err() != nil {
			return
		}
		timer := time.NewTimer(s.opts.RetryDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// Stop 取消尚未执行的任务并等待后台协程退出。
func (s *AutoCheckinScheduler) Stop() {
	s.mu.Lock()
	cancel := s.cancel
	s.cancel = nil
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.wg.Wait()
}

// RunIfDue 立即按开关与当日记录判断是否执行一轮；返回值 done 表示无需重试。
func (s *AutoCheckinScheduler) RunIfDue(ctx context.Context) (done bool, retry bool) {
	return s.runIfDue(ctx)
}

func (s *AutoCheckinScheduler) runIfDue(ctx context.Context) (done bool, retry bool) {
	if s.opts.Enabled != nil && !s.opts.Enabled() {
		return true, false
	}
	if s.opts.ListProviders == nil || s.opts.Claim == nil {
		return true, false
	}
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return false, false
	}
	s.ensureLoadedLocked()
	today := UTC8DateString(s.opts.Now())
	if s.doc.LastDate == today {
		s.mu.Unlock()
		return true, false
	}
	s.running = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.running = false
		s.mu.Unlock()
	}()

	providers, err := s.opts.ListProviders(ctx)
	if err != nil {
		s.log("warn", fmt.Sprintf("自动签到读取渠道列表失败，本次跳过: %v", err))
		return false, true
	}
	unique := make(map[string]struct{}, len(providers))
	ids := make([]string, 0, len(providers))
	for _, id := range providers {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, dup := unique[id]; dup {
			continue
		}
		unique[id] = struct{}{}
		ids = append(ids, id)
	}
	sort.Strings(ids)
	excluded := map[string]bool{}
	if s.opts.Excluded != nil {
		for _, id := range s.opts.Excluded() {
			excluded[strings.TrimSpace(id)] = true
		}
	}

	channels := make([]AutoCheckinChannel, 0, len(ids))
	successCount, failedCount, skippedCount := 0, 0, 0
	for _, provider := range ids {
		if ctx.Err() != nil {
			return false, false
		}
		if excluded[provider] {
			skippedCount++
			channels = append(channels, AutoCheckinChannel{Provider: provider, Text: "已关闭自动签到"})
			continue
		}
		outcome := s.opts.Claim(ctx, provider)
		text := strings.TrimSpace(outcome.Text)
		if text == "" {
			if outcome.Success {
				text = "签到完成"
			} else {
				text = "失败"
			}
		}
		channels = append(channels, AutoCheckinChannel{Provider: provider, Text: text})
		if outcome.Success {
			successCount++
		} else {
			failedCount++
		}
	}

	if successCount == 0 {
		s.log("warn", fmt.Sprintf("自动签到未记入今日（后续会重试）：%d 个渠道失败，%d 个跳过", failedCount, skippedCount))
		return false, true
	}
	summary := fmt.Sprintf("%d 个渠道成功", successCount)
	if failedCount > 0 {
		summary += fmt.Sprintf("，%d 个失败", failedCount)
	}
	if skippedCount > 0 {
		summary += fmt.Sprintf("，%d 个跳过", skippedCount)
	}
	s.mu.Lock()
	s.doc = AutoCheckinDoc{
		LastDate:   today,
		LastResult: summary,
		LastAt:     s.opts.Now().UnixMilli(),
		Channels:   channels,
	}
	err = s.saveLocked()
	s.mu.Unlock()
	if err != nil {
		s.log("warn", fmt.Sprintf("自动签到结果写入失败（今日可能重复触发一次）: %v", err))
	}
	s.log("info", fmt.Sprintf("自动签到完成（%s）：%s", today, summary))
	return true, false
}

// IsUnsupportedCheckin 判断错误文案是否表示渠道不支持每日签到。
func IsUnsupportedCheckin(message string) bool {
	return strings.Contains(message, "不支持每日签到") || strings.Contains(message, "unsupported provider")
}

// ErrAutoCheckinDisabled 保留给调用方判定自动签到被关闭的错误。
var ErrAutoCheckinDisabled = errors.New("自动签到已关闭")
