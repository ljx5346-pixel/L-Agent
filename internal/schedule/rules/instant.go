// 移植自 DeepSeek Harness（DSH）packages/util/time/src/instant.ts 与 schedule/schedule/src/domain.ts（MIT）。
// Copyright (c) 2026 DeepSeek

package rules

import (
	_ "embed"
	"regexp"
	"strconv"
	"strings"
	"time"
	// Windows 单文件客户端没有系统 IANA 库时仍需解析任务保存的时区。
	_ "time/tzdata"
)

const (
	instantLayout = "2006-01-02T15:04:05.000Z"
	clockLayout   = "15:04:05.000"
	dayMS         = 86400000
)

var (
	minInstant     = time.Time{}.UnixMilli()
	maxInstant     = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli() - 1
	instantPattern = regexp.MustCompile(`^[0-9]{4}-(?:0[1-9]|1[0-2])-(?:0[1-9]|[12][0-9]|3[01])T(?:[01][0-9]|2[0-3]):[0-5][0-9]:[0-5][0-9]\.[0-9]{3}Z$`)
	datePattern    = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)
	clockPattern   = regexp.MustCompile(`^[0-9]{2}:[0-9]{2}:[0-9]{2}(?:\.[0-9]{1,3})?$`)
	offsetPattern  = regexp.MustCompile(`^([0-9]{4}-[0-9]{2}-[0-9]{2})T([0-9]{2}:[0-9]{2}:[0-9]{2}(?:\.[0-9]{1,3})?)(Z|[+-][0-9]{2}:[0-9]{2})$`)
	zonePattern    = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_+.-]*(/[A-Za-z0-9_+.-]+)+$`)
)

func validInstant(ms int64) bool { return ms >= minInstant && ms <= maxInstant }

// FormatInstant 超出宿主四位年份范围时返回空串，表示没有可保存的后续时间。
func FormatInstant(ms int64) string {
	if !validInstant(ms) {
		return ""
	}
	return time.UnixMilli(ms).UTC().Format(instantLayout)
}

func ParseInstant(s string) (int64, error) {
	if !instantPattern.MatchString(s) || strings.HasPrefix(s, "0000") {
		return 0, fail("corrupt_schedule_log", "scheduledAt must be a canonical four-digit-year RFC 3339 UTC instant")
	}
	t, err := time.Parse(instantLayout, s)
	if err != nil {
		return 0, fail("corrupt_schedule_log", "scheduledAt is not a real UTC calendar instant")
	}
	return t.UnixMilli(), nil
}

// 名单取自 Go 1.27.3 的 zoneinfo.zip，每行首项为 Node 22 的 Intl（2026a）规范名。
// Go 的 LoadLocation 区分大小写且保留别名，不能直接用于规则等价比较。
//
//go:embed zones.txt
var zoneTable string

var zoneNames = func() map[string]string {
	names := make(map[string]string)
	for line := range strings.Lines(zoneTable) {
		fields := strings.Fields(line)
		for _, name := range fields {
			names[strings.ToLower(name)] = fields[0]
		}
	}
	return names
}()

func CanonicalizeTimeZone(name string) (string, error) {
	if name == "UTC" {
		return name, nil
	}
	if zonePattern.MatchString(name) {
		if canonical, ok := zoneNames[strings.ToLower(name)]; ok {
			return canonical, nil
		}
	}
	return "", fail("invalid_time_zone", "time_zone must be UTC or a valid IANA Area/Location name.")
}

func loadZone(name string) (*time.Location, error) {
	canonical, err := CanonicalizeTimeZone(name)
	if err != nil {
		return nil, err
	}
	loc, err := time.LoadLocation(canonical)
	if err != nil {
		return nil, fail("invalid_time_zone", "time_zone must be UTC or a valid IANA Area/Location name.")
	}
	return loc, nil
}

// wallTime 用 UTC 容器保存本地日历字段，跨日计算不受偏移变化影响。
func wallTime(ms int64, zone *time.Location) time.Time {
	t := time.UnixMilli(ms).In(zone)
	_, offset := t.Zone()
	return time.UnixMilli(ms + int64(offset)*1000).UTC()
}

func midnight(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// localInstant 按 Temporal 的 earlier 语义选重叠中的较早时刻。回查两侧偏移，
// 缺失的本地时间无法往返，半小时切换和跳过整日也按同一规则处理。
func localInstant(wall time.Time, zone *time.Location) (int64, bool) {
	ms := wall.UnixMilli()
	if zone == time.UTC {
		return ms, true
	}
	_, before := wall.Add(-24 * time.Hour).In(zone).Zone()
	_, after := wall.Add(24 * time.Hour).In(zone).Zone()
	for _, offset := range [...]int{max(before, after), min(before, after)} {
		target := ms - int64(offset)*1000
		_, actual := time.UnixMilli(target).In(zone).Zone()
		if actual == offset {
			return target, true
		}
	}
	return 0, false
}

func parseAt(value any) (int64, error) {
	if s, ok := value.(string); ok {
		m := offsetPattern.FindStringSubmatch(s)
		if m == nil {
			return 0, invalid("at must use YYYY-MM-DDTHH:mm:ss with optional 1-3 digit fractional seconds and an explicit Z or numeric offset.")
		}
		wall, err := time.Parse("2006-01-02T15:04:05", m[1]+"T"+m[2])
		if err != nil || wall.Year() == 0 {
			return 0, invalid("The at value must be a real ISO calendar date and time.")
		}
		if m[3] == "Z" {
			return wall.UnixMilli(), nil
		}
		h, _ := strconv.Atoi(m[3][1:3])
		min, _ := strconv.Atoi(m[3][4:])
		if h > 23 || min > 59 || m[3] == "-00:00" {
			return 0, invalid("The at numeric offset is invalid.")
		}
		offset := int64(h*60+min) * 60000
		if m[3][0] == '-' {
			offset = -offset
		}
		return wall.UnixMilli() - offset, nil
	}
	v, ok := value.(map[string]any)
	if !ok {
		return 0, invalid("at must be an explicit-offset string or local calendar object.")
	}
	if !exactKeys(v, "date", "time", "time_zone") {
		return 0, invalid("Local at must contain exactly date, time, and time_zone.")
	}
	date, dok := v["date"].(string)
	clock, cok := v["time"].(string)
	if !dok || !cok {
		return 0, invalid("Local at date and time must be strings.")
	}
	name, ok := v["time_zone"].(string)
	if !ok {
		return 0, fail("invalid_time_zone", "time_zone must be a string.")
	}
	if !datePattern.MatchString(date) || !clockPattern.MatchString(clock) {
		return 0, invalid("Local at requires date YYYY-MM-DD and time HH:mm:ss with optional one-to-three digit milliseconds.")
	}
	if _, err := time.Parse(time.TimeOnly, clock); err != nil || strings.HasPrefix(date, "0000") {
		return 0, invalid("The local at value must be a real ISO calendar date and time.")
	}
	wall, err := time.Parse(time.DateTime, date+" "+clock)
	if err != nil {
		return 0, invalid("The at value must be a real ISO calendar date and time.")
	}
	zone, err := loadZone(name)
	if err != nil {
		return 0, err
	}
	target, ok := localInstant(wall, zone)
	if !ok {
		return 0, invalid("The local at time does not exist in the selected time zone.")
	}
	return target, nil
}
