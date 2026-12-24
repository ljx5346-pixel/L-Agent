package runtimeenv

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/paths"
)

// hostFuncs 抽象进程探测、文件与环境访问，默认指向真实系统，供替换实现注入。
type hostFuncs struct {
	goos       func() string
	home       func() (string, error)
	dataHome   func() string
	getenv     func(string) string
	lookPath   func(string) (string, error)
	run        func(ctx context.Context, name string, args ...string) (string, error)
	runWithEnv func(ctx context.Context, name string, args []string, dir string, env []string) (string, error)
	stat       func(string) (os.FileInfo, error)
	readFile   func(string) ([]byte, error)
	writeFile  func(string, []byte, os.FileMode) error
	rename     func(string, string) error
	mkdirAll   func(string, os.FileMode) error
	removeAll  func(string) error
	fetch      func(ctx context.Context, url string) ([]byte, error)
	now        func() time.Time
}

// defaultHost 返回绑定真实操作系统与网络的 hostFuncs。
func defaultHost() hostFuncs {
	return hostFuncs{
		goos:       func() string { return runtime.GOOS },
		home:       os.UserHomeDir,
		dataHome:   paths.Home,
		getenv:     os.Getenv,
		lookPath:   defaultLookPath,
		run:        runCommand,
		runWithEnv: runCommandIn,
		stat:       os.Stat,
		readFile:   os.ReadFile,
		writeFile:  os.WriteFile,
		rename:     os.Rename,
		mkdirAll:   os.MkdirAll,
		removeAll:  os.RemoveAll,
		fetch:      httpFetch,
		now:        time.Now,
	}
}

// defaultLookPath 使用系统 PATH 查找可执行文件。
func defaultLookPath(name string) (string, error) {
	return exec.LookPath(name)
}

// errWithOutput 把命令 stderr 摘要附在底层错误上，便于直接展示诊断。
func errWithOutput(err error, output string) error {
	if output == "" {
		return err
	}
	return &outputError{err: err, output: output}
}

type outputError struct {
	err    error
	output string
}

func (e *outputError) Error() string { return e.err.Error() + ": " + e.output }
func (e *outputError) Unwrap() error { return e.err }

// runCommand 执行命令并返回输出；失败时把 stderr 摘要带进错误。
func runCommand(ctx context.Context, name string, args ...string) (string, error) {
	return runCommandIn(ctx, name, args, "", nil)
}

// runCommandIn 在指定工作目录与环境下执行命令。
// Windows 上经 Job Object 托管，取消或超时会终止整棵子进程树。
func runCommandIn(ctx context.Context, name string, args []string, dir string, env []string) (string, error) {
	out, err := runProcess(ctx, name, args, dir, env)
	text := trimOutputTail(string(out))
	if err != nil {
		if text != "" {
			return "", errWithOutput(err, text)
		}
		return "", err
	}
	return text, nil
}

// trimOutputTail 只保留输出末尾一段，避免把整段构建日志塞进错误字符串。
func trimOutputTail(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 800 {
		s = s[len(s)-800:]
	}
	return s
}

// nodeProbeCache 缓存本机 Node 探测结果，避免每次准备都重复拉起 node --version。
type nodeProbeCache struct {
	mu      sync.Mutex
	ttl     time.Duration
	entries map[string]probeEntry
}

type probeEntry struct {
	at    time.Time
	value nodeInstall
}

func newProbeCache(ttl time.Duration) *nodeProbeCache {
	return &nodeProbeCache{ttl: ttl, entries: make(map[string]probeEntry)}
}

func (c *nodeProbeCache) get(key string, now time.Time) (nodeInstall, bool) {
	if c == nil {
		return nodeInstall{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok || now.Sub(e.at) > c.ttl {
		delete(c.entries, key)
		return nodeInstall{}, false
	}
	return e.value, true
}

func (c *nodeProbeCache) put(key string, v nodeInstall, now time.Time) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.entries[key] = probeEntry{at: now, value: v}
	c.mu.Unlock()
}

// keyLocker 把同一缓存键的准备串行化，不同键互不阻塞。
type keyLocker struct {
	mu    sync.Mutex
	locks map[string]*keyLock
}

type keyLock struct {
	ch   chan struct{}
	refs int
}

func newKeyLocker() *keyLocker { return &keyLocker{locks: make(map[string]*keyLock)} }

// lock 获取键锁并返回释放函数；等待期间响应上下文取消。
func (l *keyLocker) lock(ctx context.Context, key string) (func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}
	l.mu.Lock()
	kl, ok := l.locks[key]
	if !ok {
		kl = &keyLock{ch: make(chan struct{}, 1)}
		kl.ch <- struct{}{}
		l.locks[key] = kl
	}
	kl.refs++
	l.mu.Unlock()

	select {
	case <-kl.ch:
		return func() {
			kl.ch <- struct{}{}
			l.release(key, kl)
		}, nil
	case <-ctx.Done():
		l.release(key, kl)
		return nil, ctx.Err()
	}
}

func (l *keyLocker) release(key string, kl *keyLock) {
	l.mu.Lock()
	kl.refs--
	if kl.refs <= 0 {
		delete(l.locks, key)
	}
	l.mu.Unlock()
}

// findExecutable 在若干目录中按候选名查找可执行文件。
func findExecutable(dirs []string, names []string) (string, bool) {
	for _, d := range dirs {
		if d == "" {
			continue
		}
		for _, n := range names {
			p := filepath.Join(d, n)
			if info, err := os.Stat(p); err == nil && !info.IsDir() {
				return p, true
			}
		}
	}
	return "", false
}

// sortedKeys 返回 map 的键排序结果，保证环境变量拼接顺序稳定。
func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// pathListSeparator 返回当前平台 PATH 分隔符。
func pathListSeparator() string {
	if runtime.GOOS == "windows" {
		return ";"
	}
	return ":"
}
