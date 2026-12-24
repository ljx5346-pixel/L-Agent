package runtimeenv

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
)

// cacheKeyOf 由平台、Node 最低版本、包管理器与锁摘要派生稳定缓存键。
// 任一维度变化都产生新键，实现版本冲突隔离与并发安装共用同一键。
func cacheKeyOf(platform, nodeVersion, pm, digest string) string {
	if digest == "" {
		digest = emptyDigest()
	}
	h := sha256.New()
	fmt.Fprintf(h, "v1|%s|%s|%s|%s", platform, nodeVersion, pm, digest)
	return hex.EncodeToString(h.Sum(nil))[:32]
}

// CacheKey 返回按平台、Node、包管理器与锁摘要计算的缓存键，供上层记录与核对。
func CacheKey(opts PrepareOptions) string {
	o := opts.normalize()
	return o.cacheKey()
}

// shortKey 返回缓存键前 16 位，用于隔离目录名与锁文件名。
func shortKey(key string) string {
	if len(key) > 16 {
		return key[:16]
	}
	return key
}

// safeName 仅保留字母数字与连字符，避免版本号拼入文件名时出现路径分隔符。
func safeName(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c == '.', c == '-', c == '_':
			b.WriteByte(c)
		default:
			b.WriteByte('_')
		}
	}
	return b.String()
}
