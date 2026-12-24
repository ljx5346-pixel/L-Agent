// Package catalog 维护本地设计工作台的稿件目录：按工作区真实根或 L 数据目录解析稿件根，
// 以稳定 ID 与原子清单管理入口、技术选型与修订。清单中的未知字段与扩展选项原样保留，
// 内存索引每次从磁盘清单扫描重建，不依赖会话记录。
package catalog

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// SchemaVersion 是当前写出的 design.json 结构版本。
	SchemaVersion = 1

	// idPrefix 是所有稳定稿件 ID 的公共前缀。
	idPrefix = "d-"

	// 框架取值。
	FrameworkReact = "react"
	FrameworkVue   = "vue"
	FrameworkHTML  = "html"

	// AdaptModeProject 表示适配现有项目，AdaptModeStandalone 表示独立稿。
	AdaptModeProject    = "project"
	AdaptModeStandalone = "standalone"

	// 语言取值。
	LanguageTS   = "ts"
	LanguageTSX  = "tsx"
	LanguageJS   = "js"
	LanguageJSX  = "jsx"
	LanguageHTML = "html"

	maxNameRunes   = 120
	maxPages       = 256
	maxRelativeLen = 512
	maxTokenRunes  = 64
)

// 错误类别；daemon 层用 errors.Is 映射为 RPC 错误码。
var (
	// ErrNotFound 表示目标稿件不存在于指定工作区。
	ErrNotFound = errors.New("catalog: 稿件不存在")
	// ErrInvalid 表示参数或清单内容非法。
	ErrInvalid = errors.New("catalog: 参数非法")
	// ErrUnsafePath 表示路径越界、包含穿越片段或指向链接。
	ErrUnsafePath = errors.New("catalog: 路径越界或指向链接")
	// ErrConflict 表示稿件目录已存在或写入冲突。
	ErrConflict = errors.New("catalog: 稿件冲突")
	// ErrWorkspace 表示工作目录不存在或不是目录。
	ErrWorkspace = errors.New("catalog: 工作目录不存在或不是目录")
)

// Source 描述稿件方案来源；Kind 取 new、fork 或 restore。
type Source struct {
	Kind     string `json:"kind,omitempty"`
	DesignID string `json:"designId,omitempty"`
	Revision int    `json:"revision,omitempty"`
}

// Manifest 是 design.json 的持久化结构。未知顶层字段保存在 Extra 中，
// Options 保存技术选型的扩展键值，两者在更新清单时原样写回。
type Manifest struct {
	SchemaVersion int    `json:"schemaVersion"`
	ID            string `json:"id"`
	Name          string `json:"name"`
	// CreatedAt 与 UpdatedAt 是 Unix 毫秒。
	CreatedAt int64 `json:"createdAt"`
	UpdatedAt int64 `json:"updatedAt"`
	// Revision 是稿件修订号，从 1 开始，每次更新递增。
	Revision int `json:"revision"`
	// ArtifactGeneration 是最近一次成功构建产物的代次，由后续运行器维护。
	ArtifactGeneration int                        `json:"artifactGeneration"`
	Framework          string                     `json:"framework"`
	Language           string                     `json:"language"`
	AdaptMode          string                     `json:"adaptMode"`
	TargetPackage      string                     `json:"targetPackage,omitempty"`
	PackageManager     string                     `json:"packageManager,omitempty"`
	Styling            string                     `json:"styling,omitempty"`
	Entry              string                     `json:"entry"`
	Pages              []string                   `json:"pages,omitempty"`
	Source             Source                     `json:"source"`
	Options            map[string]json.RawMessage `json:"options,omitempty"`
	Extra              map[string]json.RawMessage `json:"-"`
}

var manifestKnownKeys = map[string]struct{}{
	"schemaVersion":      {},
	"id":                 {},
	"name":               {},
	"createdAt":          {},
	"updatedAt":          {},
	"revision":           {},
	"artifactGeneration": {},
	"framework":          {},
	"language":           {},
	"adaptMode":          {},
	"targetPackage":      {},
	"packageManager":     {},
	"styling":            {},
	"entry":              {},
	"pages":              {},
	"source":             {},
	"options":            {},
}

// UnmarshalJSON 解析已知字段，并把未知顶层字段保留到 Extra。
func (m *Manifest) UnmarshalJSON(data []byte) error {
	type alias Manifest
	var a alias
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*m = Manifest(a)
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	for key := range manifestKnownKeys {
		delete(raw, key)
	}
	if len(raw) > 0 {
		m.Extra = raw
	} else {
		m.Extra = nil
	}
	return nil
}

// MarshalJSON 写出已知字段并合入 Extra 中的未知顶层字段。
func (m Manifest) MarshalJSON() ([]byte, error) {
	type alias Manifest
	base, err := json.Marshal(alias(m))
	if err != nil {
		return nil, err
	}
	if len(m.Extra) == 0 {
		return base, nil
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(base, &raw); err != nil {
		return nil, err
	}
	for key, value := range m.Extra {
		if _, exists := raw[key]; !exists {
			raw[key] = value
		}
	}
	return json.Marshal(raw)
}

// CreateInput 是创建稿件的入参；零值字段由规范补齐或校验拒绝。
type CreateInput struct {
	Name           string
	Framework      string
	Language       string
	AdaptMode      string
	TargetPackage  string
	PackageManager string
	Styling        string
	Entry          string
	Pages          []string
	Options        map[string]json.RawMessage
}

// Record 是一条稿件记录：清单内容与本地绝对路径。
type Record struct {
	Manifest Manifest
	// Dir 是稿件目录绝对路径，ManifestPath 是其下 design.json 的绝对路径。
	Dir          string
	ManifestPath string
	// WorkspacePath 是所属项目真实根路径；独立稿为空串。
	WorkspacePath string
}

// validateManifest 校验清单的路径与基础字段。strict 为真时额外校验新写入的枚举取值；
// 读取旧清单时保持宽松，以保留未来版本新增的未知选项。
func validateManifest(m *Manifest, strict bool) error {
	if !validID(m.ID) {
		return fmt.Errorf("%w: 稿件 ID %q 非法", ErrInvalid, m.ID)
	}
	m.Name = strings.TrimSpace(m.Name)
	if err := validateName(m.Name); err != nil {
		return err
	}
	if strings.TrimSpace(m.Entry) == "" {
		return fmt.Errorf("%w: 入口不能为空", ErrInvalid)
	}
	entry, err := cleanRelative(m.Entry, false)
	if err != nil {
		return fmt.Errorf("%w: 入口 %q: %v", ErrInvalid, m.Entry, err)
	}
	m.Entry = entry

	pages := make([]string, 0, len(m.Pages))
	seen := make(map[string]struct{}, len(m.Pages))
	for _, raw := range m.Pages {
		p, pErr := cleanRelative(raw, false)
		if pErr != nil {
			return fmt.Errorf("%w: 页面 %q: %v", ErrInvalid, raw, pErr)
		}
		if _, ok := seen[p]; ok {
			continue
		}
		seen[p] = struct{}{}
		pages = append(pages, p)
	}
	if len(pages) > maxPages {
		return fmt.Errorf("%w: 页面数量超过上限 %d", ErrInvalid, maxPages)
	}
	if len(pages) == 0 {
		pages = nil
	}
	m.Pages = pages

	if m.TargetPackage != "" {
		pkg, pkgErr := cleanRelative(m.TargetPackage, true)
		if pkgErr != nil {
			return fmt.Errorf("%w: 目标包 %q: %v", ErrInvalid, m.TargetPackage, pkgErr)
		}
		m.TargetPackage = pkg
	}

	if err := validateToken("framework", m.Framework, strict); err != nil {
		return err
	}
	if err := validateToken("language", m.Language, strict); err != nil {
		return err
	}
	if err := validateToken("adaptMode", m.AdaptMode, strict); err != nil {
		return err
	}
	if err := validateToken("packageManager", m.PackageManager, false); err != nil {
		return err
	}
	if err := validateToken("styling", m.Styling, false); err != nil {
		return err
	}

	if strict {
		switch m.Framework {
		case FrameworkReact, FrameworkVue, FrameworkHTML:
		default:
			return fmt.Errorf("%w: framework 只接受 react、vue 或 html，实际为 %q", ErrInvalid, m.Framework)
		}
		switch m.AdaptMode {
		case AdaptModeProject, AdaptModeStandalone:
		default:
			return fmt.Errorf("%w: adaptMode 只接受 project 或 standalone，实际为 %q", ErrInvalid, m.AdaptMode)
		}
		switch m.Language {
		case LanguageTS, LanguageTSX, LanguageJS, LanguageJSX, LanguageHTML:
		default:
			return fmt.Errorf("%w: language 只接受 ts、tsx、js、jsx 或 html，实际为 %q", ErrInvalid, m.Language)
		}
		if m.Framework == FrameworkHTML && m.Language != LanguageHTML {
			return fmt.Errorf("%w: html 框架的 language 必须为 html", ErrInvalid)
		}
		if m.Framework != FrameworkHTML && m.Language == LanguageHTML {
			return fmt.Errorf("%w: 非 html 框架不能使用 html 语言", ErrInvalid)
		}
	}

	for key, value := range m.Options {
		if !json.Valid(value) {
			return fmt.Errorf("%w: 选项 %q 不是合法 JSON", ErrInvalid, key)
		}
	}
	return nil
}

// normalizeSelection 给创建入参补齐默认框架、语言与适配模式。
func normalizeSelection(in CreateInput) (framework, language, adaptMode string) {
	framework = strings.ToLower(strings.TrimSpace(in.Framework))
	language = strings.ToLower(strings.TrimSpace(in.Language))
	adaptMode = strings.ToLower(strings.TrimSpace(in.AdaptMode))
	if adaptMode == "" {
		adaptMode = AdaptModeStandalone
	}
	switch framework {
	case FrameworkReact:
		if language == "" {
			language = LanguageTSX
		}
	case FrameworkVue:
		if language == "" {
			language = LanguageTS
		}
	case FrameworkHTML:
		if language == "" {
			language = LanguageHTML
		}
	default:
		if language == "" {
			language = LanguageTSX
		}
	}
	return framework, language, adaptMode
}

// defaultEntry 返回给定框架与语言下的缺省入口相对路径。
func defaultEntry(framework, language string) string {
	switch framework {
	case FrameworkHTML:
		return "index.html"
	case FrameworkVue:
		if language == LanguageJS {
			return "src/main.js"
		}
		return "src/main.ts"
	default:
		switch language {
		case LanguageJSX:
			return "src/main.jsx"
		case LanguageJS:
			return "src/main.js"
		case LanguageTS:
			return "src/main.ts"
		default:
			return "src/main.tsx"
		}
	}
}

func validateName(name string) error {
	if name == "" {
		return fmt.Errorf("%w: 稿件名不能为空", ErrInvalid)
	}
	if utf8.RuneCountInString(name) > maxNameRunes {
		return fmt.Errorf("%w: 稿件名长度超过上限 %d", ErrInvalid, maxNameRunes)
	}
	for _, r := range name {
		if unicode.IsControl(r) || r == '<' || r == '>' {
			return fmt.Errorf("%w: 稿件名包含非法字符", ErrInvalid)
		}
	}
	return nil
}

// validateToken 校验框架、语言、适配模式等短标识字段；strict 为假时只检查长度与字符集。
func validateToken(field, value string, strict bool) error {
	if value == "" {
		if strict {
			return fmt.Errorf("%w: %s 不能为空", ErrInvalid, field)
		}
		return nil
	}
	if utf8.RuneCountInString(value) > maxTokenRunes {
		return fmt.Errorf("%w: %s 长度超过上限 %d", ErrInvalid, field, maxTokenRunes)
	}
	for _, r := range value {
		if unicode.IsControl(r) || r == '<' || r == '>' {
			return fmt.Errorf("%w: %s 包含非法字符", ErrInvalid, field)
		}
	}
	return nil
}

// CleanRelative 校验并归一化相对路径：禁止绝对路径、盘符、穿越片段与非法字符，统一为正斜杠。
// allowDot 为真时允许返回 "."（用于目标包根目录），否则路径必须指向具体文件或子目录。
func CleanRelative(raw string, allowDot bool) (string, error) {
	return cleanRelative(raw, allowDot)
}

func cleanRelative(raw string, allowDot bool) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", errors.New("路径为空")
	}
	if utf8.RuneCountInString(s) > maxRelativeLen {
		return "", fmt.Errorf("路径长度超过上限 %d", maxRelativeLen)
	}
	s = strings.ReplaceAll(s, `\`, "/")
	if strings.HasPrefix(s, "/") {
		return "", errors.New("路径不能是绝对路径")
	}
	if strings.Contains(s, ":") {
		return "", errors.New("路径不能包含盘符或冒号")
	}
	if strings.ContainsAny(s, "\"|?*<>") {
		return "", errors.New("路径包含非法字符")
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return "", errors.New("路径包含控制字符")
		}
	}
	for _, seg := range strings.Split(s, "/") {
		if seg == ".." {
			return "", errors.New("路径不能包含 .. 片段")
		}
	}
	cleaned := path.Clean(s)
	if path.IsAbs(cleaned) || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", errors.New("路径越出允许范围")
	}
	if cleaned == "." && !allowDot {
		return "", errors.New("路径必须指向具体文件或子目录")
	}
	return cleaned, nil
}

// validID 校验稳定稿件 ID 的形态；只允许小写字母、数字与短横线，阻断路径穿越字符。
func validID(id string) bool {
	if !strings.HasPrefix(id, idPrefix) {
		return false
	}
	suffix := id[len(idPrefix):]
	if len(suffix) < 8 || len(suffix) > 64 {
		return false
	}
	for _, r := range suffix {
		if (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') {
			continue
		}
		return false
	}
	return true
}

// slugifyName 把显示名转为目录名片段：只保留字母、数字与连字符，超长截断。
func slugifyName(name string) string {
	var b strings.Builder
	count := 0
	lastDash := false
	for _, r := range strings.ToLower(name) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if count >= 32 {
				break
			}
			b.WriteRune(r)
			count++
			lastDash = false
			continue
		}
		if !lastDash && b.Len() > 0 && count < 32 {
			b.WriteByte('-')
			lastDash = true
		}
	}
	s := strings.Trim(b.String(), "-")
	if s == "" {
		return "design"
	}
	return s
}
