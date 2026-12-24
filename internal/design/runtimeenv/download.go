package runtimeenv

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// httpFetch 用短超时 HTTP 客户端读取小型文本或二进制资源（校验清单与 Node 发行包）。
func httpFetch(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "myagent-runtimeenv")
	client := &http.Client{Timeout: 0}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	// Node 发行包约 30MB，读取上限放宽到 256MB，防止异常响应耗尽内存。
	const limit = 256 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	if err != nil {
		return nil, err
	}
	return body, nil
}

// findChecksum 在 SHASUMS256.txt 文本中查找归档名对应的 64 位十六进制摘要。
func findChecksum(sums, archive string) (string, bool) {
	for _, line := range strings.Split(sums, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) >= 2 && fields[1] == archive && len(fields[0]) == 64 {
			return strings.ToLower(fields[0]), true
		}
	}
	return "", false
}

// extractArchive 解压 zip 或 tar.gz 到目标目录，调用方负责发布与清理。
func extractArchive(ctx context.Context, archivePath, destDir, ext string) error {
	switch ext {
	case "zip":
		return extractZip(ctx, archivePath, destDir)
	case "tar.gz", "tgz":
		return extractTarGz(ctx, archivePath, destDir)
	default:
		return fmt.Errorf("不支持的压缩格式: %s", ext)
	}
}

// extractZip 解压 zip 归档并防止 zip-slip 路径穿越。
func extractZip(ctx context.Context, archivePath, destDir string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return unzipTo(archivePath, destDir)
}

// cleanupStage 尽力删除暂存目录；失败不影响主流程错误。
func (m *Manager) cleanupStage(stage string) {
	if stage == "" {
		return
	}
	if m.host.removeAll != nil {
		_ = m.host.removeAll(stage)
		return
	}
	_ = os.RemoveAll(stage)
}

// stageDir 在指定目录下创建唯一暂存目录。
func (m *Manager) stageDir(base, prefix string) (string, error) {
	if err := m.ensureRoot(base); err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(base, prefix)
	if err != nil {
		return "", err
	}
	return dir, nil
}

// publishDir 把已完成目录原子替换为 target：先把旧的未完成目录改名为备份，
// 再把暂存目录改名为正式目录，成功后删除备份；改名失败则恢复旧目录。
func (m *Manager) publishDir(staged, target string) error {
	var backup string
	if _, err := m.host.stat(target); err == nil {
		backup = fmt.Sprintf("%s.old-%d", target, m.now().UnixNano())
		if err := m.host.rename(target, backup); err != nil {
			return err
		}
	}
	if err := m.host.rename(staged, target); err != nil {
		if backup != "" {
			_ = m.host.rename(backup, target)
		}
		return err
	}
	if backup != "" {
		_ = m.host.removeAll(backup)
	}
	return nil
}

// readDirNames 读取目录项名称；目录不存在时返回空列表。
func readDirNames(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names, nil
}

// 文件修改时间辅助，用于清理陈旧下载临时文件。
func fileModTime(p string) time.Time {
	info, err := os.Stat(p)
	if err != nil {
		return time.Time{}
	}
	return info.ModTime()
}

// cleanStaleParts 清理超过 24 小时的 .part-* 下载残留。
func (m *Manager) cleanStaleParts(dir string, now time.Time) {
	names, err := readDirNames(dir)
	if err != nil {
		return
	}
	for _, name := range names {
		if !strings.HasPrefix(name, downloadPartPrefix) {
			continue
		}
		p := filepath.Join(dir, name)
		if age := now.Sub(fileModTime(p)); age > downloadStaleAfter {
			_ = m.host.removeAll(p)
		}
	}
}
