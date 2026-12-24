// Trae 上游错误分类与冷却表。
//
// 翻译自 JetHub（MIT License, Copyright (c) 2026 Jet）的 src/trae-errors.ts 与
// src/trae-cooldown-table.ts。
//
// # 两个入口，别混用
//
//   - `classifyHTTPError`（HTTP 层）：输入是**响应体原文** ⇒ 只能做子串匹配。
//     正文里恰好出现的数字 `1005` 不算证据，故 `hard-plan` 还要求 `plan` 关键词。
//   - `classifyStreamCode`（流内 `event:error`）：输入是**结构化码** ⇒ 码本身就是
//     证据，不要求 `plan`（`message` 常常是空串）。
//
// 两者分开是因为可信度不同：HTTP 响应体是自由文本，流内码是上游枚举值。曾经把
// `{code,message}` 序列化成 JSON 去喂文案表，于是「message 为空 ⇒ 判 none ⇒ 冷却
// 0ms ⇒ 下次选号立刻又选回同一个账号」，换号形同虚设。
//
// # 冷却时长按类别，不按统一值
//
// 错误类别的自然恢复周期差好几个量级：额度日配额要等到下次签到，频率类分钟级就
// 恢复。一律长冷却会白白损失多账号池的可用容量，一律短冷却则会让已耗尽的账号被
// 反复重试（用户看到的是「稍后再试」而问题永不消失）。
package trae

import (
	"net/http"
	"time"
)

// errorKind 是 Trae 上游错误的类别。
type errorKind string

const (
	// errorNone 表示成功（HTTP < 400 且无流内错误码）。
	errorNone errorKind = "none"
	// errorHardPlan 表示 Plan 权益不足（1005）→ 长冷却 12 小时。
	errorHardPlan errorKind = "hard-plan"
	// errorSoftRate 表示 429 软限流或频率超限（4011）→ 短冷却 60 秒。
	errorSoftRate errorKind = "soft-rate"
	// errorSessionDead 表示会话终止（令牌失效）→ 需重新登录，冷却无意义。
	errorSessionDead errorKind = "session-dead"
	// errorQuotaExceeded 表示额度超限（4008 ide_credits 耗尽）→ 24 小时。
	errorQuotaExceeded errorKind = "quota-exceeded"
	// errorNotFound 表示 404 → 短冷却 1 小时。
	errorNotFound errorKind = "not-found"
	// errorServer 表示 5xx 上游故障。
	errorServer errorKind = "server"
	// errorClient 表示其余 4xx / 业务错误。
	errorClient errorKind = "client"
)

// streamPayloadTooLargeCode 是流内「请求体过大」的错误码。
//
// 上游原文 `content is too large for AI to understand`，HTTP 仍是 200 ⇒ 只看状态码
// 会把它误判成「成功但没内容」。它与「模型不可调用」（4001）不可合并：后者换号与
// 压缩都无益，前者压缩或减少图片能救。
const streamPayloadTooLargeCode = 4006

// cooldownTable 是各类别的冷却时长，取值依据逐条见注释。
var cooldownTable = map[errorKind]time.Duration{
	// 额度耗尽：日配额（签到积分，余额 API 实测标「签到奖励/30 天到期」）⇒ 24 小时，
	// 覆盖到下次签到；上游响应没有可靠的重置字段，故改的是兜底值本身。
	errorQuotaExceeded: 24 * time.Hour,
	// Plan 权益不足：既有定义的长冷却 12 小时（与积分端点的 PlanLimit 同值）。
	errorHardPlan: 12 * time.Hour,
	// 频率超限：既有的短冷却 60 秒（频率类分钟级恢复，放大到小时级会白白损失容量）。
	errorSoftRate: time.Minute,
	// 404：可能是暂时性路由问题，按 1 小时兜底。
	errorNotFound: time.Hour,
	// 会话死亡：不靠冷却恢复（只能重登），记 0。
	errorSessionDead: 0,
	// 5xx：1 小时。
	errorServer: time.Hour,
	// 其余 4xx：1 小时。
	errorClient: time.Hour,
	// 成功：0。
	errorNone: 0,
}

// fallbackCooldown 是表外类别的兜底冷却（保守，与旧行为一致）。
const fallbackCooldown = time.Hour

// cooldownFor 返回该类别的冷却时长；未知类别回落 1 小时兜底。
func cooldownFor(kind errorKind) time.Duration {
	if value, ok := cooldownTable[kind]; ok {
		return value
	}
	return fallbackCooldown
}

// sessionDeadMarkers 是会话死亡文案标记（对齐参考实现的 `sessionDeadMarkers`）。
var sessionDeadMarkers = []string{
	"login", "token 失效", "token invalid", "session", "unauthorized", "401",
}

// planLimitMarkers 是 Plan 权益不足的文案标记（必须与 `plan` 关键词共现）。
var planLimitMarkers = []string{`"code":1005`, "1005"}

// quotaExceededMarkers 是额度超限的文案标记。
var quotaExceededMarkers = []string{"4008", `"code":4008`, "quota", "exceeded the quota"}

// streamErrorKinds 是流内结构化码 → 类别的唯一一张表。
//
// 这张表**同时**是「哪些流内错误值得换号」的唯一依据（见 `isRotatableStreamCode`）：
// 两处各写一份必然漂移。
var streamErrorKinds = map[int]errorKind{
	// 套餐权益不足 ⇒ 长冷却 12 小时（与积分端点的 PlanLimit 同值）。
	1005: errorHardPlan,
	// ide_credits 日配额耗尽 ⇒ 24 小时。
	4008: errorQuotaExceeded,
	// 频率超限 ⇒ 60 秒。
	4011: errorSoftRate,
}

// classifyHTTPError 按 HTTP 状态码 + 响应体原文判定错误类别。
//
// 判定顺序（对齐参考实现的文案表）：
//  1. body 含 1005 + plan → hard-plan
//  2. body 含 4008 或 quota 措辞 → quota-exceeded（**必须先于 4011**）
//  3. body 含 4011 → soft-rate
//  4. HTTP 401 → session-dead
//  5. HTTP 429 → soft-rate
//  6. HTTP 404 → not-found
//  7. >= 500 → server
//  8. >= 400 → client
//  9. 否则 none
//
// 第 2 步必须排在 4011 之前：网关会把多个错误码拼在同一个 msg 里，让较轻的类别
// 抢先命中会让一个已耗尽额度的账号在 60 秒后被反复重试。
func classifyHTTPError(status int, body string) errorKind {
	lower := toLowerASCII(body)

	for _, marker := range planLimitMarkers {
		if containsFold(body, marker) && containsFold(lower, "plan") {
			return errorHardPlan
		}
	}
	for _, marker := range quotaExceededMarkers {
		if containsFold(body, marker) {
			return errorQuotaExceeded
		}
	}
	if containsFold(body, "4011") {
		return errorSoftRate
	}
	if status == http.StatusUnauthorized {
		for _, marker := range sessionDeadMarkers {
			if containsFold(lower, marker) {
				return errorSessionDead
			}
		}
		return errorSessionDead
	}
	switch {
	case status == http.StatusTooManyRequests:
		return errorSoftRate
	case status == http.StatusNotFound:
		return errorNotFound
	case status >= 500:
		return errorServer
	case status >= 400:
		return errorClient
	default:
		return errorNone
	}
}

// classifyStreamCode 按流内 `event:error` 的**结构化码**判定类别（只查表，不猜文案）。
//
// 表外码返回 `errorNone` 与 false：调用方据此决定退回文案兜底，而不是把
// `{code,message}` 序列化成 JSON 喂文案表 —— 那个形态会让空 message 的 1005 判成
// `none`（冷却 0ms），换号形同虚设。
func classifyStreamCode(code int) (errorKind, bool) {
	kind, ok := streamErrorKinds[code]
	return kind, ok
}

// toLowerASCII 只对 ASCII 字母做小写转换（中文不受影响）。
func toLowerASCII(text string) string {
	buf := []byte(text)
	for i := 0; i < len(buf); i++ {
		if buf[i] >= 'A' && buf[i] <= 'Z' {
			buf[i] += 'a' - 'A'
		}
	}
	return string(buf)
}
