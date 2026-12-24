// 移植自 DeepSeek Harness（DSH）packages/util/time/src/rrule.ts（MIT）。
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

var (
	startPattern   = regexp.MustCompile(`^DTSTART(?::([0-9]{8}T[0-9]{6})Z|;TZID=([^:;]+):([0-9]{8}T[0-9]{6}))$`)
	untilPattern   = regexp.MustCompile(`^[0-9]{8}T[0-9]{6}Z$`)
	weekdayPattern = regexp.MustCompile(`^([+-]?(?:[1-9]|[1-4][0-9]|5[0-3]))?(MO|TU|WE|TH|FR|SA|SU)$`)
	weekdays       = []string{"MO", "TU", "WE", "TH", "FR", "SA", "SU"}
	frequencies    = []string{"MINUTELY", "HOURLY", "DAILY", "WEEKLY", "MONTHLY", "YEARLY"}
	listRanges     = []fieldSpec{
		{"BYSECOND", 0, 59}, {"BYMINUTE", 0, 59}, {"BYHOUR", 0, 23}, {"BYMONTHDAY", -31, 31},
		{"BYYEARDAY", -366, 366}, {"BYWEEKNO", -53, 53}, {"BYMONTH", 1, 12}, {"BYSETPOS", -366, 366},
	}
)

const supportedParts = "FREQ, INTERVAL, COUNT, UNTIL, WKST, BYSECOND, BYMINUTE, BYHOUR, BYDAY, BYMONTHDAY, BYYEARDAY, BYWEEKNO, BYMONTH, BYSETPOS"

type weekdaySelector struct {
	day, ordinal int
}

type recurrence struct {
	zone *time.Location
	// DTSTART 保存本地日历字段，UNTIL 则是包含在内的 UTC 毫秒上界。
	start            time.Time
	limit            int64
	frequency        string
	interval         int64
	count, weekStart int
	lists            map[string][]int
	days             []weekdaySelector
	times            []time.Duration
}

func basicTime(field, text string) (time.Time, error) {
	t, err := time.Parse("20060102T150405", text)
	if err != nil || t.Year() < 100 {
		return time.Time{}, invalid("%s must be a real calendar date and time in years 0100 through 9999.", field)
	}
	return t, nil
}

func parseRRule(text string, strict bool) (*recurrence, string, error) {
	var lines []string
	for line := range strings.Lines(text) {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "DTSTART") || !strings.HasPrefix(lines[1], "RRULE:") {
		return nil, "", invalid("rrule must contain one DTSTART line followed by one RRULE line.")
	}
	m := startPattern.FindStringSubmatch(lines[0])
	if m == nil {
		return nil, "", invalid("DTSTART must use UTC with Z or a local date-time with an explicit TZID.")
	}
	r := &recurrence{zone: time.UTC, limit: maxInstant, interval: 1, weekStart: 1, lists: make(map[string][]int)}
	start := m[1]
	var err error
	if m[2] != "" {
		r.zone, err = loadZone(m[2])
		if err != nil {
			return nil, "", fail("invalid_time_zone", "TZID must be UTC or a valid IANA Area/Location name.")
		}
		start = m[3]
	}
	r.start, err = basicTime("DTSTART", start)
	if err != nil {
		return nil, "", err
	}
	if _, ok := localInstant(r.start, r.zone); !ok {
		return nil, "", invalid("DTSTART must be a real local date and time in its time zone.")
	}
	parts := make(map[string]string)
	supported := strings.Split(supportedParts, ", ")
	for field := range strings.SplitSeq(strings.TrimPrefix(lines[1], "RRULE:"), ";") {
		name, value, _ := strings.Cut(field, "=")
		if name == "" || value == "" || parts[name] != "" {
			return nil, "", invalid("RRULE fields must be non-empty and unique.")
		}
		if !slices.Contains(supported, name) {
			return nil, "", invalid("RRULE supports only %s.", supportedParts)
		}
		parts[name] = value
	}
	if err := r.readParts(parts); err != nil {
		return nil, "", err
	}
	if err := r.validate(parts); err != nil {
		return nil, "", err
	}
	r.startDefaults()
	if err := r.checkCost(strict); err != nil {
		return nil, "", err
	}
	// 表达式保留原始 TZID 和字段顺序，展开默认值只影响求值。
	return r, strings.Join(lines, "\n"), nil
}

func (r *recurrence) readParts(parts map[string]string) error {
	r.frequency = parts["FREQ"]
	if r.frequency == "" {
		return invalid("RRULE must contain FREQ.")
	}
	if r.frequency == "SECONDLY" {
		return fail("frequency_too_high", "FREQ=SECONDLY is not supported; occurrences must be at least 60 seconds apart.")
	}
	if !slices.Contains(frequencies, r.frequency) {
		return invalid("FREQ must be MINUTELY, HOURLY, DAILY, WEEKLY, MONTHLY, or YEARLY.")
	}
	if text, ok := parts["INTERVAL"]; ok {
		n, err := strconv.ParseUint(text, 10, 64)
		if err != nil || n < 1 || n > maxSafe {
			return invalid("INTERVAL must be a positive safe integer.")
		}
		r.interval = int64(n)
	}
	if text, ok := parts["COUNT"]; ok {
		n, err := strconv.ParseUint(text, 10, 64)
		if err != nil || n < 1 || n > 1000 {
			return invalid("COUNT must be an integer from 1 to 1000; use UNTIL for a longer finite recurrence.")
		}
		r.count = int(n)
	}
	if text, ok := parts["UNTIL"]; ok {
		if !untilPattern.MatchString(text) {
			return invalid("UNTIL must be an absolute UTC date-time ending in Z.")
		}
		t, err := basicTime("UNTIL", text[:15])
		if err != nil {
			return err
		}
		r.limit = t.UnixMilli()
	}
	if text, ok := parts["WKST"]; ok {
		r.weekStart = slices.Index(weekdays, text) + 1
		if r.weekStart == 0 {
			return invalid("WKST must be MO, TU, WE, TH, FR, SA, or SU.")
		}
	}
	for _, spec := range listRanges {
		raw, ok := parts[spec.name]
		if !ok {
			continue
		}
		var values []int
		for item := range strings.SplitSeq(raw, ",") {
			n, err := strconv.Atoi(item)
			if err != nil || n < spec.low || n > spec.high || spec.low < 0 && n == 0 || spec.low >= 0 && (item[0] == '+' || item[0] == '-') {
				suffix := ""
				if spec.low < 0 {
					suffix = ", excluding 0"
				}
				return invalid("%s values must be integers from %d to %d%s.", spec.name, spec.low, spec.high, suffix)
			}
			values = append(values, n)
		}
		slices.Sort(values)
		if len(slices.Compact(values)) != len(values) {
			return invalid("%s values must be unique.", spec.name)
		}
		r.lists[spec.name] = values
	}
	if text, ok := parts["BYDAY"]; ok {
		for item := range strings.SplitSeq(text, ",") {
			m := weekdayPattern.FindStringSubmatch(item)
			if m == nil {
				return invalid("BYDAY contains an invalid weekday selector.")
			}
			ordinal, _ := strconv.Atoi(m[1])
			day := weekdaySelector{slices.Index(weekdays, m[2]) + 1, ordinal}
			if slices.Contains(r.days, day) {
				return invalid("BYDAY values must be unique.")
			}
			r.days = append(r.days, day)
		}
	}
	return nil
}

func (r *recurrence) validate(parts map[string]string) error {
	if r.count > 0 && parts["UNTIL"] != "" {
		return invalid("RRULE must not contain both COUNT and UNTIL.")
	}
	if len(r.lists["BYSECOND"]) > 1 {
		return fail("frequency_too_high", "BYSECOND must contain one value; occurrences must be at least 60 seconds apart.")
	}
	freq := r.frequency
	if (freq == "MINUTELY" || freq == "HOURLY") && (len(r.lists) > 0 || len(r.days) > 0) {
		return invalid("FREQ=%s does not support BY rule parts; use FREQ=DAILY or FREQ=WEEKLY with BYHOUR and BYMINUTE.", freq)
	}
	for _, key := range []string{"BYWEEKNO", "BYYEARDAY"} {
		if r.lists[key] != nil && freq != "YEARLY" {
			return invalid("%s requires FREQ=YEARLY.", key)
		}
	}
	if r.lists["BYMONTHDAY"] != nil && freq != "MONTHLY" && freq != "YEARLY" {
		return invalid("BYMONTHDAY requires FREQ=MONTHLY or FREQ=YEARLY.")
	}
	if slices.ContainsFunc(r.days, func(d weekdaySelector) bool { return d.ordinal != 0 }) {
		if freq != "MONTHLY" && freq != "YEARLY" {
			return invalid("BYDAY ordinals require FREQ=MONTHLY or FREQ=YEARLY.")
		}
		if r.lists["BYWEEKNO"] != nil {
			return invalid("BYDAY ordinals cannot be combined with BYWEEKNO.")
		}
	}
	if r.lists["BYSETPOS"] != nil && len(r.lists) == 1 && len(r.days) == 0 {
		return invalid("BYSETPOS requires another BY rule part.")
	}
	return nil
}

func (r *recurrence) startDefaults() {
	if r.frequency == "MINUTELY" || r.frequency == "HOURLY" {
		return
	}
	l := r.lists
	for key, n := range map[string]int{"BYHOUR": r.start.Hour(), "BYMINUTE": r.start.Minute(), "BYSECOND": r.start.Second()} {
		if l[key] == nil {
			l[key] = []int{n}
		}
	}
	for _, h := range l["BYHOUR"] {
		for _, m := range l["BYMINUTE"] {
			r.times = append(r.times, time.Duration(h*3600+m*60+l["BYSECOND"][0])*time.Second)
		}
	}
	if len(r.days) > 0 || l["BYMONTHDAY"] != nil || l["BYYEARDAY"] != nil || l["BYWEEKNO"] != nil {
		return
	}
	switch r.frequency {
	case "WEEKLY":
		r.days = []weekdaySelector{{day: isoDay(r.start)}}
	case "MONTHLY", "YEARLY":
		l["BYMONTHDAY"] = []int{r.start.Day()}
		if r.frequency == "YEARLY" && l["BYMONTH"] == nil {
			l["BYMONTH"] = []int{int(r.start.Month())}
		}
	}
}

// DSH 以单个周期展开前的候选上界限制计算量，不能用 BYSETPOS 筛选后的数量抵扣。
func (r *recurrence) periodDays() int {
	size := func(key string) int {
		if n := len(r.lists[key]); n > 0 {
			return n
		}
		return 366
	}
	byDay := func(perWeekday int) int {
		if len(r.days) == 0 {
			return 366
		}
		total := 0
		for _, d := range r.days {
			if d.ordinal == 0 {
				total += perWeekday
			} else {
				total++
			}
		}
		return total
	}
	switch r.frequency {
	case "WEEKLY":
		return min(7, byDay(1))
	case "MONTHLY":
		return min(31, size("BYMONTHDAY"), byDay(5))
	case "YEARLY":
		if months := len(r.lists["BYMONTH"]); months > 0 {
			return min(31*months, size("BYYEARDAY"), months*size("BYMONTHDAY"), 9*size("BYWEEKNO"), months*byDay(5))
		}
		return min(366, size("BYYEARDAY"), 12*size("BYMONTHDAY"), 9*size("BYWEEKNO"), byDay(53))
	default:
		return 1
	}
}

func (r *recurrence) checkCost(strict bool) error {
	candidates := r.periodDays() * max(1, len(r.times))
	if candidates > 10080 {
		return fail("frequency_too_high", fmt.Sprintf("One FREQ period of this RRULE can contain up to %d occurrences; the limit is 10080.", candidates))
	}
	positions := r.lists["BYSETPOS"]
	if strict && candidates == 1 && len(positions) > 0 {
		return invalid("BYSETPOS has no effect because one FREQ=%s period of this RRULE contains at most 1 occurrence. "+
			"BYSETPOS selects among the occurrences of one period; for example, "+
			"FREQ=MONTHLY;BYDAY=MO,TU,WE,TH,FR;BYSETPOS=-1 selects the last weekday of each month.", r.frequency)
	}
	if len(positions) > 31 {
		return invalid("BYSETPOS must contain at most 31 values.")
	}
	for _, pos := range positions {
		if pos > candidates || pos < -candidates {
			return invalid("BYSETPOS values must be from 1 to %d or from -%d to -1; one FREQ period of this RRULE contains at most %d occurrences.", candidates, candidates, candidates)
		}
	}
	return nil
}
