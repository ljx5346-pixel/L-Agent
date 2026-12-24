package adapt

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// resolveWorkspace 规范化工作目录并解析链接，返回真实根路径。
func resolveWorkspace(workspacePath string) (string, error) {
	trimmed := strings.TrimSpace(workspacePath)
	if trimmed == "" {
		return "", ErrWorkspace
	}
	abs, err := filepath.Abs(filepath.Clean(trimmed))
	if err != nil {
		return "", errors.Join(ErrWorkspace, err)
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", errors.Join(ErrWorkspace, err)
	}
	info, err := os.Stat(real)
	if err != nil || !info.IsDir() {
		return "", ErrWorkspace
	}
	if normalized, normErr := store.NormalizePath(real); normErr == nil {
		real = normalized
	}
	return real, nil
}

// within 判断 target 是否位于 base 目录内（含 base 本身）。
func within(base, target string) bool {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return !filepath.IsAbs(rel)
}

// safeJoin 把相对路径拼到 base 下并阻止穿越与链接逃逸；路径不存在时只做词法校验。
func safeJoin(base, rel string) (string, error) {
	clean := strings.TrimSpace(strings.ReplaceAll(rel, `\`, "/"))
	if clean == "" {
		return "", ErrUnsafePath
	}
	if strings.ContainsRune(clean, 0) || strings.HasPrefix(clean, "/") || strings.Contains(clean, ":") {
		return "", ErrUnsafePath
	}
	if filepath.IsAbs(clean) {
		return "", ErrUnsafePath
	}
	for _, seg := range strings.Split(clean, "/") {
		if seg == ".." {
			return "", ErrUnsafePath
		}
	}
	target := filepath.Join(base, filepath.FromSlash(clean))
	if !within(base, target) {
		return "", ErrUnsafePath
	}
	// 逐级解析已存在的路径段，拒绝中途经过指向 base 之外的链接。
	probe := base
	for _, seg := range strings.Split(clean, "/") {
		if seg == "" || seg == "." {
			continue
		}
		probe = filepath.Join(probe, seg)
		info, err := os.Lstat(probe)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				break
			}
			return "", err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			resolved, evalErr := filepath.EvalSymlinks(probe)
			if evalErr != nil || !within(base, resolved) {
				return "", ErrUnsafePath
			}
		}
	}
	return target, nil
}

// resolveInside 把相对路径按候选基准目录依次解析，并确保结果位于 base 内。
func resolveInside(base string, bases []string, raw string) (string, error) {
	value := strings.TrimSpace(strings.ReplaceAll(raw, `\`, "/"))
	if value == "" {
		return "", ErrInvalid
	}
	if filepath.IsAbs(value) {
		abs, err := filepath.Abs(filepath.Clean(value))
		if err != nil {
			return "", ErrUnsafePath
		}
		if !within(base, abs) {
			return "", ErrUnsafePath
		}
		return abs, nil
	}
	for _, candidateBase := range bases {
		resolved, err := safeJoin(candidateBase, value)
		if err != nil {
			continue
		}
		if _, statErr := os.Stat(resolved); statErr == nil {
			return resolved, nil
		}
	}
	return "", ErrUnsafePath
}

// relSlash 返回相对 base 的正斜杠路径；不在 base 内时返回错误。
func relSlash(base, target string) (string, error) {
	rel, err := filepath.Rel(base, target)
	if err != nil || !within(base, target) {
		return "", ErrUnsafePath
	}
	return filepath.ToSlash(rel), nil
}

// fileExists 判断路径是否为普通文件。
func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// dirExists 判断路径是否为目录。
func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}
