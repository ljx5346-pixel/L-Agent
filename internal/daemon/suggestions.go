package daemon

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
	"github.com/ljx5346-pixel/L-Agent/internal/skills"
)

func (s *sessionService) suggestions(ctx context.Context, _ *rpc.Conn, p api.SessionSuggestionsParams) ([]api.SessionSuggestion, error) {
	row, err := s.d.sessions.Get(ctx, p.ID)
	if err != nil {
		return nil, mapStoreError(err)
	}
	query := strings.ToLower(filepath.ToSlash(p.Query))
	items := []api.SessionSuggestion{}
	switch p.Trigger {
	case "/":
		for _, sk := range skills.NewLoader(row.WorkspacePath, "").List() {
			if strings.Contains(strings.ToLower(sk.Name+" "+sk.Description), query) {
				items = append(items, api.SessionSuggestion{Name: sk.Name, Description: sk.Description})
			}
		}
	case "@":
		err = filepath.WalkDir(row.WorkspacePath, func(path string, entry fs.DirEntry, err error) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if path == row.WorkspacePath {
				return err
			}
			// 子目录无权限时仍保留工作区内其他可读文件。
			if err != nil {
				return nil
			}
			if entry.IsDir() {
				switch entry.Name() {
				case ".git", "node_modules", ".venv", "__pycache__", ".next":
					return filepath.SkipDir
				}
				return nil
			}
			rel, err := filepath.Rel(row.WorkspacePath, path)
			name := filepath.ToSlash(rel)
			if err == nil && entry.Type().IsRegular() && strings.Contains(strings.ToLower(name), query) {
				items = append(items, api.SessionSuggestion{Name: name})
				// 只返回首批候选，缩小关键词后重新检索，避免大仓库全量传输。
				if len(items) >= 80 {
					return filepath.SkipAll
				}
			}
			return nil
		})
		if err != nil {
			return nil, rpc.InternalError(err.Error())
		}
	default:
		return nil, rpc.InvalidParams("仅支持 / 和 @")
	}
	return items, nil
}

func composerPrompt(loader *skills.Loader, input string) (string, error) {
	var prompt string
	if strings.Contains(input, "@") {
		prompt = "\n\n用户消息中 @路径 或 @\"路径\" 表示文件引用。绝对路径直接使用，相对路径以当前工作目录为基准。请用 read 工具读取所引用的文件后再回答。邮箱地址不属于引用。"
	}
	input = strings.TrimSpace(input)
	if !strings.HasPrefix(input, "/") {
		return prompt, nil
	}
	name := strings.Fields(input)[0][1:]
	body, err := loader.LoadContent(name)
	// 未命中技能的斜杠文本可能是绝对路径，保留为普通消息。
	if errors.Is(err, skills.ErrSkillNotFound) {
		return prompt, nil
	}
	if err != nil {
		return "", err
	}
	return prompt + "\n\n## 用户本轮调用的技能 /" + name + "\n按以下技能正文执行，命令后的文本为用户参数。\n" + body, nil
}
