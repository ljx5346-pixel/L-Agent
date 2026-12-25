package executor

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/logwatch"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// 参数模板中的占位符名。{coord} 是唯一的多值占位符，其余都是一对一替换。
const (
	phProject    = "project"
	phCoord      = "coord"
	phPrompt     = "prompt"
	phPromptFile = "prompt_file"
	phSchema     = "schema"
	phResult     = "result"
	phLog        = "log"
	phSlice      = "slice"
)

// wslPromptToken 是 WSL 模板里提示词参数的内部标记。渲染到脚本后它变成读取临时文件的 shell 片段，
// 提示词正文始终不进入 Windows 命令行：wsl.exe 的参数转义会破坏其中的引号与换行。
const wslPromptToken = "\x00wsl-prompt\x00"

// Template 是一套外部执行器模板的运行时形态，字段与 store.ExecutorTemplateConfig 一一对应。
// 命令形态、提示词投递方式与结果提取规则全部来自模板，executor 内部不再按工具名分支。
type Template store.ExecutorTemplateConfig

// idleTimeout 返回模板声明的空闲超时；未配置时取 DefaultExternalIdleTimeout。
func (t Template) idleTimeout() time.Duration {
	if t.IdleTimeoutSec > 0 {
		return time.Duration(t.IdleTimeoutSec) * time.Second
	}
	return DefaultExternalIdleTimeout
}

// NamedTemplate 是模板名与运行时模板的组合，供目录列举与查找使用。
type NamedTemplate struct {
	Name     string
	Template Template
}

// LookupTemplate 按模板名取模板：templates 非空时以 DB 为唯一真相源（不缓存，每次直查），
// 为空时退回内置缺省模板。返回 false 表示该名称的模板不存在。
func LookupTemplate(ctx context.Context, templates store.ExecutorRepo, name string) (Template, bool, error) {
	return lookupTemplate(ctx, templates, name)
}

// ListTemplates 按模板名升序返回全部模板；templates 为空时取内置缺省模板。
func ListTemplates(ctx context.Context, templates store.ExecutorRepo) ([]NamedTemplate, error) {
	if templates == nil {
		builtin := store.DefaultExecutors()
		out := make([]NamedTemplate, 0, len(builtin))
		for _, name := range slices.Sorted(maps.Keys(builtin)) {
			out = append(out, NamedTemplate{Name: name, Template: Template(builtin[name])})
		}
		return out, nil
	}
	rows, err := templates.ListTemplates(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]NamedTemplate, 0, len(rows))
	for _, row := range rows {
		out = append(out, NamedTemplate{Name: row.Name, Template: TemplateFromStore(row)})
	}
	slices.SortFunc(out, func(a, b NamedTemplate) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// TemplateFromStore 把 executor_templates 表的一行转换为运行时模板形态。
func TemplateFromStore(row store.ExecutorTemplate) Template {
	return Template{
		Command:        row.Command,
		Args:           row.Args,
		StdinArgs:      row.StdinArgs,
		PromptMode:     row.PromptMode,
		Env:            row.Env,
		WSL:            row.WSL,
		WSLProxyScript: row.WSLProxyScript,
		LogFormat:      row.LogFormat,
		ResultMode:     row.ResultMode,
		RequireSchema:  row.RequireSchema,
		IdleTimeoutSec: row.IdleTimeoutSec,
	}
}

// lookupTemplate 按模板名取模板：templates 非空时以 DB 为唯一真相源，
// 为空时退回内置缺省模板，供尚未接库的调用方（如按名称提取结果的旧入口）使用。
func lookupTemplate(ctx context.Context, templates store.ExecutorRepo, name string) (Template, bool, error) {
	if templates == nil {
		tpl, ok := store.DefaultExecutors()[name]
		return Template(tpl), ok, nil
	}
	row, err := templates.GetTemplate(ctx, name)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return Template{}, false, nil
		}
		return Template{}, false, err
	}
	return TemplateFromStore(row), true, nil
}

// resolveTemplate 选出本次调用使用的模板名与模板：显式模板优先，其次按 Kind 查 ExecutorRepo。
func resolveTemplate(ctx context.Context, req ExternalRequest, templates store.ExecutorRepo) (string, Template, error) {
	if req.Template != nil {
		name := strings.TrimSpace(string(req.Kind))
		if name == "" {
			name = strings.TrimSpace(req.Template.Command)
		}
		return name, Template(*req.Template), nil
	}
	name := strings.TrimSpace(string(req.Kind))
	if name == "" {
		return "", Template{}, fmt.Errorf("%w: 未指定 Kind 或 Template", ErrUnsupportedKind)
	}
	tpl, ok, err := lookupTemplate(ctx, templates, name)
	if err != nil {
		return "", Template{}, fmt.Errorf("executor: 查询执行器模板 %q 失败: %w", name, err)
	}
	if !ok {
		return "", Template{}, fmt.Errorf("%w: %q", ErrUnsupportedKind, name)
	}
	return name, tpl, nil
}

// LogFormatOf 返回模板 log_format 对应的日志跟随格式，供打开日志流时选用解析器。
func LogFormatOf(tpl Template) (logwatch.Format, error) {
	return logwatch.ParseFormat(tpl.LogFormat)
}

// renderArgs 展开一整个参数表模板。整参数形式的 {coord} 展开为多个参数（坐标值不拆开重拼），
// 其余占位符按字符串替换。
func renderArgs(tpl []string, values map[string]string, multi map[string][]string) ([]string, error) {
	if len(tpl) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(tpl))
	for _, arg := range tpl {
		if name, ok := wholePlaceholder(arg); ok {
			if vals, isMulti := multi[name]; isMulti {
				out = append(out, vals...)
				continue
			}
			value, known := values[name]
			if !known {
				return nil, unknownPlaceholder(name)
			}
			out = append(out, value)
			continue
		}
		out = append(out, expandPlaceholders(arg, values, multi))
	}
	return out, nil
}

// expandPlaceholders 替换参数中内嵌的占位符：多值占位符按空格拼成单参数，单值占位符直接替换。
// 内嵌的未知占位符原样保留，避免误伤命令行里本就存在的花括号（如 JSON 片段、awk 脚本）；
// 整参数形式的占位符则在 renderArgs 里严格校验，拼错即报错。
func expandPlaceholders(arg string, values map[string]string, multi map[string][]string) string {
	var sb strings.Builder
	for i := 0; i < len(arg); {
		start := strings.IndexByte(arg[i:], '{')
		if start < 0 {
			sb.WriteString(arg[i:])
			break
		}
		start += i
		sb.WriteString(arg[i:start])
		name, width, ok := placeholderAt(arg[start:])
		if !ok {
			sb.WriteByte('{')
			i = start + 1
			continue
		}
		switch vals, isMulti := multi[name]; {
		case isMulti:
			sb.WriteString(strings.Join(vals, " "))
		default:
			if value, known := values[name]; known {
				sb.WriteString(value)
			} else {
				sb.WriteString(arg[start : start+width])
			}
		}
		i = start + width
	}
	return sb.String()
}

// referencesPlaceholder 判断模板的任何参数是否引用指定占位符，用于决定是否要事先准备提示词或约束文件。
func referencesPlaceholder(tpl Template, name string) bool {
	for _, list := range [][]string{tpl.Args, tpl.StdinArgs} {
		for _, arg := range list {
			if containsPlaceholder(arg, name) {
				return true
			}
		}
	}
	return false
}

// containsPlaceholder 判断单个参数串中是否包含指定名称的占位符（支持 {name} 与 {{name}}）。
func containsPlaceholder(arg, name string) bool {
	for i := 0; i < len(arg); {
		start := strings.IndexByte(arg[i:], '{')
		if start < 0 {
			return false
		}
		start += i
		found, width, ok := placeholderAt(arg[start:])
		if !ok {
			i = start + 1
			continue
		}
		if found == name {
			return true
		}
		i = start + width
	}
	return false
}

// wholePlaceholder 判断参数是否整体就是一个占位符，返回其名称。
// 两种写法都接受：{{coord}} 与 {coord}，后者是 config.yaml 缺省模板使用的形态。
func wholePlaceholder(arg string) (string, bool) {
	for _, wrap := range [][2]string{{"{{", "}}"}, {"{", "}"}} {
		open, close := wrap[0], wrap[1]
		if len(arg) <= len(open)+len(close) || !strings.HasPrefix(arg, open) || !strings.HasSuffix(arg, close) {
			continue
		}
		name := arg[len(open) : len(arg)-len(close)]
		if name != "" && !strings.ContainsAny(name, "{} ") {
			return name, true
		}
	}
	return "", false
}

// placeholderAt 读取文本开头的占位符，返回名称与被占用的字节数。
func placeholderAt(text string) (string, int, bool) {
	for _, wrap := range [][2]string{{"{{", "}}"}, {"{", "}"}} {
		open, close := wrap[0], wrap[1]
		if !strings.HasPrefix(text, open) {
			continue
		}
		idx := strings.Index(text[len(open):], close)
		if idx <= 0 {
			continue
		}
		name := text[len(open) : len(open)+idx]
		if strings.ContainsAny(name, "{} ") {
			continue
		}
		return name, len(open) + idx + len(close), true
	}
	return "", 0, false
}

func unknownPlaceholder(name string) error {
	return fmt.Errorf("executor: 未知的参数模板占位符 %q", name)
}

// templateSlots 汇总一次渲染的占位符取值：values 供单值替换，multi 供多值展开。
// 实例只在一次调用内使用；WSL 模式下 toWSL 会把路径类取值改写成 /mnt/<盘符>/... 形式。
type templateSlots struct {
	values map[string]string
	multi  map[string][]string
	// promptFile 是本地提示词文件路径，仅 WSL 模式创建；wslPromptFile 是它在 WSL 里的路径。
	promptFile    string
	wslPromptFile string
}

// newTemplateSlots 按请求填入占位符取值。
func newTemplateSlots(req ExternalRequest) *templateSlots {
	return &templateSlots{
		values: map[string]string{
			phProject: req.ProjectDir,
			phPrompt:  req.Prompt,
			phSchema:  req.SchemaPath,
			phResult:  req.ResultPath,
			phLog:     req.LogPath,
			phSlice:   req.Slice,
		},
		multi: map[string][]string{phCoord: nil},
	}
}

// toWSL 把路径类占位符转成 WSL 挂载路径，并把提示词占位符换成内部标记，避免正文进入 Windows 命令行。
func (s *templateSlots) toWSL() error {
	for _, key := range []string{phProject, phSchema, phResult, phLog} {
		value := s.values[key]
		if value == "" {
			continue
		}
		converted, err := toWSLPath(value)
		if err != nil {
			return err
		}
		s.values[key] = converted
	}
	s.values[phPrompt] = wslPromptToken
	return nil
}

// writePrompt 把提示词写到日志所在目录（scratchpad）并记下它的 WSL 路径。
// 文件留在原处供事后排查失败原因，不做删除。
func (s *templateSlots) writePrompt(logPath, slice, content string) error {
	dir := filepath.Dir(logPath)
	if dir == "" {
		dir = "."
	}
	path, err := writePromptFile(dir, promptFileName(slice), content)
	if err != nil {
		return err
	}
	wslPath, err := toWSLPath(path)
	if err != nil {
		return err
	}
	s.promptFile = path
	s.wslPromptFile = wslPath
	return nil
}

// toWSLPath 把 Windows 绝对路径转成 WSL 的 /mnt/<盘符小写>/... 形式；已是 POSIX 路径时原样返回。
func toWSLPath(path string) (string, error) {
	if strings.HasPrefix(path, "/") {
		return path, nil
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("executor: 解析路径 %s 失败: %w", path, err)
	}
	volume := filepath.VolumeName(abs)
	if len(volume) != 2 || volume[1] != ':' {
		return "", fmt.Errorf("executor: 无法把 %s 转换为 WSL 挂载路径，仅支持本地盘符路径", abs)
	}
	rest := strings.TrimPrefix(abs[len(volume):], string(filepath.Separator))
	return "/mnt/" + strings.ToLower(volume[:1]) + "/" + filepath.ToSlash(rest), nil
}

// buildWSLScript 拼出 wsl.exe 里 bash 执行的脚本：先加载代理脚本，再进入项目目录 exec WSL 内层程序。
// 内层程序与参数逐项加引号留在脚本里，因此不受 Windows 命令行转义影响；
// 提示词只在 Bash 内作为单个参数传给执行器，正文不进入脚本。
// 若 pidFileWSL 非空，在 exec 前把当前 shell 的 Linux PID 写入该文件（exec 保持同 PID），
// 供静默复核探针检查 WSL 侧进程树的存活与 CPU 活跃度。
func buildWSLScript(tpl Template, program, projectWSL string, args []string, promptWSL, pidFileWSL string) (string, error) {
	var sb strings.Builder
	if pidFileWSL != "" {
		sb.WriteString("printf '%s\\n' \"$$\" > " + shellQuote(pidFileWSL) + "\n")
	}
	if proxy := strings.TrimSpace(tpl.WSLProxyScript); proxy != "" {
		// bash -l 只加载登录脚本；代理脚本按配置显式加载，缺失时继续执行以免整条下发被阻断。
		ref := shellPathRef(proxy)
		sb.WriteString("[ -f " + ref + " ] && . " + ref + " </dev/null\n")
	}
	if projectWSL != "" {
		sb.WriteString("cd " + shellQuote(projectWSL) + " || exit 1\n")
	}
	if slices.Contains(args, wslPromptToken) {
		if promptWSL == "" {
			return "", fmt.Errorf("%w: {%s} 需要提示词文件，但本次调用未写出", ErrInvalidTemplate, phPrompt)
		}
		// Bash 命令替换会删除末尾换行，追加哨兵后仅移除该字符。读取失败时不能用残缺的提示词启动任务。
		sb.WriteString("lhub_prompt=$(cat -- " + shellQuote(promptWSL) + " && printf .) || exit 1\n")
	}
	sb.WriteString("exec " + shellQuote(program))
	for _, arg := range args {
		switch {
		case arg == wslPromptToken:
			sb.WriteString(` "${lhub_prompt%.}"`)
		case strings.Contains(arg, wslPromptToken):
			return "", fmt.Errorf("%w: WSL 模板中的 {%s} 必须独占一个参数", ErrInvalidTemplate, phPrompt)
		default:
			sb.WriteString(" " + shellQuote(arg))
		}
	}
	sb.WriteString(" </dev/null\n")
	return sb.String(), nil
}

// shellQuote 在单引号外转义参数内部的单引号，避免中断 Bash 字符串。
func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// shellPathRef 把配置中的脚本路径转成脚本内可用的片段：~/ 展开为 $HOME，其余按单引号转义。
func shellPathRef(p string) string {
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		return `"$HOME"/` + shellQuote(rest)
	}
	return shellQuote(p)
}

// stripWSLShellPrefix 去掉模板里已写死的 wsl 外壳（如 -- bash -l -s --），只留内层程序参数。
// 外壳由本包统一生成，否则模板里的 bash 会被当成 WSL 内层要执行的程序。
func stripWSLShellPrefix(args []string) []string {
	if len(args) < 2 || args[0] != "--" {
		return args
	}
	switch args[1] {
	case "bash", "sh", "zsh":
	default:
		return args
	}
	for i := 2; i+1 < len(args); i++ {
		if args[i] == "--" {
			return args[i+1:]
		}
	}
	return args[2:]
}

// wslProgram 返回 WSL 内层执行的程序名：取去掉 -wsl 后缀的同名模板的 command（如 agy-wsl 取 agy），
// 找不到同名模板时退化为去掉后缀的名字，模板名不带该后缀时按模板名本身执行。
func wslProgram(ctx context.Context, name string, templates store.ExecutorRepo) string {
	base, ok := strings.CutSuffix(name, "-wsl")
	if !ok || base == "" {
		return name
	}
	if tpl, found, err := lookupTemplate(ctx, templates, base); err == nil && found && strings.TrimSpace(tpl.Command) != "" {
		return tpl.Command
	}
	return base
}

// writePromptFile 把提示词写入 dir 下的 UTF-8 文件并返回绝对路径。
func writePromptFile(dir, name, prompt string) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("executor: 创建提示词目录失败: %w", err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(prompt), 0o644); err != nil {
		return "", fmt.Errorf("executor: 写入提示词文件失败: %w", err)
	}
	return path, nil
}

// promptFileName 返回提示词文件名：带切片编号时带上它，同一目录下多条切片互不覆盖。
func promptFileName(slice string) string {
	if s := strings.TrimSpace(slice); s != "" {
		return s + "-prompt.txt"
	}
	return "prompt.txt"
}

// templateEnv 把模板声明的环境变量追加到当前进程环境之后，同名键以模板为准：
// Windows 取同名环境变量时以最后一次出现为准。
func templateEnv(tpl Template) []string {
	env := os.Environ()
	for _, key := range slices.Sorted(maps.Keys(tpl.Env)) {
		env = append(env, key+"="+tpl.Env[key])
	}
	return env
}

// wantsAgyStreamInput 判断参数表是否以 --input-format stream-json 读取提示词。
func wantsAgyStreamInput(args []string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--input-format" && args[i+1] == "stream-json" {
			return true
		}
	}
	return false
}
