package adapt

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var (
	tokenPattern         = regexp.MustCompile(`(?m)(--[A-Za-z0-9_-]+)\s*:`)
	themeSelectorPattern = regexp.MustCompile(`\[data-theme\s*=\s*['"]?([A-Za-z0-9_-]+)['"]?\]`)
)

// uiLibrarySpec 描述一个可识别的第三方 UI 组件库及其样式入口。
type uiLibrarySpec struct {
	Name      string
	Package   string
	StylePath string
	// Prefix 是该库导出的组件名公共前缀，用于校验符号存在。
	Prefix string
}

var uiLibrarySpecs = []uiLibrarySpec{
	{Name: "element-plus", Package: "element-plus", StylePath: "dist/index.css", Prefix: "El"},
	{Name: "antd", Package: "antd", StylePath: "dist/reset.css", Prefix: ""},
	{Name: "ant-design-vue", Package: "ant-design-vue", StylePath: "dist/reset.css", Prefix: "A"},
	{Name: "naive-ui", Package: "naive-ui", StylePath: "", Prefix: "N"},
	{Name: "vuetify", Package: "vuetify", StylePath: "dist/vuetify.css", Prefix: "V"},
	{Name: "quasar", Package: "quasar", StylePath: "dist/quasar.css", Prefix: "Q"},
	{Name: "primevue", Package: "primevue", StylePath: "", Prefix: ""},
	{Name: "vant", Package: "vant", StylePath: "lib/index.css", Prefix: ""},
	{Name: "tdesign-vue-next", Package: "tdesign-vue-next", StylePath: "dist/tdesign.css", Prefix: "T"},
	{Name: "mantine", Package: "@mantine/core", StylePath: "styles.css", Prefix: ""},
	{Name: "chakra-ui", Package: "@chakra-ui/react", StylePath: "", Prefix: ""},
	{Name: "material-ui", Package: "@mui/material", StylePath: "", Prefix: ""},
	{Name: "arco-design", Package: "@arco-design/web-react", StylePath: "dist/css/arco.css", Prefix: ""},
}

// detectedUI 是检测到的 UI 库信息。
type detectedUI struct {
	Library   UILibrary
	StyleFile string
	Spec      uiLibrarySpec
	Evidence  Evidence
}

// detectUILibrary 按目标包依赖与本地公共组件目录识别 UI 库。
func detectUILibrary(pkg packageJSON, packageRoot, workspaceRoot string) (detectedUI, bool, []Evidence) {
	evidence := make([]Evidence, 0)
	for _, spec := range uiLibrarySpecs {
		version, ok := pkg.depVersion(spec.Package)
		if !ok {
			continue
		}
		styleFile := ""
		if spec.StylePath != "" {
			candidate := filepath.Join(packageRoot, "node_modules", filepath.FromSlash(spec.Package), filepath.FromSlash(spec.StylePath))
			if fileExists(candidate) {
				styleFile = candidate
			}
		}
		item := detectedUI{
			Library: UILibrary{
				Name:        spec.Name,
				DisplayName: spec.Name,
				Version:     version,
				Source:      "package.json",
			},
			StyleFile: styleFile,
			Spec:      spec,
			Evidence: Evidence{
				Field:  "uiLibrary",
				Value:  spec.Package + "@" + version,
				Source: "package.json",
				Detail: "dependencies/UI 库声明",
			},
		}
		evidence = append(evidence, item.Evidence)
		return item, true, evidence
	}

	// 目标包内存在 src/components 时视为本地公共组件库。
	componentsDir := filepath.Join(packageRoot, "src", "components")
	if dirExists(componentsDir) {
		entry := ""
		for _, name := range []string{"index.ts", "index.tsx", "index.js", "index.jsx"} {
			if fileExists(filepath.Join(componentsDir, name)) {
				entry = filepath.Join(componentsDir, name)
				break
			}
		}
		if entry != "" {
			item := detectedUI{
				Library: UILibrary{
					Name:        "local",
					DisplayName: "本地公共组件",
					Source:      relPath(workspaceRoot, entry),
					Local:       true,
				},
				StyleFile: styleFileForDir(componentsDir),
				Spec: uiLibrarySpec{
					Name:    "local",
					Package: relPathOrEmpty(packageRoot, componentsDir),
					Prefix:  "",
				},
				Evidence: Evidence{
					Field:  "uiLibrary",
					Value:  "local",
					Source: relPath(workspaceRoot, entry),
					Detail: "目标包存在 src/components 公共组件导出入口",
				},
			}
			evidence = append(evidence, item.Evidence)
			return item, true, evidence
		}
	}
	return detectedUI{}, false, evidence
}

// styleFileForDir 返回目录下最常见的样式入口文件绝对路径。
func styleFileForDir(dir string) string {
	for _, name := range []string{"components.css", "index.css", "styles.css", "style.css", "components.scss", "index.scss"} {
		candidate := filepath.Join(dir, name)
		if fileExists(candidate) {
			return candidate
		}
	}
	return ""
}

// detectThemeFiles 按已知命名和内容特征收集目标包样式文件，按加载顺序排序。
func detectThemeFiles(packageRoot, workspaceRoot string) (files []string, themes []string, defaultTheme string, tokenNames []string, evidence []Evidence, styling []string) {
	roots := []string{
		filepath.Join(packageRoot, "src", "theme"),
		filepath.Join(packageRoot, "src", "styles"),
		filepath.Join(packageRoot, "src", "assets"),
		filepath.Join(packageRoot, "src"),
	}
	candidates := []string{
		"src/theme/tokens.css",
		"src/theme/base.css",
		"src/theme/index.css",
		"src/styles/tokens.css",
		"src/styles/global.css",
		"src/styles/index.css",
		"src/styles/main.css",
		"src/styles.scss",
		"src/styles.css",
		"src/index.css",
		"src/App.css",
		"src/app.css",
		"src/main.css",
	}
	seen := make(map[string]struct{})
	ordered := make([]string, 0, len(candidates))
	for _, rel := range candidates {
		full := filepath.Join(packageRoot, filepath.FromSlash(rel))
		if !fileExists(full) {
			continue
		}
		if _, dup := seen[full]; dup {
			continue
		}
		seen[full] = struct{}{}
		ordered = append(ordered, full)
	}
	// 其余未匹配命名的 src 顶层 css/scss 也纳入候选，但不越出 src。
	for _, root := range roots {
		if !dirExists(root) {
			continue
		}
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			lower := strings.ToLower(entry.Name())
			if !strings.HasSuffix(lower, ".css") && !strings.HasSuffix(lower, ".scss") && !strings.HasSuffix(lower, ".less") {
				continue
			}
			full := filepath.Join(root, entry.Name())
			if _, dup := seen[full]; dup {
				continue
			}
			seen[full] = struct{}{}
			ordered = append(ordered, full)
		}
	}
	sort.SliceStable(ordered, func(i, j int) bool {
		return orderIndex(ordered[i], candidateOrder) < orderIndex(ordered[j], candidateOrder)
	})

	usedStyling := make(map[string]struct{})
	themeSet := make(map[string]struct{})
	tokenSet := make(map[string]struct{})
	for _, full := range ordered {
		rel := relPath(workspaceRoot, full)
		content := readText(full)
		isTheme := false
		if tokenPattern.MatchString(content) {
			isTheme = true
		}
		if strings.Contains(strings.ToLower(full), "token") || strings.Contains(strings.ToLower(full), "theme") {
			isTheme = true
		}
		if isTheme {
			files = append(files, full)
			evidence = append(evidence, Evidence{
				Field:  "theme",
				Value:  rel,
				Source: rel,
				Detail: "检测到主题/令牌样式文件",
			})
			lower := strings.ToLower(filepath.Base(full))
			switch {
			case strings.HasSuffix(lower, ".scss"):
				usedStyling["scss"] = struct{}{}
			case strings.HasSuffix(lower, ".less"):
				usedStyling["less"] = struct{}{}
			default:
				usedStyling["css"] = struct{}{}
			}
		}
		for _, match := range themeSelectorPattern.FindAllStringSubmatch(content, -1) {
			value := strings.TrimSpace(match[1])
			if value != "" && value != "root" {
				themeSet[value] = struct{}{}
			}
		}
		for _, match := range tokenPattern.FindAllStringSubmatch(content, -1) {
			tokenSet[match[1]] = struct{}{}
		}
	}
	for name := range themeSet {
		themes = append(themes, name)
	}
	sort.Strings(themes)
	if len(themes) > 0 {
		for _, preferred := range []string{"night", "dark", "paper", "light"} {
			for _, item := range themes {
				if item == preferred {
					defaultTheme = item
					break
				}
			}
			if defaultTheme != "" {
				break
			}
		}
		if defaultTheme == "" {
			defaultTheme = themes[0]
		}
	}
	for name := range tokenSet {
		tokenNames = append(tokenNames, name)
	}
	sort.Strings(tokenNames)
	if len(tokenNames) > 0 {
		evidence = append(evidence, Evidence{
			Field:  "tokens",
			Value:  strings.Join(tokenNames[:minInt(len(tokenNames), 12)], ", "),
			Source: "主题样式文件",
			Detail: "CSS 变量定义",
		})
	}
	for name := range usedStyling {
		styling = append(styling, name)
	}
	// 检测 Tailwind 指令与配置。
	tailwindFound := false
	for _, full := range ordered {
		if strings.Contains(readText(full), "@tailwind") {
			tailwindFound = true
			break
		}
	}
	if tailwindFound || fileExists(filepath.Join(packageRoot, "tailwind.config.js")) || fileExists(filepath.Join(packageRoot, "tailwind.config.ts")) || fileExists(filepath.Join(packageRoot, "tailwind.config.cjs")) {
		styling = append(styling, "tailwind")
		evidence = append(evidence, Evidence{Field: "styling", Value: "tailwind", Source: "tailwind.config.* / 样式指令", Detail: "检测到 Tailwind 配置或指令"})
	}
	sort.Strings(styling)
	return files, themes, defaultTheme, tokenNames, evidence, styling
}

// candidateOrder 定义样式文件稳定排序的优先级。
var candidateOrder = []string{
	"theme/tokens", "theme/base", "theme/index", "styles/tokens", "styles/global",
	"styles/index", "styles/main", "styles.css", "app.css", "main.css", "index.css",
	"components.css",
}

func orderIndex(path string, order []string) int {
	normalized := strings.ToLower(filepath.ToSlash(path))
	for i, marker := range order {
		if strings.Contains(normalized, marker) {
			return i
		}
	}
	return len(order)
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
