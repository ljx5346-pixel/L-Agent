package worksetup

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/pelletier/go-toml/v2"
)

type integration struct {
	id, label, config string
	links             []string
}

var clients = []integration{
	{"claude", "Claude Code", ".mcp.json", []string{".claude/skills", ".claude/agents"}},
	{"codex", "Codex", ".codex/config.toml", []string{".codex/skills"}},
	{"agy", "Antigravity", ".agents/mcp_config.json", []string{".agents/skills", ".agents/agents"}},
	{"other", "Qoder / Kimi / Hermes", "", []string{".qoder/skills", ".kimi-code/skills", ".hermes/skills"}},
}

func serverTable(data []byte, name string) (start, body, end int, err error) {
	table := "[mcp_servers." + name + "]"
	header := regexp.MustCompile("(?m)^[ \\t]*" + regexp.QuoteMeta(table) + "[ \\t]*(?:#[^\\n]*)?\\r?$").FindIndex(data)
	if header == nil {
		return 0, 0, 0, fmt.Errorf("非标准 TOML 表，已保留原文件")
	}
	end = len(data)
	if offset := regexp.MustCompile("(?m)^[ \\t]*\\[").FindIndex(data[header[1]:]); offset != nil {
		end = header[1] + offset[0]
	}
	return header[0], header[1], end, nil
}

func (change mcpChange) mergeConfig(data []byte) ([]byte, string, error) {
	serverName := api.MCPName
	exe, codex := change.exe, change.client.id == "codex"
	doc := map[string]any{}
	section := "mcpServers"
	var err error
	if codex {
		section = "mcp_servers"
	}
	if len(data) > 0 {
		if codex {
			err = toml.Unmarshal(data, &doc)
		} else {
			decoder := json.NewDecoder(bytes.NewReader(data))
			decoder.UseNumber()
			if !json.Valid(data) {
				return nil, "", fmt.Errorf("JSON 格式无效，已保留原文件")
			}
			err = decoder.Decode(&doc)
		}
	}
	if err != nil || doc == nil {
		return nil, "", fmt.Errorf("配置无法解析，已保留原文件：%v", err)
	}
	if _, ok := doc[section]; !ok {
		doc[section] = map[string]any{}
	}
	servers, ok := doc[section].(map[string]any)
	if !ok {
		return nil, "", fmt.Errorf("%s 不是配置表", section)
	}
	state := "pending"
	entry := map[string]any{}
	// 只迁移旧版初始化生成的标准条目，避免静默丢弃用户设置的环境变量或工具权限。
	migrated := false
	for _, service := range []string{"design", "dispatch"} {
		name := "myagent-" + service
		old, ok := servers[name].(map[string]any)
		if !ok || !reflect.DeepEqual(old["args"], []any{"mcp", service}) {
			continue
		}
		cmd, _ := old["command"].(string)
		base := strings.TrimSuffix(strings.ToLower(filepath.Base(cmd)), ".exe")
		if base != "l" && base != "myagent" && !strings.EqualFold(filepath.Clean(cmd), filepath.Clean(exe)) {
			continue
		}
		if len(old) != 2 {
			return nil, "", fmt.Errorf("%s 含自定义设置，请先合并至 L MCP，已保留原文件", name)
		}
		if codex {
			start, _, end, err := serverTable(data, name)
			if err != nil {
				return nil, "", err
			}
			data = append(bytes.Clone(data[:start]), data[end:]...)
		}
		delete(servers, name)
		migrated = true
	}
	args := []any{"mcp"}
	v, exists := servers[serverName]
	if exists {
		entry, ok = v.(map[string]any)
		if !ok || entry["url"] != nil || entry["serverUrl"] != nil || (entry["type"] != nil && entry["type"] != "stdio") {
			return nil, "", fmt.Errorf("同名服务类型冲突，已保留")
		}
		cmd, _ := entry["command"].(string)
		if strings.EqualFold(filepath.Clean(cmd), filepath.Clean(exe)) && reflect.DeepEqual(entry["args"], args) {
			if !migrated {
				return data, "ready", nil
			}
		} else {
			state = "conflict"
		}
	}
	entry["command"], entry["args"] = exe, args
	servers[serverName] = entry
	if !codex {
		out, e := json.MarshalIndent(doc, "", "  ")
		return append(out, '\n'), state, e
	}
	// 只改目标表，保留 Codex 配置中其他表的注释、顺序和排版。
	table := "[mcp_servers." + serverName + "]"
	var out, tail []byte
	if exists {
		_, body, end, err := serverTable(data, serverName)
		if err != nil {
			return nil, "", err
		}
		// env 等子表会在原位置保留，重写父表时不能再次序列化这些子表。
		fields := map[string]any{}
		if err := toml.Unmarshal(data[body:end], &fields); err != nil {
			return nil, "", fmt.Errorf("无法解析服务配置，已保留原文件")
		}
		fields["command"], fields["args"] = exe, args
		entry = fields
		out, tail = append(bytes.Clone(data[:body]), '\n'), data[end:]
	} else {
		out = append(bytes.Clone(data), "\n"+table+"\n"...)
	}
	block, e := toml.Marshal(entry)
	if e != nil {
		return nil, "", e
	}
	out = append(out, block...)
	out = append(out, tail...)
	var check map[string]any
	if toml.Unmarshal(out, &check) != nil || !reflect.DeepEqual(check, doc) {
		return nil, "", fmt.Errorf("无法无损合并 TOML，已保留原文件")
	}
	return out, state, nil
}
