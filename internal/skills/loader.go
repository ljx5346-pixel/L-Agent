// Package skills 扫描技能目录并加载技能正文，同时加载项目说明（CLAUDE.md / AGENTS.md）与 ~/.claude/CLAUDE.md。
// 本包不依赖任何 internal/ 内部包。
package skills

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// ErrSkillNotFound 表示按名称查不到技能。
var ErrSkillNotFound = errors.New("skills: 技能不存在")

const (
	// skillFileName 是技能目录下承载 frontmatter 与正文的文件名。
	skillFileName = "SKILL.md"
	// globalSkillsDir 是全局技能目录名，位于用户主目录下。
	globalSkillsDir = "skills"
	// projectSkillsDir 是项目级技能目录相对工作目录的路径。
	projectSkillsDir = ".lhub/skills"
	// frontmatterFence 是 YAML frontmatter 的起止标记。
	frontmatterFence = "---"
	// claudeDir 与 instructionFileName 构成用户级说明文件 ~/.claude/CLAUDE.md。
	claudeDir           = ".claude"
	instructionFileName = "CLAUDE.md"
	// agentsFileName 是项目级说明的备选文件名。
	agentsFileName = "AGENTS.md"
)

// SkillScope 标识技能来源目录。
type SkillScope string

const (
	// ScopeGlobal 表示来自 ~/skills。
	ScopeGlobal SkillScope = "global"
	// ScopeProject 表示来自 <cwd>/.lhub/skills。
	ScopeProject SkillScope = "project"
)

// Skill 是一个技能的索引项，来自 SKILL.md 的 YAML frontmatter。
type Skill struct {
	// Name 是技能名，取 frontmatter 的 name，缺失时退回目录名；同名时项目级覆盖全局。
	Name string
	// Description 是技能用途简述，取 frontmatter 的 description。
	Description string
	// Path 是 SKILL.md 的路径。
	Path string
	// Scope 是技能来源目录。
	Scope SkillScope
}

// Loader 扫描全局与项目级技能目录并按名称加载技能正文。
// 每次 List 与 LoadContent 都重新扫描目录、不缓存，便于会话运行期间新增技能立即可见。
type Loader struct {
	cwd        string
	globalDir  string
	projectDir string
}

// NewLoader 创建绑定到指定工作目录的技能加载器；home 为空时取当前用户主目录。
func NewLoader(cwd, home string) *Loader {
	if home == "" {
		if h, err := os.UserHomeDir(); err == nil {
			home = h
		}
	}
	return &Loader{
		cwd:        cwd,
		globalDir:  filepath.Join(home, globalSkillsDir),
		projectDir: filepath.Join(cwd, filepath.FromSlash(projectSkillsDir)),
	}
}

// CWD 返回加载器绑定的工作目录。
func (l *Loader) CWD() string { return l.cwd }

// GlobalDir 返回全局技能目录。
func (l *Loader) GlobalDir() string { return l.globalDir }

// ProjectDir 返回项目级技能目录。
func (l *Loader) ProjectDir() string { return l.projectDir }

// List 返回全部技能索引，按名称升序；同名技能项目级覆盖全局。
// 目录不存在或单个技能文件无法读取时跳过该技能，不影响其余技能。
func (l *Loader) List() []Skill {
	found := make(map[string]Skill)
	for _, s := range scanDir(l.globalDir, ScopeGlobal) {
		found[s.Name] = s
	}
	for _, s := range scanDir(l.projectDir, ScopeProject) {
		found[s.Name] = s
	}

	out := make([]Skill, 0, len(found))
	for _, s := range found {
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b Skill) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// LoadContent 按名称返回对应技能 SKILL.md 的正文（已剥离 frontmatter）。
// 名称先精确匹配，未命中时再做大小写不敏感匹配；查不到返回包装 ErrSkillNotFound 的错误。
func (l *Loader) LoadContent(name string) (string, error) {
	want := strings.TrimSpace(name)
	if want == "" {
		return "", fmt.Errorf("%w: 技能名称不能为空", ErrSkillNotFound)
	}
	list := l.List()
	for _, s := range list {
		if s.Name == want {
			return readSkillBody(s.Path)
		}
	}
	for _, s := range list {
		if strings.EqualFold(s.Name, want) {
			return readSkillBody(s.Path)
		}
	}
	return "", fmt.Errorf("%w: %q", ErrSkillNotFound, name)
}

// Index 返回技能目录索引文本，供拼入系统提示；无技能时返回空串。
func (l *Loader) Index() string {
	list := l.List()
	if len(list) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("可用技能（需要时先调用 skill 工具按名称加载正文，再按正文指示执行）：\n")
	for _, s := range list {
		desc := strings.TrimSpace(s.Description)
		if desc == "" {
			desc = "（无描述）"
		}
		fmt.Fprintf(&b, "- %s：%s\n", s.Name, desc)
	}
	return b.String()
}

// SystemPrompt 按 M1 技术方案 8.1 的顺序拼装系统提示：
// 基础环境与工具约束 → ~/.claude/CLAUDE.md（存在时） → 工作目录 CLAUDE.md（不存在时 AGENTS.md） → 技能目录索引。
// 各段之间以空行分隔，缺失的段落直接跳过。
func (l *Loader) SystemPrompt(base string) string {
	parts := make([]string, 0, 3)
	if text := strings.TrimSpace(base); text != "" {
		parts = append(parts, text)
	}
	if text := strings.TrimSpace(LoadInstructions(l.cwd)); text != "" {
		parts = append(parts, text)
	}
	if text := strings.TrimSpace(l.Index()); text != "" {
		parts = append(parts, text)
	}
	return strings.Join(parts, "\n\n")
}

// LoadInstructions 按序读取用户级与项目级说明文件，返回拼接后的文本。
// 用户级为 ~/.claude/CLAUDE.md（存在时）；项目级优先 <cwd>/CLAUDE.md，不存在时退回 <cwd>/AGENTS.md。
// 两级文件均不存在时返回空串。
func LoadInstructions(cwd string) string {
	home := ""
	if h, err := os.UserHomeDir(); err == nil {
		home = h
	}

	parts := make([]string, 0, 2)
	if home != "" {
		path := filepath.Join(home, claudeDir, instructionFileName)
		if text := readInstruction(path); text != "" {
			parts = append(parts, wrapInstruction("用户级说明 "+path, text))
		}
	}

	projectFile := filepath.Join(cwd, instructionFileName)
	if _, err := os.Stat(projectFile); err != nil {
		projectFile = filepath.Join(cwd, agentsFileName)
	}
	if text := readInstruction(projectFile); text != "" {
		parts = append(parts, wrapInstruction("项目级说明 "+projectFile, text))
	}
	return strings.Join(parts, "\n\n")
}

func wrapInstruction(title, text string) string {
	return fmt.Sprintf("【%s】\n%s", title, text)
}

// readInstruction 读取说明文件；不存在或读取失败时返回空串。
func readInstruction(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

// scanDir 扫描技能根目录下各子目录中的 SKILL.md。
func scanDir(root string, scope SkillScope) []Skill {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	out := make([]Skill, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		path := filepath.Join(root, e.Name(), skillFileName)
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		meta, _ := splitFrontmatter(string(raw))
		name := strings.TrimSpace(meta.Name)
		if name == "" {
			name = e.Name()
		}
		out = append(out, Skill{
			Name:        name,
			Description: strings.TrimSpace(meta.Description),
			Path:        path,
			Scope:       scope,
		})
	}
	return out
}

// frontmatter 是 SKILL.md 头部 YAML 中被识别的字段。
type frontmatter struct {
	Name        string `yaml:"name"`
	Description string `yaml:"description"`
}

// splitFrontmatter 分离 SKILL.md 的 YAML frontmatter 与正文。
// 无 frontmatter 或解析失败时 meta 为零值，正文为全文。
func splitFrontmatter(content string) (frontmatter, string) {
	var meta frontmatter
	text := strings.ReplaceAll(content, "\r\n", "\n")
	if !strings.HasPrefix(text, frontmatterFence+"\n") {
		return meta, strings.TrimSpace(text)
	}

	rest := text[len(frontmatterFence)+1:]
	end := strings.Index(rest, "\n"+frontmatterFence)
	if end < 0 {
		return meta, strings.TrimSpace(text)
	}
	head := rest[:end]
	body := rest[end+len("\n"+frontmatterFence):]
	body = strings.TrimPrefix(body, "\n")

	// frontmatter 解析失败时按无 frontmatter 处理，正文退回全文，避免模型拿到半截内容。
	if err := yaml.Unmarshal([]byte(head), &meta); err != nil {
		return frontmatter{}, strings.TrimSpace(text)
	}
	return meta, strings.TrimSpace(body)
}

func readSkillBody(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("skills: 读取技能文件 %s 失败: %w", path, err)
	}
	_, body := splitFrontmatter(string(raw))
	return body, nil
}
