package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/llm"
)

// 下发器管理工具名常量，供管理会话（如 internal/api/executors_session.go）注册与核对。
const (
	ToolProbeHelp           = "probe_help"
	ToolTrialRunExecutor    = "trial_run_executor"
	ToolTrialRunTier        = "trial_run_tier"
	ToolWriteExecutorConfig = "write_executor_config"
	ToolUpdateScoreEntry    = "update_score_entry"
	ToolListExecutors       = "list_executors"
)

// 与 internal/store/executor.go 对齐的枚举取值；本包不依赖 internal/store，在此镜像定义。
const (
	ExecutorHostExternalCLI = "external_cli"
	ExecutorHostSelf        = "self"

	ScoreSourceMeasured  = "measured"
	ScoreSourceUserGiven = "user_given"
	ScoreSourceFolded    = "folded"

	ScoreReadinessReady    = "ready"
	ScoreReadinessDisabled = "disabled"
	ScoreReadinessStopped  = "stopped"
)

const (
	// defaultProbeHelpTimeout 限制单条 --version/--help 探测命令的最长执行时间。
	defaultProbeHelpTimeout = 15 * time.Second
	// defaultTrialRunTierTimeout 限制内部档位连通性检查的最长耗时。
	defaultTrialRunTierTimeout = 30 * time.Second
	// defaultTrialPrompt 是试跑工具未显式给出提示词时的默认无副作用提示。
	defaultTrialPrompt = "请不要修改任何文件，也不要执行任何命令，只原样返回：OK"
	// defaultTrialTierMaxTokens 是内部档位连通性探测的回复 token 上限。
	defaultTrialTierMaxTokens = 64
)

// ExecutorTemplateInput 描述一套下发器模板，字段与 store.ExecutorTemplate / store.ExecutorTemplateConfig 一一对应。
type ExecutorTemplateInput struct {
	Name           string            `json:"name,omitempty"`
	HostKind       string            `json:"host_kind,omitempty"`
	Command        string            `json:"command"`
	Args           []string          `json:"args,omitempty"`
	StdinArgs      []string          `json:"stdin_args,omitempty"`
	PromptMode     string            `json:"prompt_mode,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
	WSL            bool              `json:"wsl,omitempty"`
	WSLProxyScript string            `json:"wsl_proxy_script,omitempty"`
	LogFormat      string            `json:"log_format,omitempty"`
	ResultMode     string            `json:"result_mode,omitempty"`
	RequireSchema  bool              `json:"require_schema,omitempty"`
	IdleTimeoutSec int               `json:"idle_timeout_sec,omitempty"`
	UpdatedAt      int64             `json:"updated_at,omitempty"`
}

// ExecutorMetricInput 的版本指评测基准版本，与下发模型版本独立。
type ExecutorMetricInput struct {
	Version    string `json:"version,omitempty"`
	Source     string `json:"source,omitempty"`
	SourceNote string `json:"source_note,omitempty"`
}

// ExecutorScoreInput 限定管理会话可写的档位字段，不能接受选型规则或人工豁免。
// 旧价格与额度省略时保留已有配置，三项编码跑分为 nil 时表示缺分。
// RelativeCost 只用于管理会话读回已有成本；工具入口拒绝写入，相对成本仅用户可在设置页修改。
type ExecutorScoreInput struct {
	TemplateName string `json:"template_name"`
	TierName     string `json:"tier_name"`
	Coord        string `json:"coord"`
	Price        int    `json:"price"`
	TokenQuota   int    `json:"token_quota"`
	// RelativeCost 是读回的已有相对成本，管理工具不得改写。
	RelativeCost *float64 `json:"relative_cost,omitempty"`
	// RelativeCostSource 记录读取时相对成本的来源；沿用旧值时保留来源，避免把 legacy_price 改写为 user_given。
	RelativeCostSource string                         `json:"-"`
	ModelFamily        string                         `json:"model_family,omitempty"`
	ModelID            string                         `json:"model_id,omitempty"`
	Version            string                         `json:"version,omitempty"`
	Reasoning          string                         `json:"reasoning,omitempty"`
	Capabilities       []string                       `json:"capabilities,omitempty"`
	Metrics            map[string]ExecutorMetricInput `json:"metrics,omitempty"`
	IntelligenceIndex  float64                        `json:"intelligence_index"`
	SWEAtlasQnA        *float64                       `json:"swe_atlas_qna"`
	TerminalBench      *float64                       `json:"terminal_bench"`
	FrontierCode       *float64                       `json:"frontier_code"`
	ScoreSource        string                         `json:"score_source"`
	ScoreSourceNote    string                         `json:"score_source_note,omitempty"`
	Readiness          string                         `json:"readiness"`
	UpdatedAt          int64                          `json:"updated_at,omitempty"`
	provided           map[string]json.RawMessage
}

// WithDefaults 区分管理工具省略字段与显式传入零或 null。直接构造的记录仍按完整评分处理。
func (e ExecutorScoreInput) WithDefaults(old ExecutorScoreInput) ExecutorScoreInput {
	if e.provided == nil {
		return e
	}
	if e.provided["coord"] == nil {
		e.Coord = old.Coord
	}
	if e.provided["price"] == nil {
		e.Price = old.Price
	}
	if e.provided["token_quota"] == nil {
		e.TokenQuota = old.TokenQuota
	}
	if e.provided["intelligence_index"] == nil {
		e.IntelligenceIndex = old.IntelligenceIndex
	}
	if e.provided["swe_atlas_qna"] == nil {
		e.SWEAtlasQnA = old.SWEAtlasQnA
	}
	if e.provided["terminal_bench"] == nil {
		e.TerminalBench = old.TerminalBench
	}
	if e.provided["frontier_code"] == nil {
		e.FrontierCode = old.FrontierCode
	}
	if e.provided["score_source_note"] == nil {
		e.ScoreSourceNote = old.ScoreSourceNote
	}
	// 选型元数据省略时沿用已有值，避免管理工具的一次局部更新抹掉家族版本与分项来源。
	// 相对成本由工具入口拒绝写入，这里只读回旧值与来源，保证落库时不被误改。
	e.RelativeCost, e.RelativeCostSource = old.RelativeCost, old.RelativeCostSource
	if e.provided["model_family"] == nil {
		e.ModelFamily = old.ModelFamily
	}
	if e.provided["model_id"] == nil {
		e.ModelID = old.ModelID
	}
	if e.provided["version"] == nil {
		e.Version = old.Version
	}
	if e.provided["reasoning"] == nil {
		e.Reasoning = old.Reasoning
	}
	if e.provided["capabilities"] == nil {
		e.Capabilities = old.Capabilities
	}
	if e.provided["metrics"] == nil {
		e.Metrics = old.Metrics
	}
	return e
}

// ProbeCommandOutput 保存单条探测命令的原始输出与退出状态。
type ProbeCommandOutput struct {
	Args     []string `json:"args"`
	ExitCode int      `json:"exit_code"`
	Output   string   `json:"output"`
	Error    string   `json:"error,omitempty"`
}

// ProbeHelpResult 保存外部 CLI 的 --version 与 --help 原始返回文本，不做任何解析。
type ProbeHelpResult struct {
	ToolName string             `json:"tool_name"`
	Version  ProbeCommandOutput `json:"version"`
	Help     ProbeCommandOutput `json:"help"`
}

// TrialRunExecutorRequest 描述一次外部执行器候选模板的最小试跑请求。
type TrialRunExecutorRequest struct {
	CandidateTemplate ExecutorTemplateInput `json:"candidate_template"`
	TestPrompt        string                `json:"test_prompt"`
	Coord             string                `json:"coord,omitempty"`
	ProjectDir        string                `json:"project_dir,omitempty"`
	IdleTimeoutSec    int                   `json:"idle_timeout_sec,omitempty"`
}

// TrialRunExecutorOutcome 镜像 executor.ExternalOutcome，原样保留执行结果、stderr 尾部与错误文本。
// Err 以字符串表达，避免 Go error 接口在 JSON 序列化时丢失信息。
type TrialRunExecutorOutcome struct {
	Outcome    any    `json:"outcome,omitempty"`
	Result     any    `json:"result,omitempty"`
	ExitCode   int    `json:"exit_code"`
	ElapsedMs  int64  `json:"elapsed_ms"`
	TimedOut   bool   `json:"timed_out"`
	Cancelled  bool   `json:"cancelled"`
	StderrTail string `json:"stderr_tail,omitempty"`
	Err        string `json:"err,omitempty"`
}

// TrialRunTierResult 描述 self 内部档位的连通性/最小请求检查结果。
type TrialRunTierResult struct {
	TierName     string     `json:"tier_name"`
	OK           bool       `json:"ok"`
	Endpoint     string     `json:"endpoint,omitempty"`
	Protocol     string     `json:"protocol,omitempty"`
	Model        string     `json:"model,omitempty"`
	Reasoning    string     `json:"reasoning,omitempty"`
	Reply        string     `json:"reply,omitempty"`
	FinishReason string     `json:"finish_reason,omitempty"`
	Usage        *llm.Usage `json:"usage,omitempty"`
	ElapsedMs    int64      `json:"elapsed_ms"`
	Error        string     `json:"error,omitempty"`
}

// ExecutorAdminDeps 注入下发器管理工具集所需的外部执行与持久化依赖。
// 本包仅依赖 internal/llm 与 internal/session，不能引用 internal/executor（反向依赖本包）或 internal/store，
// 故由调用方（如 internal/api）注入对接实现。
type ExecutorAdminDeps struct {
	// ListExecutors 仅读取模板概览和评分，排除运行环境变量和任务参数。
	ListExecutors func(context.Context) (string, error)
	// ProbeHelp 探测外部 CLI 的 --version 与 --help 原文；为 nil 时直接调用本机可执行文件。
	ProbeHelp func(ctx context.Context, toolName string) (ProbeHelpResult, error)
	// TrialRunExecutor 使用候选模板走 executor.RunExternal 跑最小无副作用任务，原样返回 ExternalOutcome。
	TrialRunExecutor func(ctx context.Context, req TrialRunExecutorRequest) (TrialRunExecutorOutcome, error)
	// TrialRunTier 针对 self 内部档位走内部 LLM 调用路径做连通性检查；为 nil 时使用 TierRouter 直调。
	TrialRunTier func(ctx context.Context, tierName, testPrompt string) (TrialRunTierResult, error)
	// TierRouter 是可选的模型档位路由器，在 TrialRunTier 为 nil 时用于发起最小 LLM 请求。
	TierRouter *llm.Router
	// WriteExecutorConfig 将确认后的模板写入 executor_templates（对接 store.ExecutorRepo.SaveTemplate）。
	WriteExecutorConfig func(ctx context.Context, tpl ExecutorTemplateInput) (ExecutorTemplateInput, error)
	// UpdateScoreEntry 将模型给出的最终评分记录写入 executor_scores（对接 store.ExecutorRepo.SaveScore）。
	UpdateScoreEntry func(ctx context.Context, entry ExecutorScoreInput) (ExecutorScoreInput, error)
}

// ExecutorAdminToolNames 返回下发器管理工具集注册的全部工具名。
func ExecutorAdminToolNames() []string {
	return []string{
		ToolProbeHelp,
		ToolTrialRunExecutor,
		ToolTrialRunTier,
		ToolWriteExecutorConfig,
		ToolUpdateScoreEntry,
		ToolListExecutors,
		ToolWebSearch,
		ToolWebFetch,
	}
}

// ExecutorAdminTools 构造下发器管理会话专用的工具实例。
func ExecutorAdminTools(deps ExecutorAdminDeps) []Tool {
	return []Tool{
		&probeHelpTool{deps: deps},
		&trialRunExecutorTool{deps: deps},
		&trialRunTierTool{deps: deps},
		&writeExecutorConfigTool{deps: deps},
		&updateScoreEntryTool{deps: deps},
		listExecutorsTool{deps: deps},
		webSearchTool{},
		webFetchTool{},
	}
}

// RegisterExecutorAdminTools 将下发器管理会话专用的工具注册到指定注册表。
func RegisterExecutorAdminTools(reg *Registry, deps ExecutorAdminDeps) error {
	if reg == nil {
		return errors.New("core: 工具注册表不能为空")
	}
	for _, t := range ExecutorAdminTools(deps) {
		if err := reg.Register(t); err != nil {
			return fmt.Errorf("core: 注册下发器管理工具失败: %w", err)
		}
	}
	return nil
}

type listExecutorsTool struct{ deps ExecutorAdminDeps }

func (listExecutorsTool) Name() string { return ToolListExecutors }
func (listExecutorsTool) Description() string {
	return "读取当前接入的下发器、模型档位、命令、评分来源与启用状态。"
}
func (listExecutorsTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`)
}
func (t listExecutorsTool) Execute(ctx context.Context, _ json.RawMessage) (string, error) {
	if t.deps.ListExecutors == nil {
		return "", errors.New("下发器仓库未连接")
	}
	return t.deps.ListExecutors(ctx)
}

type probeHelpTool struct {
	deps ExecutorAdminDeps
}

func (t *probeHelpTool) Name() string { return ToolProbeHelp }

func (t *probeHelpTool) Description() string {
	return "对外部 CLI 执行 --version 与 --help，原样返回输出文本与退出码，不做任何解析。"
}

func (t *probeHelpTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"tool_name": {
				"type": "string",
				"description": "待探测的外部 CLI 可执行文件名或路径。"
			}
		},
		"required": ["tool_name"],
		"additionalProperties": false
	}`)
}

func (t *probeHelpTool) Execute(ctx context.Context, args json.RawMessage) (string, error) {
	var in struct {
		ToolName string `json:"tool_name"`
	}
	if err := decodeExecutorToolArgs(args, &in); err != nil {
		return "", err
	}
	toolName := strings.TrimSpace(in.ToolName)
	if toolName == "" {
		return "", errors.New("参数 tool_name 不能为空")
	}
	var (
		res ProbeHelpResult
		err error
	)
	if t.deps.ProbeHelp != nil {
		res, err = t.deps.ProbeHelp(ctx, toolName)
	} else {
		res = defaultProbeHelp(ctx, toolName)
	}
	if err != nil {
		return "", err
	}
	return marshalExecutorToolJSON(res)
}

func defaultProbeHelp(ctx context.Context, toolName string) ProbeHelpResult {
	return ProbeHelpResult{
		ToolName: toolName,
		Version:  runProbeCommand(ctx, toolName, "--version"),
		Help:     runProbeCommand(ctx, toolName, "--help"),
	}
}

func runProbeCommand(ctx context.Context, toolName string, flag string) ProbeCommandOutput {
	runCtx, cancel := context.WithTimeout(ctx, defaultProbeHelpTimeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, toolName, flag)
	out, err := cmd.CombinedOutput()
	res := ProbeCommandOutput{
		Args:     []string{flag},
		ExitCode: 0,
		Output:   string(out),
	}
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			res.ExitCode = exitErr.ExitCode()
		} else {
			res.ExitCode = -1
		}
		res.Error = err.Error()
	}
	return res
}

type trialRunExecutorTool struct {
	deps ExecutorAdminDeps
}

func (t *trialRunExecutorTool) Name() string { return ToolTrialRunExecutor }

func (t *trialRunExecutorTool) Description() string {
	return "使用候选模板经 executor.RunExternal 试跑一个最小化、无副作用的任务（如原样返回一段文本），原样返回 ExternalOutcome（含 err 与 stderr_tail）。不得用于执行真实开发任务。"
}

func (t *trialRunExecutorTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"candidate_template": {
				"type": "object",
				"description": "待试跑的候选执行器模板。",
				"properties": {
					"name": { "type": "string" },
					"host_kind": { "type": "string", "enum": ["external_cli", "self"] },
					"command": { "type": "string" },
					"args": { "type": "array", "items": { "type": "string" } },
					"stdin_args": { "type": "array", "items": { "type": "string" } },
					"prompt_mode": { "type": "string" },
					"env": { "type": "object", "additionalProperties": { "type": "string" } },
					"wsl": { "type": "boolean" },
					"wsl_proxy_script": { "type": "string" },
					"log_format": { "type": "string" },
					"result_mode": { "type": "string" },
					"require_schema": { "type": "boolean" },
					"idle_timeout_sec": { "type": "integer" }
				},
				"required": ["command"]
			},
			"test_prompt": {
				"type": "string",
				"description": "无副作用的最小测试提示词（如读一段文本原样返回），不得包含真实开发或写操作任务；留空时使用默认回显提示。"
			},
			"coord": {
				"type": "string",
				"description": "可选的执行坐标参数（如 --model xxx）。"
			},
			"project_dir": {
				"type": "string",
				"description": "可选的工作目录绝对路径；留空时由后端选择临时无副作用目录。"
			},
			"idle_timeout_sec": {
				"type": "integer",
				"description": "可选的空闲超时秒数。"
			}
		},
		"required": ["candidate_template"],
		"additionalProperties": false
	}`)
}

func (t *trialRunExecutorTool) Execute(ctx context.Context, args json.RawMessage) (string, error) {
	if t.deps.TrialRunExecutor == nil {
		return "", errors.New("core: 未配置 TrialRunExecutor 后端，无法试跑外部执行器")
	}
	var in TrialRunExecutorRequest
	if err := decodeExecutorToolArgs(args, &in); err != nil {
		return "", err
	}
	in.CandidateTemplate.Command = strings.TrimSpace(in.CandidateTemplate.Command)
	if in.CandidateTemplate.Command == "" {
		return "", errors.New("参数 candidate_template.command 不能为空")
	}
	if strings.TrimSpace(in.TestPrompt) == "" {
		in.TestPrompt = defaultTrialPrompt
	}
	outcome, err := t.deps.TrialRunExecutor(ctx, in)
	if err != nil {
		return "", err
	}
	return marshalExecutorToolJSON(outcome)
}

type trialRunTierTool struct {
	deps ExecutorAdminDeps
}

func (t *trialRunTierTool) Name() string { return ToolTrialRunTier }

func (t *trialRunTierTool) Description() string {
	return "针对 self 内部档位走内部 LLM 调用路径做一次连通性与最小请求检查，不走 executor.RunExternal。"
}

func (t *trialRunTierTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"tier_name": {
				"type": "string",
				"description": "待检查的 self 内部档位名（须已在 tiers 中配置）。"
			},
			"test_prompt": {
				"type": "string",
				"description": "可选的最小无副作用探测提示词；留空时使用默认回显提示。"
			}
		},
		"required": ["tier_name"],
		"additionalProperties": false
	}`)
}

func (t *trialRunTierTool) Execute(ctx context.Context, args json.RawMessage) (string, error) {
	var in struct {
		TierName   string `json:"tier_name"`
		TestPrompt string `json:"test_prompt"`
	}
	if err := decodeExecutorToolArgs(args, &in); err != nil {
		return "", err
	}
	tierName := strings.TrimSpace(in.TierName)
	if tierName == "" {
		return "", errors.New("参数 tier_name 不能为空")
	}
	prompt := strings.TrimSpace(in.TestPrompt)
	if prompt == "" {
		prompt = defaultTrialPrompt
	}

	var (
		res TrialRunTierResult
		err error
	)
	switch {
	case t.deps.TrialRunTier != nil:
		res, err = t.deps.TrialRunTier(ctx, tierName, prompt)
	case t.deps.TierRouter != nil:
		res = trialRunTierWithRouter(ctx, t.deps.TierRouter, tierName, prompt)
	default:
		return "", errors.New("core: 未配置 TrialRunTier 或 TierRouter，无法检查内部档位")
	}
	if err != nil {
		return "", err
	}
	return marshalExecutorToolJSON(res)
}

func trialRunTierWithRouter(ctx context.Context, router *llm.Router, tierName, prompt string) TrialRunTierResult {
	started := time.Now()
	res := TrialRunTierResult{TierName: tierName}

	client, resolved, err := router.Resolve(tierName)
	if err != nil {
		res.ElapsedMs = time.Since(started).Milliseconds()
		res.Error = err.Error()
		return res
	}
	res.Endpoint = resolved.Endpoint
	res.Protocol = resolved.Protocol
	res.Model = resolved.Model
	res.Reasoning = resolved.Reasoning

	runCtx, cancel := context.WithTimeout(ctx, defaultTrialRunTierTimeout)
	defer cancel()

	stream, err := client.Stream(runCtx, llm.ChatRequest{
		Model:           resolved.Model,
		ReasoningEffort: resolved.Reasoning,
		MaxTokens:       defaultTrialTierMaxTokens,
		Messages: []llm.Message{
			{Role: llm.RoleUser, Content: prompt},
		},
	})
	if err != nil {
		res.ElapsedMs = time.Since(started).Milliseconds()
		res.Error = err.Error()
		return res
	}
	defer stream.Close()

	var reply strings.Builder
	for {
		ev, nextErr := stream.Next()
		if errors.Is(nextErr, io.EOF) {
			break
		}
		if nextErr != nil {
			res.Reply = reply.String()
			res.ElapsedMs = time.Since(started).Milliseconds()
			res.Error = nextErr.Error()
			return res
		}
		switch ev.Type {
		case llm.EventTextDelta:
			reply.WriteString(ev.Text)
		case llm.EventUsage:
			res.Usage = ev.Usage
		case llm.EventDone:
			res.FinishReason = ev.FinishReason
		}
	}
	res.OK = true
	res.Reply = reply.String()
	res.ElapsedMs = time.Since(started).Milliseconds()
	return res
}

type writeExecutorConfigTool struct {
	deps ExecutorAdminDeps
}

func (t *writeExecutorConfigTool) Name() string { return ToolWriteExecutorConfig }

func (t *writeExecutorConfigTool) Description() string {
	return "确认后将下发器模板写入 executor_templates 表（按 name 新增或覆盖）。"
}

func (t *writeExecutorConfigTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"template": {
				"type": "object",
				"description": "待写入 executor_templates 的完整模板配置。",
				"properties": {
					"name": { "type": "string", "description": "模板名（主键）。" },
					"host_kind": { "type": "string", "enum": ["external_cli", "self"], "description": "宿主类别：external_cli 或 self。" },
					"command": { "type": "string" },
					"args": { "type": "array", "items": { "type": "string" } },
					"stdin_args": { "type": "array", "items": { "type": "string" } },
					"prompt_mode": { "type": "string" },
					"env": { "type": "object", "additionalProperties": { "type": "string" } },
					"wsl": { "type": "boolean" },
					"wsl_proxy_script": { "type": "string" },
					"log_format": { "type": "string" },
					"result_mode": { "type": "string" },
					"require_schema": { "type": "boolean" },
					"idle_timeout_sec": { "type": "integer" }
				},
				"required": ["name", "host_kind"]
			}
		},
		"required": ["template"],
		"additionalProperties": false
	}`)
}

func (t *writeExecutorConfigTool) Execute(ctx context.Context, args json.RawMessage) (string, error) {
	if t.deps.WriteExecutorConfig == nil {
		return "", errors.New("core: 未配置 WriteExecutorConfig 后端，无法写入执行器模板")
	}
	var in struct {
		Template ExecutorTemplateInput `json:"template"`
	}
	if err := decodeExecutorToolArgs(args, &in); err != nil {
		return "", err
	}
	tpl := in.Template
	tpl.Name = strings.TrimSpace(tpl.Name)
	tpl.HostKind = strings.TrimSpace(tpl.HostKind)
	if tpl.Name == "" {
		return "", errors.New("参数 template.name 不能为空")
	}
	switch tpl.HostKind {
	case ExecutorHostExternalCLI, ExecutorHostSelf:
	default:
		return "", fmt.Errorf("参数 template.host_kind 只接受 %s 或 %s，实际为 %q",
			ExecutorHostExternalCLI, ExecutorHostSelf, tpl.HostKind)
	}
	saved, err := t.deps.WriteExecutorConfig(ctx, tpl)
	if err != nil {
		return "", err
	}
	return marshalExecutorToolJSON(saved)
}

type updateScoreEntryTool struct {
	deps ExecutorAdminDeps
}

func (t *updateScoreEntryTool) Name() string { return ToolUpdateScoreEntry }

func (t *updateScoreEntryTool) Description() string {
	return "按 template_name 和 tier_name 保存档位评分及模型资料。可逐项记录基准版本和来源。禁止修改用户选型策略或写入手动豁免。"
}

func (t *updateScoreEntryTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"entry": {
				"type": "object",
				"description": "省略的字段沿用已有值。编码跑分显式传 null 表示清除该项评分。",
				"properties": {
					"template_name": { "type": "string", "description": "所属模板名。" },
					"tier_name": { "type": "string", "description": "档位名，同一模板下唯一。" },
					"coord": { "type": "string", "description": "执行坐标（如 self --tier flash）。" },
					"price": { "type": "integer", "description": "旧整数价格，仅供兼容。" },
					"token_quota": { "type": "integer", "description": "旧额度，仅供兼容。" },
					"model_family": { "type": "string" },
					"model_id": { "type": "string" },
					"version": { "type": "string", "description": "模型版本。" },
					"reasoning": { "type": "string", "description": "实际下发的推理档。" },
					"capabilities": { "type": "array", "items": { "type": "string" } },
					"metrics": {
						"type": "object",
						"propertyNames": { "enum": ["intelligence_index","swe_atlas_qna","terminal_bench","frontier_code"] },
						"additionalProperties": {
							"type": "object",
							"properties": {
								"version": { "type": "string" },
								"source": { "type": "string", "enum": ["measured","user_given","folded","estimated","unknown","missing"] },
								"source_note": { "type": "string" }
							},
							"additionalProperties": false
						}
					},
					"intelligence_index": { "type": "number", "description": "智能指数（0 表示缺分）。" },
					"swe_atlas_qna": { "type": ["number", "null"], "description": "SWE-Atlas QnA 跑分；null 表示缺分。" },
					"terminal_bench": { "type": ["number", "null"], "description": "Terminal-Bench 跑分；null 表示缺分。" },
					"frontier_code": { "type": ["number", "null"], "description": "FrontierCode 跑分；null 表示缺分。" },
					"score_source": { "type": "string", "enum": ["measured", "user_given", "folded"], "description": "来源类型：measured 榜单实测 / user_given 用户给定 / folded 折算推导。" },
					"score_source_note": { "type": "string", "description": "来源说明（榜单出处、折算公式或补录依据）。" },
					"readiness": { "type": "string", "enum": ["ready", "disabled", "stopped"], "description": "就绪状态：ready 可用 / disabled 禁用 / stopped 停用。" }
				},
				"required": ["template_name", "tier_name", "score_source", "readiness"],
				"additionalProperties": false
			}
		},
		"required": ["entry"],
		"additionalProperties": false
	}`)
}

func (t *updateScoreEntryTool) Execute(ctx context.Context, args json.RawMessage) (string, error) {
	if t.deps.UpdateScoreEntry == nil {
		return "", errors.New("core: 未配置 UpdateScoreEntry 后端，无法写入评分记录")
	}
	var in struct {
		Entry ExecutorScoreInput `json:"entry"`
	}
	// 调用方可能跳过工具描述中的字段校验，越权参数必须在调用后端前拒绝。
	decoder := json.NewDecoder(bytes.NewReader(args))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&in); err != nil {
		return "", fmt.Errorf("评分参数解析失败: %w", err)
	}
	var fields struct {
		Entry map[string]json.RawMessage `json:"entry"`
	}
	if err := json.Unmarshal(args, &fields); err != nil {
		return "", fmt.Errorf("评分参数解析失败: %w", err)
	}
	entry := in.Entry
	entry.provided = fields.Entry
	// 相对成本属于受保护属性，只能由用户在设置页修改，管理会话不得代改。
	if _, ok := fields.Entry["relative_cost"]; ok {
		return "", errors.New("参数 entry.relative_cost 属于受保护属性，仅用户可在设置页修改档位成本，管理会话不得代改")
	}
	for name, metric := range entry.Metrics {
		switch name {
		case "intelligence_index", "swe_atlas_qna", "terminal_bench", "frontier_code":
		default:
			return "", fmt.Errorf("未知评分指标 %q", name)
		}
		switch metric.Source {
		case "", ScoreSourceMeasured, ScoreSourceUserGiven, ScoreSourceFolded, "estimated", "unknown", "missing":
		default:
			return "", fmt.Errorf("指标 %s 的来源无效", name)
		}
	}
	entry.TemplateName = strings.TrimSpace(entry.TemplateName)
	entry.TierName = strings.TrimSpace(entry.TierName)
	entry.Coord = strings.TrimSpace(entry.Coord)
	entry.ScoreSource = strings.TrimSpace(entry.ScoreSource)
	entry.Readiness = strings.TrimSpace(entry.Readiness)

	if entry.TemplateName == "" || entry.TierName == "" {
		return "", errors.New("参数 entry.template_name 与 entry.tier_name 不能为空")
	}
	switch entry.ScoreSource {
	case ScoreSourceMeasured, ScoreSourceUserGiven, ScoreSourceFolded:
	default:
		return "", fmt.Errorf("参数 entry.score_source 只接受 %s、%s 或 %s，实际为 %q",
			ScoreSourceMeasured, ScoreSourceUserGiven, ScoreSourceFolded, entry.ScoreSource)
	}
	switch entry.Readiness {
	case ScoreReadinessReady, ScoreReadinessDisabled, ScoreReadinessStopped:
	default:
		return "", fmt.Errorf("参数 entry.readiness 只接受 %s、%s 或 %s，实际为 %q",
			ScoreReadinessReady, ScoreReadinessDisabled, ScoreReadinessStopped, entry.Readiness)
	}

	saved, err := t.deps.UpdateScoreEntry(ctx, entry)
	if err != nil {
		return "", err
	}
	return marshalExecutorToolJSON(saved)
}

func decodeExecutorToolArgs(raw json.RawMessage, dst any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return errors.New("参数不能为空")
	}
	if err := json.Unmarshal(trimmed, dst); err != nil {
		return fmt.Errorf("参数解析失败: %w", err)
	}
	return nil
}

func marshalExecutorToolJSON(v any) (string, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("core: 序列化工具结果失败: %w", err)
	}
	return string(data), nil
}
