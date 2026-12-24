package worksetup

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
)

type mcpChange struct {
	client   integration
	key, exe string
}

func (p *plan) scanMCP(c integration) {
	// 客户端是否在当前进程的 PATH 上不影响项目配置，尤其是通过 WSL 启动时。
	path := filepath.Join(p.root, c.config)
	var old []byte
	var exe string
	err := p.checkPath(c.config)
	if err == nil {
		old, err = readOptional(path)
	}
	if err == nil {
		exe, err = os.Executable()
	}
	change := mcpChange{client: c, key: "mcp-" + c.id, exe: filepath.ToSlash(exe)}
	state, detail := "blocked", path
	if err == nil {
		_, state, err = change.mergeConfig(old)
	}
	if err != nil {
		state, detail = "blocked", err.Error()
	} else if state == "conflict" {
		// 重新检测时若出现同名冲突，不能沿用之前的创建授权。
		change.key = "replace-" + change.key
		detail = "同名配置不同，勾选后替换启动命令 · " + path
	}
	p.item(change.key, api.SetupMCP, c.label, detail, state)
	if state == "pending" || state == "conflict" {
		p.original[c.config] = old
		p.mcpChanges = append(p.mcpChanges, change)
	}
}

func (p *plan) mergeMCP(on map[string]bool, writes map[string][]byte) error {
	for _, change := range p.mcpChanges {
		if !on[change.key] {
			continue
		}
		name := change.client.config
		next, _, err := change.mergeConfig(p.original[name])
		if err != nil {
			return fmt.Errorf("%s：%w", name, err)
		}
		writes[name] = next
	}
	return nil
}
