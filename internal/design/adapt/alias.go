package adapt

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// aliasRule 是一条路径别名规则；Target 已解析为工作区内的绝对路径。
type aliasRule struct {
	Find   string `json:"find"`
	Target string `json:"target"`
	Source string `json:"source"`
	// Local 为真表示目标指向目标包内部目录，对应 Vite 别名匹配采用前缀方式。
	Local bool `json:"local"`
}

// detectedAlias 是待写回计划的一组别名与证据。
type detectedAlias struct {
	Rules    []aliasRule
	Evidence []Evidence
	Warnings []string
	Unmapped int
}

var (
	// RE2 不支持反向引用，键名带引号与否分别匹配。
	viteAliasEntry      = regexp.MustCompile(`(?m)['"]([A-Za-z0-9_@/.~$-]+)['"]\s*:\s*(?:path\.resolve|resolve)\s*\(\s*(?:__dirname|process\.cwd\(\)|fileURLToPath\([^)]*\)|\w+)\s*,\s*['"]([^'"]+)['"]\s*\)`)
	viteAliasBareEntry  = regexp.MustCompile(`(?m)^\s*([A-Za-z_@][A-Za-z0-9_@/.~$-]*)\s*:\s*(?:path\.resolve|resolve)\s*\(\s*(?:__dirname|process\.cwd\(\)|fileURLToPath\([^)]*\)|\w+)\s*,\s*['"]([^'"]+)['"]\s*\)`)
	viteAliasSimple     = regexp.MustCompile(`(?m)['"]([A-Za-z0-9_@/.~$-]+)['"]\s*:\s*['"]([^'"]+)['"]`)
	viteAliasBareSimple = regexp.MustCompile(`(?m)^\s*([A-Za-z_@][A-Za-z0-9_@/.~$-]*)\s*:\s*['"]([^'"]+)['"]`)
	tsAliasPath         = regexp.MustCompile(`(?m)^\s*"([^"]+)"\s*:\s*\[\s*"([^"]+)"`)
)

// extractViteAliases 从 Vite 配置文本中提取 alias 映射，返回源路径与解析目标，未解析目标留空。
func extractViteAliases(content, configPath, workspaceRoot string) []detectedAlias {
	start := strings.Index(content, "alias")
	if start < 0 {
		return nil
	}
	segment := content
	// 从 alias 出现处开始截取到下一个同级配置项或声明末尾，避免误读其他配置中的键。
	rest := content[start:]
	if end := nextConfigBoundary(rest); end > 0 {
		segment = rest[:end]
	}
	out := make([]detectedAlias, 0)
	seen := make(map[string]struct{})
	appendRule := func(rawKey, rawTarget string) {
		key := strings.TrimSpace(rawKey)
		target := strings.TrimSpace(rawTarget)
		if key == "" || target == "" || strings.Contains(key, " ") {
			return
		}
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		out = append(out, detectedAlias{
			Rules:    []aliasRule{{Find: key, Target: target, Source: configPath, Local: true}},
			Evidence: []Evidence{{Field: "aliases", Value: key + " -> " + target, Source: relPath(workspaceRoot, configPath), Detail: "解析自 vite.config 的 resolve.alias"}},
		})
	}
	for _, match := range viteAliasEntry.FindAllStringSubmatch(segment, -1) {
		appendRule(match[1], match[2])
	}
	for _, match := range viteAliasBareEntry.FindAllStringSubmatch(segment, -1) {
		appendRule(match[1], match[2])
	}
	for _, match := range viteAliasSimple.FindAllStringSubmatch(segment, -1) {
		if strings.HasPrefix(strings.TrimSpace(match[2]), "http") {
			continue
		}
		appendRule(match[1], match[2])
	}
	for _, match := range viteAliasBareSimple.FindAllStringSubmatch(segment, -1) {
		if strings.HasPrefix(strings.TrimSpace(match[2]), "http") {
			continue
		}
		appendRule(match[1], match[2])
	}
	return out
}

// nextConfigBoundary 找到 alias 块后下一个顶层配置项或块结束的位置。
func nextConfigBoundary(text string) int {
	keys := []string{"\n  plugins", "\n  server", "\n  build", "\n  css", "\n  root", "\n  resolve", "\n}"}
	best := -1
	for _, key := range keys {
		if idx := strings.Index(text, key); idx > 0 && (best < 0 || idx < best) {
			best = idx
		}
	}
	return best
}

// extractTsconfigAliases 从 tsconfig 文本读取 compilerOptions.paths 与 baseUrl。
func extractTsconfigAliases(content, tsconfigPath, packageRoot, workspaceRoot string) []detectedAlias {
	baseURL := packageRoot
	pathsStart := strings.Index(content, `"paths"`)
	if pathsStart < 0 {
		return nil
	}
	// 只截取 paths 对象内的映射，避免把 compilerOptions 中其他数组型选项（lib、include 等）误当别名。
	segment := content[pathsStart:]
	if open := strings.Index(segment, "{"); open >= 0 {
		segment = segment[open:]
	}
	if close := matchingBrace(segment); close > 0 {
		segment = segment[:close+1]
	}
	if match := regexp.MustCompile(`(?m)"baseUrl"\s*:\s*"([^"]+)"`).FindStringSubmatch(content); len(match) == 2 {
		candidate := filepath.Join(packageRoot, filepath.FromSlash(match[1]))
		if within(packageRoot, candidate) {
			baseURL = candidate
		}
	}
	out := make([]detectedAlias, 0)
	for _, match := range tsAliasPath.FindAllStringSubmatch(segment, -1) {
		key := strings.TrimSpace(match[1])
		target := strings.TrimSpace(match[2])
		if key == "" || target == "" {
			continue
		}
		find := key
		if strings.HasSuffix(find, "/*") {
			find = strings.TrimSuffix(find, "/*")
		}
		resolved := filepath.Join(baseURL, filepath.FromSlash(strings.TrimSuffix(target, "/*")))
		if !within(workspaceRoot, resolved) {
			continue
		}
		out = append(out, detectedAlias{
			Rules:    []aliasRule{{Find: find, Target: resolved, Source: tsconfigPath, Local: true}},
			Evidence: []Evidence{{Field: "aliases", Value: find + " -> " + relPathOrEmpty(workspaceRoot, resolved), Source: relPath(workspaceRoot, tsconfigPath), Detail: "解析自 tsconfig 的 compilerOptions.paths"}},
		})
	}
	return out
}

// matchingBrace 返回文本中第一个 '{' 对应的闭合 '}' 位置，找不到返回 -1。
func matchingBrace(text string) int {
	depth := 0
	inString := false
	for i := 0; i < len(text); i++ {
		ch := text[i]
		if inString {
			if ch == '\\' {
				i++
				continue
			}
			if ch == '"' {
				inString = false
			}
			continue
		}
		switch ch {
		case '"':
			inString = true
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// resolveAliasOverrides 把调用方覆盖的别名转成引擎可用的绝对目标。
func resolveAliasOverrides(overrides map[string]string, workspaceRoot, packageRoot string) ([]aliasRule, error) {
	if len(overrides) == 0 {
		return nil, nil
	}
	rules := make([]aliasRule, 0, len(overrides))
	for find, rawTarget := range overrides {
		find = strings.TrimSpace(find)
		if find == "" || strings.ContainsAny(find, "\r\n\t") {
			return nil, ErrInvalid
		}
		target, err := resolveInside(workspaceRoot, []string{packageRoot, workspaceRoot}, rawTarget)
		if err != nil {
			return nil, err
		}
		rules = append(rules, aliasRule{Find: find, Target: target, Source: "override", Local: true})
	}
	return rules, nil
}

func relPath(base, target string) string {
	if rel, err := relSlash(base, target); err == nil {
		return rel
	}
	return filepath.ToSlash(target)
}

func relPathOrEmpty(base, target string) string {
	if rel, err := relSlash(base, target); err == nil {
		return rel
	}
	return ""
}

// readText 读取文件文本内容，失败返回空串。
func readText(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(data)
}
