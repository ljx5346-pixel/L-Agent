package adapt

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// packageJSON 只解析检测需要的 manifest 字段。
type packageJSON struct {
	Name                 string            `json:"name"`
	Version              string            `json:"version"`
	Main                 string            `json:"main"`
	Module               string            `json:"module"`
	PackageManager       string            `json:"packageManager"`
	Dependencies         map[string]string `json:"dependencies"`
	DevDependencies      map[string]string `json:"devDependencies"`
	PeerDependencies     map[string]string `json:"peerDependencies"`
	OptionalDependencies map[string]string `json:"optionalDependencies"`
	Workspaces           json.RawMessage   `json:"workspaces"`
	Scripts              map[string]string `json:"scripts"`
}

// readPackageJSON 读取并解析目录下的 package.json。
func readPackageJSON(dir string) (packageJSON, bool) {
	raw, err := os.ReadFile(filepath.Join(dir, "package.json"))
	if err != nil {
		return packageJSON{}, false
	}
	var pkg packageJSON
	if err := json.Unmarshal(raw, &pkg); err != nil {
		return packageJSON{}, false
	}
	return pkg, true
}

// depVersion 返回依赖在三类 dependencies 中的声明版本。
func (p packageJSON) depVersion(name string) (string, bool) {
	if v, ok := p.Dependencies[name]; ok {
		return v, true
	}
	if v, ok := p.DevDependencies[name]; ok {
		return v, true
	}
	if v, ok := p.PeerDependencies[name]; ok {
		return v, true
	}
	if v, ok := p.OptionalDependencies[name]; ok {
		return v, true
	}
	return "", false
}

// allDeps 返回合并后的依赖表，dev 覆盖 runtime 无关，仅用于存在性检测。
func (p packageJSON) allDeps() map[string]string {
	out := make(map[string]string, len(p.Dependencies)+len(p.DevDependencies))
	for name, version := range p.Dependencies {
		out[name] = version
	}
	for name, version := range p.DevDependencies {
		out[name] = version
	}
	for name, version := range p.OptionalDependencies {
		if _, exists := out[name]; !exists {
			out[name] = version
		}
	}
	return out
}

// frontendSignals 返回目录中体现前端工程的标记文件是否存在。
func frontendSignals(dir string) []string {
	signals := make([]string, 0, 4)
	for _, name := range []string{"index.html", "vite.config.ts", "vite.config.js", "vite.config.mjs", "vite.config.cjs", "vite.config.tsx"} {
		if fileExists(filepath.Join(dir, name)) {
			signals = append(signals, name)
		}
	}
	for _, name := range []string{"src/main.tsx", "src/main.jsx", "src/main.ts", "src/main.js", "src/App.tsx", "src/App.jsx", "src/App.vue", "app.vue"} {
		if fileExists(filepath.Join(dir, filepath.FromSlash(name))) {
			signals = append(signals, name)
		}
	}
	return signals
}

// isFrontendPackage 判断包是否具备前端应用特征：声明前端框架运行库或含 Vite 配置与入口信号。
// 仅声明框架依赖的多包成员也计为候选，避免多前端工作区漏报候选而误选其他包。
func isFrontendPackage(dir string, pkg packageJSON) bool {
	frameworks := []string{"react", "react-dom", "vue", "nuxt", "next", "svelte", "solid-js"}
	for _, name := range frameworks {
		if _, ok := pkg.depVersion(name); ok {
			return true
		}
	}
	if len(frontendSignals(dir)) == 0 {
		return false
	}
	for _, name := range []string{"vite", "@vitejs/plugin-react", "@vitejs/plugin-vue"} {
		if _, ok := pkg.depVersion(name); ok {
			return true
		}
	}
	return false
}

// detectFramework 从依赖声明与配置文件推断框架。
func detectFramework(pkg packageJSON, dir string) (framework string, source string, detail string) {
	if version, ok := pkg.depVersion("vue"); ok {
		return "vue", "package.json", "dependencies.vue = " + version
	}
	if version, ok := pkg.depVersion("react"); ok {
		if _, dom := pkg.depVersion("react-dom"); dom {
			return "react", "package.json", "dependencies.react = " + version + ", react-dom 已声明"
		}
		return "react", "package.json", "dependencies.react = " + version
	}
	if version, ok := pkg.depVersion("@vitejs/plugin-vue"); ok {
		return "vue", "package.json", "devDependencies.@vitejs/plugin-vue = " + version
	}
	if version, ok := pkg.depVersion("@vitejs/plugin-react"); ok {
		return "react", "package.json", "devDependencies.@vitejs/plugin-react = " + version
	}
	if fileExists(filepath.Join(dir, "src", "App.vue")) {
		return "vue", "src/App.vue", "检测到 Vue 单文件组件入口"
	}
	if fileExists(filepath.Join(dir, "index.html")) {
		return "html", "index.html", "仅检测到静态 HTML 入口"
	}
	return "", "", ""
}

// detectLanguage 返回框架对应的语言取值与证据。
func detectLanguage(pkg packageJSON, dir, framework string) (language string, source string) {
	hasTypescript := false
	tsSource := "package.json"
	if _, ok := pkg.depVersion("typescript"); ok {
		hasTypescript = true
	} else if fileExists(filepath.Join(dir, "tsconfig.json")) {
		hasTypescript = true
		tsSource = "tsconfig.json"
	}
	switch framework {
	case "react":
		if hasTypescript {
			return "tsx", tsSource
		}
		return "jsx", tsSource
	case "vue":
		if hasTypescript {
			return "ts", tsSource
		}
		return "js", tsSource
	case "html":
		return "html", "index.html"
	default:
		return "", tsSource
	}
}

// lockCandidates 按包管理器给出优先锁文件顺序。
func lockCandidates(pm string) []string {
	switch pm {
	case "pnpm":
		return []string{"pnpm-lock.yaml", "package-lock.json", "yarn.lock"}
	case "yarn":
		return []string{"yarn.lock", "package-lock.json", "pnpm-lock.yaml"}
	default:
		return []string{"package-lock.json", "pnpm-lock.yaml", "yarn.lock"}
	}
}

// findLockFile 从包根向上直到工作区根寻找最近锁文件。
func findLockFile(packageRoot, workspaceRoot, hintedPM string) (path, manager string) {
	order := lockCandidates(hintedPM)
	for dir := packageRoot; ; dir = filepath.Dir(dir) {
		for _, name := range order {
			candidate := filepath.Join(dir, name)
			if fileExists(candidate) {
				switch name {
				case "pnpm-lock.yaml":
					return candidate, "pnpm"
				case "yarn.lock":
					return candidate, "yarn"
				default:
					return candidate, "npm"
				}
			}
		}
		if dir == workspaceRoot || dir == filepath.Dir(dir) {
			break
		}
	}
	return "", ""
}

// packageManagerHint 从 package.json 的 packageManager 字段提取包管理器名。
func packageManagerHint(pkg packageJSON) string {
	value := strings.TrimSpace(pkg.PackageManager)
	if value == "" {
		return ""
	}
	if i := strings.IndexAny(value, "@"); i > 0 {
		value = value[:i]
	}
	switch value {
	case "pnpm", "yarn", "npm":
		return value
	}
	return ""
}

// workspaceDescriptor 描述多包工作区根与描述文件。
type workspaceDescriptor struct {
	Root string
	File string
}

// findWorkspaceDescriptor 从包根向上寻找带 packages 字段的工作区描述文件。
func findWorkspaceDescriptor(packageRoot, workspaceRoot string) (workspaceDescriptor, bool) {
	for dir := packageRoot; ; dir = filepath.Dir(dir) {
		for _, name := range []string{"pnpm-workspace.yaml", "package.json"} {
			candidate := filepath.Join(dir, name)
			if !fileExists(candidate) {
				continue
			}
			raw, err := os.ReadFile(candidate)
			if err != nil {
				continue
			}
			if name == "pnpm-workspace.yaml" {
				if pnpmWorkspaceHasPackages(string(raw)) {
					return workspaceDescriptor{Root: dir, File: candidate}, true
				}
				continue
			}
			var pkg packageJSON
			if json.Unmarshal(raw, &pkg) == nil && len(pkg.Workspaces) > 0 && string(pkg.Workspaces) != "null" {
				var list []string
				var object struct {
					Packages []string `json:"packages"`
				}
				if json.Unmarshal(pkg.Workspaces, &list) == nil && len(list) > 0 {
					return workspaceDescriptor{Root: dir, File: candidate}, true
				}
				if json.Unmarshal(pkg.Workspaces, &object) == nil && len(object.Packages) > 0 {
					return workspaceDescriptor{Root: dir, File: candidate}, true
				}
			}
		}
		if dir == workspaceRoot || dir == filepath.Dir(dir) {
			break
		}
	}
	return workspaceDescriptor{}, false
}

// pnpmWorkspaceHasPackages 判断 pnpm-workspace.yaml 是否声明了 packages 列表。
func pnpmWorkspaceHasPackages(content string) bool {
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.HasPrefix(trimmed, "packages:") {
			return true
		}
	}
	return false
}
