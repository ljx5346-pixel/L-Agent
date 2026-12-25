package designmcp

import (
	"context"
	"encoding/json"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/mcpbridge"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type createInput struct {
	Name           string                     `json:"name,omitempty"`
	Framework      string                     `json:"framework,omitempty"`
	Language       string                     `json:"language,omitempty"`
	AdaptMode      string                     `json:"adaptMode,omitempty"`
	TargetPackage  string                     `json:"targetPackage,omitempty"`
	PackageManager string                     `json:"packageManager,omitempty"`
	Styling        string                     `json:"styling,omitempty"`
	Entry          string                     `json:"entry,omitempty"`
	Pages          []string                   `json:"pages,omitempty"`
	Options        map[string]json.RawMessage `json:"options,omitempty"`
}

type infoInput struct {
	ID string `json:"id"`
}
type emptyInput struct{}

var toolExtensions []func(s *mcp.Server, c *rpc.Client, workspace string)

// registerToolExtension 供同包扩展文件在 init 中挂载新增 MCP 工具。
func registerToolExtension(fn func(s *mcp.Server, c *rpc.Client, workspace string)) {
	toolExtensions = append(toolExtensions, fn)
}

// RegisterTools 将设计工具绑定到启动目录，连接关闭后保留稿件。
func RegisterTools(s *mcp.Server, c *rpc.Client, workspace string) {
	mcp.AddTool(s, &mcp.Tool{Name: "design_list", Description: "列出当前工作区的稿件。"}, func(ctx context.Context, _ *mcp.CallToolRequest, _ emptyInput) (*mcp.CallToolResult, any, error) {
		result, err := rpc.Call(ctx, c, api.DesignList, api.DesignListParams{WorkspacePath: workspace})
		return toolResult(result, err)
	})
	mcp.AddTool(s, &mcp.Tool{Name: "design_create", Description: "在当前工作区创建稿件，返回稿件 ID、可编辑目录和修订。framework 可取 react、vue 或 html。需求涉及多个界面/页面（例如列表页+详情页、多步骤向导、多个 Tab 对应的独立路由）时，必须把每个界面各自的入口相对路径列进 pages（例如 [\"index.html\", \"detail.html\"] 或路由型应用的 [\"#/list\", \"#/detail\"]），不要把多界面硬塞进一个入口文件；用户在预览区可通过页面下拉逐个查看。单一界面的稿件可省略 pages。"}, func(ctx context.Context, _ *mcp.CallToolRequest, in createInput) (*mcp.CallToolResult, any, error) {
		result, err := rpc.Call(ctx, c, api.DesignCreate, api.DesignCreateParams{WorkspacePath: workspace, Name: in.Name, Framework: in.Framework, Language: in.Language, AdaptMode: in.AdaptMode, TargetPackage: in.TargetPackage, PackageManager: in.PackageManager, Styling: in.Styling, Entry: in.Entry, Pages: in.Pages, Options: in.Options})
		return toolResult(result, err)
	})
	registerHistoryTools(s, c, workspace)
	for _, ext := range toolExtensions {
		ext(s, c, workspace)
	}
}

func toolResult(value any, err error) (*mcp.CallToolResult, any, error) {
	return mcpbridge.ToolResult(value, err)
}
