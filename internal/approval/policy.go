package approval

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"

	"github.com/ljx5346-pixel/L-Agent/internal/core"
)

// Policy 是审批策略取值，对应 config.yaml 的 approval.default_policy。
type Policy string

const (
	// PolicyAsk 对写操作与外部工具挂起等待用户决策，只读工具直接放行。
	PolicyAsk Policy = "ask"
	// PolicyAllowlist 只放行配置白名单内的工具与命令前缀，其余拒绝。
	PolicyAllowlist Policy = "allowlist"
	// PolicyBypass 除强制禁令外全部放行。
	PolicyBypass Policy = "bypass"
)

// 审批决策取值，与 session 中同名常量一致；本包不依赖 internal/session，故在此重复声明。
const (
	DecisionAllow  = "allow"
	DecisionAlways = "always"
	DecisionDeny   = "deny"
)

// ToolShell 是执行 shell 命令的内置工具名；强制禁令只对该工具的命令参数生效。
const ToolShell = "shell"

// mcpToolPrefix 是 MCP 桥接工具的统一前缀。
const mcpToolPrefix = "mcp__"

// readOnlyTools 是 ask 策略下无需审批即可放行的只读工具。
var readOnlyTools = map[string]struct{}{
	"read": {}, "glob": {}, "grep": {}, "todo": {}, "skill": {}, "ask_user": {},
}

// summaryMaxRunes 是审批块参数摘要的最大字符数，超出部分截断。
const summaryMaxRunes = 200

// ParsePolicy 解析审批策略字符串；空串视为 ask，未知取值返回错误。
func ParsePolicy(s string) (Policy, error) {
	switch Policy(strings.ToLower(strings.TrimSpace(s))) {
	case "", PolicyAsk:
		return PolicyAsk, nil
	case PolicyAllowlist:
		return PolicyAllowlist, nil
	case PolicyBypass:
		return PolicyBypass, nil
	}
	return "", fmt.Errorf("approval: 未知审批策略 %q", s)
}

// Request 是一次挂起的审批请求，字段与 api.ApprovalRequest 对应，供调用方转发到 TUI。
type Request struct {
	RequestID string
	Tool      string
	// Slice 是调用所属切片或模式标签，用于审批块标题行。
	Slice string
	// Summary 是参数摘要，Command 是 shell 工具的原始命令。
	Summary string
	Command string
	// Arguments 是工具调用原始参数 JSON。
	Arguments string
}

// Prompter 向调用方发出审批请求并阻塞，直到得到 allow / always / deny 之一或 ctx 结束。
// ctx 结束时返回的决策被忽略，本次调用按拒绝处理。
type Prompter interface {
	Request(ctx context.Context, req Request) (string, error)
}

// PrompterFunc 让普通函数满足 Prompter。
type PrompterFunc func(ctx context.Context, req Request) (string, error)

// Request 实现 Prompter。
func (f PrompterFunc) Request(ctx context.Context, req Request) (string, error) {
	return f(ctx, req)
}

// Options 配置审批器。
type Options struct {
	// Policy 是审批策略；空串按 ask 处理。
	Policy Policy
	// Mode 是会话模式；为 ModeExecutor 时启用 git 写禁令。Hook 事件自带模式时以事件为准。
	Mode string
	// Tools 与 ShellPrefixes 是 allowlist 策略的放行清单。
	Tools         []string
	ShellPrefixes []string
	// Slice 是审批块标题行显示的切片或模式标签。
	Slice string
	// Roots 是免审批读取的目录；首个为工作目录（相对路径的解析基准）。为空时不限制读取范围。
	Roots []string
	// Memory 保存“总是允许”的决策；同一会话的多轮复用同一实例。为空时仅在本实例内记忆。
	Memory *Memory
	// Prompter 是 ask 策略的挂起回调；为空时需要审批的调用一律拒绝。
	Prompter Prompter
	// NewRequestID 生成审批请求 ID；为空时使用内置的随机 ID。
	NewRequestID func() string
}

// Memory 是会话级的“总是允许”记录，并发安全。
type Memory struct {
	mu   sync.RWMutex
	keys map[string]struct{}
}

// NewMemory 创建空的审批记忆。
func NewMemory() *Memory { return &Memory{keys: make(map[string]struct{})} }

// Approver 实现强制禁令、审批策略与会话级白名单记忆，并发安全。
// “总是允许”的记录保存在 Memory 中，由调用方决定其生命周期。
type Approver struct {
	policy        Policy
	mode          string
	tools         map[string]struct{}
	shellPrefixes []string
	slice         string
	prompter      Prompter
	newRequestID  func() string

	roots  []string
	memory *Memory
}

// New 创建审批器；策略取值非法时返回错误。
func New(opts Options) (*Approver, error) {
	policy, err := ParsePolicy(string(opts.Policy))
	if err != nil {
		return nil, err
	}
	tools := make(map[string]struct{}, len(opts.Tools))
	for _, t := range opts.Tools {
		name := strings.ToLower(strings.TrimSpace(t))
		if name != "" {
			tools[name] = struct{}{}
		}
	}
	prefixes := make([]string, 0, len(opts.ShellPrefixes))
	for _, p := range opts.ShellPrefixes {
		if norm := normalizeCommandText(p); norm != "" {
			prefixes = append(prefixes, norm)
		}
	}
	newID := opts.NewRequestID
	if newID == nil {
		newID = randomRequestID
	}
	memory := opts.Memory
	if memory == nil {
		memory = NewMemory()
	}
	return &Approver{
		policy:        policy,
		mode:          opts.Mode,
		tools:         tools,
		shellPrefixes: prefixes,
		slice:         opts.Slice,
		prompter:      opts.Prompter,
		newRequestID:  newID,
		roots:         opts.Roots,
		memory:        memory,
	}, nil
}

// Policy 返回当前审批策略。
func (a *Approver) Policy() Policy {
	if a == nil {
		return PolicyAsk
	}
	return a.policy
}

// Attach 把审批 Hook 挂载到 Hook 链的 tool/pre-execute。
func (a *Approver) Attach(chain *core.HookChain) {
	if a == nil || chain == nil {
		return
	}
	chain.Register(core.HookToolPreExecute, a.Hook())
}

// Hook 返回可注册到 core.HookChain 的 tool/pre-execute 处理函数：
// 先执行强制禁令，再按策略判定，ask 策略下需要审批的调用挂起等待用户决策。
func (a *Approver) Hook() core.HookFunc {
	return func(ctx context.Context, ev *core.HookEvent) (core.HookResult, error) {
		if a == nil || ev == nil {
			return core.AllowResult(), nil
		}

		toolName := strings.TrimSpace(ev.ToolCall.Name)
		command := shellCommand(toolName, ev.ToolCall.Arguments)

		mode := ev.Mode
		if mode == "" {
			mode = a.mode
		}
		if v := CheckBanned(command, mode); v != nil {
			return core.DenyResult(v.Reason), nil
		}

		switch a.policy {
		case PolicyBypass:
			return core.AllowResult(), nil
		case PolicyAllowlist:
			if path, outside := a.outsideRoots(toolName, ev.ToolCall.Arguments); outside {
				return core.DenyResult(fmt.Sprintf("allowlist 策略：%q 在工作目录之外，已拒绝读取。", path)), nil
			}
			if toolName == ToolShell {
				if reason := unsafeShellArgs(command, ev.ToolCall.Arguments, a.roots); reason != "" {
					return core.DenyResult("allowlist 策略：" + reason + "，已拒绝执行。"), nil
				}
			}
			return a.checkAllowlist(toolName, command), nil
		default:
			return a.checkAsk(ctx, toolName, command, ev.ToolCall.Arguments)
		}
	}
}

// checkAllowlist 只放行配置白名单内的工具与命令前缀。
// shell 命令要求每个子命令都按词命中前缀，且不含重定向、子表达式等可夹带其它操作的语法。
func (a *Approver) checkAllowlist(toolName, command string) core.HookResult {
	if toolName == ToolShell {
		if strings.ContainsAny(command, allowlistUnsafeChars) {
			return core.DenyResult("allowlist 策略：命令含重定向、括号、变量或转义语法，已拒绝执行。")
		}
		if flag := dangerousFlag(command); flag != "" {
			return core.DenyResult(fmt.Sprintf("allowlist 策略：参数 %q 可执行其它程序或写文件，已拒绝执行。", flag))
		}
		segments := Segments(command)
		if len(segments) == 0 {
			return core.DenyResult("allowlist 策略：shell 命令为空，已拒绝执行。")
		}
		for _, seg := range segments {
			if !a.matchShellPrefix(seg) {
				return core.DenyResult(fmt.Sprintf(
					"allowlist 策略：命令 %q 不在白名单前缀内，已拒绝执行。",
					strings.TrimSpace(seg),
				))
			}
		}
		return core.AllowResult()
	}
	if _, ok := a.tools[strings.ToLower(toolName)]; ok {
		return core.AllowResult()
	}
	return core.DenyResult(fmt.Sprintf("allowlist 策略：工具 %q 不在白名单内，已拒绝执行。", toolName))
}

// matchShellPrefix 按词比较：前缀 "git status" 不匹配 "git statusfoo"。
func (a *Approver) matchShellPrefix(segment string) bool {
	words := splitWords(segment)
	for _, p := range a.shellPrefixes {
		want := strings.Fields(p)
		if len(want) == 0 || len(words) < len(want) {
			continue
		}
		if strings.EqualFold(strings.Join(words[:len(want)], "\x00"), strings.Join(want, "\x00")) {
			return true
		}
	}
	return false
}

const (
	// allowlistUnsafeChars 是白名单命令中一律拒绝的语法字符；管道与分号由逐段匹配处理。
	allowlistUnsafeChars = "<>(){}$`‘’‚‛“”„"
	// compoundChars 额外包含命令分隔符，含任一字符的命令不按程序名记忆。
	compoundChars = allowlistUnsafeChars + ";|&\n\r"
)

// dangerousFlag 返回命令中能让只读类命令执行其它程序或写文件的参数。
func dangerousFlag(command string) string {
	for _, w := range splitWords(command) {
		name, _, _ := strings.Cut(strings.ToLower(w), "=")
		if strings.HasPrefix(name, "--") {
			name = name[1:]
		}
		switch name {
		case "-exec", "-toolexec", "-vettool", "-ldflags", "-gcflags", "-asmflags",
			"-overlay", "-o", "-output", "-ext-diff":
			return w
		}
	}
	return ""
}

// unsafeShellArgs 检查命令前缀之外的 shell 工具参数。
func unsafeShellArgs(command, rawArgs string, roots []string) string {
	var args struct {
		Shell string `json:"shell"`
		CWD   string `json:"cwd"`
	}
	_ = json.Unmarshal([]byte(rawArgs), &args)
	// bash 的反斜杠是转义符，可把危险参数伪装过去；PowerShell 中它只是路径分隔符。
	if strings.EqualFold(strings.TrimSpace(args.Shell), "bash") && strings.Contains(command, `\`) {
		return "bash 命令含反斜杠转义"
	}
	if args.CWD != "" && !withinRoots(args.CWD, roots) {
		return "cwd 在工作目录之外"
	}
	return ""
}

// outsideRoots 判断只读文件工具的目标是否落在允许目录之外。
func (a *Approver) outsideRoots(toolName, rawArgs string) (string, bool) {
	switch strings.ToLower(toolName) {
	case "read", "glob", "grep":
	default:
		return "", false
	}
	var args struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal([]byte(rawArgs), &args); err != nil || strings.TrimSpace(args.Path) == "" {
		return "", false
	}
	if withinRoots(args.Path, a.roots) {
		return "", false
	}
	return resolvePath(args.Path, a.roots), true
}

// resolvePath 按工具的解析规则取绝对路径，并尽量展开符号链接与目录联接。
func resolvePath(p string, roots []string) string {
	p = strings.TrimSpace(p)
	if !filepath.IsAbs(p) && len(roots) > 0 {
		p = filepath.Join(roots[0], p)
	}
	p = filepath.Clean(p)
	// 目标可能尚不存在：展开最深的现存上级目录，使链接与 Windows 短文件名两侧一致。
	rest := ""
	for dir := p; ; dir = filepath.Dir(dir) {
		if target, err := filepath.EvalSymlinks(dir); err == nil {
			return filepath.Join(target, rest)
		}
		if filepath.Dir(dir) == dir {
			return p
		}
		rest = filepath.Join(filepath.Base(dir), rest)
	}
}

func withinRoots(p string, roots []string) bool {
	if len(roots) == 0 {
		return true
	}
	target := resolvePath(p, roots)
	for _, root := range roots {
		if strings.TrimSpace(root) == "" {
			continue
		}
		rel, err := filepath.Rel(resolvePath(root, nil), target)
		if err == nil && (rel == "." || filepath.IsLocal(rel)) {
			return true
		}
	}
	return false
}

// checkAsk 放行只读工具与已记住的白名单项，其余经 Prompter 挂起等待用户决策。
func (a *Approver) checkAsk(ctx context.Context, toolName, command, rawArgs string) (core.HookResult, error) {
	outsidePath, outside := a.outsideRoots(toolName, rawArgs)
	if _, ok := readOnlyTools[strings.ToLower(toolName)]; ok && !outside {
		return core.AllowResult(), nil
	}

	key := a.memoryKey(toolName, command)
	if outside {
		// 工作目录外的读取按目录记忆，不因一次授权放开任意路径。
		key = "outside:" + filepath.Dir(outsidePath)
	}
	if a.remembered(key) {
		return core.AllowResult(), nil
	}

	if a.prompter == nil {
		return core.DenyResult(fmt.Sprintf(
			"工具 %q 需要审批，但当前会话未接入审批回调，已拒绝执行。", toolName,
		)), nil
	}

	decision, err := a.prompter.Request(ctx, Request{
		RequestID: a.newRequestID(),
		Tool:      toolName,
		Slice:     a.slice,
		Summary:   summarize(toolName, command, rawArgs),
		Command:   command,
		Arguments: rawArgs,
	})
	if err != nil {
		return core.DenyResult(fmt.Sprintf("工具 %q 审批未完成：%v", toolName, err)), nil
	}

	switch strings.ToLower(strings.TrimSpace(decision)) {
	case DecisionAllow:
		return core.AllowResult(), nil
	case DecisionAlways:
		a.remember(key)
		return core.AllowResult(), nil
	default:
		return core.DenyResult(fmt.Sprintf("用户拒绝了工具 %q 的本次调用，请改用其它方式或先向用户说明理由。", toolName)), nil
	}
}

// memoryKey 返回 always 决策记住的键：简单 shell 命令记主程序名，复合命令只记原文，
// 其余工具记工具全名。
func (a *Approver) memoryKey(toolName, command string) string {
	if toolName == ToolShell {
		if strings.ContainsAny(command, compoundChars) {
			return ToolShell + "=" + command
		}
		if prog := ShellProgram(command); prog != "" {
			return ToolShell + ":" + prog
		}
	}
	return strings.ToLower(toolName)
}

func (a *Approver) remembered(key string) bool {
	a.memory.mu.RLock()
	_, ok := a.memory.keys[key]
	a.memory.mu.RUnlock()
	return ok
}

func (a *Approver) remember(key string) {
	a.memory.mu.Lock()
	a.memory.keys[key] = struct{}{}
	a.memory.mu.Unlock()
}

// shellCommand 从 shell 工具参数中取出原始命令；非 shell 工具或参数无法解析时返回空串。
func shellCommand(toolName, rawArgs string) string {
	if toolName != ToolShell {
		return ""
	}
	var args struct {
		Command string `json:"command"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(rawArgs)), &args); err != nil {
		return ""
	}
	return args.Command
}

// summarize 生成审批块展示的参数摘要：shell 工具用命令原文，其余工具用截断后的参数 JSON。
func summarize(toolName, command, rawArgs string) string {
	text := strings.TrimSpace(rawArgs)
	if toolName == ToolShell {
		text = strings.TrimSpace(command)
	}
	if text == "" {
		return ""
	}
	runes := []rune(text)
	if len(runes) <= summaryMaxRunes {
		return text
	}
	return string(runes[:summaryMaxRunes]) + "…"
}

// normalizeCommandText 归一化命令文本用于前缀比较：小写并折叠连续空白，规避大小写与空格差异。
func normalizeCommandText(s string) string {
	return strings.Join(strings.Fields(strings.ToLower(s)), " ")
}

func randomRequestID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "req-fallback"
	}
	return "req-" + hex.EncodeToString(b[:])
}
