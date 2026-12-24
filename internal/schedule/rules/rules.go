// 移植自 DeepSeek Harness（DSH）packages/schedule/schedule/src/domain.ts、types.ts、update.ts 与 util/time/src/recurrence.ts（MIT）。
// Copyright (c) 2026 DeepSeek

package rules

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"
)

// DSH 的秒数和毫秒时间戳受 JavaScript 安全整数范围限制。
const maxSafe = 1<<53 - 1
const MinEveryIntervalSeconds = 60

type Error struct {
	Code    string
	Message string
}

func (e *Error) Error() string { return e.Message }

func fail(code, detail string) error { return &Error{code, detail} }
func invalid(format string, args ...any) error {
	return fail("invalid_rule", fmt.Sprintf(format, args...))
}

// Rule 仅通过 Parse 或 ParseStored 构造，不持有调度进度。所有时间参数均为 Unix 毫秒。
type Rule struct {
	kind     string
	timing   json.RawMessage
	zone     *time.Location
	seconds  int64
	at       int64
	calendar calendar
	rr       *recurrence
}

func (r *Rule) Kind() string            { return r.kind }
func (r *Rule) TimeZone() string        { return r.zone.String() }
func (r *Rule) Timing() json.RawMessage { return slices.Clone(r.timing) }
func (r *Rule) Recurring() bool         { return r.kind != "at" && r.kind != "after" }

func (r *Rule) FormatLocalTime(ms int64) string {
	return time.UnixMilli(ms).In(r.zone).Format("2006-01-02T15:04:05-07:00")
}

func exactKeys(obj map[string]any, keys ...string) bool {
	if len(obj) != len(keys) {
		return false
	}
	for _, k := range keys {
		if _, ok := obj[k]; !ok {
			return false
		}
	}
	return true
}

func safeInteger(value any) (int64, bool) {
	n, ok := value.(float64)
	return int64(n), ok && n >= -maxSafe && n <= maxSafe && float64(int64(n)) == n
}

type parseMode int

const (
	authorRule parseMode = iota
	compareRule
	storedRule
)

// Parse 接收新建或变更的 DSH ScheduleTiming 对象，包含 kind 和对应的单个选择器。
func Parse(timing []byte) (*Rule, error) { return parse(timing, authorRule) }

// Normalize 仅供编辑时比较规则，未变更的旧 RRULE 不触发新建校验，也不移动已保存的目标。
func Normalize(timing []byte) (json.RawMessage, error) {
	r, err := parse(timing, compareRule)
	if err != nil {
		return nil, err
	}
	return r.timing, nil
}

// ParseStored 读取已规范化的 Timing，兼容旧任务中无实际筛选效果的 BYSETPOS。
func ParseStored(timing []byte) (*Rule, error) {
	r, err := parse(timing, storedRule)
	if err != nil {
		return nil, fail("corrupt_schedule_log", err.Error())
	}
	return r, nil
}

func parse(timing []byte, mode parseMode) (*Rule, error) {
	stored := mode == storedRule
	var obj map[string]any
	if err := json.Unmarshal(timing, &obj); err != nil {
		return nil, invalid("Invalid schedule timing.")
	}
	kind, _ := obj["kind"].(string)
	key := kind
	if kind == "every" || kind == "after" {
		key += "_seconds"
	}
	if !exactKeys(obj, "kind", key) {
		return nil, invalid("timing must contain exactly kind and its matching selector.")
	}
	r := &Rule{kind: kind, zone: time.UTC}
	value := obj[key]
	switch kind {
	case "at":
		ms, err := parseAt(value)
		if err != nil {
			return nil, err
		}
		r.at = ms
		if stored && (FormatInstant(ms) == "" || value != FormatInstant(ms)) {
			return nil, invalid("Stored at must be a canonical UTC instant.")
		}
		if validInstant(ms) {
			obj[key] = FormatInstant(ms)
		}
	case "after", "every":
		n, ok := safeInteger(value)
		if kind == "after" && (!ok || n <= 0) {
			return nil, invalid("after_seconds must be a positive safe integer.")
		}
		if !ok {
			return nil, invalid("every_seconds must be a safe integer.")
		}
		if kind == "every" && n < MinEveryIntervalSeconds {
			return nil, fail("frequency_too_high", "every_seconds must be at least 60.")
		}
		if stored && kind == "every" && n > maxSafe/1000 {
			return nil, invalid("every interval milliseconds must be a positive safe integer")
		}
		r.seconds = n
	case "daily", "weekly", "cron":
		input, _ := value.(map[string]any)
		if err := r.parseCalendar(input, stored); err != nil {
			return nil, err
		}
	case "rrule":
		text, _ := value.(string)
		rr, normalized, err := parseRRule(text, mode == authorRule)
		if err != nil {
			return nil, err
		}
		if stored && text != normalized {
			return nil, invalid("schedule rrule must be normalized")
		}
		r.rr = rr
		r.zone = rr.zone
		obj[key] = normalized
	default:
		return nil, invalid("timing must contain exactly kind and its matching selector.")
	}
	normalized, err := json.Marshal(obj)
	if err != nil {
		return nil, err
	}
	r.timing = normalized
	return r, nil
}

func (r *Rule) parseCalendar(v map[string]any, stored bool) error {
	keys := []string{"time", "time_zone"}
	if r.kind == "weekly" {
		keys = append(keys, "weekdays")
	}
	if r.kind == "cron" {
		keys[0] = "expression"
	}
	text, ok := v[keys[0]].(string)
	if !ok || !exactKeys(v, keys...) {
		switch r.kind {
		case "cron":
			return invalid("cron must contain exactly expression and time_zone, with a five-field cron expression.")
		case "weekly":
			return invalid("weekly must contain exactly time, time_zone, and weekdays, with time HH:mm:ss and optional 1-3 fractional digits.")
		default:
			return invalid("daily must contain exactly time and time_zone, with time HH:mm:ss and optional 1-3 fractional digits.")
		}
	}
	name, ok := v["time_zone"].(string)
	if !ok {
		return fail("invalid_time_zone", "time_zone must be a string.")
	}
	var normalized string
	if r.kind == "cron" {
		c, expr, err := parseCron(text)
		if err != nil {
			return err
		}
		r.calendar = c
		normalized = expr
	} else {
		t, err := time.Parse(time.TimeOnly, text)
		if err != nil || !clockPattern.MatchString(text) {
			return invalid("%s.time must use HH:mm:ss with optional 1-3 fractional digits, without leap seconds or 24:00.", r.kind)
		}
		normalized = t.Format(clockLayout)
		r.calendar.times = []time.Duration{t.Sub(midnight(t))}
	}
	if stored && normalized != text {
		return invalid("Stored %s must be normalized.", keys[0])
	}
	v[keys[0]] = normalized
	zone, err := loadZone(name)
	if err != nil {
		return err
	}
	r.zone = zone
	if !stored {
		v["time_zone"] = zone.String()
	}
	if r.kind == "weekly" {
		days, _ := v["weekdays"].([]any)
		if len(days) == 0 {
			return invalid("weekly.weekdays must be a non-empty array of ISO weekday numbers.")
		}
		var sorted []int
		for _, raw := range days {
			d, ok := safeInteger(raw)
			if !ok || d < 1 || d > 7 {
				return invalid("Each weekly.weekdays entry must be an integer from 1 (Monday) through 7 (Sunday).")
			}
			if slices.Contains(sorted, int(d)) {
				return invalid("weekly.weekdays must not repeat weekday %d.", d)
			}
			sorted = append(sorted, int(d))
		}
		if stored && !slices.IsSorted(sorted) {
			return invalid("weekly weekdays must be normalized to unique ascending ISO weekday numbers")
		}
		slices.Sort(sorted)
		v["weekdays"] = sorted
		r.calendar.weekdays = sorted
	}
	return nil
}

// First 只用于创建或重新起算，要求首个目标严格晚于 nowMS。
func (r *Rule) First(nowMS int64) (string, error) {
	target := r.at
	switch r.kind {
	case "at", "after", "every":
		if nowMS < -maxSafe || nowMS > maxSafe || r.seconds > maxSafe/1000 {
			return "", rangeError()
		}
		if r.kind != "at" {
			target = nowMS + r.seconds*1000
		}
		if !validInstant(target) {
			return "", rangeError()
		}
		if target <= nowMS {
			return "", fail("not_future", "The scheduled time must be strictly in the future.")
		}
		return FormatInstant(target), nil
	case "rrule":
		if !validInstant(nowMS) {
			return "", fail("time_out_of_range", "The recurrence reference time is outside the supported range.")
		}
		_, next := r.rr.window(nowMS, false)
		if next == "" {
			return "", fail("not_future", "rrule must contain an occurrence strictly in the future.")
		}
		return next, nil
	default:
		if !validInstant(nowMS) {
			selector := map[string]string{"daily": "Daily", "weekly": "Weekly", "cron": "Cron"}[r.kind]
			return "", fail("time_out_of_range", selector+" creation time must be a representable four-digit-year UTC instant.")
		}
		next := r.calendar.next(r.zone, nowMS, nil)
		if next == "" {
			return "", fail("time_out_of_range", fmt.Sprintf("No future %s occurrence is representable as a four-digit-year UTC instant.", r.kind))
		}
		return next, nil
	}
}

func rangeError() error {
	return fail("time_out_of_range", "The scheduled time must be representable as a four-digit-year RFC 3339 UTC instant.")
}

type Occurrence struct {
	OccurrenceAt string `json:"occurrenceAt"`
	// 空串表示规则耗尽，不能再从当前时间重新起算。
	NextScheduledAt string `json:"nextScheduledAt,omitempty"`
}

// Resolve 以已保存的目标为下界，返回截至接受时刻的最后一次和严格晚于它的下一次。
func (r *Rule) Resolve(scheduledAt string, acceptedMS int64) (Occurrence, error) {
	saved, err := ParseInstant(scheduledAt)
	if err != nil {
		return Occurrence{}, err
	}
	if !validInstant(acceptedMS) {
		return Occurrence{}, fail("corrupt_schedule_log", r.kind+" acceptedAt must be a representable four-digit-year instant")
	}
	if acceptedMS < saved {
		return Occurrence{}, fail("corrupt_schedule_log", r.kind+" dispatch cannot precede the active scheduledAt")
	}
	latest := saved
	var next string
	switch r.kind {
	case "every":
		if r.seconds > maxSafe/1000 {
			return Occurrence{}, fail("corrupt_schedule_log", "every interval milliseconds must be a positive safe integer")
		}
		step := r.seconds * 1000
		latest = saved + (acceptedMS-saved)/step*step
		next = FormatInstant(latest + step)
	case "daily", "weekly", "cron":
		latest = r.calendar.latest(r.zone, saved, acceptedMS)
		var afterDate *time.Time
		if r.kind != "cron" {
			// 时区数据变化可能使已保存目标提前，同一本地日期仍只允许一次。
			date := midnight(wallTime(latest, r.zone))
			afterDate = &date
		}
		next = r.calendar.next(r.zone, acceptedMS, afterDate)
	case "rrule":
		latest, next = r.rr.window(acceptedMS, true)
		latest = max(saved, latest)
	}
	return Occurrence{OccurrenceAt: FormatInstant(latest), NextScheduledAt: next}, nil
}
