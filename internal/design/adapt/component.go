package adapt

import (
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// exclusionRule 描述一种禁止加载的生产入口或副作用模块，按路径与内容特征识别。
type exclusionRule struct {
	Kind   string
	Reason string
	Match  func(rel, content string) bool
}

var exclusionRules = []exclusionRule{
	{
		Kind:   "entry",
		Reason: "生产启动入口会初始化整套业务，不允许加载",
		Match: func(rel, _ string) bool {
			normalized := strings.TrimPrefix(filepath.ToSlash(rel), "./")
			switch normalized {
			case "src/main.tsx", "src/main.jsx", "src/main.ts", "src/main.js", "src/index.tsx", "src/index.ts", "src/index.jsx", "src/index.js":
				return true
			}
			return false
		},
	},
	{
		Kind:   "auth",
		Reason: "认证初始化会读取真实凭据或触发登录",
		Match: func(rel, content string) bool {
			lower := strings.ToLower(rel)
			base := strings.ToLower(filepath.Base(lower))
			if strings.Contains(base, "auth") || strings.Contains(base, "login") || strings.Contains(base, "permission") || strings.Contains(base, "guard") {
				return true
			}
			if strings.Contains(lower, "/auth/") || strings.Contains(lower, "/login/") {
				return true
			}
			return authSideEffectPattern.MatchString(content)
		},
	},
	{
		Kind:   "api",
		Reason: "真实写接口会修改业务数据，不得在预览中加载",
		Match: func(rel, content string) bool {
			lower := strings.ToLower(rel)
			base := strings.ToLower(filepath.Base(lower))
			if strings.Contains(lower, "/services/") || strings.Contains(lower, "/service/") || strings.Contains(lower, "/request/") || strings.Contains(lower, "/http/") {
				return true
			}
			if strings.Contains(base, "client") || strings.Contains(base, "request") || strings.Contains(base, "service") || strings.Contains(base, "http") || strings.Contains(base, "axios") || strings.Contains(base, "endpoint") {
				return true
			}
			return apiCallPattern.MatchString(content)
		},
	},
}

var (
	apiCallPattern        = regexp.MustCompile(`(?i)(?:axios|http|client|api|request)\.(?:get|post|put|patch|delete)\(|fetch\(|XMLHttpRequest|sendBeacon|new WebSocket`)
	importPattern         = regexp.MustCompile(`(?m)(?:import|export)\s+(?:type\s+)?[^;]*?from\s+['"]([^'"]+)['"]`)
	authSideEffectPattern = regexp.MustCompile(`(?i)(?:^|[^\w$])(?:login|signIn|authenticate|fetchToken)\s*\(|localStorage\.getItem\(['"]token|sessionStorage\.getItem\(['"]token|document\.cookie`)
)

// 页面/视图目录中的文件属于完整业务页面，不直接作为可复用组件。
var pagePathMarkers = []string{"/pages/", "/views/", "/routes/", "/layouts/"}

// 组件导出声明：export function Name、export const Name、export default Name。
var componentExportPattern = regexp.MustCompile(`(?m)^\s*export\s+(?:default\s+)?(?:function|const|class)\s+([A-Z][A-Za-z0-9_]*)`)

// detectLocalComponents 枚举目标包公共组件入口与 src/components 下的组件文件。
// 可独立复用的组件标记为 reuse，依赖业务上下文的组件标记为 appearance 并说明原因。
func detectLocalComponents(packageRoot, workspaceRoot string, packageName string, knownExcluded map[string]string) (components []Component, excluded []Excluded, unreusable []string, evidence []Evidence) {
	root := filepath.Join(packageRoot, "src", "components")
	if !dirExists(root) {
		return nil, nil, nil, nil
	}
	seenNames := make(map[string]struct{})
	seenExcluded := make(map[string]struct{})
	addExcluded := func(path, reason string) {
		if path == "" || reason == "" {
			return
		}
		if _, dup := seenExcluded[path]; dup {
			return
		}
		seenExcluded[path] = struct{}{}
		excluded = append(excluded, Excluded{Path: relPathOrEmpty(workspaceRoot, path), AbsPath: path, Reason: reason})
	}
	componentExt := func(name string) bool {
		lower := strings.ToLower(name)
		return strings.HasSuffix(lower, ".tsx") || strings.HasSuffix(lower, ".ts") ||
			strings.HasSuffix(lower, ".jsx") || strings.HasSuffix(lower, ".js") ||
			strings.HasSuffix(lower, ".vue")
	}
	// 先收集组件文件与直接判定（路径/内容/导入排除文件），再沿组件间导入关系传播外观适配标记。
	type componentFile struct {
		path    string
		content string
		names   []string
		reason  string
	}
	files := make([]componentFile, 0)
	fileReason := make(map[string]string)
	fileImports := make(map[string][]string)
	_ = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil || info == nil || info.IsDir() {
			return nil
		}
		name := info.Name()
		// 入口汇总文件仅用于列举导出名，不再作为单组件。
		if strings.HasPrefix(strings.ToLower(name), "index.") {
			return nil
		}
		if !componentExt(name) {
			return nil
		}
		rel := relPath(workspaceRoot, path)
		relToPackage := relPathOrEmpty(packageRoot, path)
		content := readText(path)
		reason := ""
		for _, rule := range exclusionRules {
			if rule.Kind == "entry" {
				continue
			}
			if rule.Match(relToPackage, content) {
				reason = rule.Reason
				break
			}
		}
		if reason == "" {
			lower := strings.ToLower(filepath.ToSlash(rel))
			for _, marker := range pagePathMarkers {
				if strings.Contains(lower, marker) {
					reason = "位于页面或路由目录，依赖业务上下文"
					break
				}
			}
		}
		// 直接或间接导入已排除的写接口、认证初始化时，组件无法脱离业务上下文。
		localImports := make([]string, 0)
		for _, match := range importPattern.FindAllStringSubmatch(content, -1) {
			if len(match) < 2 {
				continue
			}
			specifier := strings.TrimSpace(match[1])
			if !strings.HasPrefix(specifier, ".") {
				continue
			}
			resolved := resolveImportFile(filepath.Dir(path), specifier)
			if resolved == "" {
				continue
			}
			real, evalErr := filepath.EvalSymlinks(resolved)
			if evalErr != nil {
				real = resolved
			}
			if excludedReason := knownExcluded[filepath.Clean(real)]; excludedReason != "" && reason == "" {
				reason = "依赖被排除的模块：" + excludedReason
				if fileReason[path] == "" {
					fileReason[path] = reason
				}
			}
			localImports = append(localImports, filepath.Clean(real))
		}
		fileImports[path] = localImports
		exported := componentExportPattern.FindAllStringSubmatch(content, -1)
		names := make([]string, 0, len(exported)+1)
		for _, match := range exported {
			name := match[1]
			// 全大写导出通常是常量表，不作为可渲染组件映射。
			if name != strings.ToUpper(name) {
				names = append(names, name)
			}
		}
		baseName := strings.TrimSuffix(name, filepath.Ext(name))
		if len(names) == 0 {
			names = append(names, baseName)
		}
		if existing := fileReason[path]; existing != "" && reason == "" {
			reason = existing
		}
		if reason != "" {
			fileReason[path] = reason
		}
		files = append(files, componentFile{path: path, content: content, names: names, reason: reason})
		return nil
	})
	// 依赖了外观适配组件的组件同样无法复用（最多传播 4 层，避免循环依赖死循环）。
	appearanceFiles := make(map[string]struct{})
	for _, file := range files {
		if file.reason != "" {
			appearanceFiles[filepath.Clean(file.path)] = struct{}{}
		}
	}
	for round := 0; round < 4; round++ {
		changed := false
		for i := range files {
			path := filepath.Clean(files[i].path)
			if files[i].reason != "" {
				continue
			}
			for _, imported := range fileImports[files[i].path] {
				if _, isAppearance := appearanceFiles[imported]; isAppearance {
					files[i].reason = "依赖的组件需要外观适配"
					appearanceFiles[path] = struct{}{}
					changed = true
					break
				}
			}
		}
		if !changed {
			break
		}
	}
	for _, file := range files {
		rel := relPath(workspaceRoot, file.path)
		reason := file.reason
		for _, componentName := range file.names {
			if _, dup := seenNames[componentName]; dup {
				continue
			}
			seenNames[componentName] = struct{}{}
			component := Component{
				Name:      componentName,
				Package:   packageName,
				Source:    file.path,
				SourceRel: relPath(packageRoot, file.path),
				Kind:      ComponentReuse,
			}
			if reason != "" {
				component.Kind = ComponentAppearance
				component.Reason = reason
				addExcluded(file.path, reason)
				unreusable = append(unreusable, componentName+"（"+reason+"）")
			}
			components = append(components, component)
			evidence = append(evidence, Evidence{
				Field:  "component",
				Value:  componentName + " -> " + component.Kind,
				Source: rel,
				Detail: reason,
			})
		}
	}
	sort.Slice(components, func(i, j int) bool {
		if components[i].Name != components[j].Name {
			return components[i].Name < components[j].Name
		}
		return components[i].Source < components[j].Source
	})
	return components, excluded, unreusable, evidence
}

// resolveImportFile 把相对导入解析为本地源文件；忽略样式与资源导入。
func resolveImportFile(baseDir, specifier string) string {
	clean := path.Clean(strings.ReplaceAll(specifier, `\`, "/"))
	target := filepath.Join(baseDir, filepath.FromSlash(clean))
	candidates := []string{target}
	for _, ext := range []string{".ts", ".tsx", ".js", ".jsx", ".vue", ".mjs", ".cjs"} {
		candidates = append(candidates, target+ext)
	}
	for _, ext := range []string{".ts", ".tsx", ".js", ".jsx", ".vue", ".mjs", ".cjs"} {
		candidates = append(candidates, filepath.Join(target, "index"+ext))
	}
	for _, candidate := range candidates {
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return filepath.Clean(candidate)
		}
	}
	return ""
}

// detectExcludedPaths 枚举目标包中不得作为组件加载的生产启动、认证与真实写接口文件。
func detectExcludedPaths(packageRoot, workspaceRoot string) ([]Excluded, []string) {
	excluded := make([]Excluded, 0)
	unreusable := make([]string, 0)
	seen := make(map[string]struct{})
	srcRoot := filepath.Join(packageRoot, "src")
	if !dirExists(srcRoot) {
		return excluded, unreusable
	}
	_ = filepath.Walk(srcRoot, func(path string, info os.FileInfo, err error) error {
		if err != nil || info == nil || info.IsDir() {
			return nil
		}
		rel := relPath(workspaceRoot, path)
		content := ""
		// 只读取源码文件判断副作用特征，避免扫描二进制资源。
		lower := strings.ToLower(path)
		isSource := strings.HasSuffix(lower, ".ts") || strings.HasSuffix(lower, ".tsx") ||
			strings.HasSuffix(lower, ".js") || strings.HasSuffix(lower, ".jsx") || strings.HasSuffix(lower, ".vue")
		if isSource {
			content = readText(path)
		}
		relToPackage := relPathOrEmpty(packageRoot, path)
		for _, rule := range exclusionRules {
			// 入口规则用相对目标包的路径判定；其余规则用工作区相对路径记录证据。
			if !rule.Match(relToPackage, content) {
				continue
			}
			if _, dup := seen[path]; dup {
				break
			}
			seen[path] = struct{}{}
			excluded = append(excluded, Excluded{Path: rel, AbsPath: path, Reason: rule.Reason})
			unreusable = append(unreusable, rel+"（"+rule.Reason+"）")
			break
		}
		return nil
	})
	sort.Slice(excluded, func(i, j int) bool { return excluded[i].Path < excluded[j].Path })
	return excluded, unreusable
}

// detectThirdPartyComponents 根据检测到的 UI 库导出符号，产出待目录校验的组件候选。
func detectThirdPartyComponents(packageRoot string, lib detectedUI) []Component {
	if !lib.Spec.PackageIsModule() {
		return nil
	}
	moduleRoot := filepath.Join(packageRoot, "node_modules", filepath.FromSlash(lib.Spec.Package))
	if !dirExists(moduleRoot) {
		return nil
	}
	components := make([]Component, 0)
	switch lib.Spec.Name {
	case "element-plus", "antd", "ant-design-vue", "naive-ui", "vant", "tdesign-vue-next", "arco-design":
		for _, name := range defaultLibraryComponents(lib.Spec.Name) {
			components = append(components, Component{
				Name:      name,
				Package:   lib.Spec.Package,
				Kind:      ComponentReuse,
				SourceRel: lib.Spec.Package,
			})
		}
	}
	return components
}

// PackageIsModule 判断 UI 库是否为 node_modules 中的第三方包。
func (s uiLibrarySpec) PackageIsModule() bool {
	return s.Name != "local" && s.Package != "" && !strings.HasPrefix(s.Package, "src/") && !strings.HasPrefix(s.Package, "./")
}

// defaultLibraryComponents 返回各 UI 库常用的基础展示组件名，引擎只有在包导出中确实存在时才映射。
func defaultLibraryComponents(library string) []string {
	switch library {
	case "element-plus":
		return []string{"ElButton", "ElTag", "ElInput", "ElDialog", "ElCard", "ElTable"}
	case "antd":
		return []string{"Button", "Tag", "Input", "Modal", "Card", "Table"}
	case "ant-design-vue":
		return []string{"Button", "Tag", "Input", "Modal", "Card", "Table"}
	case "naive-ui":
		return []string{"NButton", "NTag", "NInput", "NModal", "NCard", "NDataTable"}
	case "vant":
		return []string{"Button", "Tag", "Field", "Popup", "Cell"}
	case "tdesign-vue-next":
		return []string{"Button", "Tag", "Input", "Dialog", "Card", "Table"}
	case "arco-design":
		return []string{"Button", "Tag", "Input", "Modal", "Card", "Table"}
	default:
		return nil
	}
}
