// Package approval 实现工具调用的强制禁令检查与三种审批策略（ask / allowlist / bypass）。
// 本包仅依赖 internal/core。
package approval

import (
	"fmt"
	"strings"
)

// ModeExecutor 是执行器模式取值，与 session.ModeExecutor 一致。
// 本包不依赖 internal/session，故在此重复声明该常量。
const ModeExecutor = "executor"

// maxUnwrapDepth 限制命令包装器与内层命令串的递归展开层数，防止畸形输入造成无限递归。
const maxUnwrapDepth = 4

// Violation 描述一次命中的强制禁令。
type Violation struct {
	// Rule 是禁令规则标识，取 deploy（部署禁令）或 git-write（执行器 git 写禁令）。
	Rule string
	// Segment 是命中的子命令原文。
	Segment string
	// Reason 是返回给模型的拒绝原因。
	Reason string
}

// CheckBanned 对命令做词法切分（管道、分号、逻辑与、换行、$(...) 与反引号子表达式、命令包装器）
// 后执行强制禁令检查。部署禁令在任何模式下生效；mode 为 ModeExecutor 时额外拦截全部 git 写操作，
// 只读 git 命令放行。命中返回 Violation，未命中返回 nil。
func CheckBanned(command, mode string) *Violation {
	return scanCommand(command, mode, 0)
}

// Segments 返回命令按管道、分号、逻辑与、换行与 $(...) 子表达式切分出的子命令原文。
// allowlist 策略据此要求每个子命令都命中白名单前缀，避免借白名单前缀夹带其它命令。
func Segments(command string) []string {
	return splitSegments(command)
}

// ShellProgram 返回命令首个有效子命令的主程序名（小写、去目录与 .exe），无法解析时返回空串。
func ShellProgram(command string) string {
	for _, seg := range splitSegments(command) {
		if cmd := parseCommand(splitWords(seg)); cmd.prog != "" {
			return cmd.prog
		}
	}
	return ""
}

func scanCommand(command, mode string, depth int) *Violation {
	if depth > maxUnwrapDepth {
		return nil
	}
	// 反引号在 PowerShell 中是转义符、在 bash 中是命令替换，两种语义无法从文本区分，
	// 故把跨度大于 1 个字符的反引号对额外当作子命令扫描，宁可多查一次也不漏判。
	segments := append(splitSegments(command), backtickSpans(command)...)
	// 括号与花括号内可能是子表达式或脚本块（`(ssh h)`、`if ($x) { ssh h }`），引号外一律再切开查一次。
	segments = append(segments, splitSegments(splitGroups(command))...)
	for _, seg := range segments {
		words := splitWords(seg)
		if len(words) == 0 {
			continue
		}
		cmd := parseCommand(words)
		if cmd.encoded {
			return &Violation{Rule: "obfuscated", Segment: seg, Reason: "禁止使用 PowerShell 编码命令（-EncodedCommand），请直接给出命令原文。"}
		}
		if cmd.inner != "" {
			if v := scanCommand(cmd.inner, mode, depth+1); v != nil {
				return v
			}
		}
		if cmd.prog == "" {
			continue
		}
		if v := checkProgram(cmd, seg, mode); v != nil {
			return v
		}
	}
	return nil
}

// parsedCommand 是子命令去掉环境变量赋值与包装器后的解析结果。
type parsedCommand struct {
	// prog 是主程序名（小写、去目录与 .exe 后缀）。
	prog string
	// progFile 是主程序文件名（小写、去目录，保留扩展名），用于识别 deploy*/release* 脚本。
	progFile string
	// args 是主程序之后的全部参数。
	args []string
	// inner 是包装器（cmd /c、powershell -Command、bash -c、Start-Process 等）给出的内层命令串。
	inner string
	// encoded 表示使用了无法审查内容的编码命令。
	encoded bool
}

// parseCommand 剥离前导环境变量赋值与命令包装器，定位主程序及其参数。
func parseCommand(words []string) parsedCommand {
	i := 0
	for i < len(words) && isEnvAssignment(words[i]) {
		i++
	}
	for i < len(words) {
		base := strings.TrimSuffix(baseName(words[i]), ".exe")
		switch base {
		case "timeout":
			i = skipWrapperArgs(words, i+1)
			if i < len(words) && words[i] != "" && words[i][0] >= '0' && words[i][0] <= '9' {
				i++
			}
			continue
		case "sudo", "doas", "nohup", "time", "command", "env", "exec", "wsl", "xargs", "nice", "stdbuf", "setsid":
			i = skipWrapperArgs(words, i+1)
			continue
		case "start-process":
			return parsedCommand{inner: startProcessInner(words[i+1:])}
		case "cmd":
			rest := words[i+1:]
			// `/c"ssh h"` 这类开关与命令粘连的写法。
			for k, w := range rest {
				if !strings.HasPrefix(w, "/") {
					break
				}
				low := strings.ToLower(w)
				if len(w) > 2 && (strings.HasPrefix(low, "/c") || strings.HasPrefix(low, "/k")) {
					return parsedCommand{inner: strings.Join(append([]string{w[2:]}, rest[k+1:]...), " ")}
				}
			}
			j := 0
			for j < len(rest) && strings.HasPrefix(rest[j], "/") {
				j++
			}
			if j > 0 && j < len(rest) {
				return parsedCommand{inner: strings.Join(rest[j:], " ")}
			}
			i = skipWrapperArgs(words, i+1)
			continue
		case "powershell", "pwsh":
			rest := words[i+1:]
			for k, w := range rest {
				name, value, joined := strings.Cut(w, ":")
				name = strings.ToLower(name)
				if len(name) < 2 || (name[0] != '-' && name[0] != '/') {
					continue
				}
				name = name[1:]
				// PowerShell 接受参数名的任意无歧义缩写。
				if name == "ec" || strings.HasPrefix("encodedcommand", name) {
					return parsedCommand{encoded: true}
				}
				if strings.HasPrefix("command", name) {
					if joined {
						return parsedCommand{inner: value}
					}
					return parsedCommand{inner: strings.Join(rest[k+1:], " ")}
				}
			}
		case "bash", "sh", "zsh", "dash", "ksh":
			if inner, ok := shellCommandArg(words[i+1:]); ok {
				return parsedCommand{inner: inner}
			}
		case "invoke-expression", "iex":
			if i+1 < len(words) {
				return parsedCommand{inner: strings.Join(words[i+1:], " ")}
			}
		}
		break
	}
	if i >= len(words) {
		return parsedCommand{}
	}
	return parsedCommand{
		prog:     strings.TrimSuffix(baseName(words[i]), ".exe"),
		progFile: baseName(words[i]),
		args:     words[i+1:],
	}
}

// skipWrapperArgs 跳过包装器自身的选项、环境变量赋值与带取值选项的值，返回真正的被调用命令下标。
func skipWrapperArgs(words []string, i int) int {
	for i < len(words) {
		w := words[i]
		if isEnvAssignment(w) {
			i++
			continue
		}
		if !strings.HasPrefix(w, "-") {
			break
		}
		if _, ok := wrapperValueOptions[strings.ToLower(w)]; ok && i+1 < len(words) {
			i += 2
			continue
		}
		i++
	}
	return i
}

// wrapperValueOptions 是包装器中自身带取值、需连同下一个词一起跳过的选项。
var wrapperValueOptions = map[string]struct{}{
	"-u": {}, "--user": {}, "-g": {}, "--group": {}, "-p": {}, "--prompt": {},
	"--unset": {}, "-c": {}, "--chdir": {}, "-w": {}, "--workdir": {},
}

// startProcessInner 取出 Start-Process 的 -FilePath 目标及其余参数拼成内层命令串。
func startProcessInner(args []string) string {
	file := ""
	rest := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		low := strings.ToLower(args[i])
		switch {
		case low == "-filepath" && i+1 < len(args):
			file = args[i+1]
			i++
		case strings.HasPrefix(low, "-filepath:"):
			file = args[i][len("-filepath:"):]
		case low == "-argumentlist" || low == "-argumentlist:":
			if low == "-argumentlist" && i+1 < len(args) {
				rest = append(rest, args[i+1])
				i++
			}
		default:
			rest = append(rest, args[i])
		}
	}
	parts := make([]string, 0, len(rest)+1)
	if file != "" {
		parts = append(parts, file)
	}
	parts = append(parts, rest...)
	return strings.Join(parts, " ")
}

// checkProgram 按主程序与参数判定是否命中强制禁令。
func checkProgram(cmd parsedCommand, segment, mode string) *Violation {
	switch cmd.prog {
	case "ssh", "scp", "rsync", "sftp":
		return deployViolation("远程连接或文件传输命令 "+cmd.prog, segment)
	case "ansible-playbook":
		return deployViolation("ansible-playbook 批量下发", segment)
	case "docker":
		if detail, ok := bannedDockerArg(cmd.args); ok {
			return deployViolation("远程或发布类 docker 操作（"+detail+"）", segment)
		}
	case "kubectl":
		if sub, ok := findArg(cmd.args, kubectlBanned); ok {
			return deployViolation("kubectl "+sub, segment)
		}
	case "helm":
		if sub, ok := findArg(cmd.args, helmBanned); ok {
			return deployViolation("helm "+sub, segment)
		}
	case "terraform":
		if sub, ok := findArg(cmd.args, terraformBanned); ok {
			return deployViolation("terraform "+sub, segment)
		}
	case "git":
		if mode == ModeExecutor {
			if v := checkGitWrite(cmd.args, segment); v != nil {
				return v
			}
		}
	}

	if isDeployScript(cmd.progFile) {
		return deployViolation("deploy*/release* 脚本 "+cmd.progFile, segment)
	}
	if _, ok := interpreterProgs[cmd.prog]; ok {
		if arg, ok := firstNonFlagArg(cmd.args); ok && isDeployScript(arg) {
			return deployViolation("deploy*/release* 脚本 "+baseName(arg), segment)
		}
	}
	return nil
}

// bannedDockerArg 判定 docker 参数是否指向远程主机、远程上下文或发布类子命令。
// -H 与 --host 大小写敏感：docker 中 -h 是帮助，-H 才是主机。
func bannedDockerArg(args []string) (string, bool) {
	for _, a := range args {
		switch a {
		case "-H", "--host", "--context", "push", "login", "deploy", "stack":
			return a, true
		}
		if strings.HasPrefix(a, "--host=") || strings.HasPrefix(a, "--context=") {
			return a, true
		}
	}
	return "", false
}

var (
	kubectlBanned   = map[string]struct{}{"apply": {}, "delete": {}, "rollout": {}}
	helmBanned      = map[string]struct{}{"install": {}, "upgrade": {}}
	terraformBanned = map[string]struct{}{"apply": {}}
)

// gitWriteSubcommands 是执行器模式下禁止的 git 子命令；未列入的只读子命令（status、diff、log 等）放行。
var gitWriteSubcommands = map[string]struct{}{
	"add": {}, "commit": {}, "push": {}, "pull": {}, "merge": {}, "rebase": {},
	"reset": {}, "checkout": {}, "switch": {}, "restore": {}, "clean": {},
	"cherry-pick": {}, "revert": {}, "stash": {}, "tag": {}, "rm": {}, "mv": {},
	"init": {}, "clone": {}, "apply": {}, "am": {},
	"update-ref": {}, "symbolic-ref": {}, "update-index": {}, "filter-branch": {},
}

// gitNestedWrites 是按二级动作区分读写的子命令。
var gitNestedWrites = map[string]map[string]struct{}{
	"remote":   {"add": {}, "remove": {}, "rm": {}, "rename": {}, "set-url": {}, "set-head": {}, "set-branches": {}, "prune": {}},
	"worktree": {"add": {}, "move": {}, "remove": {}, "prune": {}},
}

// gitBranchWriteFlags 是 git branch 的写操作开关；不带这些开关的 git branch 为只读列举。
var gitBranchWriteFlags = map[string]struct{}{
	"-d": {}, "-D": {}, "-m": {}, "-M": {}, "--delete": {}, "--move": {},
	"-f": {}, "--force": {}, "-c": {}, "-C": {}, "--copy": {},
}

// gitValueOptions 是自身带取值、需连同下一个词一起跳过的 git 全局选项。
var gitValueOptions = map[string]struct{}{
	"-C": {}, "-c": {}, "--git-dir": {}, "--work-tree": {}, "--namespace": {},
	"--exec-path": {}, "--super-prefix": {},
}

func checkGitWrite(args []string, segment string) *Violation {
	for i, a := range args {
		if a == "-c" && i+1 < len(args) && strings.HasPrefix(strings.ToLower(args[i+1]), "alias.") {
			return gitViolation("git -c alias", segment)
		}
	}
	sub, rest := gitSubcommand(args)
	if sub == "" {
		return nil
	}
	if _, ok := gitWriteSubcommands[sub]; ok {
		return gitViolation("git "+sub, segment)
	}
	if sub == "branch" {
		for _, a := range rest {
			if _, ok := gitBranchWriteFlags[a]; ok {
				return gitViolation("git branch "+a, segment)
			}
		}
		// 没有任何开关却带名称参数时是新建分支。
		if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
			return gitViolation("git branch "+rest[0], segment)
		}
	}
	if writes, ok := gitNestedWrites[sub]; ok {
		if action, found := firstNonFlagArg(rest); found {
			if _, banned := writes[action]; banned {
				return gitViolation("git "+sub+" "+action, segment)
			}
		}
	}
	return nil
}

// gitSubcommand 跳过 git 全局选项后返回子命令及其后的参数。
func gitSubcommand(args []string) (string, []string) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") {
			if _, ok := gitValueOptions[a]; ok {
				i++
			}
			continue
		}
		return a, args[i+1:]
	}
	return "", nil
}

func deployViolation(detail, segment string) *Violation {
	return &Violation{
		Rule:    "deploy",
		Segment: segment,
		Reason: fmt.Sprintf(
			"部署禁令：禁止执行部署、发布或远程操作命令（命中 %s）。部署只能由主 Agent 实施，请改用本地操作，或把部署需求交回主 Agent。",
			detail,
		),
	}
}

func gitViolation(detail, segment string) *Violation {
	return &Violation{
		Rule:    "git-write",
		Segment: segment,
		Reason: fmt.Sprintf(
			"执行器禁令：执行器模式下禁止 git 写操作（命中 %s）。提交与分支操作由调用方负责，请只使用只读 git 命令（如 status、diff、log、show）。",
			detail,
		),
	}
}

// interpreterProgs 是会直接执行脚本文件的解释器，其首个非选项参数需按脚本名再判一次禁令。
var interpreterProgs = map[string]struct{}{
	"bash": {}, "sh": {}, "zsh": {}, "dash": {}, "ksh": {},
	"powershell": {}, "pwsh": {},
	"python": {}, "python3": {}, "py": {}, "node": {}, "ruby": {}, "perl": {},
}

// scriptExts 是脚本文件常见扩展名，判定 deploy*/release* 脚本时先剥离。
var scriptExts = []string{
	".ps1", ".psm1", ".sh", ".bat", ".cmd", ".py", ".js", ".mjs", ".cjs",
	".ts", ".rb", ".pl", ".exe",
}

func isDeployScript(file string) bool {
	stem := baseName(file)
	for _, ext := range scriptExts {
		if strings.HasSuffix(stem, ext) {
			stem = strings.TrimSuffix(stem, ext)
			break
		}
	}
	return strings.HasPrefix(stem, "deploy") || strings.HasPrefix(stem, "release")
}

// findArg 返回参数中首个命中集合的词；子命令可能位于带取值选项之后，故扫描全部参数而非只看第一个。
func findArg(args []string, banned map[string]struct{}) (string, bool) {
	for _, a := range args {
		if _, ok := banned[strings.ToLower(a)]; ok {
			return a, true
		}
	}
	return "", false
}

func firstNonFlagArg(args []string) (string, bool) {
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			continue
		}
		return a, true
	}
	return "", false
}

// shellCommandArg 查找类 Unix shell 的 -c 开关（兼容 -lc、-ic 等合并写法），返回其后内层命令串。
func shellCommandArg(args []string) (string, bool) {
	for i, a := range args {
		if !isShellCommandFlag(a) {
			continue
		}
		if i+1 < len(args) {
			return strings.Join(args[i+1:], " "), true
		}
		return "", false
	}
	return "", false
}

func isShellCommandFlag(arg string) bool {
	if !strings.HasPrefix(arg, "-") || strings.HasPrefix(arg, "--") || len(arg) < 2 {
		return false
	}
	for _, r := range arg[1:] {
		if r != 'c' && !(r >= 'a' && r <= 'z') && !(r >= 'A' && r <= 'Z') {
			return false
		}
	}
	return strings.ContainsRune(arg, 'c')
}

// baseName 返回去目录、去首尾引号并转小写的文件名。
func baseName(word string) string {
	w := strings.TrimSpace(word)
	w = strings.Trim(w, `"'`)
	if idx := strings.LastIndexAny(w, `/\`); idx >= 0 {
		w = w[idx+1:]
	}
	return strings.ToLower(w)
}

func isEnvAssignment(word string) bool {
	idx := strings.IndexByte(word, '=')
	if idx <= 0 {
		return false
	}
	for i := 0; i < idx; i++ {
		c := word[i]
		switch {
		case c == '_', c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z':
		case i > 0 && c >= '0' && c <= '9':
		default:
			return false
		}
	}
	return true
}

// splitGroups 把引号外的圆括号与花括号替换为分号，使组内命令成为独立子命令。
func splitGroups(command string) string {
	var buf strings.Builder
	var quote rune
	for _, c := range command {
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case c == '(' || c == ')' || c == '{' || c == '}':
			c = ';'
		}
		buf.WriteRune(c)
	}
	return buf.String()
}

// splitSegments 按管道、分号、逻辑与、换行切分命令，并把 $(...) 内层表达式单独抽成一个子命令。
// 引号内的分隔符不切分；PowerShell 的反引号按转义符处理。
func splitSegments(command string) []string {
	var (
		segments []string
		buf      strings.Builder
		quote    rune
	)
	flush := func() {
		if strings.TrimSpace(buf.String()) != "" {
			segments = append(segments, buf.String())
		}
		buf.Reset()
	}

	runes := []rune(command)
	for i := 0; i < len(runes); i++ {
		c := runes[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			} else if quote == '"' && c == '`' && i+1 < len(runes) {
				buf.WriteRune(c)
				i++
				buf.WriteRune(runes[i])
				continue
			}
			buf.WriteRune(c)
			continue
		}
		switch c {
		case '\'', '"':
			quote = c
			buf.WriteRune(c)
		case '`':
			buf.WriteRune(c)
			if i+1 < len(runes) {
				i++
				buf.WriteRune(runes[i])
			}
		case ';', '|', '&', '\n', '\r':
			flush()
		case '$':
			if i+1 < len(runes) && runes[i+1] == '(' {
				if inner, next, ok := readGroup(runes, i+2); ok {
					segments = append(segments, inner)
					i = next
					continue
				}
			}
			buf.WriteRune(c)
		default:
			buf.WriteRune(c)
		}
	}
	flush()
	return segments
}

// backtickSpans 取出命令中成对反引号之间的文本，跨度超过 1 个字符时视为可能的命令替换。
func backtickSpans(command string) []string {
	var spans []string
	runes := []rune(command)
	for i := 0; i < len(runes); i++ {
		if runes[i] != '`' {
			continue
		}
		for j := i + 1; j < len(runes); j++ {
			if runes[j] != '`' {
				continue
			}
			inner := strings.TrimSpace(string(runes[i+1 : j]))
			if len([]rune(inner)) > 1 {
				spans = append(spans, inner)
			}
			i = j
			break
		}
	}
	return spans
}

// readGroup 读取 $( 之后的内层表达式，返回其原文与右括号所在下标。
func readGroup(runes []rune, start int) (inner string, next int, ok bool) {
	var (
		buf   strings.Builder
		quote rune
		depth = 1
	)
	for i := start; i < len(runes); i++ {
		c := runes[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			buf.WriteRune(c)
			continue
		}
		switch c {
		case '\'', '"':
			quote = c
			buf.WriteRune(c)
		case '(':
			depth++
			buf.WriteRune(c)
		case ')':
			depth--
			if depth == 0 {
				return buf.String(), i, true
			}
			buf.WriteRune(c)
		default:
			buf.WriteRune(c)
		}
	}
	return "", start, false
}

// splitWords 按空白切分子命令并剥离引号；空字符串引号对也算一个词。
func splitWords(segment string) []string {
	var (
		words []string
		buf   strings.Builder
		quote rune
		has   bool
	)
	flush := func() {
		if has {
			words = append(words, buf.String())
			buf.Reset()
			has = false
		}
	}

	runes := []rune(segment)
	for i := 0; i < len(runes); i++ {
		c := runes[i]
		if quote != 0 {
			switch {
			case c == quote:
				quote = 0
			case quote == '"' && c == '`' && i+1 < len(runes):
				i++
				buf.WriteRune(runes[i])
			default:
				buf.WriteRune(c)
			}
			continue
		}
		switch c {
		case '\'', '"':
			quote = c
			has = true
		case '`':
			if i+1 < len(runes) {
				i++
				buf.WriteRune(runes[i])
				has = true
			}
		case ' ', '\t':
			flush()
		default:
			buf.WriteRune(c)
			has = true
		}
	}
	flush()
	return words
}
