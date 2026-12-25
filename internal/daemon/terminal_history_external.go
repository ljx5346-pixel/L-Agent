package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// 同一工具的多个启动入口共享历史。全部视图只显示一份，按来源筛选时使用用户指定的预设恢复。
func presetHistory(p store.TerminalPresetConfig) string {
	if p.Visible != nil && !*p.Visible || p.Kind != store.TerminalPresetKindTool {
		return ""
	}
	tool := p.History
	if tool == "" {
		name := strings.ToLower(filepath.Base(p.Command))
		tool = strings.TrimSuffix(name, filepath.Ext(name))
		if tool == "wsl" {
			for _, arg := range p.Args {
				if slices.Contains(strings.Fields(arg), "agy") {
					return "agy-wsl"
				}
			}
		}
	}
	switch tool {
	case "claude", "codex", "agy", "agy-wsl", "grok", "kimi":
		return tool
	}
	return ""
}

func (w historyWindow) accepts(id string, stamp int64) bool {
	if w.target != "" {
		return id == w.target
	}
	return stamp >= w.since && (w.before == 0 || stamp < w.before || stamp == w.before && id < w.beforeID)
}

// Grok 的 meta.json 与 Kimi 的 state.json 都保存了工作目录，只读取索引和上下文文件的存在性。
func fileToolHistory(ctx context.Context, home, workspace, tool string, w historyWindow) ([]api.ToolConversation, error) {
	pattern := filepath.Join(home, ".grok", "agent-host", "sessions", "*", "meta.json")
	if tool == "kimi" {
		pattern = filepath.Join(home, ".kimi-code", "sessions", "wd_*", "session_*", "state.json")
	}
	files, err := filepath.Glob(pattern)
	if err != nil {
		return nil, err
	}
	var items []api.ToolConversation
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		dir := filepath.Dir(file)
		id := filepath.Base(dir)
		if (w.target != "" && id != w.target) || !validHistoryID(tool, id) {
			continue
		}
		data, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		var meta struct {
			ID, SessionID, Title, LastPrompt, Cwd string
			Archived, IsArchived                  bool
			UpdatedAt, UpdatedAtMs                int64
			WorkspacePaths                        []string
		}
		if json.Unmarshal(data, &meta) != nil || meta.Archived || meta.IsArchived {
			continue
		}
		stamp := meta.UpdatedAtMs
		history := filepath.Join(dir, "session.sqlite")
		if tool == "kimi" {
			if meta.ID != id || !matchesWorkspace(meta.Cwd, workspace) {
				continue
			}
			stamp = meta.UpdatedAt
			history = filepath.Join(dir, "agents", "main", "wire.jsonl")
			if meta.Title == "" {
				meta.Title = meta.LastPrompt
			}
		} else if meta.SessionID != id || !slices.ContainsFunc(meta.WorkspacePaths, func(path string) bool { return matchesWorkspace(path, workspace) }) {
			continue
		}
		if !w.accepts(id, stamp) {
			continue
		}
		info, err := os.Stat(history)
		if err != nil || info.IsDir() || info.Size() == 0 {
			continue
		}
		items = append(items, api.ToolConversation{ID: id, UpdatedAt: stamp, Title: conversationTitle(meta.Title)})
	}
	slices.SortFunc(items, historyOrder)
	return items[:min(len(items), historyPageSize+1)], nil
}

func validHistoryID(tool, id string) bool {
	if tool == "kimi" {
		id = strings.TrimPrefix(id, "session_")
	}
	return conversationID.MatchString(id)
}

// Linux 侧 SQLite 可能仍有未合并的 WAL，使用发行版内的 Python 标准库只读查询，避免跨文件系统复制或改写数据库。
// 脚本由标准输入传入，所有目录与筛选条件均走独立参数。
const wslHistoryQuery = `
import datetime,json,os,sqlite3,sys,urllib.parse
workspace,since,before,before_id,target,limit=sys.argv[1:]
root=os.path.expanduser('~/.gemini/antigravity-cli')
index=os.path.join(root,'conversation_summaries.db')
if not os.path.isfile(index):
 print('[]')
 sys.exit()
db=sqlite3.connect('file:'+urllib.parse.quote(index)+'?mode=ro',uri=True)
query="""SELECT conversation_id,workspace_uris,substr(coalesce(nullif(title,''),preview,''),1,256),last_modified_time
 FROM conversation_summaries WHERE coalesce(parent_conversation_id,'')='' AND step_count>0"""
items=[]
for key,uris,title,stamp in db.execute(query+(' AND conversation_id=?' if target else ''),(target,) if target else ()):
 try:
  paths=json.loads(uris or '[]')
  ms=int(datetime.datetime.fromisoformat(stamp.replace('Z','+00:00')).timestamp()*1000)
 except (TypeError,ValueError,AttributeError):
  continue
 if ms<int(since) or (int(before) and (ms,key)>=(int(before),before_id)):continue
 if not isinstance(paths,list) or not any(isinstance(u,str) and urllib.parse.unquote(u).rstrip('/').casefold()==workspace.casefold() for u in paths):continue
 if os.path.basename(key)==key and os.path.isfile(os.path.join(root,'conversations',key+'.db')):
  items.append(dict(id=key,title=title,updatedAt=ms))
items.sort(key=lambda x:(x['updatedAt'],x['id']),reverse=True)
print(json.dumps(items[:int(limit)]))
`

func wslAgyHistory(ctx context.Context, workspace string, w historyWindow) ([]api.ToolConversation, error) {
	if len(workspace) < 3 || workspace[1] != ':' {
		return nil, nil
	}
	uri := "file:///mnt/" + strings.ToLower(workspace[:1]) + strings.TrimSuffix(filepath.ToSlash(workspace[2:]), "/")
	// WSL 冷启动可能较慢，限制单次读取等待时间，避免阻塞其他来源。
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "wsl.exe", "--exec", "python3", "-I", "-", uri, fmt.Sprint(w.since), fmt.Sprint(w.before), w.beforeID, w.target, fmt.Sprint(historyPageSize+1))
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	cmd.Stdin = strings.NewReader(wslHistoryQuery)
	data, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("无法读取 WSL 会话，请检查默认发行版和 Python 3：%w", err)
	}
	var items []api.ToolConversation
	if err := json.Unmarshal(data, &items); err != nil {
		return nil, err
	}
	for i := range items {
		items[i].Title = conversationTitle(items[i].Title)
	}
	return items, nil
}
