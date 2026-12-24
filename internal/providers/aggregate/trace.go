// 聚合派发的排障追踪日志：把「候选重算 / 占用重排 / 逐候选尝试与失败」写到
// <数据根>/logs/aggregate-trace.log（一行一条 JSON）。
//
// 翻译/借鉴自 JetHub（MIT License, Copyright (c) 2026 Jet）的 src/aggregate-trace.ts
// 与 aggregate-adapter.ts 各 trace(...) 调用点。
//
// # 为什么需要
//
// 聚合把请求从某渠道切走时，账本只记录「调用成功的渠道」，记不到「谁被剔除、为什么」：
// 候选折算失败 ⇒ UNUSABLE、账号池判不可用、占用重排、失败切换，四条路径对外表现相同。
// daemon 日志的位置对用户不可见，故自带一份固定位置的文件。
//
// # 约束
//
//   - 绝不影响推理：落盘与滚动都在单独的写盘 goroutine 里完成，队列满了直接丢弃当前这条，
//     任何错误一律静默吞掉；
//   - 不含任何凭据：只写 provider / 模型 id / 账号 id / 错误文案，且错误文案必须过 redact。
//     这是 JetHub 明文写下的硬性要求，理由是本文件落在数据根下的固定路径、会被整段拷进
//     排障对话：上游错误原文常见回显 Bearer token、API key 或带签名的 URL，一旦落盘，
//     追踪就从排障工具变成泄漏面，且写出去的内容无法回收；
//   - 有封顶：超过 TraceMaxBytes 就把旧文件改名为 .old（只留一份），不无限增长。
package aggregate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/paths"
)

// TraceMaxBytes 是追踪日志单文件封顶字节数（对照 JetHub aggregate-trace.ts:26 的
// TRACE_MAX_BYTES）：超过后把旧文件滚动为 .old，只留一份。
const TraceMaxBytes = 2 * 1024 * 1024

// traceQueueSize 是等待写盘的追踪行数上限：写盘慢于推理时丢追踪，绝不反压推理路径。
const traceQueueSize = 256

// redactMaxRunes 是脱敏后的最大长度（对照 JetHub aggregate-trace.ts:40 的 slice(0, 300)）。
const redactMaxRunes = 300

// redactSecretPattern 匹配疑似凭据的长串：≥24 位的字母数字与 -_. 连续串。
var redactSecretPattern = regexp.MustCompile(`[A-Za-z0-9_.\-]{24,}`)

// redact 遮蔽疑似凭据的长串（≥24 位的字母数字/`-_.`）并截断到 300 字
// （对照 JetHub aggregate-trace.ts:30-41）。
// 追踪是排障工具，不能成为泄漏面：凡写进追踪的错误文本、URL、报文片段都必须先过它。
// 脱敏失败时返回空串而不是原文——宁可丢一条排障信息，也不让凭据随原文落盘。
func redact(text string) (out string) {
	defer func() {
		if recover() != nil {
			out = ""
		}
	}()
	masked := redactSecretPattern.ReplaceAllString(text, "***")
	if runes := []rune(masked); len(runes) > redactMaxRunes {
		return string(runes[:redactMaxRunes])
	}
	return masked
}

// traceExpiry 把毫秒时间戳（或哨兵）转成可读串（对照 JetHub aggregate-trace.ts:29-36）：
// NEVER / UNUSABLE / 本地时间。哨兵语义与 engine.go 里定下的口径一致：
// ExpiryNever 是「可用但无临期额度」，ExpiryUnusable 是「本次不可用」。
func traceExpiry(expiry int64) string {
	switch expiry {
	case ExpiryNever:
		return "NEVER"
	case ExpiryUnusable:
		return "UNUSABLE"
	}
	if expiry <= 0 {
		// 未知（ExpiryUnknown=0）按原值写出，对应 JetHub 对非有限值取 String(expiry)。
		return strconv.FormatInt(expiry, 10)
	}
	return time.UnixMilli(expiry).Local().Format("2006-01-02 15:04")
}

// tracePath 返回追踪日志路径：数据根下 logs 目录（对照 JetHub 的
// <home>/.dsh/jet-hub/aggregate-trace.log，本项目落在 paths.Home() 的 logs 子目录）。
func tracePath() string { return filepath.Join(paths.LogsDir(), "aggregate-trace.log") }

var (
	traceStartOnce sync.Once
	traceQueue     chan string
)

// traceEvent 追加一条追踪记录（对照 JetHub aggregate-trace.ts:67-77 的 trace）。
// event 取 JetHub 的九类事件名：arrange / unavailable / probe / probe-error / rank /
// attempt / fail / retry / retry-exhausted；data 只放可序列化的原始值。
// 本函数永不抛错、永不阻塞：它跑在推理路径上。
func traceEvent(event string, data map[string]any) {
	defer func() { _ = recover() }()
	line, err := json.Marshal(map[string]any{
		"at":    time.Now().Format("15:04:05.000"),
		"event": event,
		"data":  data,
	})
	if err != nil {
		return
	}
	traceStartOnce.Do(func() {
		traceQueue = make(chan string, traceQueueSize)
		go traceWriter(traceQueue)
	})
	select {
	case traceQueue <- string(line):
	default:
		// 队列已满：丢弃当前这条，排障日志不得反压推理。
	}
}

// traceWriter 是唯一的写盘方：串行追加与滚动，避免多路并发写同一文件互相破坏。
// 单行写盘 panic 也不得让写盘协程退出（否则队列填满后追踪永久失效）。
func traceWriter(queue <-chan string) {
	for line := range queue {
		func(l string) {
			defer func() { _ = recover() }()
			appendTraceLine(l)
		}(line)
	}
}

// appendTraceLine 把一行 JSON 追加到追踪文件。超过封顶先把旧文件改名为 .old 再重新写；
// 建立目录、改名、打开、写入的全部失败都静默吞掉（排障日志不得影响推理）。
func appendTraceLine(line string) {
	path := tracePath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return
	}
	if info, err := os.Stat(path); err == nil && info.Size() > TraceMaxBytes {
		_ = os.Rename(path, path+".old")
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.WriteString(line + "\n")
}

// TraceRoute 把一次路由的完整追踪写入排障日志，供装配处接在 Options.OnTrace 上。
// 九类事件记录选路过程，本函数补上路由级结果摘要（含每一跳的失败原因）；
// 所有错误文本先过 redact，落盘失败静默吞掉。回调在 recordTrace 里被调用，
// traceEvent 本身非阻塞。
func TraceRoute(trace RouteTrace) {
	entries := make([]map[string]any, 0, len(trace.Entries))
	for _, entry := range trace.Entries {
		entries = append(entries, map[string]any{
			"attempt":     entry.Attempt,
			"provider":    entry.Provider,
			"model":       entry.Model,
			"accountId":   entry.AccountID,
			"at":          entry.At,
			"durationMs":  entry.DurationMs,
			"error":       redact(entry.Err),
			"recoverable": entry.Recoverable,
		})
	}
	traceEvent("route", map[string]any{
		"requested":    trace.Requested,
		"logicalModel": trace.LogicalModel,
		"provider":     trace.Provider,
		"model":        trace.Model,
		"accountId":    trace.AccountID,
		"startedAt":    trace.StartedAt,
		"durationMs":   trace.DurationMs,
		"error":        redact(trace.Err),
		"entries":      entries,
	})
}
