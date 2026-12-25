package daemon

import (
	"bufio"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
	"github.com/ljx5346-pixel/L-Agent/internal/session"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

var conversationID = regexp.MustCompile("(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")

// 侧栏每页展示 20 条，多取一条判断是否还有下一页。
const historyPageSize = 20

type historyWindow struct {
	since, before int64
	beforeID      string
	// 恢复只核对指定会话，不遍历所有历史。
	target string
}

func historyOrder(a, b api.ToolConversation) int {
	return cmp.Or(cmp.Compare(b.UpdatedAt, a.UpdatedAt), cmp.Compare(b.PresetID, a.PresetID), cmp.Compare(b.ID, a.ID))
}

func (s *terminalService) terminalHistory(ctx context.Context, p api.TerminalHistoryParams) (api.TerminalHistoryResult, error) {
	result := api.TerminalHistoryResult{Items: []api.ToolConversation{}, Warnings: []string{}}
	if strings.TrimSpace(p.WorkspacePath) == "" {
		return result, rpc.InvalidParams("工作目录不能为空")
	}
	workspace, err := store.NormalizePath(p.WorkspacePath)
	if err != nil {
		return result, err
	}
	sources := []api.TerminalHistorySource{{ID: "session", Name: "L"}}
	profiles := map[string]string{}
	for _, preset := range s.launchPresets(s.d.cfg.Get().Terminal) {
		profile := presetHistory(preset)
		if profile == "" || preset.ID == "session" {
			continue
		}
		profiles[preset.ID] = profile
		sources = append(sources, api.TerminalHistorySource{ID: preset.ID, Name: preset.Name, Icon: preset.Icon})
	}
	if p.Before == nil && p.Since == 0 {
		result.Sources = sources
	}
	seen := map[string]bool{}
	for _, source := range sources {
		tool := source.ID
		if p.Source != "" && p.Source != tool {
			continue
		}
		window := historyWindow{since: p.Since}
		if cursor := p.Before; cursor != nil {
			window.before = cursor.UpdatedAt
			// 全局按时间、来源、ID 倒序。时间相同时，仅排在游标之后的来源保留全部 ID。
			if tool < cursor.PresetID {
				window.beforeID = "\uffff"
			} else if tool == cursor.PresetID {
				window.beforeID = cursor.ID
			}
		}
		if tool == "session" {
			rows, err := s.d.sessions.ListByWorkspace(ctx, workspace, store.SessionQuery{
				SinceMS: window.since, BeforeMS: window.before, BeforeID: window.beforeID, OnlyContent: true, Limit: historyPageSize + 1,
			})
			if err != nil {
				return result, mapStoreError(err)
			}
			for _, row := range rows {
				result.Items = append(result.Items, api.ToolConversation{PresetID: tool, ID: row.ID, UpdatedAt: row.UpdatedAt, Status: row.Status, Title: row.Title})
			}
			continue
		}
		profile := profiles[tool]
		if seen[profile] {
			continue
		}
		seen[profile] = true
		items, err := toolHistory(ctx, workspace, profile, window)
		for i := range items {
			items[i].PresetID = tool
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			result.Warnings = append(result.Warnings, source.Name+"："+err.Error())
		}
		result.Items = append(result.Items, items...)
	}
	slices.SortFunc(result.Items, historyOrder)
	if len(result.Items) > historyPageSize {
		result.Items = result.Items[:historyPageSize]
		last := result.Items[historyPageSize-1]
		result.Next = &api.HistoryCursor{UpdatedAt: last.UpdatedAt, PresetID: last.PresetID, ID: last.ID}
	}
	// 归并完成后才读取本页缺少标题的内置会话日志。
	for i, item := range result.Items {
		if item.PresetID == "session" && (strings.TrimSpace(item.Title) == "" || item.Title == item.ID) {
			result.Items[i].Title = conversationTitle(session.FirstInput(item.ID))
		}
	}
	return result, nil
}

func resumeArgs(path, tool, id string) ([]string, error) {
	// 命令会被写入交互式 Shell，只允许工具生成的 UUID 和 Kimi 的 session_ 前缀，并在启动前复查目录归属。
	if !validHistoryID(tool, id) || strings.TrimSpace(path) == "" {
		return nil, rpc.InvalidParams("无效的会话或工作目录")
	}
	workspace, err := store.NormalizePath(path)
	if err != nil {
		return nil, err
	}
	items, err := toolHistory(context.Background(), workspace, tool, historyWindow{target: id})
	if err != nil {
		return nil, err
	}
	for _, item := range items {
		if item.ID == id {
			switch tool {
			case "codex":
				return []string{"resume", id}, nil
			case "agy", "agy-wsl":
				return []string{"--conversation", id}, nil
			case "grok":
				return []string{"--resume", id}, nil
			case "kimi":
				return []string{"--session", id}, nil
			case "claude":
				return []string{"--resume", id}, nil
			}
		}
	}
	return nil, rpc.InvalidParams("当前工作目录下找不到该工具会话，请刷新最近对话")
}

func matchesWorkspace(path, workspace string) bool {
	// Codex 在 Windows 上常保存扩展长度路径，agy 则记录 file URI。
	path = strings.TrimPrefix(path, "\\\\?\\")
	if !filepath.IsAbs(path) {
		return false
	}
	return strings.EqualFold(filepath.Clean(path), workspace)
}

func conversationTitle(title string) string {
	title = strings.Join(strings.Fields(title), " ")
	// 与内置会话标签的摘要长度一致。
	if chars := []rune(title); len(chars) > 80 {
		return string(chars[:80]) + "…"
	}
	return title
}

func toolHistory(ctx context.Context, workspace, tool string, window historyWindow) ([]api.ToolConversation, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	var file, query string
	var args []any
	switch tool {
	case "agy-wsl":
		return wslAgyHistory(ctx, workspace, window)
	case "grok", "kimi":
		return fileToolHistory(ctx, home, workspace, tool, window)
	case "claude":
		root := os.Getenv("CLAUDE_CONFIG_DIR")
		if root == "" {
			root = filepath.Join(home, ".claude")
		}
		return claudeHistory(ctx, filepath.Join(root, "projects"), workspace, window)
	case "codex":
		root := os.Getenv("CODEX_HOME")
		if root == "" {
			root = filepath.Join(home, ".codex")
		}
		file = filepath.Join(root, "state_5.sqlite")
		query = `SELECT id, cwd, substr(coalesce(nullif(title,''),first_user_message,''),1,256) AS title,
             coalesce(updated_at_ms,updated_at*1000) AS stamp, rollout_path
             FROM threads WHERE archived=0 AND source IN ('cli','vscode','exec')
             AND (cwd=? COLLATE NOCASE OR cwd=? COLLATE NOCASE)`
		args = []any{workspace, "\\\\?\\" + workspace}
	case "agy":
		file = filepath.Join(home, ".gemini", "antigravity-cli", "conversation_summaries.db")
		// agy 时间为带时区的小数秒文本，分页和排序使用同一个毫秒值。
		// 未绑定目录时 workspace_uris 可能是空字符串，直接调用 json_each 会中断整页查询。
		query = `SELECT conversation_id AS id, workspace_uris, substr(coalesce(nullif(title,''),preview,''),1,256) AS title,
          cast(round(unixepoch(last_modified_time,'subsec')*1000) AS INTEGER) AS stamp, '' AS rollout_path
          FROM conversation_summaries WHERE coalesce(parent_conversation_id,'')='' AND step_count>0
          AND EXISTS (SELECT 1 FROM json_each(CASE WHEN json_valid(workspace_uris) THEN workspace_uris ELSE '[]' END)
                      WHERE value=? COLLATE NOCASE OR value=? COLLATE NOCASE)`
		location := url.URL{Scheme: "file", Path: "/" + filepath.ToSlash(workspace)}
		args = []any{location.String(), "file://" + location.Path}
	default:
		return nil, rpc.InvalidParams("不支持此工具的历史会话")
	}
	if _, err := os.Stat(file); err != nil {
		return nil, err
	}
	// 外部索引由工具自行维护，只读打开，避免创建空库或改动其日志模式。
	uri := url.URL{Scheme: "file", Path: "/" + filepath.ToSlash(file), RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return nil, err
	}
	defer db.Close()
	// 失效的索引行可能仍指向已删除的文件，分批补足有效记录。
	var result []api.ToolConversation
	for {
		sqlText := "SELECT * FROM (" + query + ") WHERE stamp>=?"
		params := append(slices.Clone(args), window.since)
		if window.target != "" {
			sqlText += " AND id=?"
			params = append(params, window.target)
		}
		if window.before > 0 {
			sqlText += " AND (stamp,id)<(?,?)"
			params = append(params, window.before, window.beforeID)
		}
		limit := historyPageSize + 1 - len(result)
		sqlText += " ORDER BY stamp DESC,id DESC LIMIT ?"
		rows, err := db.QueryContext(ctx, sqlText, append(params, limit)...)
		if err != nil {
			return result, err
		}
		count := 0
		for rows.Next() {
			item := api.ToolConversation{PresetID: tool}
			var path, historyFile string
			if err := rows.Scan(&item.ID, &path, &item.Title, &item.UpdatedAt, &historyFile); err != nil {
				rows.Close()
				return result, err
			}
			count++
			window.before, window.beforeID = item.UpdatedAt, item.ID
			if !conversationID.MatchString(item.ID) {
				continue
			}
			if tool == "agy" {
				if !agyWorkspace(path, workspace) {
					continue
				}
				historyFile = filepath.Join(filepath.Dir(file), "conversations", item.ID+".db")
			} else if !matchesWorkspace(path, workspace) {
				continue
			}
			if info, err := os.Stat(historyFile); err != nil || info.IsDir() {
				continue
			}
			item.Title = conversationTitle(item.Title)
			result = append(result, item)
		}
		rows.Close()
		if rows.Err() != nil || count < limit || len(result) > historyPageSize || window.target != "" {
			return result, rows.Err()
		}
	}
}

func agyWorkspace(raw, workspace string) bool {
	var uris []string
	if json.Unmarshal([]byte(raw), &uris) != nil {
		return false
	}
	for _, value := range uris {
		u, err := url.Parse(value)
		if err != nil || u.Scheme != "file" || u.Host != "" {
			continue
		}
		if matchesWorkspace(filepath.FromSlash(strings.TrimPrefix(u.Path, "/")), workspace) {
			return true
		}
	}
	return false
}

func claudeHistory(ctx context.Context, projects, workspace string, window historyWindow) ([]api.ToolConversation, error) {
	// Claude Code 将路径中的非字母数字字符替换为短横线，不同目录可能同名，仍须核对记录里的 cwd。
	key := regexp.MustCompile("[^a-zA-Z0-9]").ReplaceAllString(workspace, "-")
	dir := filepath.Join(projects, key)
	if window.target != "" {
		path := filepath.Join(dir, window.target+".jsonl")
		if _, ok := claudeFirstPrompt(path, workspace, window.target); ok {
			return []api.ToolConversation{{ID: window.target}}, nil
		}
		return nil, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	// Claude Code 没有按时间排序的索引，先筛文件元数据，再按需打开本页会话。
	var candidates []api.ToolConversation
	for _, entry := range entries {
		id, ok := strings.CutSuffix(entry.Name(), ".jsonl")
		if !ok || !conversationID.MatchString(id) || entry.IsDir() {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		stamp := info.ModTime().UnixMilli()
		if stamp < window.since || window.before > 0 && (stamp > window.before || stamp == window.before && id >= window.beforeID) {
			continue
		}
		candidates = append(candidates, api.ToolConversation{ID: id, PresetID: "claude", UpdatedAt: stamp})
	}
	slices.SortFunc(candidates, historyOrder)
	var items []api.ToolConversation
	for _, item := range candidates {
		if err := ctx.Err(); err != nil {
			return items, err
		}
		title, ok := claudeFirstPrompt(filepath.Join(dir, item.ID+".jsonl"), workspace, item.ID)
		if !ok {
			continue
		}
		item.Title = title
		items = append(items, item)
		if len(items) > historyPageSize {
			break
		}
	}
	return items, nil
}

func claudeFirstPrompt(path, workspace, id string) (string, bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	reader := bufio.NewReader(f)
	for {
		line, err := reader.ReadBytes('\n')
		var event struct {
			Type        string
			Cwd         string
			SessionID   string
			IsSidechain bool
			IsMeta      bool
			Message     struct{ Content json.RawMessage }
		}
		if json.Unmarshal(line, &event) == nil && event.Type == "user" && !event.IsMeta && !event.IsSidechain && event.SessionID == id {
			if !matchesWorkspace(event.Cwd, workspace) {
				return "", false
			}
			var title string
			if json.Unmarshal(event.Message.Content, &title) != nil {
				var parts []struct{ Type, Text string }
				if json.Unmarshal(event.Message.Content, &parts) == nil {
					for _, part := range parts {
						if part.Type == "text" {
							title = part.Text
							break
						}
					}
				}
			}
			return conversationTitle(title), true
		}
		if err != nil {
			return "", false
		}
	}
}
