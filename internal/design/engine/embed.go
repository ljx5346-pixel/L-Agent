// Package engine 提供本地设计工作台隔离的 Vite 驱动、依赖锁与多框架运行模板。
package engine

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// Framework 标识原型运行模板支持的框架类型。
type Framework string

const (
	// FrameworkReact 表示 React + TSX/JSX 原型模板。
	FrameworkReact Framework = "react"
	// FrameworkVue 表示 Vue 3 单文件组件原型模板。
	FrameworkVue Framework = "vue"
	// FrameworkHTML 表示轻量 HTML + JS/TS 原型模板。
	FrameworkHTML Framework = "html"
)

// FrameworkSpec 描述一个原型框架模板的嵌入目录、入口与驱动能力，供 S05 等后续框架扩展注册。
type FrameworkSpec struct {
	ID               Framework
	DisplayName      string
	TemplateDir      string
	DefaultEntry     string
	DriverFramework  string
	SupportsHMR      bool
	SupportsTS       bool
	SupportsSCSS     bool
	SupportsTailwind bool
	Languages        []string
}

// TemplateOptions 控制模板落盘行为。
type TemplateOptions struct {
	// Overwrite 为 false 时跳过目标目录中已存在的文件，避免覆写已有设计稿。
	Overwrite bool
}

// DriverEvent 表示 driver.mjs 向 stdout 输出的结构化 NDJSON 事件。
type DriverEvent struct {
	Timestamp  string   `json:"ts,omitempty"`
	Type       string   `json:"type"`
	Mode       string   `json:"mode,omitempty"`
	Event      string   `json:"event,omitempty"`
	Level      string   `json:"level,omitempty"`
	Phase      string   `json:"phase,omitempty"`
	Code       string   `json:"code,omitempty"`
	ExitCode   int      `json:"exitCode,omitempty"`
	Reason     string   `json:"reason,omitempty"`
	URL        string   `json:"url,omitempty"`
	Host       string   `json:"host,omitempty"`
	Port       int      `json:"port,omitempty"`
	Framework  string   `json:"framework,omitempty"`
	Root       string   `json:"root,omitempty"`
	OutDir     string   `json:"outDir,omitempty"`
	DurationMs int64    `json:"durationMs,omitempty"`
	Files      []string `json:"files,omitempty"`
	Message    string   `json:"message,omitempty"`
	File       string   `json:"file,omitempty"`
	Line       int      `json:"line,omitempty"`
	Column     int      `json:"column,omitempty"`
	Frame      string   `json:"frame,omitempty"`
}

// 模板嵌入只取源码与配置，Vue 目录按文件与 src 子树声明，避免把稿件构建产物 dist 打进可执行文件。
// adapt 目录提供项目组件适配 Vite 插件，随驱动一同释放到运行环境。
//
//go:embed driver.mjs package.json package-lock.json adapt all:react all:html
//go:embed vue/index.html vue/vite.config.ts vue/tsconfig.json all:vue/src
var embeddedAssets embed.FS

var runtimeAssetNames = []string{
	"driver.mjs",
	"package.json",
	"package-lock.json",
}

// runtimeAssetDirs 是随驱动释放的目录资源（项目适配插件）。
var runtimeAssetDirs = []string{"adapt"}

var (
	registryMu sync.RWMutex
	registry   = map[Framework]FrameworkSpec{
		FrameworkReact: {
			ID:               FrameworkReact,
			DisplayName:      "React",
			TemplateDir:      "react",
			DefaultEntry:     "src/main.tsx",
			DriverFramework:  "react",
			SupportsHMR:      true,
			SupportsTS:       true,
			SupportsSCSS:     true,
			SupportsTailwind: true,
			Languages:        []string{"ts", "js"},
		},
		FrameworkVue: {
			ID:               FrameworkVue,
			DisplayName:      "Vue",
			TemplateDir:      "vue",
			DefaultEntry:     "src/main.ts",
			DriverFramework:  "vue",
			SupportsHMR:      true,
			SupportsTS:       true,
			SupportsSCSS:     true,
			SupportsTailwind: true,
			Languages:        []string{"ts", "js"},
		},
		FrameworkHTML: {
			ID:               FrameworkHTML,
			DisplayName:      "HTML",
			TemplateDir:      "html",
			DefaultEntry:     "index.html",
			DriverFramework:  "html",
			SupportsHMR:      true,
			SupportsTS:       true,
			SupportsSCSS:     true,
			SupportsTailwind: true,
			Languages:        []string{"html", "js", "ts"},
		},
	}
)

// RegisterFramework 注册或更新原型框架模板描述，为后续框架扩展（如 Vue）提供统一入口。
func RegisterFramework(spec FrameworkSpec) error {
	if spec.ID == "" {
		return errors.New("framework id must not be empty")
	}
	if spec.TemplateDir == "" {
		return fmt.Errorf("framework %q template dir must not be empty", spec.ID)
	}
	registryMu.Lock()
	defer registryMu.Unlock()
	registry[spec.ID] = spec
	return nil
}

// LookupFramework 按框架标识查询已注册的模板描述。
func LookupFramework(id Framework) (FrameworkSpec, bool) {
	registryMu.RLock()
	defer registryMu.RUnlock()
	spec, ok := registry[id]
	return spec, ok
}

// Frameworks 按标识排序返回全部已注册框架描述。
func Frameworks() []FrameworkSpec {
	registryMu.RLock()
	defer registryMu.RUnlock()
	out := make([]FrameworkSpec, 0, len(registry))
	for _, spec := range registry {
		out = append(out, spec)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].ID < out[j].ID
	})
	return out
}

// FS 返回包含驱动脚本、依赖锁与全部框架模板的内嵌只读文件系统。
func FS() fs.FS {
	return embeddedAssets
}

// TemplateFS 返回指定已注册框架对应的模板子目录文件系统。
func TemplateFS(framework Framework) (fs.FS, error) {
	spec, ok := LookupFramework(framework)
	if !ok {
		return nil, fmt.Errorf("unknown design framework %q", framework)
	}
	sub, err := fs.Sub(embeddedAssets, spec.TemplateDir)
	if err != nil {
		return nil, fmt.Errorf("open embedded template %q: %w", spec.TemplateDir, err)
	}
	return sub, nil
}

// ExtractRuntime 将驱动脚本与锁定依赖清单释放到目标环境目录。
func ExtractRuntime(destDir string) error {
	if strings.TrimSpace(destDir) == "" {
		return errors.New("runtime destination directory must not be empty")
	}
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return fmt.Errorf("create runtime directory: %w", err)
	}
	for _, name := range runtimeAssetNames {
		data, err := embeddedAssets.ReadFile(name)
		if err != nil {
			return fmt.Errorf("read embedded runtime asset %q: %w", name, err)
		}
		target := filepath.Join(destDir, name)
		if err := os.WriteFile(target, data, 0o644); err != nil {
			return fmt.Errorf("write runtime asset %q: %w", target, err)
		}
	}
	for _, dir := range runtimeAssetDirs {
		err := fs.WalkDir(embeddedAssets, dir, func(rel string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			target := filepath.Join(destDir, filepath.FromSlash(rel))
			if d.IsDir() {
				return os.MkdirAll(target, 0o755)
			}
			data, readErr := embeddedAssets.ReadFile(rel)
			if readErr != nil {
				return fmt.Errorf("read embedded runtime asset %q: %w", rel, readErr)
			}
			if mkErr := os.MkdirAll(filepath.Dir(target), 0o755); mkErr != nil {
				return mkErr
			}
			return os.WriteFile(target, data, 0o644)
		})
		if err != nil {
			return fmt.Errorf("extract runtime directory %q: %w", dir, err)
		}
	}
	return nil
}

// ExtractTemplate 将指定框架的初始模板释放到设计稿根目录。
func ExtractTemplate(framework Framework, destDir string, opts TemplateOptions) error {
	if strings.TrimSpace(destDir) == "" {
		return errors.New("template destination directory must not be empty")
	}
	srcFS, err := TemplateFS(framework)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return fmt.Errorf("create template directory: %w", err)
	}

	return fs.WalkDir(srcFS, ".", func(rel string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if rel == "." {
			return nil
		}
		target := filepath.Join(destDir, filepath.FromSlash(rel))
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !opts.Overwrite {
			if _, statErr := os.Stat(target); statErr == nil {
				return nil
			}
		}
		data, readErr := fs.ReadFile(srcFS, rel)
		if readErr != nil {
			return fmt.Errorf("read embedded template file %q: %w", rel, readErr)
		}
		if mkErr := os.MkdirAll(filepath.Dir(target), 0o755); mkErr != nil {
			return mkErr
		}
		return os.WriteFile(target, data, 0o644)
	})
}

// ParseDriverEvent 解析 driver.mjs 输出的单行 NDJSON 事件。
func ParseDriverEvent(line string) (DriverEvent, error) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return DriverEvent{}, errors.New("empty driver event line")
	}
	var ev DriverEvent
	if err := json.Unmarshal([]byte(trimmed), &ev); err != nil {
		return DriverEvent{}, err
	}
	return ev, nil
}
