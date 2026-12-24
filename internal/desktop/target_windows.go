package desktop

import (
	"bytes"
	"errors"
	"fmt"
	"image/png"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"golang.org/x/sys/windows"
)

var sourcePosition = regexp.MustCompile("(?i)(?::|#L)([0-9]+)(?::([0-9]+))?$")

func (b *bridge) handleSliceDetail(w http.ResponseWriter, r *http.Request) {
	if !b.authorizeWindowRequest(w, r) {
		return
	}
	var req struct {
		ListPath   string
		DetailPath string
	}
	if !b.decodeJSONBody(w, r, &req) {
		return
	}
	workspace := b.currentWorkspace()
	base := filepath.Dir(req.ListPath)
	// 清单索引既可写相对路径，也可写 Markdown 链接，守护进程将整个单元格拼在清单目录后。
	cell, err := filepath.Rel(base, req.DetailPath)
	if err != nil || workspace == "" {
		writeJSONError(w, 400, api.ErrInvalidParams, "无法定位委派详情")
		return
	}
	cell = strings.Trim(cell, "`")
	if _, dest, ok := strings.Cut(cell, "]("); ok && strings.HasPrefix(cell, "[") && strings.HasSuffix(dest, ")") {
		cell = strings.TrimSuffix(dest, ")")
	}
	dir := filepath.Join(workspace, "Document")
	rel, err := filepath.Rel(dir, filepath.Join(base, cell))
	if err != nil || !filepath.IsLocal(rel) || !strings.EqualFold(filepath.Ext(rel), ".md") {
		writeJSONError(w, 400, api.ErrInvalidParams, "委派详情路径无效")
		return
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		writeJSONError(w, 404, api.ErrInvalidParams, "无法打开文档目录")
		return
	}
	defer root.Close()
	body, err := root.ReadFile(rel)
	if err != nil {
		writeJSONError(w, 404, api.ErrInvalidParams, "委派详情文件不存在或无法读取")
		return
	}
	writeJSON(w, 200, map[string]string{"text": string(body)})
}

func (b *bridge) handleTarget(w http.ResponseWriter, r *http.Request) {
	if !b.authorizeWindowRequest(w, r) {
		return
	}
	var req struct {
		Target string
		Action string
	}
	if !b.decodeJSONBody(w, r, &req) {
		return
	}
	path, err := b.resolveTarget(strings.TrimSpace(req.Target), req.Action)
	if err != nil {
		writeJSONError(w, 400, api.ErrInvalidParams, err.Error())
		return
	}
	writeJSON(w, 200, map[string]string{"path": path})
}

func (b *bridge) resolveTarget(raw, action string) (string, error) {
	if action != "open" && action != "copy" && action != "reveal" {
		return "", errors.New("未知链接操作")
	}
	if raw == "" || strings.ContainsAny(raw, "\r\n\x00") {
		return "", errors.New("链接无效")
	}
	if u, err := url.Parse(raw); err == nil {
		switch u.Scheme {
		case "http", "https", "mailto":
			if u.Host == "" && u.Scheme != "mailto" {
				return "", errors.New("网址缺少主机名")
			}
			if action == "copy" {
				return raw, nil
			}
			if action != "open" {
				return "", errors.New("网址没有本地目录")
			}
			return raw, shellOpen(raw)
		case "file":
			if u.Host != "" && !strings.EqualFold(u.Host, "localhost") {
				return "", errors.New("不支持远程文件链接")
			}
			raw = u.EscapedPath()
			if u.Fragment != "" {
				raw += "#" + u.Fragment
			}
		}
	}
	pos := sourcePosition.FindStringSubmatch(raw)
	if pos != nil {
		raw = strings.TrimSuffix(raw, pos[0])
	}
	if decoded, err := url.PathUnescape(raw); err == nil {
		raw = decoded
	}
	path := filepath.FromSlash(raw)
	if len(path) >= 4 && path[0] == '\\' && path[2] == ':' && path[3] == '\\' {
		path = path[1:]
	}
	if path == "" || strings.HasPrefix(path, "\\") || strings.Contains(strings.TrimPrefix(path, filepath.VolumeName(path)), ":") {
		return "", errors.New("不支持此路径或协议")
	}
	if !filepath.IsAbs(path) {
		root := b.currentWorkspace()
		if root == "" || filepath.VolumeName(path) != "" {
			return "", errors.New("无法确定工作目录")
		}
		path = filepath.Join(root, path)
	}
	path = filepath.Clean(path)
	if action == "copy" {
		return path, nil
	}
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("文件或目录不存在：%s", path)
	}
	if err != nil {
		return "", fmt.Errorf("文件或目录无法访问：%w", err)
	}
	if info.IsDir() {
		return path, openInExplorer(path)
	}
	if action == "reveal" {
		return path, openInExplorer(filepath.Dir(path))
	}
	if pos != nil {
		dest := path + ":" + pos[1]
		if pos[2] != "" {
			dest += ":" + pos[2]
		}
		return path, launchCode("--goto", dest)
	}
	// 仅向系统关联程序交付文档和媒体，脚本、快捷方式及未知扩展名只允许定位。
	switch strings.ToLower(filepath.Ext(path)) {
	case ".md", ".markdown", ".txt", ".log", ".json", ".yaml", ".yml", ".xml", ".csv", ".pdf", ".doc", ".docx", ".xls", ".xlsx", ".ppt", ".pptx", ".rtf", ".odt", ".ods", ".odp", ".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp", ".svg", ".mp3", ".mp4", ".wav", ".mov", ".html", ".htm", ".zip":
		return path, shellOpen(path)
	case ".go", ".rs", ".py", ".js", ".jsx", ".ts", ".tsx", ".vue", ".css", ".cs", ".c", ".cpp", ".h", ".java", ".sql", ".toml":
		return path, launchCode(path)
	}
	return "", errors.New("不直接启动此类型文件，请右键打开所在目录")
}

func shellOpen(target string) error {
	p, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	return windows.ShellExecute(0, windows.StringToUTF16Ptr("open"), p, nil, nil, windows.SW_SHOWNORMAL)
}

func (b *bridge) handlePasteImage(w http.ResponseWriter, r *http.Request) {
	if !b.authorizeWindowRequest(w, r) {
		return
	}
	// 单次剪贴板上传限制为 32 MiB，避免大图耗尽宿主内存。
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 32<<20))
	if err != nil {
		writeJSONError(w, 400, api.ErrInvalidParams, "图片读取失败或超过 32 MiB")
		return
	}
	if _, err = png.DecodeConfig(bytes.NewReader(data)); err != nil {
		writeJSONError(w, 400, api.ErrInvalidParams, "无效的 PNG 图片")
		return
	}
	f, err := os.CreateTemp("", "myagent-paste-*.png")
	if err == nil {
		_, err = f.Write(data)
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			_ = os.Remove(f.Name())
		}
	}
	if err != nil {
		writeJSONError(w, 500, api.ErrInternal, err.Error())
		return
	}
	writeJSON(w, 200, map[string]string{"path": f.Name()})
}
