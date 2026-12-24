package term

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Manager 并发安全地按工作目录托管多个 ConPTY 伪终端实例。
type Manager struct {
	scrollbackBytes int
	onOutput        func(termID, workspacePath string, data []byte, seq int64)
	onStatus        func(termID, workspacePath, status string, exitCode int, errMsg string)

	mu        sync.RWMutex
	closed    bool
	instances map[string]*instance
}

// NewManager 创建终端管理器。
func NewManager(cfg ManagerConfig) *Manager {
	sb := cfg.ScrollbackBytes
	if sb <= 0 {
		sb = DefaultScrollbackBytes
	}
	return &Manager{
		scrollbackBytes: sb,
		onOutput:        cfg.OnOutput,
		onStatus:        cfg.OnStatus,
		instances:       make(map[string]*instance),
	}
}

// Create 在指定工作目录启动一个新的 ConPTY 终端实例并返回其初始快照。
func (m *Manager) Create(opts CreateOptions) (Info, error) {
	m.mu.RLock()
	if m.closed {
		m.mu.RUnlock()
		return Info{}, ErrClosed
	}
	m.mu.RUnlock()

	cmdName := strings.TrimSpace(opts.Command)
	if cmdName == "" {
		return Info{}, fmt.Errorf("%w: 启动命令不能为空", ErrStartFailed)
	}

	ws, err := resolveWorkspaceDir(opts.WorkspacePath)
	if err != nil {
		return Info{}, err
	}

	cols, rows, err := validateDims(opts.Cols, opts.Rows, true)
	if err != nil {
		return Info{}, err
	}

	title := strings.TrimSpace(opts.Title)
	if title == "" {
		if opts.PresetID != "" {
			title = opts.PresetID
		} else {
			title = filepath.Base(cmdName)
		}
	}

	args := slices.Clone(opts.Args)
	env := maps.Clone(opts.Env)

	pty, err := startPTY(ws, cmdName, args, env, cols, rows)
	if err != nil {
		return Info{}, err
	}

	id := newTermID()
	readDone := make(chan struct{})
	waitDone := make(chan struct{})

	inst := &instance{
		id:            id,
		workspacePath: ws,
		presetID:      opts.PresetID,
		title:         title,
		command:       cmdName,
		args:          args,
		env:           env,
		cols:          cols,
		rows:          rows,
		status:        StatusRunning,
		exitCode:      -1,
		startedAt:     time.Now().UnixMilli(),
		ring:          newRingBuffer(m.scrollbackBytes),
		onOutput:      m.onOutput,
		onStatus:      m.onStatus,
		pty:           pty,
		readDone:      readDone,
		waitDone:      waitDone,
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		pty.terminate()
		pty.closeConPTY()
		pty.closeWriters()
		pty.closeHandles()
		return Info{}, ErrClosed
	}
	m.instances[id] = inst
	info := inst.infoLocked()
	m.mu.Unlock()

	go inst.readLoop(pty, readDone)
	go inst.waitLoop(pty, readDone, waitDone)
	return info, nil
}

// List 返回指定工作目录下的终端实例；workspacePath 为空时返回全部工作目录的实例。
func (m *Manager) List(workspacePath string) []Info {
	var filter string
	if strings.TrimSpace(workspacePath) != "" {
		filter = normalizePathOnly(workspacePath)
	}

	m.mu.RLock()
	items := make([]*instance, 0, len(m.instances))
	for _, inst := range m.instances {
		if filter != "" && !strings.EqualFold(inst.workspacePath, filter) {
			continue
		}
		items = append(items, inst)
	}
	m.mu.RUnlock()

	out := make([]Info, 0, len(items))
	for _, inst := range items {
		out = append(out, inst.info())
	}
	slices.SortFunc(out, func(a, b Info) int {
		if a.StartedAt != b.StartedAt {
			if a.StartedAt < b.StartedAt {
				return -1
			}
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out
}

// Get 返回指定终端实例的只读信息快照。
func (m *Manager) Get(id string) (Info, error) {
	inst, err := m.lookup(id)
	if err != nil {
		return Info{}, err
	}
	return inst.info(), nil
}

// Write 向指定终端的输入管道写入原始字节（UTF-8 或 VT 控制序列）。
func (m *Manager) Write(id string, data []byte) error {
	inst, err := m.lookup(id)
	if err != nil {
		return err
	}
	return inst.write(data)
}

// Resize 校验行列范围后调整指定终端的伪终端尺寸。
func (m *Manager) Resize(id string, cols, rows int) error {
	c, r, err := validateDims(cols, rows, false)
	if err != nil {
		return err
	}
	inst, err := m.lookup(id)
	if err != nil {
		return err
	}
	return inst.resize(c, r)
}

// Close 显式关闭指定终端的 ConPTY、终止整棵进程树并从管理器移除。
func (m *Manager) Close(id string) error {
	m.mu.Lock()
	inst, ok := m.instances[id]
	if !ok {
		m.mu.Unlock()
		return ErrNotFound
	}
	delete(m.instances, id)
	m.mu.Unlock()

	return inst.close(true)
}

// Restart 在同一终端实例 ID 下重启进程（若原进程仍在运行则先终止），并清空旧输出缓冲。
func (m *Manager) Restart(id string) (Info, error) {
	m.mu.RLock()
	if m.closed {
		m.mu.RUnlock()
		return Info{}, ErrClosed
	}
	inst, ok := m.instances[id]
	m.mu.RUnlock()
	if !ok {
		return Info{}, ErrNotFound
	}
	return inst.restart()
}

// Snapshot 返回指定终端的当前元数据及序号大于 afterSeq 的历史缓冲输出。
func (m *Manager) Snapshot(id string, afterSeq int64) (SnapshotResult, error) {
	inst, err := m.lookup(id)
	if err != nil {
		return SnapshotResult{}, err
	}
	return inst.snapshot(afterSeq), nil
}

// CloseAll 关闭全部托管终端并终止所有子进程树；调用后管理器不可再创建或重启终端。
func (m *Manager) CloseAll() error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	items := make([]*instance, 0, len(m.instances))
	for id, inst := range m.instances {
		items = append(items, inst)
		delete(m.instances, id)
	}
	m.mu.Unlock()

	var (
		wg       sync.WaitGroup
		errMu    sync.Mutex
		firstErr error
	)
	for _, inst := range items {
		wg.Add(1)
		go func(target *instance) {
			defer wg.Done()
			if err := target.close(true); err != nil {
				errMu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				errMu.Unlock()
			}
		}(inst)
	}
	wg.Wait()
	return firstErr
}

func (m *Manager) lookup(id string) (*instance, error) {
	m.mu.RLock()
	inst, ok := m.instances[id]
	m.mu.RUnlock()
	if !ok {
		return nil, ErrNotFound
	}
	return inst, nil
}

type instance struct {
	id            string
	workspacePath string
	presetID      string
	title         string
	command       string
	args          []string
	env           map[string]string

	onOutput func(termID, workspacePath string, data []byte, seq int64)
	onStatus func(termID, workspacePath, status string, exitCode int, errMsg string)

	// opMu 串行化 Close 与 Restart，避免重建与销毁并发交错。
	opMu sync.Mutex

	mu        sync.Mutex
	cols      int
	rows      int
	status    string
	exitCode  int
	errMsg    string
	startedAt int64
	exitedAt  int64
	closed    bool
	ring      *ringBuffer
	pty       *ptySession
	readDone  chan struct{}
	waitDone  chan struct{}
}

func (inst *instance) info() Info {
	inst.mu.Lock()
	defer inst.mu.Unlock()
	return inst.infoLocked()
}

func (inst *instance) infoLocked() Info {
	return Info{
		ID:            inst.id,
		WorkspacePath: inst.workspacePath,
		PresetID:      inst.presetID,
		Title:         inst.title,
		Command:       inst.command,
		Args:          slices.Clone(inst.args),
		Env:           maps.Clone(inst.env),
		Cols:          inst.cols,
		Rows:          inst.rows,
		Status:        inst.status,
		ExitCode:      inst.exitCode,
		Error:         inst.errMsg,
		Seq:           inst.ring.lastSeq,
		StartedAt:     inst.startedAt,
		ExitedAt:      inst.exitedAt,
	}
}

func (inst *instance) snapshot(afterSeq int64) SnapshotResult {
	inst.mu.Lock()
	defer inst.mu.Unlock()
	data, _ := inst.ring.read(afterSeq)
	return SnapshotResult{
		Info: inst.infoLocked(),
		Data: data,
	}
}

func (inst *instance) write(data []byte) error {
	inst.mu.Lock()
	if inst.closed || inst.status != StatusRunning || inst.pty == nil {
		inst.mu.Unlock()
		return ErrClosed
	}
	pty := inst.pty
	if !pty.beginWrite() {
		inst.mu.Unlock()
		return ErrClosed
	}
	inst.mu.Unlock()

	defer pty.endWrite()
	if len(data) == 0 {
		return nil
	}
	return pty.write(data)
}

func (inst *instance) resize(cols, rows int) error {
	inst.mu.Lock()
	if inst.closed || inst.status != StatusRunning || inst.pty == nil {
		inst.mu.Unlock()
		return ErrClosed
	}
	pty := inst.pty
	inst.mu.Unlock()

	if err := pty.resize(cols, rows); err != nil {
		return err
	}

	inst.mu.Lock()
	if !inst.closed && inst.pty == pty {
		inst.cols = cols
		inst.rows = rows
	}
	inst.mu.Unlock()
	return nil
}

func (inst *instance) close(emitClosed bool) error {
	inst.opMu.Lock()
	defer inst.opMu.Unlock()

	inst.mu.Lock()
	if inst.closed {
		inst.mu.Unlock()
		return nil
	}
	inst.closed = true
	pty := inst.pty
	readDone := inst.readDone
	waitDone := inst.waitDone
	if inst.status == StatusRunning {
		inst.status = StatusClosed
		inst.exitedAt = time.Now().UnixMilli()
	} else if emitClosed {
		inst.status = StatusClosed
	}
	exitCode := inst.exitCode
	onStatus := inst.onStatus
	id := inst.id
	ws := inst.workspacePath
	inst.mu.Unlock()

	stopAndWaitPTY(pty, readDone, waitDone)

	if emitClosed && onStatus != nil {
		onStatus(id, ws, StatusClosed, exitCode, "")
	}
	return nil
}

func (inst *instance) restart() (Info, error) {
	inst.opMu.Lock()
	defer inst.opMu.Unlock()

	inst.mu.Lock()
	if inst.closed {
		inst.mu.Unlock()
		return Info{}, ErrClosed
	}
	oldPTY := inst.pty
	oldReadDone := inst.readDone
	oldWaitDone := inst.waitDone
	ws := inst.workspacePath
	cmdName := inst.command
	args := slices.Clone(inst.args)
	env := maps.Clone(inst.env)
	cols := inst.cols
	rows := inst.rows
	inst.mu.Unlock()

	stopAndWaitPTY(oldPTY, oldReadDone, oldWaitDone)

	newPTY, err := startPTY(ws, cmdName, args, env, cols, rows)

	inst.mu.Lock()
	if inst.closed {
		inst.mu.Unlock()
		if newPTY != nil {
			newPTY.terminate()
			newPTY.closeConPTY()
			newPTY.closeWriters()
			newPTY.closeHandles()
		}
		return Info{}, ErrClosed
	}
	if err != nil {
		inst.pty = nil
		inst.readDone = nil
		inst.waitDone = nil
		inst.status = StatusFailed
		inst.exitCode = -1
		inst.errMsg = err.Error()
		inst.exitedAt = time.Now().UnixMilli()
		onStatus := inst.onStatus
		id := inst.id
		wsPath := inst.workspacePath
		errMsg := inst.errMsg
		inst.mu.Unlock()
		if onStatus != nil {
			onStatus(id, wsPath, StatusFailed, -1, errMsg)
		}
		return Info{}, err
	}

	inst.ring.clear()
	readDone := make(chan struct{})
	waitDone := make(chan struct{})
	inst.pty = newPTY
	inst.readDone = readDone
	inst.waitDone = waitDone
	inst.status = StatusRunning
	inst.exitCode = -1
	inst.errMsg = ""
	inst.startedAt = time.Now().UnixMilli()
	inst.exitedAt = 0
	info := inst.infoLocked()
	onStatus := inst.onStatus
	inst.mu.Unlock()

	if onStatus != nil {
		onStatus(info.ID, info.WorkspacePath, StatusRunning, -1, "")
	}
	go inst.readLoop(newPTY, readDone)
	go inst.waitLoop(newPTY, readDone, waitDone)
	return info, nil
}

func (inst *instance) readLoop(pty *ptySession, readDone chan struct{}) {
	defer close(readDone)
	buf := make([]byte, readChunkBytes+utf8.UTFMax-1)
	pending := 0
	for {
		n, err := pty.read(buf[pending : pending+readChunkBytes])
		n += pending
		end := n
		// ConPTY 可能在 UTF-8 字符中间分块，分别编码成 JSON 会把半个字符替换成多个占位符。
		if err == nil && n > 0 {
			start := n - 1
			for start > 0 && n-start < utf8.UTFMax && !utf8.RuneStart(buf[start]) {
				start--
			}
			if !utf8.FullRune(buf[start:n]) {
				n = start
			}
		}
		if n > 0 {
			inst.mu.Lock()
			seq := inst.ring.append(buf[:n])
			onOutput := inst.onOutput
			id := inst.id
			ws := inst.workspacePath
			inst.mu.Unlock()

			if onOutput != nil {
				chunk := make([]byte, n)
				copy(chunk, buf[:n])
				onOutput(id, ws, chunk, seq)
			}
		}
		if err != nil {
			return
		}
		pending = copy(buf, buf[n:end])
	}
}

func (inst *instance) waitLoop(pty *ptySession, readDone, waitDone chan struct{}) {
	defer close(waitDone)

	exitCode, waitErr := pty.wait()
	// 子进程退出后立即关闭 ConPTY，促使 conhost 刷空并关闭输出管道写端，使 readLoop 正常结束。
	pty.closeConPTY()
	<-readDone
	pty.closeWriters()
	pty.closeHandles()

	inst.mu.Lock()
	notify := !inst.closed && inst.pty == pty && inst.status == StatusRunning
	var (
		onStatus func(termID, workspacePath, status string, exitCode int, errMsg string)
		id       string
		ws       string
		errMsg   string
	)
	if notify {
		inst.status = StatusExited
		inst.exitCode = exitCode
		inst.exitedAt = time.Now().UnixMilli()
		if waitErr != nil {
			inst.errMsg = waitErr.Error()
		}
		onStatus = inst.onStatus
		id = inst.id
		ws = inst.workspacePath
		errMsg = inst.errMsg
	}
	inst.mu.Unlock()

	if notify && onStatus != nil {
		onStatus(id, ws, StatusExited, exitCode, errMsg)
	}
}

// stopAndWaitPTY 终止活动子进程并等待读写协程与句柄彻底收尾。
func stopAndWaitPTY(pty *ptySession, readDone, waitDone chan struct{}) {
	if pty != nil {
		pty.terminate()
		pty.closeConPTY()
		pty.closeWriters()
	}
	if readDone != nil {
		<-readDone
	}
	if waitDone != nil {
		<-waitDone
	}
	if pty != nil {
		pty.closeHandles()
	}
}

func validateDims(cols, rows int, allowZero bool) (int, int, error) {
	if allowZero {
		if cols == 0 {
			cols = DefaultCols
		}
		if rows == 0 {
			rows = DefaultRows
		}
	}
	if cols < 1 || cols > maxTerminalDim || rows < 1 || rows > maxTerminalDim {
		return 0, 0, fmt.Errorf("%w: cols=%d rows=%d", ErrInvalidSize, cols, rows)
	}
	return cols, rows, nil
}

func resolveWorkspaceDir(path string) (string, error) {
	raw := strings.TrimSpace(path)
	if raw == "" {
		wd, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("%w: 获取当前目录失败: %v", ErrStartFailed, err)
		}
		raw = wd
	}
	p := normalizePathOnly(raw)
	info, err := os.Stat(p)
	if err != nil || !info.IsDir() {
		return "", fmt.Errorf("%w: 工作目录不存在或不是目录: %s", ErrStartFailed, p)
	}
	return p, nil
}

// normalizePathOnly 与 store.NormalizePath 保持相同的 Windows 路径归一化规则。
func normalizePathOnly(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		return filepath.Clean(path)
	}
	p := filepath.Clean(abs)
	if len(p) >= 2 && p[1] == ':' {
		p = strings.ToUpper(p[:1]) + p[1:]
	}
	if len(p) > 3 {
		p = strings.TrimRight(p, `\/`)
	}
	return p
}

func newTermID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "term-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	return "term-" + hex.EncodeToString(b[:])
}
