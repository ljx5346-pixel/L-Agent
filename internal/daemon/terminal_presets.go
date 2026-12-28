package daemon

import (
	"context"
	"encoding/json"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/core"
	"github.com/ljx5346-pixel/L-Agent/internal/llm"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// WSL 的非登录环境没有 ~/.local/bin，代理脚本也需要主动加载。保留交互终端的标准输入。
const agyLogin = "if [ -f ~/.wsl_proxy.sh ]; then . ~/.wsl_proxy.sh </dev/null; fi; exec agy \"$@\""

// 只为已知的旧入口提供初始值。用户保存的同名预设始终优先，后续接入下发器不会创建任意启动命令。
func (s *terminalService) launchPresets(cfg store.TerminalConfig) []store.TerminalPresetConfig {
	enabled := true
	ordinary := store.TerminalPresetConfig{ID: "default-shell", Name: "普通终端", Command: cfg.DefaultShell, Args: cfg.DefaultArgs, Kind: store.TerminalPresetKindShell, Visible: &enabled, Icon: "terminal"}
	if saved, ok := findTerminalPreset(cfg.Presets, ordinary.ID); ok {
		ordinary = saved
	}
	result := []store.TerminalPresetConfig{ordinary}
	for _, p := range cfg.Presets {
		if strings.EqualFold(p.ID, ordinary.ID) {
			continue
		}
		if p.Icon == "" {
			switch p.ID {
			case "claude", "agy", "codex", "grok", "kimi":
				p.Icon = p.ID
			case "agy-wsl":
				p.Icon = "agy"
			case "grok-build":
				p.Icon = "grok"
			default:
				p.Icon = "terminal"
			}
		}
		result = append(result, p)
	}
	if s.d.executors == nil {
		return result
	}
	for _, p := range []store.TerminalPresetConfig{
		{ID: "agy-wsl", Name: "Antigravity (WSL)", Command: "wsl.exe", Args: []string{"--exec", "bash", "-lc", agyLogin, "agy"}, Icon: "agy"},
		{ID: "grok-build", Name: "Grok Build", Command: "grok", Icon: "grok"},
		{ID: "kimi", Name: "Kimi", Command: "kimi", Icon: "kimi"},
	} {
		if _, exists := findTerminalPreset(result, p.ID); exists {
			continue
		}
		if tpl, err := s.d.executors.GetTemplate(context.Background(), p.ID); err == nil && tpl.HostKind == store.ExecutorHostExternalCLI {
			p.Kind = store.TerminalPresetKindTool
			result = append(result, p)
		}
	}
	return result
}

// PowerShell 的双引号会提前展开 Bash 的变量，按参数逐个传递字面值。
func shellToolCommand(shell, command string, args []string) string {
	// Codex 0.180 的共享服务可跨终端保留旧登录态。默认交互入口和恢复会话都应从磁盘重新读取。
	if strings.EqualFold(command, "codex") && (len(args) == 0 || args[0] == "resume") {
		args = append([]string{"--no-daemon"}, args...)
	}
	switch strings.TrimSuffix(strings.ToLower(filepath.Base(shell)), ".exe") {
	case "pwsh", "powershell":
		quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }
		parts := []string{"&", quote(command)}
		for _, arg := range args {
			parts = append(parts, quote(arg))
		}
		return strings.Join(parts, " ")
	default:
		return joinToolCommandLine(command, args)
	}
}

func (s *terminalService) saveTerminalPreset(_ context.Context, _ *rpc.Conn, p api.TerminalPreset) (api.Empty, error) {
	p.Name = strings.TrimSpace(p.Name)
	p.Command = strings.TrimSpace(p.Command)
	if strings.TrimSpace(p.ID) == "" || p.Name == "" || p.Command == "" || (p.Kind != "tool" && p.Kind != "shell") {
		return api.Empty{}, rpc.InvalidParams("请填写入口名称、启动程序和类型")
	}
	for _, v := range append(slices.Clone(p.Args), p.Command, p.Name, p.ID) {
		if strings.ContainsAny(v, "\x00\r\n\x1b") {
			return api.Empty{}, rpc.InvalidParams("程序与单个参数不能包含换行或控制字符")
		}
	}
	if len(p.Icon) > 100000 {
		return api.Empty{}, rpc.InvalidParams("图标文件过大")
	}
	err := s.d.cfg.Update(func(c *store.Config) {
		// 配置更新使用浅副本，不能在校验和落盘前覆盖旧预设或环境变量。
		items := slices.Clone(c.Terminal.Presets)
		next := store.TerminalPresetConfig{History: p.History, ID: p.ID, Name: p.Name, Kind: p.Kind, Command: p.Command, Args: p.Args, Icon: p.Icon, Visible: &p.Visible}
		for i, old := range items {
			if strings.EqualFold(old.ID, p.ID) {
				next.ID, next.Env = old.ID, old.Env
				items[i] = next
				c.Terminal.Presets = items
				return
			}
		}
		c.Terminal.Presets = append(items, next)
	})
	if err != nil {
		return api.Empty{}, mapStoreError(err)
	}
	return api.Empty{}, nil
}

func (s *sessionService) suggestTerminalPreset(ctx context.Context, _ *rpc.Conn, p api.TerminalSuggestion) (api.TerminalPreset, error) {
	var out api.TerminalPreset
	if strings.TrimSpace(p.Instruction) == "" {
		return out, rpc.InvalidParams("请描述要启动的终端")
	}
	client, tier, err := s.resolveTier(api.ResolveExecutorAdminTier(s.d.cfg.Get()))
	if err != nil {
		return out, err
	}
	// 只提交可编辑的启动信息，不向模型发送环境变量、图片或整份本地配置。
	p.Draft.Env = nil
	if strings.HasPrefix(p.Draft.Icon, "data:") {
		p.Draft.Icon = ""
	}
	input, err := json.Marshal(p)
	if err != nil {
		return out, err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	stream, err := client.Stream(ctx, llm.ChatRequest{Model: tier.Model, Messages: []llm.Message{
		{Role: llm.RoleSystem, Content: `为 Windows 终端生成交互启动预设，仅输出 JSON 对象 {"name":"显示名","command":"可执行文件名","args":["每个参数单独一个元素"],"kind":"tool","icon":"terminal","visible":true}。tool 在 PowerShell 内运行，shell 直接启动，仅适用于独立 shell。图标 icon 优先使用对应的内置品牌 claude、codex、agy、grok、kimi。其他品牌填写产品官网的 HTTPS 首页网址，由程序下载网站图标，不要猜测图片路径或返回 Base64。用户指定了官网或公开图片链接时优先原样使用。只允许公开地址，禁止在地址中包含本地信息、参数或凭证。没有品牌时可选 terminal、code、bot。已有 custom 图标且没有要求换图时保留 custom。现有草稿只改要求修改的项。不要拼接多条命令、不要自动跳过权限或加入下发任务参数。Grok Build 使用 grok。WSL 运行 agy 固定使用 wsl.exe，args 前五项为 ` + agyLoginJSON() + `，额外参数追加在后面。默认可见，按用户要求可隐藏。`},
		{Role: llm.RoleUser, Content: string(input)},
	}})
	if err != nil {
		return out, err
	}
	defer stream.Close()
	var text strings.Builder
	for {
		e, err := stream.Next()
		if err == io.EOF || e.Type == llm.EventDone {
			break
		}
		if err != nil {
			return out, err
		}
		if e.Type == llm.EventTextDelta {
			text.WriteString(e.Text)
		}
	}
	raw := text.String()
	i, j := strings.IndexByte(raw, '{'), strings.LastIndexByte(raw, '}')
	if i < 0 || j < i || json.Unmarshal([]byte(raw[i:j+1]), &out) != nil || out.Command == "" || out.Name == "" {
		return out, rpc.InvalidParams("AI 未返回完整的启动配置，请补充工具名称后重试")
	}
	if strings.HasPrefix(out.Icon, "https://") {
		out.Icon = core.TerminalIconData(ctx, out.Icon)
	} else if strings.HasPrefix(out.Icon, "data:") {
		out.Icon = ""
	}
	out.History = p.Draft.History
	out.ID = p.Draft.ID
	out.Env = nil
	return out, nil
}

func agyLoginJSON() string {
	data, _ := json.Marshal([]string{"--exec", "bash", "-lc", agyLogin, "agy"})
	return string(data)
}
