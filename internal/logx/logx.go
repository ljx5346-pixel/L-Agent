// Package logx 提供按天切分、保留 14 天的 slog JSON 日志。
package logx

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// retention 是日志保留天数。
const retention = 14

// Options 描述一个日志器。
type Options struct {
	Dir    string
	Prefix string // 文件名前缀：daemon、tui
	// WithPID 为 true 时文件名追加进程号，用于同时存在多个进程的 TUI。
	WithPID bool
	Level   slog.Level
}

// New 创建日志器，并清理超过保留期的日志。返回的 Closer 关闭当前日志文件。
func New(o Options) (*slog.Logger, io.Closer, error) {
	if err := os.MkdirAll(o.Dir, 0o700); err != nil {
		return nil, nil, err
	}
	w := &dayWriter{opts: o, now: time.Now}
	if err := w.rotate(w.now()); err != nil {
		return nil, nil, err
	}
	w.cleanup()
	h := slog.NewJSONHandler(w, &slog.HandlerOptions{Level: o.Level})
	return slog.New(h), w, nil
}

// ParseLevel 把配置中的级别名转为 slog.Level，无法识别时返回 info。
func ParseLevel(s string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	}
	return slog.LevelInfo
}

// dayWriter 在每次写入时检查日期，跨天后切换到新文件。
type dayWriter struct {
	opts Options
	now  func() time.Time

	mu   sync.Mutex
	day  string
	file *os.File
}

func (w *dayWriter) fileName(t time.Time) string {
	name := w.opts.Prefix + "-" + t.Format("20060102")
	if w.opts.WithPID {
		name += fmt.Sprintf("-%d", os.Getpid())
	}
	return name + ".log"
}

func (w *dayWriter) rotate(t time.Time) error {
	f, err := os.OpenFile(filepath.Join(w.opts.Dir, w.fileName(t)), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if w.file != nil {
		_ = w.file.Close()
	}
	w.file = f
	w.day = t.Format("20060102")
	return nil
}

func (w *dayWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if t := w.now(); t.Format("20060102") != w.day {
		// 切换失败时继续写旧文件，避免丢日志。
		if err := w.rotate(t); err == nil {
			go w.cleanup()
		}
	}
	return w.file.Write(p)
}

func (w *dayWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.file.Close()
}

// cleanup 删除目录中修改时间早于保留期的 .log 文件，不区分前缀，daemon 与 tui 日志共用同一期限。
func (w *dayWriter) cleanup() {
	entries, err := os.ReadDir(w.opts.Dir)
	if err != nil {
		return
	}
	cutoff := w.now().AddDate(0, 0, -retention)
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".log") {
			continue
		}
		if info, err := e.Info(); err == nil && info.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(w.opts.Dir, e.Name()))
		}
	}
}
