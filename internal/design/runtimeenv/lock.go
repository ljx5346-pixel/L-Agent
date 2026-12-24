package runtimeenv

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
)

// emptyDigestSalt 参与无锁项目的摘要计算，避免空锁与其他项目键碰撞。
const emptyDigestSalt = "runtimeenv:no-lock"

// projectLockCandidates 按包管理器给出项目目录内可接受的锁文件，顺序即优先级。
func projectLockCandidates(pm string) []string {
	switch pm {
	case PackageManagerPNPM:
		return []string{"pnpm-lock.yaml", "package-lock.json", "yarn.lock"}
	case PackageManagerYarn:
		return []string{"yarn.lock", "package-lock.json", "pnpm-lock.yaml"}
	default:
		return []string{"package-lock.json", "pnpm-lock.yaml", "yarn.lock"}
	}
}

// projectLockPath 解析项目的清单与锁文件：显式 LockFile 优先，否则在 ProjectDir 下
// 按包管理器候选顺序查找锁文件，找不到时回退 package.json。
func projectLockPath(o PrepareOptions) string {
	if o.LockFile != "" {
		if abs, err := filepath.Abs(o.LockFile); err == nil {
			return abs
		}
		return o.LockFile
	}
	if o.ProjectDir == "" {
		return ""
	}
	abs, err := filepath.Abs(o.ProjectDir)
	if err != nil {
		abs = o.ProjectDir
	}
	for _, name := range projectLockCandidates(o.PackageManager) {
		p := filepath.Join(abs, name)
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p
		}
	}
	return filepath.Join(abs, "package.json")
}

// computeLockDigest 读取内联清单或项目锁文件并计算摘要。
// 文件不存在时不报错，而是返回空锁标识，由具体模式决定是否按缺项处理。
func computeLockDigest(o PrepareOptions) string {
	if len(o.Manifest) > 0 {
		sum := sha256.Sum256(o.Manifest)
		return hex.EncodeToString(sum[:])
	}
	p := projectLockPath(o)
	if p == "" {
		return emptyDigest()
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return emptyDigest()
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// emptyDigest 返回无锁内容的稳定摘要，不随环境变化。
func emptyDigest() string {
	sum := sha256.Sum256([]byte(emptyDigestSalt))
	return hex.EncodeToString(sum[:])
}

// lockFileExists 判断项目目录下是否存在锁文件或清单。
func lockFileExists(o PrepareOptions) bool {
	if len(o.Manifest) > 0 {
		return true
	}
	p := projectLockPath(o)
	if p == "" {
		return false
	}
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

// hasProjectManifest 判断是否具备可用于安装的清单：内联 Manifest、显式 LockFile
// 或项目目录下的 package.json 任一存在即可。
func hasProjectManifest(o PrepareOptions) bool {
	if len(o.Manifest) > 0 {
		return true
	}
	if o.LockFile != "" {
		if info, err := os.Stat(o.LockFile); err == nil && !info.IsDir() {
			return true
		}
	}
	if o.ProjectDir == "" {
		return false
	}
	info, err := os.Stat(filepath.Join(o.ProjectDir, "package.json"))
	return err == nil && !info.IsDir()
}

// validVersion 校验版本串只含数字、点与常见预发布后缀，避免拼入 URL 时注入路径。
func validVersion(v string) bool {
	if v == "" {
		return true
	}
	if len(v) > 64 {
		return false
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		switch {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c == '.', c == '-', c == '+':
		default:
			return false
		}
	}
	return v[0] >= '0' && v[0] <= '9'
}

// normalizeVersion 去掉输出中的空白与前缀 v，返回语义化版本号。
func normalizeVersion(s string) (string, error) {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "v")
	if s == "" || !validVersion(s) {
		return "", errNoVersion
	}
	return s, nil
}

// versionAtLeast 比较两个语义化版本（忽略预发布后缀），a >= b 返回 true。
func versionAtLeast(a, b string) bool {
	if b == "" {
		return true
	}
	as := parseVersionParts(a)
	bs := parseVersionParts(b)
	for i := 0; i < 3; i++ {
		if as[i] != bs[i] {
			return as[i] > bs[i]
		}
	}
	return true
}

// parseVersionParts 取主版本号、次版本号与修订号三段，缺失补零。
func parseVersionParts(v string) [3]int {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if i := strings.IndexAny(v, "-+"); i >= 0 {
		v = v[:i]
	}
	parts := strings.Split(v, ".")
	var out [3]int
	for i := 0; i < len(parts) && i < 3; i++ {
		out[i] = parseLeadingInt(parts[i])
	}
	return out
}

// parseLeadingInt 解析非负整数，非法返回 0。
func parseLeadingInt(s string) int {
	n := 0
	if s == "" {
		return 0
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			break
		}
		n = n*10 + int(c-'0')
	}
	return n
}
