package store

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
)

// Config 是 config.yaml 的已识别部分；文件中其余字段由 ConfigFile 原样保留。
// 映射与切片字段与其内部副本共享底层数据，Get 返回的副本上不得原地修改这些字段。
type Config struct {
	UI       UIConfig              `yaml:"ui"`
	Log      LogConfig             `yaml:"log"`
	LLM      LLMConfig             `yaml:"llm"`
	Gateway  GatewayConfig         `yaml:"gateway"`
	Tiers    map[string]TierConfig `yaml:"tiers"`
	Approval ApprovalConfig        `yaml:"approval"`
	Context  ContextConfig         `yaml:"context"`
	MCP      MCPConfig             `yaml:"mcp"`
	// Executors、Terminal、MainAgent 供统一外部执行器框架、内置终端与主Agent 选择使用；
	// 旧 config.yaml 缺少这三段时沿用内置缺省值，不影响既有配置加载。
	Executors map[string]ExecutorTemplateConfig `yaml:"executors"`
	Terminal  TerminalConfig                    `yaml:"terminal"`
	MainAgent MainAgentConfig                   `yaml:"main_agent"`
	// Dispatch 是任务下发服务的队列与默认行为配置；旧配置缺该段时沿用内置缺省值。
	Dispatch DispatchConfig `yaml:"dispatch"`
}

// DispatchConfig 是任务下发的队列与默认值设置。
type DispatchConfig struct {
	// MaxConcurrent 是同工作区活动运行（排队 + 运行中）的上限；0 表示不设上限、不排队。
	MaxConcurrent int `yaml:"max_concurrent"`
	// DefaultTimeoutSec 是任务空闲超时的缺省秒数；非正数取 DefaultDispatchTimeoutSec。
	DefaultTimeoutSec int `yaml:"default_timeout_sec"`
}

// GatewayConfig 是独立本地网关的监听配置。网关只监听本机回环地址，
// 不接管 DSH 的 8326 端口；请求须携带 APIKeyFile 中的访问令牌。
type GatewayConfig struct {
	// Enabled 表示是否随服务进程启动网关。
	Enabled bool `yaml:"enabled"`
	// Host 只允许本机回环地址：127.0.0.1、localhost 或 ::1。
	Host string `yaml:"host"`
	// Port 是监听端口，取值 1..65535；缺省 8327，与 DSH 的 8326 错开。
	Port int `yaml:"port"`
	// APIKeyFile 是访问令牌文件路径，首次启动时生成。
	APIKeyFile string `yaml:"api_key_file"`
	// AllowLan 表示是否允许局域网访问：为 true 时监听 0.0.0.0，
	// 为 false 时只监听本机回环地址。
	AllowLan bool `yaml:"allow_lan"`
}

// 网关缺省值。
const (
	// DefaultGatewayHost 是网关监听地址的缺省值，只绑本机回环。
	DefaultGatewayHost = "127.0.0.1"
	// DefaultGatewayPort 是网关监听端口的缺省值，与 DSH 的 8326 错开。
	DefaultGatewayPort = 8327
	// DefaultGatewayAPIKeyFile 是网关访问令牌文件的缺省路径。
	DefaultGatewayAPIKeyFile = "~/.myagent/gateway-api-key"
	// MyAgentEndpointName 是内置的 myagent 端点名，指向本机独立网关。
	MyAgentEndpointName = "myagent"
)

type UIConfig struct {
	// Skin 取 night（夜航）、paper（纸白）或 celadon（青瓷）。
	Skin string `yaml:"skin"`
}

type LogConfig struct {
	// Level 取 debug、info、warn、error。
	Level string `yaml:"level"`
}

// LLMConfig 描述模型服务端点与会话未指定档位时使用的默认档位。
type LLMConfig struct {
	// DefaultTier 须存在于 Tiers。
	DefaultTier string                    `yaml:"default_tier"`
	Endpoints   map[string]EndpointConfig `yaml:"endpoints"`
}

// EndpointConfig 是一个模型服务端点，Protocol 取 openai 或 anthropic。
// APIKey 优先于 APIKeyFile；APIKeyFile 每次请求前重新读取，便于网关轮换密钥。
type EndpointConfig struct {
	Protocol   string `yaml:"protocol"`
	BaseURL    string `yaml:"base_url"`
	APIKey     string `yaml:"api_key"`
	APIKeyFile string `yaml:"api_key_file"`
}

// TierConfig 是一个模型档位；Channel 非空时模型 ID 拼装为 <channel>/<model>。
type TierConfig struct {
	Endpoint string `yaml:"endpoint"`
	Channel  string `yaml:"channel"`
	Model    string `yaml:"model"`
	// Reasoning 透传为推理强度，取 low、medium、high 或 max。
	Reasoning string `yaml:"reasoning"`
	// ContextWindow 是该档位模型的上下文窗口（token）。
	ContextWindow int `yaml:"context_window"`
}

// ApprovalConfig 描述审批策略，DefaultPolicy 取 ask、allowlist 或 bypass。
type ApprovalConfig struct {
	DefaultPolicy string          `yaml:"default_policy"`
	Allowlist     AllowlistConfig `yaml:"allowlist"`
}

// AllowlistConfig 是 allowlist 策略的放行清单，仅两项同时未命中时才拒绝调用。
type AllowlistConfig struct {
	Tools []string `yaml:"tools"`
	// ShellPrefixes 按命令前缀放行 shell 工具。
	ShellPrefixes []string `yaml:"shell_prefixes"`
}

// ContextConfig 是上下文控制参数。
type ContextConfig struct {
	// SpillBytes 是工具输出落盘阈值（字节）。
	SpillBytes int `yaml:"spill_bytes"`
	// CompactRatio 是触发上下文压缩的消息占比，取值 (0, 1]。
	CompactRatio float64 `yaml:"compact_ratio"`
	// LoopLimit 是同一工具同一参数的连续调用上限。
	LoopLimit int `yaml:"loop_limit"`
}

// MCPConfig 列出 MCP 服务器。
type MCPConfig struct {
	Servers map[string]MCPServerConfig `yaml:"servers"`
}

// MCPServerConfig 是一个 MCP 服务器，Type 取 stdio 或 http：
// http 使用 URL，stdio 使用 Command 与 Args。
type MCPServerConfig struct {
	Type    string   `yaml:"type"`
	URL     string   `yaml:"url"`
	Command string   `yaml:"command"`
	Args    []string `yaml:"args"`
}

// 执行器模板的提示词投递方式。
const (
	// PromptModeArg 把提示词作为命令行参数注入 Args 中的 {prompt} 占位符。
	PromptModeArg = "arg"
	// PromptModeStdin 把提示词经子进程 stdin 投递，命令行取 StdinArgs。
	PromptModeStdin = "stdin"
	// PromptModeStdinAgyStream 把提示词包成 agy --input-format stream-json 所需的 NDJSON 用户消息，经 stdin 投递。
	PromptModeStdinAgyStream = "stdin_agy_stream"
	// PromptModeFile 把提示词写入临时文件，以 {prompt_file} 占位符路径作为参数。
	PromptModeFile = "file"
)

// 执行器日志格式，与 logwatch 的解析格式对应；plain 表示按纯文本展示。
const (
	ExecutorLogFormatClaude = "claude"
	ExecutorLogFormatCodex  = "codex"
	ExecutorLogFormatKimi   = "kimi"
	ExecutorLogFormatPlain  = "plain"
)

// 执行器结构化结果的提取方式。
const (
	// ResultModeFile 从 {result} 指定的结果文件读取。
	ResultModeFile = "file"
	// ResultModeStdoutEnvelope 从 stdout 的最终 JSON 信封解包（如 Claude Code --output-format json）。
	ResultModeStdoutEnvelope = "stdout_envelope"
	// ResultModeStdoutStream 从 stdout 的 stream-json 事件流中提取最后一条结果事件（如 agy）。
	ResultModeStdoutStream = "stdout_stream"
	// ResultModeStdoutJSON 要求 stdout 整体是一个 JSON 对象。
	ResultModeStdoutJSON = "stdout_json"
)

// 终端与主Agent 的缺省值。
const (
	// DefaultTerminalShell 是内置终端的缺省 shell。
	DefaultTerminalShell = "pwsh"
	// DefaultTerminalScrollbackBytes 是内置终端每个实例保留的历史输出字节数，缺省 256 KiB。
	DefaultTerminalScrollbackBytes = 262144
	// DefaultExecutorIdleTimeoutSec 是执行器模板的空闲超时缺省秒数，与表 5-2 的 900 秒一致。
	DefaultExecutorIdleTimeoutSec = 900
)

// 终端预设的类别，区分终端载体与在载体内运行的程序。
const (
	// TerminalPresetKindShell 表示预设本身是终端载体（Shell），启动后直接作为伪终端顶层进程。
	TerminalPresetKindShell = "shell"
	// TerminalPresetKindTool 表示预设是在 Shell 载体内运行的 CLI 工具，
	// 启动时先起 Shell 载体，再把工具命令行写入其标准输入执行。
	TerminalPresetKindTool = "tool"
)

// ExecutorTemplateConfig 是一套统一外部执行器模板，把原本硬编码在 executor 包里的命令形态搬到配置里。
// Args 与 StdinArgs 中的占位符在执行时替换：{project} 项目根绝对路径、{prompt} 提示词正文、
// {prompt_file} 提示词临时文件、{schema} 结果契约文件、{result} 结构化结果文件、{coord} 整段下发坐标。
type ExecutorTemplateConfig struct {
	// Command 是可执行文件名或绝对路径。
	Command string `yaml:"command"`
	// Args 是提示词随参数投递时的完整参数表模板。
	Args []string `yaml:"args"`
	// StdinArgs 是提示词改走 stdin、或命令行超长时的参数表模板，不得含 {prompt}。
	StdinArgs []string `yaml:"stdin_args"`
	// PromptMode 取 arg、stdin、stdin_agy_stream 或 file。
	PromptMode string `yaml:"prompt_mode"`
	// Env 是追加到子进程环境变量的键值对。
	Env map[string]string `yaml:"env"`
	// WSL 表示经 wsl.exe 执行，路径占位符需转为 /mnt/<盘符>/... 形式。
	WSL bool `yaml:"wsl"`
	// WSLProxyScript 是 WSL 登录 shell 中加载的代理脚本，如 ~/.wsl_proxy.sh；WSL 为 false 时忽略。
	WSLProxyScript string `yaml:"wsl_proxy_script"`
	// LogFormat 取 claude、codex、kimi 或 plain。
	LogFormat string `yaml:"log_format"`
	// ResultMode 取 file、stdout_envelope、stdout_stream 或 stdout_json。
	ResultMode string `yaml:"result_mode"`
	// RequireSchema 表示该执行器接受并须提供结果 schema。
	RequireSchema bool `yaml:"require_schema"`
	// IdleTimeoutSec 是空闲超时秒数，非正数取 DefaultExecutorIdleTimeoutSec。
	IdleTimeoutSec int `yaml:"idle_timeout_sec"`
}

// TerminalConfig 是内置终端的缺省设置与可启动的预设。
type TerminalConfig struct {
	// DefaultShell 是新建终端默认执行的程序。
	DefaultShell string `yaml:"default_shell"`
	// DefaultArgs 是 DefaultShell 的默认参数。
	DefaultArgs []string `yaml:"default_args"`
	// ScrollbackBytes 是每个终端实例保留的历史输出字节数。
	ScrollbackBytes int `yaml:"scrollback_bytes"`
	// Presets 是工具快捷启动项，ID 在表内唯一。
	Presets []TerminalPresetConfig `yaml:"presets"`
}

// TerminalPresetConfig 是终端的一个启动预设，对应界面上的一键启动入口。
type TerminalPresetConfig struct {
	ID      string            `yaml:"id"`
	Name    string            `yaml:"name"`
	Command string            `yaml:"command"`
	Args    []string          `yaml:"args"`
	Env     map[string]string `yaml:"env"`
	// Kind 取 TerminalPresetKindShell 或 TerminalPresetKindTool；旧配置缺省时由 inferTerminalPresetKind 推导。
	Kind string `yaml:"kind,omitempty"`
}

// MainAgentConfig 是主Agent 的默认注入与外部主Agent 候选。
type MainAgentConfig struct {
	// DefaultSkills 是 MyAgent 担任主Agent 时默认注入的技能名。
	DefaultSkills []string `yaml:"default_skills"`
	// DefaultTools 是默认放行的工具名；为空表示开放全部内置工具（含 dispatch）。
	DefaultTools []string `yaml:"default_tools"`
	// ExternalPresets 是外部宿主工具担任主Agent 时的启动候选。
	ExternalPresets []ExternalMainAgentPreset `yaml:"external_presets"`
}

// ExternalMainAgentPreset 是一个外部主Agent 启动项；Tool 取 claude、agy、codex 或自定义标识。
type ExternalMainAgentPreset struct {
	ID      string   `yaml:"id"`
	Name    string   `yaml:"name"`
	Tool    string   `yaml:"tool"`
	Model   string   `yaml:"model"`
	Command string   `yaml:"command"`
	Args    []string `yaml:"args"`
}

const defaultConfigText = `ui:
  skin: night   # night 夜航 | paper 纸白 | celadon 青瓷
log:
  level: info   # debug | info | warn | error
llm:
  default_tier: flash
  endpoints:
    myagent:
      protocol: openai
      base_url: http://127.0.0.1:8327/v1
      api_key_file: ~/.myagent/gateway-api-key
gateway:
  enabled: true
  host: 127.0.0.1   # 只允许本机回环：127.0.0.1 | localhost | ::1；allow_lan=true 时监听 0.0.0.0
  port: 8327
  api_key_file: ~/.myagent/gateway-api-key
  allow_lan: false  # true 时允许局域网访问（监听 0.0.0.0）
tiers:
  flash:   { endpoint: myagent, channel: aggregate, model: deepseek-v4-1-flash, reasoning: high, context_window: 128000 }
  glm:     { endpoint: myagent, channel: aggregate, model: glm-5-4,             reasoning: max,  context_window: 128000 }
  kimi:    { endpoint: myagent, channel: aggregate, model: kimi-k3-1-pro,       reasoning: max,  context_window: 128000 }
  minimax: { endpoint: myagent, channel: aggregate, model: minimax-m4,          reasoning: high, context_window: 128000 }
  qwen:    { endpoint: myagent, channel: aggregate, model: qwen4-max,           reasoning: high, context_window: 128000 }
approval:
  default_policy: ask
  allowlist:
    tools: [read, glob, grep, todo, skill]
    shell_prefixes: ["go test", "go build", "git status", "git diff", "git log"]
context:
  spill_bytes: 32768
  compact_ratio: 0.8
  loop_limit: 3
mcp:
  servers:
    context7:
      type: http
      url: https://mcp.context7.com/mcp
    chrome-devtools:
      type: stdio
      command: cmd
      args: ["/c", "%USERPROFILE%\\.claude\\chrome-devtools-mcp.cmd"]
executors:
  # 提示词投递：arg 走参数 | stdin 走标准输入 | stdin_agy_stream 走 agy 的 NDJSON | file 走临时文件
  # 结果提取：file 读结果文件 | stdout_envelope 解 stdout 信封 | stdout_stream 取流末事件 | stdout_json 整体 JSON
  claude:
    command: claude
    args: ["-p", "{prompt}", "--add-dir", "{project}", "--dangerously-skip-permissions", "{coord}", "--json-schema", "{schema}", "--output-format", "stream-json", "--verbose"]
    stdin_args: ["-p", "--add-dir", "{project}", "--dangerously-skip-permissions", "{coord}", "--json-schema", "{schema}", "--output-format", "stream-json", "--verbose"]
    prompt_mode: arg
    log_format: claude
    result_mode: stdout_stream
    require_schema: true
    idle_timeout_sec: 900
  agy:
    command: agy
    args: ["-p", "{prompt}", "--add-dir", "{project}", "--dangerously-skip-permissions", "{coord}", "--json-schema", "{schema}", "--output-format", "stream-json"]
    stdin_args: ["--input-format", "stream-json", "--add-dir", "{project}", "--dangerously-skip-permissions", "{coord}", "--json-schema", "{schema}", "--output-format", "stream-json"]
    prompt_mode: arg
    log_format: claude
    result_mode: stdout_stream
    require_schema: true
    idle_timeout_sec: 900
  agy-wsl:
    # 经 wsl.exe 起 WSL 登录 shell 调用 WSL 侧 agy；wsl: true 时 {project}/{schema} 等路径自动转成 /mnt/... 形式。
    command: wsl.exe
    args: ["--", "bash", "-l", "-s", "--", "-p", "{prompt}", "--add-dir", "{project}", "--dangerously-skip-permissions", "{coord}", "--json-schema", "{schema}", "--output-format", "stream-json"]
    stdin_args: ["--", "bash", "-l", "-s", "--", "--input-format", "stream-json", "--add-dir", "{project}", "--dangerously-skip-permissions", "{coord}", "--json-schema", "{schema}", "--output-format", "stream-json"]
    prompt_mode: arg
    wsl: true
    wsl_proxy_script: ~/.wsl_proxy.sh
    log_format: claude
    result_mode: stdout_stream
    require_schema: true
    idle_timeout_sec: 900
  codex:
    command: codex
    args: ["exec", "{coord}", "-C", "{project}", "--json", "-c", "model_reasoning_summary=\"detailed\"", "--dangerously-bypass-approvals-and-sandbox", "--output-schema", "{schema}", "-o", "{result}", "{prompt}"]
    stdin_args: ["exec", "{coord}", "-C", "{project}", "--json", "-c", "model_reasoning_summary=\"detailed\"", "--dangerously-bypass-approvals-and-sandbox", "--output-schema", "{schema}", "-o", "{result}"]
    prompt_mode: arg
    log_format: codex
    result_mode: file
    require_schema: true
    idle_timeout_sec: 900
  kimi:
    command: kimi
    args: ["-p", "{prompt}", "--add-dir", "{project}", "{coord}", "--output-format", "stream-json"]
    prompt_mode: arg
    env:
      KIMI_MODEL_THINKING_EFFORT: max
    log_format: kimi
    result_mode: stdout_stream
    require_schema: false
    idle_timeout_sec: 900
terminal:
  default_shell: pwsh   # 新建终端的缺省程序
  default_args: []
  scrollback_bytes: 262144   # 每个终端保留的历史输出字节数
  presets:
    # kind: shell 是终端载体本身；kind: tool 是在载体里运行的 CLI 工具，由载体启动后自动写入命令行执行
    - id: pwsh
      name: PowerShell
      command: pwsh
      args: ["-NoLogo"]
      kind: shell
    - id: cmd
      name: CMD
      command: cmd.exe
      args: []
      kind: shell
    - id: claude
      name: Claude Code
      command: claude
      args: []
      kind: tool
    - id: agy
      name: Antigravity
      command: agy
      args: []
      kind: tool
    - id: codex
      name: Codex
      command: codex
      args: []
      kind: tool
main_agent:
  default_skills: [dev-start, dev-pro]   # MyAgent 担任主Agent 时默认注入的技能
  default_tools: []                      # 空表示开放全部内置工具（含 dispatch），非空时按列表过滤
  external_presets:
    - id: claude-code
      name: Claude Code
      tool: claude
      model: claude-opus-5-5
      command: claude
      args: []
    - id: agy
      name: Antigravity
      tool: agy
      model: gemini-4-neon-high
      command: agy
      args: []
    - id: codex
      name: Codex
      tool: codex
      model: gpt-6-astra
      command: codex
      args: []
`

func defaultConfig() Config {
	return Config{
		UI:  UIConfig{Skin: "night"},
		Log: LogConfig{Level: "info"},
		LLM: LLMConfig{
			DefaultTier: "flash",
			Endpoints: map[string]EndpointConfig{
				// myagent 端点指向本机独立网关，是默认且唯一的缺省端点。
				MyAgentEndpointName: {
					Protocol:   "openai",
					BaseURL:    "http://127.0.0.1:8327/v1",
					APIKeyFile: DefaultGatewayAPIKeyFile,
				},
			},
		},
		Gateway: GatewayConfig{
			Enabled:    true,
			Host:       DefaultGatewayHost,
			Port:       DefaultGatewayPort,
			APIKeyFile: DefaultGatewayAPIKeyFile,
		},
		Tiers: map[string]TierConfig{
			"flash":   {Endpoint: MyAgentEndpointName, Channel: "aggregate", Model: "deepseek-v4-1-flash", Reasoning: "high", ContextWindow: 128000},
			"glm":     {Endpoint: MyAgentEndpointName, Channel: "aggregate", Model: "glm-5-4", Reasoning: "max", ContextWindow: 128000},
			"kimi":    {Endpoint: MyAgentEndpointName, Channel: "aggregate", Model: "kimi-k3-1-pro", Reasoning: "max", ContextWindow: 128000},
			"minimax": {Endpoint: MyAgentEndpointName, Channel: "aggregate", Model: "minimax-m4", Reasoning: "high", ContextWindow: 128000},
			"qwen":    {Endpoint: MyAgentEndpointName, Channel: "aggregate", Model: "qwen4-max", Reasoning: "high", ContextWindow: 128000},
		},
		Approval: ApprovalConfig{
			DefaultPolicy: "ask",
			Allowlist: AllowlistConfig{
				Tools:         []string{"read", "glob", "grep", "todo", "skill"},
				ShellPrefixes: []string{"go test", "go build", "git status", "git diff", "git log"},
			},
		},
		Context: ContextConfig{SpillBytes: 32768, CompactRatio: 0.8, LoopLimit: 3},
		MCP: MCPConfig{Servers: map[string]MCPServerConfig{
			"context7":        {Type: "http", URL: "https://mcp.context7.com/mcp"},
			"chrome-devtools": {Type: "stdio", Command: "cmd", Args: []string{"/c", `%USERPROFILE%\.claude\chrome-devtools-mcp.cmd`}},
		}},
		Executors: defaultExecutorTemplates(),
		Terminal: TerminalConfig{
			DefaultShell:    DefaultTerminalShell,
			DefaultArgs:     []string{},
			ScrollbackBytes: DefaultTerminalScrollbackBytes,
			Presets: []TerminalPresetConfig{
				{ID: "pwsh", Name: "PowerShell", Command: "pwsh", Args: []string{"-NoLogo"}, Kind: TerminalPresetKindShell},
				{ID: "cmd", Name: "CMD", Command: "cmd.exe", Args: []string{}, Kind: TerminalPresetKindShell},
				{ID: "claude", Name: "Claude Code", Command: "claude", Args: []string{}, Kind: TerminalPresetKindTool},
				{ID: "agy", Name: "Antigravity", Command: "agy", Args: []string{}, Kind: TerminalPresetKindTool},
				{ID: "codex", Name: "Codex", Command: "codex", Args: []string{}, Kind: TerminalPresetKindTool},
			},
		},
		MainAgent: MainAgentConfig{
			DefaultSkills: []string{"dev-start", "dev-pro"},
			DefaultTools:  []string{},
			ExternalPresets: []ExternalMainAgentPreset{
				{ID: "claude-code", Name: "Claude Code", Tool: "claude", Model: "claude-opus-5-5", Command: "claude", Args: []string{}},
				{ID: "agy", Name: "Antigravity", Tool: "agy", Model: "gemini-4-neon-high", Command: "agy", Args: []string{}},
				{ID: "codex", Name: "Codex", Tool: "codex", Model: "gpt-6-astra", Command: "codex", Args: []string{}},
			},
		},
		Dispatch: DispatchConfig{MaxConcurrent: 0, DefaultTimeoutSec: DefaultExecutorIdleTimeoutSec},
	}
}

// defaultExecutorTemplates 返回五套内置执行器模板，参数形态与 executor 包原有的硬编码命令
// 及 dev-pro 执行器下发协议第 4 节一致；返回新副本，调用方可自由修改。
func defaultExecutorTemplates() map[string]ExecutorTemplateConfig {
	return map[string]ExecutorTemplateConfig{
		"claude": {
			Command:    "claude",
			Args:       []string{"-p", "{prompt}", "--add-dir", "{project}", "--dangerously-skip-permissions", "{coord}", "--json-schema", "{schema}", "--output-format", "stream-json", "--verbose"},
			StdinArgs:  []string{"-p", "--add-dir", "{project}", "--dangerously-skip-permissions", "{coord}", "--json-schema", "{schema}", "--output-format", "stream-json", "--verbose"},
			PromptMode: PromptModeArg, LogFormat: ExecutorLogFormatClaude,
			ResultMode: ResultModeStdoutStream, RequireSchema: true,
			IdleTimeoutSec: DefaultExecutorIdleTimeoutSec,
		},
		"agy": {
			Command:    "agy",
			Args:       []string{"-p", "{prompt}", "--add-dir", "{project}", "--dangerously-skip-permissions", "{coord}", "--json-schema", "{schema}", "--output-format", "stream-json"},
			StdinArgs:  []string{"--input-format", "stream-json", "--add-dir", "{project}", "--dangerously-skip-permissions", "{coord}", "--json-schema", "{schema}", "--output-format", "stream-json"},
			PromptMode: PromptModeArg, LogFormat: ExecutorLogFormatClaude,
			ResultMode: ResultModeStdoutStream, RequireSchema: true,
			IdleTimeoutSec: DefaultExecutorIdleTimeoutSec,
		},
		// agy-wsl 在 WSL2 的独立账号下运行 agy：wsl.exe 起登录 shell 加载代理脚本，
		// 并把项目、提示词、契约路径统一转成 /mnt/... 形式。
		"agy-wsl": {
			Command:    "wsl.exe",
			Args:       []string{"--", "bash", "-l", "-s", "--", "-p", "{prompt}", "--add-dir", "{project}", "--dangerously-skip-permissions", "{coord}", "--json-schema", "{schema}", "--output-format", "stream-json"},
			StdinArgs:  []string{"--", "bash", "-l", "-s", "--", "--input-format", "stream-json", "--add-dir", "{project}", "--dangerously-skip-permissions", "{coord}", "--json-schema", "{schema}", "--output-format", "stream-json"},
			PromptMode: PromptModeArg, WSL: true, WSLProxyScript: "~/.wsl_proxy.sh",
			LogFormat: ExecutorLogFormatClaude, ResultMode: ResultModeStdoutStream, RequireSchema: true,
			IdleTimeoutSec: DefaultExecutorIdleTimeoutSec,
		},
		"codex": {
			Command: "codex",
			Args: []string{"exec", "{coord}", "-C", "{project}", "--json",
				"-c", `model_reasoning_summary="detailed"`, "--dangerously-bypass-approvals-and-sandbox",
				"--output-schema", "{schema}", "-o", "{result}", "{prompt}"},
			StdinArgs: []string{"exec", "{coord}", "-C", "{project}", "--json",
				"-c", `model_reasoning_summary="detailed"`, "--dangerously-bypass-approvals-and-sandbox",
				"--output-schema", "{schema}", "-o", "{result}"},
			PromptMode: PromptModeArg, LogFormat: ExecutorLogFormatCodex,
			ResultMode: ResultModeFile, RequireSchema: true,
			IdleTimeoutSec: DefaultExecutorIdleTimeoutSec,
		},
		"kimi": {
			Command: "kimi",
			Args: []string{"-p", "{prompt}", "--add-dir", "{project}", "{coord}",
				"--output-format", "stream-json"},
			PromptMode: PromptModeArg,
			Env:        map[string]string{"KIMI_MODEL_THINKING_EFFORT": "max"},
			LogFormat:  ExecutorLogFormatKimi,
			ResultMode: ResultModeStdoutStream,
			// kimi 的命令不接受 schema 参数，结果契约由提示词约束。
			RequireSchema:  false,
			IdleTimeoutSec: DefaultExecutorIdleTimeoutSec,
		},
	}
}

// DefaultExecutors 返回内置执行器模板的副本，供尚未加载 config.yaml 的一方兜底。
// 返回新副本且其中的切片与映射也是新分配的，调用方可自由修改。
func DefaultExecutors() map[string]ExecutorTemplateConfig {
	src := defaultExecutorTemplates()
	out := make(map[string]ExecutorTemplateConfig, len(src))
	for name, tpl := range src {
		clone := tpl
		clone.Args = slices.Clone(tpl.Args)
		clone.StdinArgs = slices.Clone(tpl.StdinArgs)
		clone.Env = maps.Clone(tpl.Env)
		out[name] = clone
	}
	return out
}

// validate 校验全部已识别字段；档位与端点的交叉引用一并检查，避免运行期才暴露拼写错误。
func (c Config) validate() error {
	switch c.UI.Skin {
	case "night", "paper", "celadon":
	default:
		return fmt.Errorf("%w: ui.skin 只接受 night、paper 或 celadon，实际为 %q", ErrInvalidConfig, c.UI.Skin)
	}
	switch c.Log.Level {
	case "debug", "info", "warn", "error":
	default:
		return fmt.Errorf("%w: log.level 只接受 debug、info、warn、error，实际为 %q", ErrInvalidConfig, c.Log.Level)
	}

	for _, name := range slices.Sorted(maps.Keys(c.LLM.Endpoints)) {
		if name == "" {
			return fmt.Errorf("%w: llm.endpoints 的端点名不能为空", ErrInvalidConfig)
		}
		ep := c.LLM.Endpoints[name]
		switch ep.Protocol {
		case "openai", "anthropic":
		default:
			return fmt.Errorf("%w: llm.endpoints.%s.protocol 只接受 openai 或 anthropic，实际为 %q",
				ErrInvalidConfig, name, ep.Protocol)
		}
		if ep.BaseURL == "" {
			return fmt.Errorf("%w: llm.endpoints.%s.base_url 不能为空", ErrInvalidConfig, name)
		}
	}

	if len(c.Tiers) == 0 {
		return fmt.Errorf("%w: tiers 不能为空", ErrInvalidConfig)
	}
	for _, name := range slices.Sorted(maps.Keys(c.Tiers)) {
		if name == "" {
			return fmt.Errorf("%w: tiers 的档位名不能为空", ErrInvalidConfig)
		}
		t := c.Tiers[name]
		if _, ok := c.LLM.Endpoints[t.Endpoint]; !ok {
			return fmt.Errorf("%w: tiers.%s.endpoint 未在 llm.endpoints 中定义，实际为 %q",
				ErrInvalidConfig, name, t.Endpoint)
		}
		if t.Model == "" {
			return fmt.Errorf("%w: tiers.%s.model 不能为空", ErrInvalidConfig, name)
		}
		switch t.Reasoning {
		case "low", "medium", "high", "max":
		default:
			return fmt.Errorf("%w: tiers.%s.reasoning 只接受 low、medium、high、max，实际为 %q",
				ErrInvalidConfig, name, t.Reasoning)
		}
		if t.ContextWindow <= 0 {
			return fmt.Errorf("%w: tiers.%s.context_window 必须为正整数，实际为 %d",
				ErrInvalidConfig, name, t.ContextWindow)
		}
	}
	if _, ok := c.Tiers[c.LLM.DefaultTier]; !ok {
		return fmt.Errorf("%w: llm.default_tier 未在 tiers 中定义，实际为 %q", ErrInvalidConfig, c.LLM.DefaultTier)
	}

	switch c.Approval.DefaultPolicy {
	case "ask", "allowlist", "bypass":
	default:
		return fmt.Errorf("%w: approval.default_policy 只接受 ask、allowlist、bypass，实际为 %q",
			ErrInvalidConfig, c.Approval.DefaultPolicy)
	}

	if c.Context.SpillBytes <= 0 {
		return fmt.Errorf("%w: context.spill_bytes 必须为正整数，实际为 %d", ErrInvalidConfig, c.Context.SpillBytes)
	}
	if c.Context.CompactRatio <= 0 || c.Context.CompactRatio > 1 {
		return fmt.Errorf("%w: context.compact_ratio 须在 (0, 1] 内，实际为 %v", ErrInvalidConfig, c.Context.CompactRatio)
	}
	if c.Context.LoopLimit <= 0 {
		return fmt.Errorf("%w: context.loop_limit 必须为正整数，实际为 %d", ErrInvalidConfig, c.Context.LoopLimit)
	}

	// 网关只允许本机回环：绑定到非回环地址会把本机令牌暴露给局域网。
	switch c.Gateway.Host {
	case "127.0.0.1", "localhost", "::1":
	case "0.0.0.0":
		// 仅在显式允许局域网访问时才接受通配地址。
		if !c.Gateway.AllowLan {
			return fmt.Errorf("%w: gateway.host 为 0.0.0.0 时必须同时设置 gateway.allow_lan=true",
				ErrInvalidConfig)
		}
	default:
		return fmt.Errorf("%w: gateway.host 只接受本机回环地址 127.0.0.1、localhost、::1 或 allow_lan=true 时的 0.0.0.0，实际为 %q",
			ErrInvalidConfig, c.Gateway.Host)
	}
	// 端口带非零下限，避免 0 端口在 Windows 上被解释为随机端口而破坏端点配置。
	if c.Gateway.Port < 1 || c.Gateway.Port > 65535 {
		return fmt.Errorf("%w: gateway.port 须在 1..65535 内，实际为 %d", ErrInvalidConfig, c.Gateway.Port)
	}
	if c.Gateway.APIKeyFile == "" {
		return fmt.Errorf("%w: gateway.api_key_file 不能为空", ErrInvalidConfig)
	}

	for _, name := range slices.Sorted(maps.Keys(c.MCP.Servers)) {
		if name == "" {
			return fmt.Errorf("%w: mcp.servers 的服务器名不能为空", ErrInvalidConfig)
		}
		srv := c.MCP.Servers[name]
		switch srv.Type {
		case "stdio":
			if srv.Command == "" {
				return fmt.Errorf("%w: mcp.servers.%s.command 不能为空", ErrInvalidConfig, name)
			}
		case "http":
			if srv.URL == "" {
				return fmt.Errorf("%w: mcp.servers.%s.url 不能为空", ErrInvalidConfig, name)
			}
		default:
			return fmt.Errorf("%w: mcp.servers.%s.type 只接受 stdio 或 http，实际为 %q",
				ErrInvalidConfig, name, srv.Type)
		}
	}

	for _, name := range slices.Sorted(maps.Keys(c.Executors)) {
		if name == "" {
			return fmt.Errorf("%w: executors 的模板名不能为空", ErrInvalidConfig)
		}
		if err := c.Executors[name].validate(name); err != nil {
			return err
		}
	}

	if err := c.Terminal.validate(); err != nil {
		return err
	}
	if c.Dispatch.MaxConcurrent < 0 {
		return fmt.Errorf("%w: dispatch.max_concurrent 不能为负数，实际为 %d", ErrInvalidConfig, c.Dispatch.MaxConcurrent)
	}
	if c.Dispatch.DefaultTimeoutSec < 0 {
		return fmt.Errorf("%w: dispatch.default_timeout_sec 不能为负数，实际为 %d", ErrInvalidConfig, c.Dispatch.DefaultTimeoutSec)
	}
	return c.MainAgent.validate()
}

// validate 校验一套执行器模板的必填项与枚举取值。
func (t ExecutorTemplateConfig) validate(name string) error {
	if strings.TrimSpace(t.Command) == "" {
		return fmt.Errorf("%w: executors.%s.command 不能为空", ErrInvalidConfig, name)
	}
	switch t.PromptMode {
	case PromptModeArg, PromptModeStdin, PromptModeStdinAgyStream, PromptModeFile:
	default:
		return fmt.Errorf("%w: executors.%s.prompt_mode 只接受 arg、stdin、stdin_agy_stream 或 file，实际为 %q",
			ErrInvalidConfig, name, t.PromptMode)
	}
	switch t.LogFormat {
	case ExecutorLogFormatClaude, ExecutorLogFormatCodex, ExecutorLogFormatKimi, ExecutorLogFormatPlain:
	default:
		return fmt.Errorf("%w: executors.%s.log_format 只接受 claude、codex、kimi 或 plain，实际为 %q",
			ErrInvalidConfig, name, t.LogFormat)
	}
	switch t.ResultMode {
	case ResultModeFile, ResultModeStdoutEnvelope, ResultModeStdoutStream, ResultModeStdoutJSON:
	default:
		return fmt.Errorf("%w: executors.%s.result_mode 只接受 file、stdout_envelope、stdout_stream 或 stdout_json，实际为 %q",
			ErrInvalidConfig, name, t.ResultMode)
	}
	// stdin 两种投递方式都靠 StdinArgs 拼命令行，缺了它子进程只能读到提示词而没有其余参数。
	switch t.PromptMode {
	case PromptModeStdin, PromptModeStdinAgyStream:
		if len(t.StdinArgs) == 0 {
			return fmt.Errorf("%w: executors.%s.prompt_mode 为 %s 时 stdin_args 不能为空",
				ErrInvalidConfig, name, t.PromptMode)
		}
	}
	if t.IdleTimeoutSec < 0 {
		return fmt.Errorf("%w: executors.%s.idle_timeout_sec 不能为负数，实际为 %d",
			ErrInvalidConfig, name, t.IdleTimeoutSec)
	}
	return nil
}

// validate 校验内置终端的缺省值与预设。
func (t TerminalConfig) validate() error {
	if strings.TrimSpace(t.DefaultShell) == "" {
		return fmt.Errorf("%w: terminal.default_shell 不能为空", ErrInvalidConfig)
	}
	if t.ScrollbackBytes <= 0 {
		return fmt.Errorf("%w: terminal.scrollback_bytes 必须为正整数，实际为 %d", ErrInvalidConfig, t.ScrollbackBytes)
	}
	seen := make(map[string]struct{}, len(t.Presets))
	for i, p := range t.Presets {
		if strings.TrimSpace(p.ID) == "" {
			return fmt.Errorf("%w: terminal.presets[%d].id 不能为空", ErrInvalidConfig, i)
		}
		if _, ok := seen[p.ID]; ok {
			return fmt.Errorf("%w: terminal.presets 的 id 重复：%q", ErrInvalidConfig, p.ID)
		}
		seen[p.ID] = struct{}{}
		if strings.TrimSpace(p.Name) == "" {
			return fmt.Errorf("%w: terminal.presets.%s.name 不能为空", ErrInvalidConfig, p.ID)
		}
		if strings.TrimSpace(p.Command) == "" {
			return fmt.Errorf("%w: terminal.presets.%s.command 不能为空", ErrInvalidConfig, p.ID)
		}
		// 空 kind 留给 normalize 推导，校验只拦非法取值，避免旧配置在归一化前被判非法。
		switch p.Kind {
		case "", TerminalPresetKindShell, TerminalPresetKindTool:
		default:
			return fmt.Errorf("%w: terminal.presets.%s.kind 只接受 shell 或 tool，实际为 %q",
				ErrInvalidConfig, p.ID, p.Kind)
		}
	}
	return nil
}

// normalize 为缺省 kind 的预设补齐类别，使旧 config.yaml（无 kind 字段）加载后与新配置同构。
func (t *TerminalConfig) normalize() {
	for i := range t.Presets {
		if strings.TrimSpace(t.Presets[i].Kind) == "" {
			t.Presets[i].Kind = inferTerminalPresetKind(t.Presets[i].Command)
		}
	}
}

// shellPresetCommands 是按命令名识别为终端载体的常见 shell；比较时忽略大小写、路径与 .exe 后缀。
var shellPresetCommands = []string{"pwsh", "powershell", "cmd", "bash", "wsl"}

// inferTerminalPresetKind 按命令名判断预设是终端载体还是载体内运行的工具：
// 命中常见 shell 归为 shell，其余一律归为 tool。
func inferTerminalPresetKind(command string) string {
	name := strings.ToLower(strings.TrimSpace(command))
	if name == "" {
		return TerminalPresetKindTool
	}
	name = strings.TrimSuffix(filepath.Base(name), ".exe")
	if slices.Contains(shellPresetCommands, name) {
		return TerminalPresetKindShell
	}
	return TerminalPresetKindTool
}

// validate 校验主Agent 的默认注入与外部预设。
func (m MainAgentConfig) validate() error {
	for _, skill := range m.DefaultSkills {
		if strings.TrimSpace(skill) == "" {
			return fmt.Errorf("%w: main_agent.default_skills 含空技能名", ErrInvalidConfig)
		}
	}
	// 空列表表示开放全部内置工具，故只校验非空项。
	for _, tool := range m.DefaultTools {
		if strings.TrimSpace(tool) == "" {
			return fmt.Errorf("%w: main_agent.default_tools 含空工具名", ErrInvalidConfig)
		}
	}
	seen := make(map[string]struct{}, len(m.ExternalPresets))
	for i, p := range m.ExternalPresets {
		if strings.TrimSpace(p.ID) == "" {
			return fmt.Errorf("%w: main_agent.external_presets[%d].id 不能为空", ErrInvalidConfig, i)
		}
		if _, ok := seen[p.ID]; ok {
			return fmt.Errorf("%w: main_agent.external_presets 的 id 重复：%q", ErrInvalidConfig, p.ID)
		}
		seen[p.ID] = struct{}{}
		if strings.TrimSpace(p.Name) == "" {
			return fmt.Errorf("%w: main_agent.external_presets.%s.name 不能为空", ErrInvalidConfig, p.ID)
		}
		if strings.TrimSpace(p.Tool) == "" {
			return fmt.Errorf("%w: main_agent.external_presets.%s.tool 不能为空", ErrInvalidConfig, p.ID)
		}
		if strings.TrimSpace(p.Command) == "" {
			return fmt.Errorf("%w: main_agent.external_presets.%s.command 不能为空", ErrInvalidConfig, p.ID)
		}
	}
	return nil
}

// ConfigFile 持有 config.yaml 的内存副本，并发安全；只应由服务进程读写该文件。
// 写回基于 yaml.Node，保留注释与未识别字段。
type ConfigFile struct {
	mu   sync.RWMutex
	path string
	doc  yaml.Node
	cfg  Config
}

// LoadConfig 读取 config.yaml；文件不存在时先写入带注释的默认内容。
// 文件中缺失的段落沿用内置默认值，取值非法时返回包装 ErrInvalidConfig 的错误。
func LoadConfig(path string) (*ConfigFile, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		raw = []byte(defaultConfigText)
		if err := writeFileAtomic(path, raw); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, fmt.Errorf("读取 config.yaml: %w", err)
	}
	f := &ConfigFile{path: path}
	if err := yaml.Unmarshal(raw, &f.doc); err != nil {
		return nil, fmt.Errorf("%w: 解析 config.yaml: %v", ErrInvalidConfig, err)
	}
	cfg := defaultConfig()
	// 空文件时 doc 为零值 Node，Decode 会报错，此时沿用默认值。
	if f.doc.Kind != 0 {
		if err := f.doc.Decode(&cfg); err != nil {
			return nil, fmt.Errorf("%w: 解码 config.yaml: %v", ErrInvalidConfig, err)
		}
	}
	// 已落盘的内置模板会覆盖默认值，仅去掉随模板下发的固定总时限，保留用户自定义时长。
	for _, name := range []string{"agy", "agy-wsl"} {
		if tpl, ok := cfg.Executors[name]; ok {
			tpl.Args = trimLegacyPrintTimeout(tpl.Args)
			tpl.StdinArgs = trimLegacyPrintTimeout(tpl.StdinArgs)
			cfg.Executors[name] = tpl
		}
	}
	cfg.Terminal.normalize()
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	f.cfg = cfg
	return f, nil
}

func trimLegacyPrintTimeout(args []string) []string {
	if n := len(args); n >= 2 && args[n-2] == "--print-timeout" && args[n-1] == "15m" {
		return args[: n-2 : n-2]
	}
	return args
}

// Get 返回当前配置的副本。
func (f *ConfigFile) Get() Config {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.cfg
}

// IsLegacyJetHubEndpoint 判断端点是否指向外部 DSH：名为 jethub，或基址落在 127.0.0.1:8326。
func IsLegacyJetHubEndpoint(name string, ep EndpointConfig) bool {
	if strings.EqualFold(strings.TrimSpace(name), "jethub") {
		return true
	}
	u, err := url.Parse(strings.TrimSpace(ep.BaseURL))
	if err != nil || u.Hostname() == "" {
		return false
	}
	if u.Port() != "8326" {
		return false
	}
	switch strings.ToLower(u.Hostname()) {
	case "127.0.0.1", "localhost", "::1":
		return true
	default:
		return false
	}
}

// HasLegacyExternalJetHub 报告配置中是否存在指向外部 DSH（jethub 或 127.0.0.1:8326）的档位。
func (c Config) HasLegacyExternalJetHub() bool {
	for _, name := range slices.Sorted(maps.Keys(c.Tiers)) {
		t := c.Tiers[name]
		if IsLegacyJetHubEndpoint(t.Endpoint, c.LLM.Endpoints[t.Endpoint]) {
			return true
		}
	}
	return false
}

// HasLegacyExternalJetHub 报告现存 config.yaml 中是否存在指向外部 DSH 的档位。
func (f *ConfigFile) HasLegacyExternalJetHub() bool {
	return f.Get().HasLegacyExternalJetHub()
}

// MigrateTiersToLocal 把残留的外部 DSH 档位一键改写为 myagent 端点，并保留原注释落盘。
func (f *ConfigFile) MigrateTiersToLocal() error {
	return f.Update(func(c *Config) {
		if ep, ok := c.LLM.Endpoints[MyAgentEndpointName]; !ok || IsLegacyJetHubEndpoint(MyAgentEndpointName, ep) {
			c.LLM.Endpoints[MyAgentEndpointName] = EndpointConfig{
				Protocol:   "openai",
				BaseURL:    fmt.Sprintf("http://%s:%d/v1", DefaultGatewayHost, DefaultGatewayPort),
				APIKeyFile: DefaultGatewayAPIKeyFile,
			}
		}
		for name, t := range c.Tiers {
			if IsLegacyJetHubEndpoint(t.Endpoint, c.LLM.Endpoints[t.Endpoint]) {
				t.Endpoint = MyAgentEndpointName
				c.Tiers[name] = t
			}
		}
	})
}

// Update 在副本上应用 fn，校验通过后写临时文件再改名；校验或写入失败时内存与磁盘均不变。
// 校验失败返回包装 ErrInvalidConfig 的错误。
func (f *ConfigFile) Update(fn func(*Config)) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	next := f.cfg
	fn(&next)
	next.Terminal.normalize()
	if err := next.validate(); err != nil {
		return err
	}
	f.applyToNode(next)
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	err := enc.Encode(&f.doc)
	if err == nil {
		err = enc.Close()
	}
	if err == nil {
		err = writeFileAtomic(f.path, buf.Bytes())
	}
	if err != nil {
		f.applyToNode(f.cfg)
		return fmt.Errorf("写回 config.yaml: %w", err)
	}
	f.cfg = next
	return nil
}

// applyToNode 把已识别字段写入 Node 树。
// 只改动已识别键的值节点：缺失的键按需追加，其余节点（含用户自定义段与注释）保持不动；
// 值未变化的节点一律不触碰，以免重排用户的书写风格。
func (f *ConfigFile) applyToNode(c Config) {
	if f.doc.Kind != yaml.DocumentNode {
		f.doc = yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}}
	}
	root := f.doc.Content[0]

	setScalar(mapChild(root, "ui"), "skin", c.UI.Skin)
	setScalar(mapChild(root, "log"), "level", c.Log.Level)

	llmNode := mapChild(root, "llm")
	setScalar(llmNode, "default_tier", c.LLM.DefaultTier)
	endpoints := mapChild(llmNode, "endpoints")
	for _, name := range slices.Sorted(maps.Keys(c.LLM.Endpoints)) {
		ep := c.LLM.Endpoints[name]
		n := mapChild(endpoints, name)
		setScalar(n, "protocol", ep.Protocol)
		setScalar(n, "base_url", ep.BaseURL)
		setScalar(n, "api_key", ep.APIKey)
		setScalar(n, "api_key_file", ep.APIKeyFile)
	}

	// gateway 段与 llm 端点并列维护：端点供档位引用，gateway 段供服务进程启动监听。
	gwNode := mapChild(root, "gateway")
	setBool(gwNode, "enabled", c.Gateway.Enabled)
	setScalar(gwNode, "host", c.Gateway.Host)
	setInt(gwNode, "port", c.Gateway.Port)
	setScalar(gwNode, "api_key_file", c.Gateway.APIKeyFile)
	setBool(gwNode, "allow_lan", c.Gateway.AllowLan)

	tiersNode := mapChild(root, "tiers")
	for _, name := range slices.Sorted(maps.Keys(c.Tiers)) {
		t := c.Tiers[name]
		n := mapChild(tiersNode, name)
		setScalar(n, "endpoint", t.Endpoint)
		setScalar(n, "channel", t.Channel)
		setScalar(n, "model", t.Model)
		setScalar(n, "reasoning", t.Reasoning)
		setInt(n, "context_window", t.ContextWindow)
	}

	approvalNode := mapChild(root, "approval")
	setScalar(approvalNode, "default_policy", c.Approval.DefaultPolicy)
	allowlist := mapChild(approvalNode, "allowlist")
	setStringList(allowlist, "tools", c.Approval.Allowlist.Tools)
	setStringList(allowlist, "shell_prefixes", c.Approval.Allowlist.ShellPrefixes)

	ctxNode := mapChild(root, "context")
	setInt(ctxNode, "spill_bytes", c.Context.SpillBytes)
	setFloat(ctxNode, "compact_ratio", c.Context.CompactRatio)
	setInt(ctxNode, "loop_limit", c.Context.LoopLimit)

	servers := mapChild(mapChild(root, "mcp"), "servers")
	for _, name := range slices.Sorted(maps.Keys(c.MCP.Servers)) {
		srv := c.MCP.Servers[name]
		n := mapChild(servers, name)
		setScalar(n, "type", srv.Type)
		setScalar(n, "url", srv.URL)
		setScalar(n, "command", srv.Command)
		setStringList(n, "args", srv.Args)
	}

	// executors 段按模板名维护；M4 新增，旧文件中缺该段时按需补齐。
	executors := mapChild(root, "executors")
	for _, name := range slices.Sorted(maps.Keys(c.Executors)) {
		t := c.Executors[name]
		n := mapChild(executors, name)
		setScalar(n, "command", t.Command)
		setStringList(n, "args", t.Args)
		setStringList(n, "stdin_args", t.StdinArgs)
		setScalar(n, "prompt_mode", t.PromptMode)
		setStringMap(n, "env", t.Env)
		setBool(n, "wsl", t.WSL)
		setScalar(n, "wsl_proxy_script", t.WSLProxyScript)
		setScalar(n, "log_format", t.LogFormat)
		setScalar(n, "result_mode", t.ResultMode)
		setBool(n, "require_schema", t.RequireSchema)
		setInt(n, "idle_timeout_sec", t.IdleTimeoutSec)
	}

	termNode := mapChild(root, "terminal")
	setScalar(termNode, "default_shell", c.Terminal.DefaultShell)
	setStringList(termNode, "default_args", c.Terminal.DefaultArgs)
	setInt(termNode, "scrollback_bytes", c.Terminal.ScrollbackBytes)
	presets := mapSeqChild(termNode, "presets")
	for _, p := range c.Terminal.Presets {
		n := seqMapChild(presets, "id", p.ID)
		setScalar(n, "id", p.ID)
		setScalar(n, "name", p.Name)
		setScalar(n, "command", p.Command)
		setStringList(n, "args", p.Args)
		setStringMap(n, "env", p.Env)
		setScalar(n, "kind", p.Kind)
	}

	agentNode := mapChild(root, "main_agent")
	setStringList(agentNode, "default_skills", c.MainAgent.DefaultSkills)
	setStringList(agentNode, "default_tools", c.MainAgent.DefaultTools)
	externals := mapSeqChild(agentNode, "external_presets")
	for _, p := range c.MainAgent.ExternalPresets {
		n := seqMapChild(externals, "id", p.ID)
		setScalar(n, "id", p.ID)
		setScalar(n, "name", p.Name)
		setScalar(n, "tool", p.Tool)
		setScalar(n, "model", p.Model)
		setScalar(n, "command", p.Command)
		setStringList(n, "args", p.Args)
	}

	dispatchNode := mapChild(root, "dispatch")
	setInt(dispatchNode, "max_concurrent", c.Dispatch.MaxConcurrent)
	setInt(dispatchNode, "default_timeout_sec", c.Dispatch.DefaultTimeoutSec)
}

// mapChild 返回 parent 下名为 key 的映射节点，不存在或类型不符时新建。
func mapChild(parent *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(parent.Content); i += 2 {
		if parent.Content[i].Value == key {
			v := parent.Content[i+1]
			if v.Kind != yaml.MappingNode {
				*v = yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			}
			return v
		}
	}
	v := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	parent.Content = append(parent.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, v)
	return v
}

// findChild 返回 parent 中 key 对应值节点的下标。
func findChild(parent *yaml.Node, key string) (int, bool) {
	for i := 0; i+1 < len(parent.Content); i += 2 {
		if parent.Content[i].Value == key {
			return i + 1, true
		}
	}
	return 0, false
}

// appendChild 在映射节点末尾追加键值对。
func appendChild(parent, child *yaml.Node, key string) {
	parent.Content = append(parent.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, child)
}

// seqMapChild 返回序列节点中按 idField 匹配 key 的映射元素，不存在时追加一个新元素。
// 预设表按 ID 对齐，避免用户调整顺序或增删条目后被整体重写。
func seqMapChild(seq *yaml.Node, idField, key string) *yaml.Node {
	if seq.Kind != yaml.SequenceNode {
		*seq = yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	}
	for _, item := range seq.Content {
		if item.Kind != yaml.MappingNode {
			continue
		}
		if i, ok := findChild(item, idField); ok && item.Content[i].Value == key {
			return item
		}
	}
	item := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	appendChild(item, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, idField)
	seq.Content = append(seq.Content, item)
	return item
}

// mapSeqChild 返回 parent 下名为 key 的序列节点，不存在或类型不符时新建。
// 与 mapChild 的区别是保留序列形态，预设表整段写入时不会把已有元素降级为映射。
func mapSeqChild(parent *yaml.Node, key string) *yaml.Node {
	if i, ok := findChild(parent, key); ok {
		v := parent.Content[i]
		if v.Kind != yaml.SequenceNode {
			*v = yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		}
		return v
	}
	v := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	appendChild(parent, v, key)
	return v
}

// setStringMap 更新已有字符串映射的内容，不存在时仅在 vals 非空时追加；
// 键按字典序写入，保证同样内容每次写出顺序稳定。
func setStringMap(m *yaml.Node, key string, vals map[string]string) {
	i, ok := findChild(m, key)
	if !ok {
		if len(vals) == 0 {
			return
		}
		appendChild(m, stringMapNode(vals), key)
		return
	}
	n := m.Content[i]
	if n.Kind == yaml.MappingNode && equalStringMap(n, vals) {
		return
	}
	if len(vals) == 0 {
		return
	}
	// 仅替换内容，保留节点自身的注释与书写风格。
	n.Kind, n.Tag, n.Content = yaml.MappingNode, "!!map", stringMapNode(vals).Content
}

func stringMapNode(vals map[string]string) *yaml.Node {
	n := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	for _, k := range slices.Sorted(maps.Keys(vals)) {
		appendChild(n, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: vals[k]}, k)
	}
	return n
}

func equalStringMap(n *yaml.Node, vals map[string]string) bool {
	if len(n.Content) != 2*len(vals) {
		return false
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		got, ok := vals[n.Content[i].Value]
		if !ok || n.Content[i+1].Kind != yaml.ScalarNode || n.Content[i+1].Value != got {
			return false
		}
	}
	return true
}

// setScalar 更新已有标量的值（保留其行尾注释），不存在时仅在 val 非空时追加。
func setScalar(m *yaml.Node, key, val string) {
	if i, ok := findChild(m, key); ok {
		n := m.Content[i]
		if n.Kind == yaml.ScalarNode && n.Tag == "!!str" && n.Value == val {
			return
		}
		n.Kind, n.Tag, n.Value, n.Style, n.Content = yaml.ScalarNode, "!!str", val, 0, nil
		return
	}
	if val == "" {
		return
	}
	appendChild(m, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: val}, key)
}

// setInt 更新已有整数，不存在时仅在 val 非零时追加。
func setInt(m *yaml.Node, key string, val int) {
	s := strconv.Itoa(val)
	if i, ok := findChild(m, key); ok {
		n := m.Content[i]
		if n.Kind == yaml.ScalarNode && n.Tag == "!!int" && n.Value == s {
			return
		}
		n.Kind, n.Tag, n.Value, n.Style, n.Content = yaml.ScalarNode, "!!int", s, 0, nil
		return
	}
	if val == 0 {
		return
	}
	appendChild(m, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: s}, key)
}

// setBool 更新已有布尔值，不存在时追加；false 也要落盘，故不按零值跳过。
func setBool(m *yaml.Node, key string, val bool) {
	s := strconv.FormatBool(val)
	if i, ok := findChild(m, key); ok {
		n := m.Content[i]
		if n.Kind == yaml.ScalarNode && n.Tag == "!!bool" && n.Value == s {
			return
		}
		n.Kind, n.Tag, n.Value, n.Style, n.Content = yaml.ScalarNode, "!!bool", s, 0, nil
		return
	}
	appendChild(m, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: s}, key)
}

// setFloat 更新已有浮点数，不存在时仅在 val 非零时追加。
func setFloat(m *yaml.Node, key string, val float64) {
	s := strconv.FormatFloat(val, 'g', -1, 64)
	if i, ok := findChild(m, key); ok {
		n := m.Content[i]
		if n.Kind == yaml.ScalarNode && n.Tag == "!!float" && n.Value == s {
			return
		}
		n.Kind, n.Tag, n.Value, n.Style, n.Content = yaml.ScalarNode, "!!float", s, 0, nil
		return
	}
	if val == 0 {
		return
	}
	appendChild(m, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!float", Value: s}, key)
}

// setStringList 更新已有字符串序列的内容（保留序列节点自身的注释与书写风格），
// 内容相同或目标为空时不改动。
func setStringList(m *yaml.Node, key string, vals []string) {
	i, ok := findChild(m, key)
	if !ok {
		if len(vals) == 0 {
			return
		}
		n := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Content: scalarNodes(vals)}
		appendChild(m, n, key)
		return
	}
	n := m.Content[i]
	if n.Kind == yaml.SequenceNode && equalStrings(n.Content, vals) {
		return
	}
	if len(vals) == 0 {
		return
	}
	n.Kind, n.Tag, n.Content = yaml.SequenceNode, "!!seq", scalarNodes(vals)
}

func scalarNodes(vals []string) []*yaml.Node {
	nodes := make([]*yaml.Node, 0, len(vals))
	for _, v := range vals {
		nodes = append(nodes, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: v})
	}
	return nodes
}

func equalStrings(nodes []*yaml.Node, vals []string) bool {
	if len(nodes) != len(vals) {
		return false
	}
	for i, n := range nodes {
		if n.Kind != yaml.ScalarNode || n.Value != vals[i] {
			return false
		}
	}
	return true
}

// writeFileAtomic 先写同目录临时文件再改名覆盖，避免进程中断留下半截文件。
func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("创建目录 %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return fmt.Errorf("创建临时文件: %w", err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return fmt.Errorf("写临时文件: %w", err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("关闭临时文件: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("改名覆盖 %s: %w", path, err)
	}
	return nil
}
