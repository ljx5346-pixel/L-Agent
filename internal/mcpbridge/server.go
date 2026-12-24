// Package mcpbridge 提供基于命名管道 RPC 与 stdio 传输的公共 MCP 服务启动与结果适配能力。
package mcpbridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	dialTimeout    = 500 * time.Millisecond
	resolveTimeout = time.Second
)

// Connect 连接本机 daemon 命名管道；未运行时按需后台拉起 daemon 并重连。
// 拉起过程的重定向全部写往 stderr，保证 stdio MCP 的 stdout 仅传输协议帧。
func Connect() (*rpc.Client, error) {
	dial := func() (*rpc.Client, error) {
		ctx, cancel := context.WithTimeout(context.Background(), dialTimeout)
		defer cancel()
		return rpc.Dial(ctx, "", api.ClientCLI, 0)
	}
	if c, err := dial(); err == nil {
		return c, nil
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(exe, "daemon", "start")
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("启动 daemon: %w", err)
	}
	return dial()
}

// RunStdio 连接 daemon、解析绑定工作区并运行指定工具集的 stdio MCP 服务。
func RunStdio(name string, groups ...func(s *mcp.Server, c *rpc.Client, workspace string)) error {
	client, err := Connect()
	if err != nil {
		return err
	}
	defer client.Close()

	workspace, err := resolveWorkspace(client)
	if err != nil {
		return err
	}

	server := mcp.NewServer(&mcp.Implementation{Name: name, Version: "1.0.0"}, nil)
	for _, register := range groups {
		register(server, client, workspace)
	}
	// MCP 子命令独占进程。服务端断开后旧客户端无法重连，不能继续等待外部宿主关闭标准输入。
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- server.Run(ctx, &mcp.StdioTransport{})
	}()
	select {
	case err := <-done:
		return err
	case <-client.Done():
		return nil
	}
}

// resolveWorkspace 依次按 L_WORKSPACE_PATH、daemon 最长前缀解析和当前工作目录确定绑定工作区。
func resolveWorkspace(client *rpc.Client) (string, error) {
	if raw := strings.TrimSpace(os.Getenv("L_WORKSPACE_PATH")); raw != "" {
		if normalized, err := store.NormalizePath(raw); err == nil {
			if info, err := os.Stat(normalized); err == nil && info.IsDir() {
				return normalized, nil
			}
		}
	}

	wd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	cwd, err := store.NormalizePath(wd)
	if err != nil {
		return "", err
	}

	ctx, cancel := context.WithTimeout(context.Background(), resolveTimeout)
	defer cancel()
	if res, err := rpc.Call(ctx, client, api.WindowResolveWorkspace, api.WindowResolveWorkspaceParams{Path: cwd}); err == nil && res.Matched {
		if target := strings.TrimSpace(res.WorkspacePath); target != "" {
			if normalized, normErr := store.NormalizePath(target); normErr == nil {
				return normalized, nil
			}
		}
	}
	return cwd, nil
}

// ToolResult 将 RPC 或本地校验结果统一编码为 MCP 工具响应，保留可机器识别的错误码与结构化负载。
func ToolResult(value any, err error) (*mcp.CallToolResult, any, error) {
	if err == nil {
		return nil, value, nil
	}
	code := api.ErrInternal
	message := err.Error()
	var rpcErr *rpc.Error
	var coded rpc.CodedError
	switch {
	case errors.As(err, &rpcErr):
		code, message = rpcErr.Code, rpcErr.Message
	case errors.As(err, &coded):
		code = coded.RPCCode()
	}
	payload := map[string]any{"code": code, "message": message}
	raw, _ := json.Marshal(payload)
	return &mcp.CallToolResult{
		IsError:           true,
		Content:           []mcp.Content{&mcp.TextContent{Text: string(raw)}},
		StructuredContent: payload,
	}, nil, nil
}
