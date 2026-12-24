package designmcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type viewportInput struct {
	Width  int `json:"width" jsonschema:"视口宽度（CSS 像素）"`
	Height int `json:"height" jsonschema:"视口高度（CSS 像素）"`
}

type observeInput struct {
	ID            string        `json:"id" jsonschema:"稿件稳定 ID"`
	Revision      int           `json:"revision,omitempty" jsonschema:"可选历史修订号，0 或省略为当前稿，大于 0 为指定历史快照"`
	Page          string        `json:"page,omitempty" jsonschema:"可选初始相对页面路径或 hash 路由"`
	Viewport      viewportInput `json:"viewport,omitempty" jsonschema:"可选视口尺寸（CSS 像素，首次调用默认 1280x820）"`
	ObservationID string        `json:"observationId,omitempty" jsonschema:"可选观察会话标识；省略时创建新观察标签，后续传入以复用同一标签状态"`
	Offline       bool          `json:"offline,omitempty" jsonschema:"是否仅用离线本地缓存准备环境"`
}

type interactInput struct {
	ID            string        `json:"id" jsonschema:"稿件稳定 ID"`
	Revision      int           `json:"revision,omitempty" jsonschema:"可选历史修订号，0 或省略为当前稿，大于 0 为指定历史快照"`
	Page          string        `json:"page,omitempty" jsonschema:"可选初始相对页面路径或 hash 路由"`
	Viewport      viewportInput `json:"viewport,omitempty" jsonschema:"可选视口尺寸（CSS 像素，首次调用默认 1280x820）"`
	ObservationID string        `json:"observationId,omitempty" jsonschema:"可选观察会话标识；建议传入已有 observationId 以在同一隔离页面内操作"`
	Offline       bool          `json:"offline,omitempty" jsonschema:"是否仅用离线本地缓存准备环境"`
	Action        string        `json:"action" jsonschema:"交互动作，仅支持 click、input 或 scroll"`
	Selector      string        `json:"selector,omitempty" jsonschema:"目标元素 CSS 选择器；click 与 input 必填，scroll 省略时滚动整页"`
	Text          string        `json:"text,omitempty" jsonschema:"action 为 input 时写入输入框的替换文本"`
	DeltaX        int           `json:"deltaX,omitempty" jsonschema:"action 为 scroll 时的横向相对滚动量（CSS 像素）"`
	DeltaY        int           `json:"deltaY,omitempty" jsonschema:"action 为 scroll 时的纵向相对滚动量（CSS 像素）"`
}

type screenshotSummary struct {
	api.DesignObservation
	MediaType string `json:"mediaType"`
	ByteSize  int    `json:"byteSize"`
}

func init() {
	registerToolExtension(registerObserveTools)
}

func registerObserveTools(s *mcp.Server, c *rpc.Client, workspace string) {
	mcp.AddTool(s, &mcp.Tool{
		Name:        "design_screenshot",
		Description: "对当前工作区稿件 id 的隔离观察页截图，返回包含 observationId、revision、renderedGeneration、url、viewport 与 stateNote 的结构化摘要及 MCP 图像内容（image）。首次调用省略 observationId，后续传入同一 observationId 复用页面状态；若重载或源码修订变化导致失效，请省略 observationId 重新定位。纯文本模型可改用 design_inspect 获取结构化 DOM 摘要。",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in observeInput) (*mcp.CallToolResult, any, error) {
		res, err := rpc.Call(ctx, c, api.DesignScreenshot, toObserveParams(workspace, in))
		if err != nil {
			return toolResult(nil, err)
		}
		rawBytes, decErr := base64.StdEncoding.DecodeString(strings.TrimSpace(res.DataBase64))
		if decErr != nil {
			return toolResult(nil, fmt.Errorf("解码截图图像失败: %w", decErr))
		}
		mediaType := strings.TrimSpace(res.MediaType)
		if mediaType == "" {
			mediaType = "image/png"
		}
		summary := screenshotSummary{
			DesignObservation: res.DesignObservation,
			MediaType:         mediaType,
			ByteSize:          len(rawBytes),
		}
		rawSummary, marshalErr := json.Marshal(summary)
		if marshalErr != nil {
			return toolResult(nil, fmt.Errorf("序列化截图摘要失败: %w", marshalErr))
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: string(rawSummary)},
				&mcp.ImageContent{MIMEType: mediaType, Data: rawBytes},
			},
		}, summary, nil
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "design_inspect",
		Description: "检查当前工作区稿件 id 的隔离观察页，返回适用于纯文本与视觉模型的结构化摘要：observationId、revision、renderedGeneration、url、viewport、stateNote、title、text、elements（含可用于 design_interact 的 selector 与坐标尺寸）、overflow（布局溢出项）及 console（近期异常与警告）。首次调用省略 observationId，后续传入同一 observationId 复用页面状态。",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in observeInput) (*mcp.CallToolResult, any, error) {
		res, err := rpc.Call(ctx, c, api.DesignInspect, toObserveParams(workspace, in))
		if err != nil {
			return toolResult(nil, err)
		}
		if res.Elements == nil {
			res.Elements = []api.DesignElement{}
		}
		if res.Overflow == nil {
			res.Overflow = []api.DesignOverflow{}
		}
		if res.Console == nil {
			res.Console = []string{}
		}
		return toolResult(res, nil)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "design_interact",
		Description: "在当前工作区稿件 id 的隔离观察页上复现交互（action 可取 click、input 或 scroll），返回更新后的 observationId、revision、renderedGeneration、url、viewport 与 stateNote。click 与 input 需提供 selector（可取自 design_inspect 的 elements[].selector）；scroll 需提供非零 deltaX 或 deltaY，省略 selector 时滚动整页。交互后可携带同一 observationId 调用 design_inspect 或 design_screenshot 验证结果。",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in interactInput) (*mcp.CallToolResult, any, error) {
		res, err := rpc.Call(ctx, c, api.DesignInteract, api.DesignInteractParams{
			DesignObserveParams: toObserveParams(workspace, observeInput{
				ID:            in.ID,
				Revision:      in.Revision,
				Page:          in.Page,
				Viewport:      in.Viewport,
				ObservationID: in.ObservationID,
				Offline:       in.Offline,
			}),
			Action:   in.Action,
			Selector: in.Selector,
			Text:     in.Text,
			DeltaX:   in.DeltaX,
			DeltaY:   in.DeltaY,
		})
		return toolResult(res, err)
	})
}

func toObserveParams(workspace string, in observeInput) api.DesignObserveParams {
	return api.DesignObserveParams{
		WorkspacePath: workspace,
		ID:            in.ID,
		Revision:      in.Revision,
		Page:          in.Page,
		Viewport: api.DesignViewport{
			Width:  in.Viewport.Width,
			Height: in.Viewport.Height,
		},
		ObservationID: in.ObservationID,
		Offline:       in.Offline,
	}
}
