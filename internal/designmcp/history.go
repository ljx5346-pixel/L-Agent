package designmcp

import (
	"context"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type snapshotInput struct {
	ID               string `json:"id"`
	ExpectedRevision int    `json:"expectedRevision"`
}

type restoreInput struct {
	ID               string `json:"id"`
	ExpectedRevision int    `json:"expectedRevision"`
	Revision         int    `json:"revision"`
}

type forkInput struct {
	ID               string `json:"id"`
	ExpectedRevision int    `json:"expectedRevision"`
	Revision         int    `json:"revision"`
	Name             string `json:"name,omitempty"`
}

func registerHistoryTools(s *mcp.Server, c *rpc.Client, workspace string) {
	mcp.AddTool(s, &mcp.Tool{Name: "design_info", Description: "用 id 查询当前工作区的稿件、在手修订、历史版本和关联方案。"}, func(ctx context.Context, _ *mcp.CallToolRequest, in infoInput) (*mcp.CallToolResult, any, error) {
		result, err := rpc.Call(ctx, c, api.DesignHistoryInfo, api.DesignInfoParams{WorkspacePath: workspace, ID: in.ID})
		return toolResult(result, err)
	})
	mcp.AddTool(s, &mcp.Tool{Name: "design_snapshot", Description: "轮末保存稿件 id 的快照。expectedRevision 填当前修订，内容未变化时复用已有版本。若本轮新增了界面/页面，先把新入口相对路径追加进稿件目录下 design.json 的 pages 数组再调用本工具，新页面会随新修订一起发布，用户可在预览区的页面下拉里看到。"}, func(ctx context.Context, _ *mcp.CallToolRequest, in snapshotInput) (*mcp.CallToolResult, any, error) {
		result, err := rpc.Call(ctx, c, api.DesignSnapshot, api.DesignSnapshotParams{WorkspacePath: workspace, ID: in.ID, ExpectedRevision: in.ExpectedRevision})
		return toolResult(result, err)
	})
	mcp.AddTool(s, &mcp.Tool{Name: "design_restore", Description: "恢复稿件 id。expectedRevision 填当前修订，revision 填 design_info 列出的目标历史修订。先保存在手修改，再生成新版本。"}, func(ctx context.Context, _ *mcp.CallToolRequest, in restoreInput) (*mcp.CallToolResult, any, error) {
		result, err := rpc.Call(ctx, c, api.DesignRestore, api.DesignRestoreParams{
			DesignSnapshotParams: api.DesignSnapshotParams{WorkspacePath: workspace, ID: in.ID, ExpectedRevision: in.ExpectedRevision}, Revision: in.Revision,
		})
		return toolResult(result, err)
	})
	mcp.AddTool(s, &mcp.Tool{Name: "design_fork", Description: "从稿件 id 分叉独立方案。expectedRevision 填当前修订，revision 填 design_info 列出的来源修订，name 可指定新方案名称。"}, func(ctx context.Context, _ *mcp.CallToolRequest, in forkInput) (*mcp.CallToolResult, any, error) {
		result, err := rpc.Call(ctx, c, api.DesignFork, api.DesignForkParams{
			DesignRestoreParams: api.DesignRestoreParams{
				DesignSnapshotParams: api.DesignSnapshotParams{WorkspacePath: workspace, ID: in.ID, ExpectedRevision: in.ExpectedRevision}, Revision: in.Revision,
			}, Name: in.Name,
		})
		return toolResult(result, err)
	})
	mcp.AddTool(s, &mcp.Tool{Name: "design_unconfirm", Description: "取消稿件 id 当前的定稿确认，不影响已保存的历史快照，可随时重新 design_confirm 认定新修订。原本未确认时视为幂等成功。"}, func(ctx context.Context, _ *mcp.CallToolRequest, in infoInput) (*mcp.CallToolResult, any, error) {
		result, err := rpc.Call(ctx, c, api.DesignUnconfirm, api.DesignInfoParams{WorkspacePath: workspace, ID: in.ID})
		return toolResult(result, err)
	})
}
