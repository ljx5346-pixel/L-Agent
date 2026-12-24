// 临期积分窗口的统一口径。
//
// 参考 JetHub（MIT License, Copyright (c) 2026 Jet）的 src/buddy-balance-rank.ts：
// 默认 15 天，可由 DSH_BUDDY_EXPIRING_WINDOW_DAYS 覆盖（0 为合法值）。
package core

import (
	"os"
	"strconv"
	"strings"
)

// DefaultExpiringWindowDays 是「临期积分」的缺省天窗口。
const DefaultExpiringWindowDays = 15

// expiringWindowEnv 是窗口天数的环境变量覆盖名。
const expiringWindowEnv = "DSH_BUDDY_EXPIRING_WINDOW_DAYS"

// ExpiringWindowDays 返回当前生效的临期窗口天数。
//
// 非法值（空、非数字、负数）回落默认值；0 是合法值，表示不存在临期积分。
func ExpiringWindowDays() int {
	raw := strings.TrimSpace(os.Getenv(expiringWindowEnv))
	if raw == "" {
		return DefaultExpiringWindowDays
	}
	parsed, err := strconv.Atoi(raw)
	if err != nil || parsed < 0 {
		return DefaultExpiringWindowDays
	}
	return parsed
}

// ExpiringWindowMs 返回当前生效的临期窗口毫秒数。
func ExpiringWindowMs() int64 {
	return int64(ExpiringWindowDays()) * 24 * 60 * 60 * 1000
}
