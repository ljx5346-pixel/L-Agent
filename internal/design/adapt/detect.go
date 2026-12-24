package adapt

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// detect 是 Detect 的实现：解析工作区、目标包、锁、别名、主题、UI 库与组件复用计划。
func detect(ctx context.Context, workspacePath string, opts Options) (Result, error) {
	if ctx != nil && ctx.Err() != nil {
		return Result{}, ctx.Err()
	}
	workspaceRoot, err := resolveWorkspace(workspacePath)
	if err != nil {
		return Result{}, err
	}
	targetPath, err := resolveTargetPath(workspaceRoot, opts.TargetPath)
	if err != nil {
		return Result{}, err
	}

	// 从目标页面最近包向上寻找 package.json，记录探测路径作为证据。
	packageRoot, pkg, pkgPath, ok := findNearestPackage(workspaceRoot, targetPath)
	if !ok {
		return Result{
			Status:   StatusNotFound,
			Plan:     Plan{SchemaVersion: SchemaVersion, WorkspaceRoot: workspaceRoot},
			Evidence: []Evidence{},
			Options:  []Option{},
			Reasons:  []string{"目标路径附近未找到 package.json，建议走独立模式"},
		}, nil
	}

	evidence := make([]Evidence, 0, 16)
	reasons := make([]string, 0, 4)
	evidence = append(evidence, Evidence{
		Field:  "package",
		Value:  relPath(workspaceRoot, packageRoot),
		Source: relPath(workspaceRoot, pkgPath),
		Detail: "目标页面最近的 package.json",
	})

	// 多前端仓库限定目标包；无法确定时返回候选。
	if strings.TrimSpace(opts.Overrides.TargetPackage) != "" {
		overrideRoot, err := resolveInside(workspaceRoot, []string{workspaceRoot}, opts.Overrides.TargetPackage)
		if err != nil {
			return Result{}, err
		}
		targetPkg, targetPkgJSON, targetPkgPath, found := findNearestPackage(workspaceRoot, overrideRoot)
		if !found {
			return Result{}, ErrInvalid
		}
		packageRoot, pkg, pkgPath = targetPkg, targetPkgJSON, targetPkgPath
		evidence = append(evidence, Evidence{
			Field:  "targetPackage",
			Value:  relPath(workspaceRoot, packageRoot),
			Source: "override",
			Detail: "调用方覆盖的目标包",
		})
	} else {
		// 未显式指定目标包时，即使没有声明工作区，也检查工作区下是否存在多个前端包。
		workspaceDescriptor, hasWorkspace := findWorkspaceDescriptor(packageRoot, workspaceRoot)
		if hasWorkspace && !within(workspaceDescriptor.Root, packageRoot) && packageRoot != workspaceDescriptor.Root {
			return Result{}, ErrUnsafePath
		}
		candidates := discoverPackages(workspaceDescriptor.Root, workspaceDescriptor)
		if len(candidates) > 1 {
			currentIsListed := false
			for _, candidate := range candidates {
				if candidate.Path == relPath(workspaceRoot, packageRoot) {
					currentIsListed = true
					break
				}
			}
			targetIsInCandidate := false
			for _, candidate := range candidates {
				candidateRoot := filepath.Join(workspaceRoot, filepath.FromSlash(candidate.Path))
				if within(candidateRoot, targetPath) {
					targetIsInCandidate = true
					break
				}
			}
			if !currentIsListed && !targetIsInCandidate {
				// 目标页面不在任何已声明的前端包内，要求调用方指定目标包。
				return Result{
					Status:        StatusNeedsTarget,
					Plan:          Plan{SchemaVersion: SchemaVersion, WorkspaceRoot: workspaceRoot},
					WorkspaceFile: relPathOrEmpty(workspaceRoot, workspaceDescriptor.File),
					Evidence:      evidence,
					Options:       []Option{},
					Candidates:    candidates,
					Reasons:       []string{"多前端仓库中未能将目标页面限定到唯一前端包，请从候选包中指定 targetPackage"},
				}, nil
			}
		} else if len(candidates) == 1 && candidates[0].Path != relPath(workspaceRoot, packageRoot) {
			// 工作区根自身是 package.json 但实际前端包唯一，优先限定到该前端包。
			candidateRoot := filepath.Join(workspaceRoot, filepath.FromSlash(candidates[0].Path))
			if targetPkg, targetPkgJSON, targetPkgPath, found := findNearestPackage(workspaceRoot, candidateRoot); found {
				packageRoot, pkg, pkgPath = targetPkg, targetPkgJSON, targetPkgPath
				if hasWorkspace {
					evidence = append(evidence, Evidence{
						Field:  "targetPackage",
						Value:  candidates[0].Path,
						Source: relPath(workspaceRoot, workspaceDescriptor.File),
						Detail: "工作区唯一前端包候选",
					})
				}
			}
		}
		if hasWorkspace {
			evidence = append(evidence, Evidence{
				Field:  "workspace",
				Value:  relPath(workspaceRoot, workspaceDescriptor.Root),
				Source: relPath(workspaceRoot, workspaceDescriptor.File),
				Detail: "检测到多包工作区声明",
			})
		}
	}

	// 应用框架覆盖或自动推断。
	framework, frameworkSource, frameworkDetail := detectFramework(pkg, packageRoot)
	if override := strings.ToLower(strings.TrimSpace(opts.Overrides.Framework)); override != "" {
		if override != "react" && override != "vue" && override != "html" {
			return Result{}, ErrInvalid
		}
		framework = override
		frameworkSource = "override"
		frameworkDetail = "调用方覆盖的框架"
	}
	if framework == "" {
		return Result{
			Status:   StatusNotFound,
			Plan:     Plan{SchemaVersion: SchemaVersion, WorkspaceRoot: workspaceRoot, PackageRoot: packageRoot, PackageManager: packageManager(pkg, opts), LockFile: ""},
			Evidence: evidence,
			Options:  []Option{},
			Reasons:  []string{"目标包未声明可识别的前端框架，建议走独立模式"},
		}, nil
	}
	if frameworkDetail != "" {
		evidence = append(evidence, Evidence{Field: "framework", Value: framework, Source: frameworkSource, Detail: frameworkDetail})
	}

	language, languageSource := detectLanguage(pkg, packageRoot, framework)

	// 锁文件与包管理器：覆盖优先，否则从目标包向上寻找最近锁文件。
	pmHint := packageManagerHint(pkg)
	lockFile, lockManager := findLockFile(packageRoot, workspaceRoot, pmHint)
	pm := lockManager
	if pm == "" {
		pm = pmHint
	}
	if pm == "" {
		pm = "npm"
	}
	if override := strings.TrimSpace(opts.Overrides.LockFile); override != "" {
		resolved, resolveErr := resolveInside(workspaceRoot, []string{packageRoot, workspaceRoot}, override)
		if resolveErr != nil {
			return Result{}, resolveErr
		}
		lockFile = resolved
		base := filepath.Base(lockFile)
		switch base {
		case "pnpm-lock.yaml":
			pm = "pnpm"
		case "yarn.lock":
			pm = "yarn"
		case "package-lock.json":
			pm = "npm"
		}
		evidence = append(evidence, Evidence{Field: "lockFile", Value: relPath(workspaceRoot, lockFile), Source: "override", Detail: "调用方覆盖的锁文件"})
	} else if lockFile != "" {
		evidence = append(evidence, Evidence{Field: "lockFile", Value: relPath(workspaceRoot, lockFile), Source: relPath(workspaceRoot, lockFile), Detail: "目标包向上最近的锁文件"})
	} else {
		reasons = append(reasons, "未找到锁文件，原型将无法复用项目依赖，建议独立模式或补齐锁文件")
	}
	if override := strings.ToLower(strings.TrimSpace(opts.Overrides.PackageManager)); override != "" {
		if override != "npm" && override != "pnpm" && override != "yarn" {
			return Result{}, ErrInvalid
		}
		pm = override
		evidence = append(evidence, Evidence{Field: "packageManager", Value: pm, Source: "override", Detail: "调用方覆盖的包管理器"})
	} else {
		evidence = append(evidence, Evidence{Field: "packageManager", Value: pm, Source: relPath(workspaceRoot, pkgPath), Detail: "按锁文件与 packageManager 字段推断"})
	}

	// 路径别名：Vite 配置优先，tsconfig 补充；覆盖项替换同名 find。
	aliases := make([]aliasRule, 0)
	aliasSeen := make(map[string]struct{})
	for _, configName := range []string{"vite.config.ts", "vite.config.js", "vite.config.mjs", "vite.config.cjs"} {
		configPath := filepath.Join(packageRoot, configName)
		if !fileExists(configPath) {
			continue
		}
		for _, item := range extractViteAliases(readText(configPath), configPath, workspaceRoot) {
			for _, rule := range item.Rules {
				if rule.Target == "" {
					continue
				}
				if _, dup := aliasSeen[rule.Find]; dup {
					continue
				}
				aliasSeen[rule.Find] = struct{}{}
				aliases = append(aliases, rule)
			}
			evidence = append(evidence, item.Evidence...)
		}
		break
	}
	tsconfigPath := filepath.Join(packageRoot, "tsconfig.json")
	if fileExists(tsconfigPath) {
		for _, item := range extractTsconfigAliases(readText(tsconfigPath), tsconfigPath, packageRoot, workspaceRoot) {
			for _, rule := range item.Rules {
				if _, dup := aliasSeen[rule.Find]; dup {
					continue
				}
				aliasSeen[rule.Find] = struct{}{}
				aliases = append(aliases, rule)
			}
			evidence = append(evidence, item.Evidence...)
		}
	}
	if overrideRules, aliasErr := resolveAliasOverrides(opts.Overrides.Aliases, workspaceRoot, packageRoot); aliasErr != nil {
		return Result{}, aliasErr
	} else {
		for _, rule := range overrideRules {
			if _, dup := aliasSeen[rule.Find]; dup {
				continue
			}
			aliasSeen[rule.Find] = struct{}{}
			aliases = append(aliases, rule)
			evidence = append(evidence, Evidence{Field: "aliases", Value: rule.Find + " -> " + relPath(workspaceRoot, rule.Target), Source: "override", Detail: "调用方覆盖的路径别名"})
		}
	}

	// 主题与样式：覆盖优先，否则检测 src 下主题/令牌样式。
	themeFiles, themes, defaultTheme, tokenNames, themeEvidence, styling := detectThemeFiles(packageRoot, workspaceRoot)
	evidence = append(evidence, themeEvidence...)
	if len(opts.Overrides.ThemeFiles) > 0 {
		themeFiles = themeFiles[:0]
		for _, raw := range opts.Overrides.ThemeFiles {
			resolved, themeErr := resolveInside(workspaceRoot, []string{packageRoot, workspaceRoot}, raw)
			if themeErr != nil {
				return Result{}, themeErr
			}
			themeFiles = append(themeFiles, resolved)
			evidence = append(evidence, Evidence{Field: "theme", Value: relPath(workspaceRoot, resolved), Source: "override", Detail: "调用方覆盖的主题样式文件"})
		}
	}
	if len(opts.Overrides.Styling) > 0 {
		styling = append([]string(nil), opts.Overrides.Styling...)
		sort.Strings(styling)
		evidence = append(evidence, Evidence{Field: "styling", Value: strings.Join(styling, ", "), Source: "override", Detail: "调用方覆盖的样式方案"})
	}

	// UI 库与本地公共组件。
	uiLib, hasUI, uiEvidence := detectUILibrary(pkg, packageRoot, workspaceRoot)
	evidence = append(evidence, uiEvidence...)
	uiLibraries := make([]UILibrary, 0, 2)
	styleFiles := append([]string(nil), themeFiles...)
	components := make([]Component, 0)
	localExcluded := make([]Excluded, 0)
	unreusable := make([]string, 0)

	if hasUI {
		uiLibraries = append(uiLibraries, uiLib.Library)
		if uiLib.StyleFile != "" {
			styleFiles = append(styleFiles, uiLib.StyleFile)
		}
		reasons = append(reasons, "检测到 UI 库 "+uiLib.Library.Name)
	}
	if override := strings.TrimSpace(opts.Overrides.UILibrary); override != "" {
		// 覆盖允许指定 local 或已检测的 UI 库名。
		uiLibraries = uiLibraries[:0]
		uiLib = detectedUI{Library: UILibrary{Name: override, Source: "override"}}
		hasUI = true
		uiLibraries = append(uiLibraries, uiLib.Library)
		evidence = append(evidence, Evidence{Field: "uiLibrary", Value: override, Source: "override", Detail: "调用方覆盖的 UI 库"})
	}

	// 先枚举需要排除的生产启动、认证与真实写接口文件，再据此判定组件是否依赖这些模块。
	excludedPaths, apiUnreusable := detectExcludedPaths(packageRoot, workspaceRoot)
	knownExcluded := make(map[string]string, len(excludedPaths))
	for _, item := range excludedPaths {
		if item.AbsPath != "" {
			knownExcluded[filepath.Clean(item.AbsPath)] = item.Reason
		}
	}
	localComponents, excluded, localUnreusable, componentEvidence := detectLocalComponents(packageRoot, workspaceRoot, "local", knownExcluded)
	evidence = append(evidence, componentEvidence...)
	localExcluded = append(localExcluded, excluded...)
	unreusable = append(unreusable, localUnreusable...)
	if len(localComponents) > 0 {
		components = append(components, localComponents...)
		if !hasUI || uiLib.Library.Name == "local" {
			uiLibraries = appendUniqueLibrary(uiLibraries, UILibrary{
				Name:        "local",
				DisplayName: "本地公共组件",
				Source:      relPathOrEmpty(workspaceRoot, filepath.Join(packageRoot, "src", "components")),
				Local:       true,
			})
		}
	}
	if hasUI && uiLib.Library.Name != "local" {
		uiLibraries = appendUniqueLibrary(uiLibraries, uiLib.Library)
		components = append(components, detectThirdPartyComponents(packageRoot, uiLib)...)
	}

	// 显式指定的组件名优先，按名称过滤本地组件；未命中则保留全部。
	if len(opts.Overrides.Components) > 0 {
		wanted := make(map[string]struct{}, len(opts.Overrides.Components))
		for _, name := range opts.Overrides.Components {
			wanted[strings.TrimSpace(name)] = struct{}{}
		}
		filtered := make([]Component, 0, len(opts.Overrides.Components))
		for _, component := range components {
			if _, ok := wanted[component.Name]; ok {
				filtered = append(filtered, component)
			}
		}
		components = filtered
	}

	// 生产启动、认证初始化与真实写接口文件从适配与加载范围中排除。
	apiUnreusable = filterOutComponentLines(apiUnreusable, components)
	localExcluded = append(localExcluded, excludedPaths...)
	unreusable = append(unreusable, apiUnreusable...)
	localExcluded = dedupeExcluded(localExcluded)
	unreusable = uniqueStrings(unreusable)

	entry := detectEntry(packageRoot, framework, language)
	if entry != "" {
		evidence = append(evidence, Evidence{Field: "entry", Value: entry, Source: relPath(workspaceRoot, filepath.Join(packageRoot, filepath.FromSlash(entry))), Detail: "目标包页面入口"})
	}

	// 别名转成引擎可用的绝对路径映射。
	aliasMap := make(map[string]string, len(aliases))
	aliasDetails := make([]aliasRule, 0, len(aliases))
	for _, rule := range aliases {
		target := rule.Target
		resolved := target
		if !filepath.IsAbs(target) {
			if candidate, err := resolveInside(workspaceRoot, []string{packageRoot, workspaceRoot}, target); err == nil {
				resolved = candidate
			} else {
				continue
			}
		}
		if !within(workspaceRoot, resolved) {
			continue
		}
		aliasMap[rule.Find] = resolved
		aliasDetails = append(aliasDetails, aliasRule{Find: rule.Find, Target: resolved, Source: rule.Source, Local: true})
	}
	// 统一框架实例：确保 react/react-dom（或 vue）始终从目标包自身依赖解析到同一份副本，
	// 避免原型内组件与边界组件各自打包框架造成两份实例。
	frameworkInstances := make([]string, 0, 2)
	if framework == "react" {
		for _, dep := range []string{"react", "react-dom"} {
			candidate := filepath.Join(packageRoot, "node_modules", dep)
			if !dirExists(candidate) {
				continue
			}
			frameworkInstances = append(frameworkInstances, dep)
			if _, exists := aliasMap[dep]; exists {
				continue
			}
			aliasMap[dep] = candidate
			evidence = append(evidence, Evidence{Field: "frameworkInstance", Value: dep, Source: relPath(workspaceRoot, candidate), Detail: "统一框架实例到目标包依赖"})
		}
	}
	if framework == "vue" {
		candidate := filepath.Join(packageRoot, "node_modules", "vue")
		if dirExists(candidate) {
			frameworkInstances = append(frameworkInstances, "vue")
			if _, exists := aliasMap["vue"]; !exists {
				aliasMap["vue"] = candidate
				evidence = append(evidence, Evidence{Field: "frameworkInstance", Value: "vue", Source: relPath(workspaceRoot, candidate), Detail: "统一框架实例到目标包依赖"})
			}
		}
	}
	// 组件复用只读映射选的组件可能间接导入框架运行库，统一别名已让解析落到目标包；
	// 这里额外声明框架实例清单，供引擎插件按真实路径去重，避免原型与项目各打一份。

	plan := Plan{
		SchemaVersion:      SchemaVersion,
		Framework:          framework,
		Language:           language,
		TargetPackage:      relPathOrEmpty(workspaceRoot, packageRoot),
		PackageRoot:        packageRoot,
		WorkspaceRoot:      workspaceRoot,
		PackageManager:     pm,
		LockFile:           lockFile,
		Entry:              entry,
		UILibrary:          uiLib.Library.Name,
		Styling:            styling,
		ThemeFiles:         themeFiles,
		StyleFiles:         dedupeStrings(styleFiles),
		Themes:             themes,
		DefaultTheme:       defaultTheme,
		TokenNames:         tokenNames,
		Aliases:            aliasMap,
		FrameworkInstances: frameworkInstances,
		Components:         components,
		Excluded:           localExcluded,
	}
	if plan.Language == "" {
		plan.Language = language
	}

	// 可覆盖选项：向 Agent 展示当前值与候选取值。
	options := make([]Option, 0, 8)
	options = append(options,
		Option{Field: "targetPackage", Label: "目标包", Current: plan.TargetPackage, Description: "多前端仓库中用目标包限定解析范围"},
		Option{Field: "framework", Label: "框架", Current: framework, Choices: []string{"react", "vue", "html"}, Description: "覆盖自动推断的前端框架"},
		Option{Field: "packageManager", Label: "包管理器", Current: pm, Choices: []string{"npm", "pnpm", "yarn"}, Description: "覆盖自动推断的包管理器"},
		Option{Field: "lockFile", Label: "锁文件", Current: relPathOrEmpty(workspaceRoot, lockFile), Description: "覆盖自动发现的锁文件路径"},
		Option{Field: "styling", Label: "样式方案", Current: strings.Join(styling, ", "), Choices: []string{"css", "scss", "less", "tailwind"}, Description: "覆盖自动识别的样式方案"},
		Option{Field: "uiLibrary", Label: "UI 库", Current: uiLib.Library.Name, Description: "覆盖自动识别的 UI 库，local 表示本地公共组件"},
		Option{Field: "themeFiles", Label: "主题文件", Current: joinRel(workspaceRoot, themeFiles), Description: "覆盖主题与令牌样式文件列表"},
	)
	aliasKeys := make([]string, 0, len(aliasDetails))
	for _, rule := range aliasDetails {
		aliasKeys = append(aliasKeys, rule.Find)
	}
	sort.Strings(aliasKeys)
	options = append(options, Option{Field: "aliases", Label: "路径别名", Current: strings.Join(aliasKeys, ", "), Description: "以 {find: target} 覆盖或补充路径别名"})

	// 记录选择理由与无法复用的依赖。
	reasons = append(reasons,
		"框架 "+framework+"（"+frameworkSource+"）",
		"语言 "+language+"（"+languageSource+"）",
		"目标包 "+plan.TargetPackage,
	)
	if len(unreusable) > 0 {
		reasons = append(reasons, "外观适配组件："+strings.Join(unreusable, "；"))
	}
	if len(components) == 0 {
		reasons = append(reasons, "未发现可复用组件，模板将使用独立基础组件")
	}

	return Result{
		Status:        StatusResolved,
		Plan:          plan,
		WorkspaceFile: workspaceFileOf(packageRoot, workspaceRoot),
		UILibraries:   uiLibraries,
		Evidence:      evidence,
		Options:       options,
		Reasons:       uniqueStrings(reasons),
		Unreusable:    unreusable,
	}, nil
}

func resolveTargetPath(workspaceRoot, targetPath string) (string, error) {
	trimmed := strings.TrimSpace(targetPath)
	if trimmed == "" {
		return workspaceRoot, nil
	}
	resolved, err := resolveInside(workspaceRoot, []string{workspaceRoot}, trimmed)
	if err != nil {
		// 目标页面尚不存在时按词法路径校验，并限定在 package.json 搜索范围内。
		clean := strings.TrimSpace(strings.ReplaceAll(trimmed, `\`, "/"))
		if strings.ContainsRune(clean, 0) || strings.HasPrefix(clean, "/") || strings.Contains(clean, ":") {
			return "", ErrUnsafePath
		}
		for _, seg := range strings.Split(clean, "/") {
			if seg == ".." {
				return "", ErrUnsafePath
			}
		}
		candidate := filepath.Join(workspaceRoot, filepath.FromSlash(clean))
		if !within(workspaceRoot, candidate) {
			return "", ErrUnsafePath
		}
		resolved = candidate
	}
	return resolved, nil
}

// findNearestPackage 从 start 目录向上直到工作区根寻找最近的 package.json。
func findNearestPackage(workspaceRoot, start string) (string, packageJSON, string, bool) {
	info, statErr := os.Stat(start)
	dir := start
	if statErr == nil && !info.IsDir() {
		dir = filepath.Dir(start)
	}
	if !within(workspaceRoot, dir) {
		dir = workspaceRoot
	}
	for {
		if pkg, ok := readPackageJSON(dir); ok {
			return dir, pkg, filepath.Join(dir, "package.json"), true
		}
		if dir == workspaceRoot || dir == filepath.Dir(dir) {
			break
		}
		dir = filepath.Dir(dir)
	}
	return "", packageJSON{}, "", false
}

// discoverPackages 在工作区声明中列举全部前端包候选。
func discoverPackages(workspaceRoot string, descriptor workspaceDescriptor) []Candidate {
	candidates := make([]Candidate, 0)
	seen := make(map[string]struct{})
	addDir := func(dir string) {
		resolved, err := filepath.EvalSymlinks(dir)
		if err != nil || !within(workspaceRoot, resolved) || !dirExists(resolved) {
			return
		}
		pkg, ok := readPackageJSON(resolved)
		if !ok || !isFrontendPackage(resolved, pkg) {
			return
		}
		rel := relPathOrEmpty(workspaceRoot, resolved)
		if _, dup := seen[rel]; dup {
			return
		}
		seen[rel] = struct{}{}
		framework, _, _ := detectFramework(pkg, resolved)
		candidates = append(candidates, Candidate{Path: rel, Name: pkg.Name, Framework: framework})
	}
	// 工作区根自身也可能是前端包（如本仓库的 web/ 子目录与根无 package.json 的情形）。
	for _, pattern := range workspacePackagePatterns(descriptor) {
		for _, match := range expandWorkspacePattern(workspaceRoot, pattern) {
			addDir(match)
		}
	}
	// 工作区根自身是前端包时也作为候选。
	if _, ok := readPackageJSON(workspaceRoot); ok {
		addDir(workspaceRoot)
	}
	// 未声明 packages 或声明未覆盖时，补充工作区一级前端子目录，避免遗漏候选。
	if entries, err := os.ReadDir(workspaceRoot); err == nil {
		for _, entry := range entries {
			if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") || entry.Name() == "node_modules" {
				continue
			}
			addDir(filepath.Join(workspaceRoot, entry.Name()))
		}
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].Path < candidates[j].Path })
	return candidates
}

// workspacePackagePatterns 从工作区声明中提取 packages 通配列表。
func workspacePackagePatterns(descriptor workspaceDescriptor) []string {
	raw := readText(descriptor.File)
	patterns := make([]string, 0)
	if strings.HasSuffix(strings.ToLower(descriptor.File), "pnpm-workspace.yaml") {
		inPackages := false
		for _, line := range strings.Split(raw, "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "packages:") {
				inPackages = true
				continue
			}
			if inPackages {
				if trimmed == "" || strings.HasPrefix(trimmed, "#") {
					continue
				}
				if !strings.HasPrefix(trimmed, "-") {
					break
				}
				item := strings.TrimSpace(strings.TrimPrefix(trimmed, "-"))
				item = strings.Trim(item, `"'`)
				if item != "" && !strings.HasPrefix(item, "!") {
					patterns = append(patterns, item)
				}
			}
		}
		return patterns
	}
	var pkg packageJSON
	if json.Unmarshal([]byte(raw), &pkg) == nil {
		var list []string
		if json.Unmarshal(pkg.Workspaces, &list) == nil && len(list) > 0 {
			for _, item := range list {
				if item != "" && !strings.HasPrefix(item, "!") {
					patterns = append(patterns, item)
				}
			}
			return patterns
		}
		var object struct {
			Packages []string `json:"packages"`
		}
		if json.Unmarshal(pkg.Workspaces, &object) == nil {
			for _, item := range object.Packages {
				if item != "" && !strings.HasPrefix(item, "!") {
					patterns = append(patterns, item)
				}
			}
		}
	}
	return patterns
}

// expandWorkspacePattern 把 packages 模式展开为具体目录。支持精确路径与末尾 "*"。
func expandWorkspacePattern(workspaceRoot, pattern string) []string {
	clean := strings.TrimSpace(strings.TrimSuffix(strings.ReplaceAll(pattern, `\`, "/"), "/"))
	if clean == "" || strings.HasPrefix(clean, "/") || strings.Contains(clean, ":") || strings.Contains(clean, "..") {
		return nil
	}
	if strings.HasSuffix(clean, "/*") || strings.HasSuffix(clean, "/**") {
		parentPattern := strings.TrimSuffix(strings.TrimSuffix(clean, "/**"), "/*")
		parent, err := safeJoin(workspaceRoot, parentPattern)
		if err != nil || !dirExists(parent) {
			return nil
		}
		entries, readErr := os.ReadDir(parent)
		if readErr != nil {
			return nil
		}
		out := make([]string, 0, len(entries))
		for _, entry := range entries {
			if entry.IsDir() && !strings.HasPrefix(entry.Name(), ".") && entry.Name() != "node_modules" {
				out = append(out, filepath.Join(parent, entry.Name()))
			}
		}
		return out
	}
	if strings.Contains(clean, "*") {
		return nil
	}
	dir, err := safeJoin(workspaceRoot, clean)
	if err != nil {
		return nil
	}
	return []string{dir}
}

// workspaceFileOf 返回工作区描述文件路径（若有）。
func workspaceFileOf(packageRoot, workspaceRoot string) string {
	if descriptor, ok := findWorkspaceDescriptor(packageRoot, workspaceRoot); ok {
		return relPathOrEmpty(workspaceRoot, descriptor.File)
	}
	return ""
}

// detectEntry 返回目标包页面入口的相对路径，供 Agent 定位源码。
func detectEntry(packageRoot, framework, language string) string {
	candidates := []string{}
	switch framework {
	case "react":
		if language == "jsx" {
			candidates = []string{"src/App.jsx", "src/App.tsx", "src/main.jsx", "src/main.tsx"}
		} else {
			candidates = []string{"src/App.tsx", "src/App.jsx", "src/main.tsx", "src/main.jsx"}
		}
	case "vue":
		candidates = []string{"src/App.vue", "src/main.ts", "src/main.js"}
	case "html":
		candidates = []string{"index.html"}
	default:
		candidates = []string{"index.html"}
	}
	for _, rel := range candidates {
		if fileExists(filepath.Join(packageRoot, filepath.FromSlash(rel))) {
			return rel
		}
	}
	return ""
}

func packageManager(pkg packageJSON, opts Options) string {
	if override := strings.TrimSpace(opts.Overrides.PackageManager); override != "" {
		switch override {
		case "npm", "pnpm", "yarn":
			return override
		}
	}
	if hint := packageManagerHint(pkg); hint != "" {
		return hint
	}
	return "npm"
}

func appendUniqueLibrary(list []UILibrary, lib UILibrary) []UILibrary {
	for _, item := range list {
		if item.Name == lib.Name {
			return list
		}
	}
	return append(list, lib)
}

func dedupeExcluded(items []Excluded) []Excluded {
	seen := make(map[string]struct{}, len(items))
	out := make([]Excluded, 0, len(items))
	for _, item := range items {
		if item.Path == "" {
			continue
		}
		if _, dup := seen[item.Path]; dup {
			continue
		}
		seen[item.Path] = struct{}{}
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

func filterOutComponentLines(lines []string, components []Component) []string {
	// 排除文件中已作为组件出现的行（外观适配组件由组件列表单独说明），避免重复记录。
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		keep := true
		for _, component := range components {
			if strings.HasPrefix(line, relBase(component)) {
				keep = false
				break
			}
		}
		if keep {
			out = append(out, line)
		}
	}
	return out
}

func relBase(component Component) string {
	if component.SourceRel != "" {
		return filepath.ToSlash(component.SourceRel)
	}
	return component.Source
}

func uniqueStrings(items []string) []string {
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, item := range items {
		if item == "" {
			continue
		}
		if _, dup := seen[item]; dup {
			continue
		}
		seen[item] = struct{}{}
		out = append(out, item)
	}
	return out
}

func dedupeStrings(items []string) []string {
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, item := range items {
		if item == "" {
			continue
		}
		if _, dup := seen[item]; dup {
			continue
		}
		seen[item] = struct{}{}
		out = append(out, item)
	}
	return out
}

func joinRel(workspaceRoot string, files []string) string {
	parts := make([]string, 0, len(files))
	for _, file := range files {
		parts = append(parts, relPathOrEmpty(workspaceRoot, file))
	}
	return strings.Join(parts, ", ")
}
