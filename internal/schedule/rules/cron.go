// 移植自 DeepSeek Harness（DSH）packages/util/time/src/cron.ts 与 schedule/schedule/src/domain.ts（MIT）。
// Copyright (c) 2026 DeepSeek

package rules

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

type fieldSpec struct {
	name      string
	low, high int
}

var cronSpecs = [...]fieldSpec{
	{"minute", 0, 59}, {"hour", 0, 23}, {"day-of-month", 1, 31}, {"month", 1, 12}, {"day-of-week", 0, 7},
}

var fieldElement = regexp.MustCompile(`^(?:\*|([0-9]+)(?:-([0-9]+))?)(?:/([0-9]+))?$`)

func (f fieldSpec) value(text string) (int, error) {
	n, err := strconv.Atoi(text)
	if err != nil || n < f.low || n > f.high {
		return 0, invalid("cron.expression %s field value %s is outside %d-%d.", f.name, text, f.low, f.high)
	}
	return n, nil
}

func (f fieldSpec) walk(first, last int, step int64) []int {
	var result []int
	for n := int64(first); n <= int64(last); n += step {
		if f.name == "day-of-week" && n == 7 {
			result = append(result, 0)
		} else {
			result = append(result, int(n))
		}
	}
	slices.Sort(result)
	return slices.Compact(result)
}

func (f fieldSpec) parse(text string) ([]int, error) {
	var result []int
	for _, part := range strings.Split(text, ",") {
		if part == "" {
			return nil, invalid("cron.expression %s field must not contain an empty list element.", f.name)
		}
		m := fieldElement.FindStringSubmatch(part)
		if m == nil || m[1] != "" && m[2] == "" && m[3] != "" {
			return nil, invalid("cron.expression %s field element %q must be *, a value, a-b, */n, a-b/n, or a comma-separated list of those.", f.name, part)
		}
		first, last := f.low, f.high
		var err error
		if m[1] != "" {
			first, err = f.value(m[1])
			if err != nil {
				return nil, err
			}
			last = first
			if m[2] != "" {
				last, err = f.value(m[2])
				if err != nil {
					return nil, err
				}
				if first > last {
					return nil, invalid("cron.expression %s field range %d-%d is inverted.", f.name, first, last)
				}
			}
		}
		step := int64(1)
		if m[3] != "" {
			step, err = strconv.ParseInt(m[3], 10, 64)
			if err != nil || step < 1 || step > maxSafe {
				return nil, invalid("cron.expression %s field step must be a positive integer.", f.name)
			}
		}
		result = append(result, f.walk(first, last, step)...)
	}
	slices.Sort(result)
	return slices.Compact(result), nil
}

func encodeValues(values []int) string {
	if len(values) == 1 {
		return strconv.Itoa(values[0])
	}
	step := values[1] - values[0]
	uniform := true
	for i := 2; i < len(values); i++ {
		if values[i]-values[i-1] != step {
			uniform = false
			break
		}
	}
	if uniform && step > 1 {
		return fmt.Sprintf("%d-%d/%d", values[0], values[len(values)-1], step)
	}
	var parts []string
	for i := 0; i < len(values); {
		start := values[i]
		for i++; i < len(values) && values[i] == values[i-1]+1; i++ {
		}
		part := strconv.Itoa(start)
		if end := values[i-1]; end != start {
			part += "-" + strconv.Itoa(end)
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, ",")
}

func (f fieldSpec) encode(values []int, star bool) string {
	if !star {
		return encodeValues(values)
	}
	// Vixie Cron 按字段首字符决定月日和星期的关系，规范化必须保留前导星号。
	var best []int
	bestStep := 0
	for step := 1; step <= f.high-f.low+1; step++ {
		walk := f.walk(f.low, f.high, int64(step))
		if len(walk) <= len(best) || slices.ContainsFunc(walk, func(n int) bool { return !slices.Contains(values, n) }) {
			continue
		}
		best, bestStep = walk, step
		if len(best) == len(values) {
			break
		}
	}
	if bestStep == 1 {
		return "*"
	}
	prefix := "*/" + strconv.Itoa(bestStep)
	var rest []int
	for _, value := range values {
		if !slices.Contains(best, value) {
			rest = append(rest, value)
		}
	}
	if len(rest) == 0 {
		return prefix
	}
	return prefix + "," + encodeValues(rest)
}

type calendar struct {
	times []time.Duration
	// weekly 采用 ISO 星期一至日 1..7，Cron 的星期日规范化为 0。
	weekdays, monthDays, months []int
	eitherDay                   bool
}

func parseCron(expr string) (calendar, string, error) {
	var c calendar
	if expr == "" || strings.TrimSpace(expr) != expr {
		return c, "", invalid("cron.expression must be a non-empty trimmed string.")
	}
	fields := strings.Fields(expr)
	if len(fields) != 5 {
		return c, "", invalid("cron.expression must contain exactly five whitespace-separated fields: minute hour day-of-month month day-of-week.")
	}
	var parsed [5][]int
	for i, spec := range cronSpecs {
		values, err := spec.parse(fields[i])
		if err != nil {
			return c, "", err
		}
		fields[i] = spec.encode(values, strings.HasPrefix(fields[i], "*"))
		parsed[i] = values
	}
	for _, h := range parsed[1] {
		for _, m := range parsed[0] {
			c.times = append(c.times, time.Duration(h*60+m)*time.Minute)
		}
	}
	c.monthDays, c.months, c.weekdays = parsed[2], parsed[3], parsed[4]
	c.eitherDay = fields[2][0] != '*' && fields[4][0] != '*'
	return c, strings.Join(fields, " "), nil
}

func isoDay(t time.Time) int { return (int(t.Weekday())+6)%7 + 1 }

func (c calendar) matches(day time.Time) bool {
	if c.months == nil {
		return c.weekdays == nil || slices.Contains(c.weekdays, isoDay(day))
	}
	dom := slices.Contains(c.monthDays, day.Day())
	dow := slices.Contains(c.weekdays, int(day.Weekday()))
	if c.eitherDay {
		return dom || dow
	}
	return dom && dow
}

// 公历每 400 年重复一次。UTC 上界以东仍可能落在本地 10000 年元旦。
const cycleYears = 400

func (c calendar) next(zone *time.Location, after int64, afterDate *time.Time) string {
	wall := wallTime(after, zone)
	date := midnight(wall)
	if afterDate != nil && !date.After(*afterDate) {
		date = afterDate.AddDate(0, 0, 1)
	}
	end := time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
	if horizon := date.AddDate(cycleYears, 0, 0); horizon.Before(end) {
		end = horizon
	}
	for !date.After(end) {
		if c.months != nil && !slices.Contains(c.months, int(date.Month())) {
			date = date.AddDate(0, 1, 1-date.Day())
			continue
		}
		if c.matches(date) {
			for _, clock := range c.times {
				candidate := date.Add(clock)
				if candidate.Before(wall) {
					continue
				}
				ms, ok := localInstant(candidate, zone)
				if ok && ms > after {
					return FormatInstant(ms)
				}
			}
		}
		date = date.AddDate(0, 0, 1)
	}
	return ""
}

func (c calendar) latest(zone *time.Location, saved, decision int64) int64 {
	// 跨日期变更线回拨时，已发生的本地日期可能比接受时的本地日期晚一天。
	date := midnight(time.UnixMilli(decision).UTC()).AddDate(0, 0, 1)
	floor := date.AddDate(-cycleYears, 0, 0)
dates:
	for !date.Before(floor) && date.UnixMilli()+2*dayMS > saved {
		if c.months != nil && !slices.Contains(c.months, int(date.Month())) {
			date = date.AddDate(0, 0, -date.Day())
			continue
		}
		if c.matches(date) {
			// 对每分钟触发的规则，整日尚未到期时只需核对首个有效时刻。
			for _, clock := range c.times {
				if first, ok := localInstant(date.Add(clock), zone); ok {
					if first > decision {
						date = date.AddDate(0, 0, -1)
						continue dates
					}
					break
				}
			}
			for i := len(c.times) - 1; i >= 0; i-- {
				wall := date.Add(c.times[i])
				if ms, ok := localInstant(wall, zone); ok && ms <= decision {
					return max(saved, ms)
				}
			}
		}
		date = date.AddDate(0, 0, -1)
	}
	return saved
}
