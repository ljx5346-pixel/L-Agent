package designmcp

import (
	"context"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type openInput struct {
	ID           string `json:"id"`
	Revision     int    `json:"revision,omitempty"`
	Target       string `json:"target,omitempty"`
	Page         string `json:"page,omitempty"`
	Offline      bool   `json:"offline,omitempty"`
	Async        bool   `json:"async,omitempty"`
	ForceBrowser bool   `json:"forceBrowser,omitempty"`
}

type buildInput struct {
	ID        string `json:"id"`
	Revision  int    `json:"revision,omitempty"`
	Offline   bool   `json:"offline,omitempty"`
	Sourcemap bool   `json:"sourcemap,omitempty"`
}

type diagnosticsInput struct {
	ID       string `json:"id"`
	Revision int    `json:"revision,omitempty"`
}

func init() {
	registerToolExtension(registerPreviewTools)
}

func registerPreviewTools(s *mcp.Server, c *rpc.Client, workspace string) {
	mcp.AddTool(s, &mcp.Tool{
		Name:        "design_open",
		Description: "打开当前工作区稿件 id 的独立预览并返回本地 url、artifactDir、artifactEntry 与运行状态。新建或首次改稿前调用，让用户在改稿开始时看到预览。revision 为 0 或省略时打开实时预览，大于 0 时打开对应历史快照只读预览；target 可取 auto（默认，桌面认领优先，否则系统浏览器）、desktop（仅桌面认领）、browser（显式唤起系统浏览器）或 none（仅准备预览源不展示）；page 指定初始相对页面路径；offline 控制离线依赖检查；async 为 true 时先返回已有静态产物并在后台启动；forceBrowser 为 true 且 target 为 browser 时忽略打开去重强制打开浏览器。",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in openInput) (*mcp.CallToolResult, any, error) {
		result, err := rpc.Call(ctx, c, api.DesignPreviewOpen, api.DesignPreviewOpenParams{
			WorkspacePath: workspace,
			ID:            in.ID,
			Revision:      in.Revision,
			Target:        in.Target,
			Page:          in.Page,
			Offline:       in.Offline,
			Async:         in.Async,
			ForceBrowser:  in.ForceBrowser,
		})
		return toolResult(result, err)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "design_build",
		Description: "对当前工作区稿件 id 执行离线静态构建，返回 artifactDir、artifactEntry、diagnostics 与 revision。revision 为 0 或省略时构建当前源码并在匹配历史快照时自动关联产物；大于 0 时构建或复用指定历史版本产物；offline 控制离线依赖检查；sourcemap 为 true 时生成 sourcemap（默认关闭）。",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in buildInput) (*mcp.CallToolResult, any, error) {
		result, err := rpc.Call(ctx, c, api.DesignPreviewBuild, api.DesignPreviewBuildParams{
			WorkspacePath: workspace,
			ID:            in.ID,
			Revision:      in.Revision,
			Offline:       in.Offline,
			Sourcemap:     in.Sourcemap,
		})
		return toolResult(result, err)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "design_diagnostics",
		Description: "查询当前工作区稿件 id 的编译、构建与运行诊断（diagnostics）、最近日志与产物状态，结果关联对应 revision。revision 为 0 或省略时查询当前稿，大于 0 时查询指定历史版本。",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in diagnosticsInput) (*mcp.CallToolResult, any, error) {
		result, err := rpc.Call(ctx, c, api.DesignPreviewDiagnostics, api.DesignPreviewDiagnosticsParams{
			WorkspacePath: workspace,
			ID:            in.ID,
			Revision:      in.Revision,
		})
		return toolResult(result, err)
	})
}
