// 移植自 DeepSeek Harness（DSH）packages/util/time/src/rrule.ts（MIT）。
// Copyright (c) 2026 DeepSeek

package rules

import (
	"slices"
	"time"
)

func weekStart(date time.Time, first int) time.Time {
	return date.AddDate(0, 0, -((isoDay(date) - first + 7) % 7))
}

// RFC 5545 以至少含四个新年日期的周为第一周，周界由 WKST 决定。
func weekNumber(date time.Time, first int) (int, int) {
	fourth := weekStart(date, first).AddDate(0, 0, 3)
	jan4 := time.Date(fourth.Year(), 1, 4, 0, 0, 0, 0, time.UTC)
	start := weekStart(jan4, first)
	end := weekStart(jan4.AddDate(1, 0, 0), first)
	const weekMS = 7 * dayMS
	return int((fourth.UnixMilli()-start.UnixMilli())/weekMS) + 1, int((end.UnixMilli() - start.UnixMilli()) / weekMS)
}

func selected(numbers []int, day, total int) bool {
	return len(numbers) == 0 || slices.Contains(numbers, day) || slices.Contains(numbers, day-total-1)
}

func (r *recurrence) matches(date time.Time) bool {
	l := r.lists
	if months := l["BYMONTH"]; months != nil && !slices.Contains(months, int(date.Month())) {
		return false
	}
	if len(r.days) == 0 && l["BYMONTHDAY"] == nil && l["BYYEARDAY"] == nil && l["BYWEEKNO"] == nil {
		return true
	}
	yearDays := time.Date(date.Year(), 12, 31, 0, 0, 0, 0, time.UTC).YearDay()
	monthDays := time.Date(date.Year(), date.Month()+1, 0, 0, 0, 0, 0, time.UTC).Day()
	if !selected(l["BYMONTHDAY"], date.Day(), monthDays) || !selected(l["BYYEARDAY"], date.YearDay(), yearDays) {
		return false
	}
	if weeks := l["BYWEEKNO"]; weeks != nil {
		week, total := weekNumber(date, r.weekStart)
		if !selected(weeks, week, total) {
			return false
		}
	}
	if len(r.days) == 0 {
		return true
	}
	day, total := date.Day(), monthDays
	if r.frequency == "YEARLY" && l["BYMONTH"] == nil {
		day, total = date.YearDay(), yearDays
	}
	// rrule 将普通星期与带序号的星期分别作为筛选条件。
	var plain, ordinal, matchPlain, matchOrdinal bool
	for _, d := range r.days {
		if d.ordinal == 0 {
			plain = true
			matchPlain = matchPlain || d.day == isoDay(date)
		} else {
			ordinal = true
			if d.day == isoDay(date) && (d.ordinal == (day-1)/7+1 || d.ordinal == -(total-day)/7-1) {
				matchOrdinal = true
			}
		}
	}
	return (!plain || matchPlain) && (!ordinal || matchOrdinal)
}

// 周期编号使用日历单位。先在可表示范围内对齐，再换算为日期，避免超大 INTERVAL 乘法溢出。
func (r *recurrence) periodIndex(wall time.Time) int64 {
	var units int64
	switch r.frequency {
	case "MINUTELY":
		units = (wall.UnixMilli() - r.start.UnixMilli()) / 60000
	case "HOURLY":
		units = (wall.UnixMilli() - r.start.UnixMilli()) / 3600000
	case "DAILY":
		units = (midnight(wall).UnixMilli() - midnight(r.start).UnixMilli()) / dayMS
	case "WEEKLY":
		first := weekStart(midnight(r.start), r.weekStart)
		units = (midnight(wall).UnixMilli() - first.UnixMilli()) / (7 * dayMS)
	case "MONTHLY":
		units = int64((wall.Year()-r.start.Year())*12 + int(wall.Month()-r.start.Month()))
	case "YEARLY":
		units = int64(wall.Year() - r.start.Year())
	}
	return max(0, units/r.interval)
}

func (r *recurrence) period(index int64) (time.Time, int) {
	n := index * r.interval
	start := midnight(r.start)
	switch r.frequency {
	case "MINUTELY":
		return time.UnixMilli(r.start.UnixMilli() + n*60000).UTC(), 0
	case "HOURLY":
		return time.UnixMilli(r.start.UnixMilli() + n*3600000).UTC(), 0
	case "DAILY":
		return start.AddDate(0, 0, int(n)), 1
	case "WEEKLY":
		first := weekStart(start, r.weekStart).AddDate(0, 0, int(7*n))
		// rrule 的首周从 DTSTART 当天开始选位，后续周均从 WKST 起算。
		if index == 0 {
			return start, 7 - int((start.UnixMilli()-first.UnixMilli())/dayMS)
		}
		return first, 7
	case "MONTHLY":
		first := time.Date(start.Year(), start.Month()+time.Month(n), 1, 0, 0, 0, 0, time.UTC)
		return first, first.AddDate(0, 1, -1).Day()
	default:
		first := time.Date(start.Year()+int(n), 1, 1, 0, 0, 0, 0, time.UTC)
		return first, first.AddDate(1, 0, -1).YearDay()
	}
}

func (r *recurrence) candidates(index int64) []time.Time {
	start, days := r.period(index)
	if days == 0 {
		return []time.Time{start}
	}
	var dates []time.Time
	for i := 0; i < days; i++ {
		date := start.AddDate(0, 0, i)
		if r.matches(date) {
			dates = append(dates, date)
		}
	}
	if len(dates) == 0 {
		return nil
	}
	// 先按本地日历选位，再剔除早于 DTSTART 或落入时区缺口的候选。
	total := len(dates) * len(r.times)
	at := func(i int) time.Time { return dates[i/len(r.times)].Add(r.times[i%len(r.times)]) }
	if positions := r.lists["BYSETPOS"]; positions != nil {
		var values []time.Time
		for _, pos := range positions {
			i := pos - 1
			if pos < 0 {
				i = total + pos
			}
			if i >= 0 && i < total {
				values = append(values, at(i))
			}
		}
		slices.SortFunc(values, time.Time.Compare)
		return slices.Compact(values)
	}
	values := make([]time.Time, total)
	for i := range values {
		values[i] = at(i)
	}
	return values
}

// 公历 400 年共有 146097 天。与 INTERVAL 对齐的完整周期内都没有有效候选时停止查找。
func (r *recurrence) cycleLength() int64 {
	const days = 146097
	units := int64(cycleYears)
	switch r.frequency {
	case "MINUTELY":
		units = days * 24 * 60
	case "HOURLY":
		units = days * 24
	case "DAILY":
		units = days
	case "WEEKLY":
		units = days / 7
	case "MONTHLY":
		units = cycleYears * 12
	}
	a, b := units, r.interval
	for b != 0 {
		a, b = b, a%b
	}
	return units / a
}

func (r *recurrence) window(decision int64, resolve bool) (int64, string) {
	// COUNT 只消耗实际存在的时刻，必须从 DTSTART 计数。无次数限制时直接定位到决策周期。
	bound := min(decision, r.limit)
	last := r.periodIndex(time.UnixMilli(maxInstant).UTC())
	first := int64(0)
	if r.count == 0 {
		first = min(last, r.periodIndex(wallTime(bound, r.zone)))
	}
	latest := minInstant
	cycle := r.cycleLength()
	lastValid := first
	remaining := r.count
	var next string
scan:
	for i := first; i <= last && i-lastValid <= cycle; i++ {
		for _, wall := range r.candidates(i) {
			if wall.Before(r.start) {
				continue
			}
			if wall.Year() > 9999 || wall.UnixMilli() >= r.limit+dayMS {
				break scan
			}
			ms, ok := localInstant(wall, r.zone)
			if !ok {
				continue
			}
			if ms > r.limit {
				break scan
			}
			if ms > decision {
				next = FormatInstant(ms)
				break scan
			}
			latest = ms
			lastValid = i
			if remaining > 0 {
				remaining--
				if remaining == 0 {
					return latest, ""
				}
			}
		}
	}
	// 回拨时决策所在的本地时刻之后仍可能有已到期的候选，故先向前找到下一次，再按需回溯。
	if resolve && latest == minInstant && r.count == 0 {
		for i := first - 1; i >= 0 && first-i <= cycle; i-- {
			candidates := r.candidates(i)
			for j := len(candidates) - 1; j >= 0; j-- {
				wall := candidates[j]
				if wall.Before(r.start) {
					break
				}
				if ms, ok := localInstant(wall, r.zone); ok && ms <= bound {
					return ms, next
				}
			}
		}
	}
	return latest, next
}
