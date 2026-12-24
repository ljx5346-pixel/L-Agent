package runtime

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const maxHashFileBytes = 4 * 1024 * 1024

// dirSnapshot 记录一次排除 dist 与 .history 后的源码及依赖文件指纹快照。
type dirSnapshot struct {
	sourceFiles  map[string]string
	depFiles     map[string]string
	sourceDigest string
}

// snapshotDraft 扫描稿件目录与可选外部依赖清单，严格过滤 dist、.history、.runtime、node_modules
// 及临时文件，不持有任何目录句柄，避免 Windows 下阻塞重命名或删除。
func snapshotDraft(draftDir string, extraDepFiles []string) (dirSnapshot, error) {
	sourceFiles := make(map[string]string)
	depFiles := make(map[string]string)

	err := filepath.WalkDir(draftDir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			// 并发编辑或短暂临时文件消失不中断整轮扫描。
			if os.IsNotExist(walkErr) {
				return nil
			}
			return walkErr
		}
		if path == draftDir {
			return nil
		}
		rel, err := filepath.Rel(draftDir, path)
		if err != nil {
			return nil
		}
		slashRel := filepath.ToSlash(rel)
		if isIgnoredWatchPath(slashRel, entry.IsDir()) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() {
			return nil
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		fp, err := fileFingerprint(path)
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return nil
		}
		sourceFiles[slashRel] = fp
		if isDependencyOrConfigFile(slashRel) {
			depFiles[slashRel] = fp
		}
		return nil
	})
	if err != nil {
		return dirSnapshot{}, err
	}

	for _, depPath := range extraDepFiles {
		trimmed := strings.TrimSpace(depPath)
		if trimmed == "" {
			continue
		}
		fp, fpErr := fileFingerprint(trimmed)
		if fpErr == nil {
			depFiles["ext:"+filepath.ToSlash(trimmed)] = fp
		} else {
			depFiles["ext:"+filepath.ToSlash(trimmed)] = "missing"
		}
	}

	return dirSnapshot{
		sourceFiles:  sourceFiles,
		depFiles:     depFiles,
		sourceDigest: digestFileMap(sourceFiles),
	}, nil
}

// isIgnoredWatchPath 过滤 dist、历史目录、运行时暂存、包目录及清单临时文件，
// 防止自动构建、历史快照与元数据写入反向触发源码变更事件。
func isIgnoredWatchPath(slashRel string, isDir bool) bool {
	base := strings.ToLower(filepath.Base(slashRel))
	switch base {
	case "dist", ".history", ".runtime", "node_modules", ".git",
		".vite", ".vite-temp", ".cache", ".npm", ".pnpm-store",
		".turbo", ".parcel-cache", ".next", ".nuxt", ".output", ".logs":
		return true
	}
	if !isDir {
		if strings.EqualFold(slashRel, "design.json") {
			return true
		}
		if strings.HasPrefix(base, "design.json.") && strings.HasSuffix(base, ".tmp") {
			return true
		}
		if strings.HasSuffix(base, ".tsbuildinfo") || strings.HasSuffix(base, ".tmp") || strings.HasSuffix(base, ".swp") {
			return true
		}
	}
	return false
}

// isDependencyOrConfigFile 判断文件变化是否影响依赖或构建配置（需要重准备环境并重启驱动）。
func isDependencyOrConfigFile(slashRel string) bool {
	if strings.Contains(slashRel, "/") {
		return false
	}
	lower := strings.ToLower(slashRel)
	switch lower {
	case "package.json", "package-lock.json", "pnpm-lock.yaml", "yarn.lock",
		"tailwind.config.cjs", "tailwind.config.mjs", "tailwind.config.js", "tailwind.config.ts",
		"postcss.config.cjs", "postcss.config.mjs", "postcss.config.js", "postcss.config.ts",
		"vite.config.ts", "vite.config.js", "vite.config.mts", "vite.config.mjs",
		"tsconfig.json":
		return true
	}
	return false
}

// diffSnapshots 对比前后两次快照，返回源码变化标志、依赖变化标志与变更文件清单。
func diffSnapshots(prev, next dirSnapshot) (sourceChanged bool, depsChanged bool, changedFiles []string) {
	depsChanged = !maps.Equal(prev.depFiles, next.depFiles)
	if maps.Equal(prev.sourceFiles, next.sourceFiles) {
		return false, depsChanged, nil
	}
	changed := make([]string, 0, 4)
	for k, v := range next.sourceFiles {
		if prevV, ok := prev.sourceFiles[k]; !ok || prevV != v {
			changed = append(changed, k)
		}
	}
	for k := range prev.sourceFiles {
		if _, ok := next.sourceFiles[k]; !ok {
			changed = append(changed, k)
		}
	}
	sort.Strings(changed)
	return true, depsChanged, changed
}

func fileFingerprint(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if info.Size() > maxHashFileBytes {
		return fmt.Sprintf("meta:%d:%d", info.Size(), info.ModTime().UnixNano()), nil
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func digestFileMap(files map[string]string) string {
	keys := make([]string, 0, len(files))
	for k := range files {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	for _, k := range keys {
		_, _ = fmt.Fprintf(h, "%s=%s\n", k, files[k])
	}
	return hex.EncodeToString(h.Sum(nil))
}
