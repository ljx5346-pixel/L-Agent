package session

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/paths"
)

var (
	// ErrInvalidSessionID 表示会话 ID 为空或包含非法路径字符。
	ErrInvalidSessionID = errors.New("session: 非法会话 ID")
	// ErrLogClosed 表示会话日志已关闭，无法继续写入。
	ErrLogClosed = errors.New("session: 日志已关闭")
	// ErrInvalidForkSeq 表示分叉序号超出有效事件范围。
	ErrInvalidForkSeq = errors.New("session: 非法分叉序号")
)

// SessionsDir 返回默认的会话日志目录（<MYAGENT_HOME>/sessions）。
func SessionsDir() string {
	return filepath.Join(paths.Home(), "sessions")
}

// Log 管理单个会话的只追加 JSONL 日志文件，所有公开方法并发安全。
type Log struct {
	mu      sync.RWMutex
	id      string
	dir     string
	path    string
	file    *os.File
	events  []Event
	nextSeq int64
	meta    SessionMeta
	todos   []TodoItem
	closed  bool
}

// Create 在默认会话目录中创建新会话日志并写入首条 session.meta 事件。
func Create(id string, meta SessionMeta) (*Log, error) {
	return CreateInDir(SessionsDir(), id, meta)
}

// CreateInDir 在指定目录中创建新会话日志并写入首条 session.meta 事件。
func CreateInDir(dir, id string, meta SessionMeta) (*Log, error) {
	if err := validateSessionID(id); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("session: 创建会话目录 %s 失败: %w", dir, err)
	}

	logPath := filepath.Join(dir, id+".jsonl")
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("session: 创建会话日志 %s 失败: %w", logPath, err)
	}

	if meta.SessionID == "" {
		meta.SessionID = id
	}

	l := &Log{
		id:      id,
		dir:     dir,
		path:    logPath,
		file:    f,
		nextSeq: 1,
		meta:    meta,
	}
	if _, err := l.Append(EventSessionMeta, meta); err != nil {
		_ = f.Close()
		_ = os.Remove(logPath)
		return nil, err
	}
	return l, nil
}

// FirstInput 只读日志开头，避免为列表标题重放整份日志或触发尾行修复。
func FirstInput(id string) string {
	if validateSessionID(id) != nil {
		return ""
	}
	f, err := os.Open(filepath.Join(SessionsDir(), id+".jsonl"))
	if err != nil {
		return ""
	}
	defer f.Close()

	// 普通会话在 session.meta 后紧接 turn.start，超长输入或缺失日志时允许列表回退到时间。
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		var event Event
		if json.Unmarshal(scanner.Bytes(), &event) != nil {
			return ""
		}
		if event.Type == EventSessionMeta {
			continue
		}
		var start TurnStart
		if event.Type == EventTurnStart && event.DecodeData(&start) == nil {
			return start.Input
		}
		break
	}
	return ""
}

// Open 打开默认会话目录中已有会话日志，重放事件恢复 nextSeq 与待办，自动忽略末尾残缺行。
func Open(id string) (*Log, error) {
	return OpenInDir(SessionsDir(), id)
}

// OpenInDir 打开指定目录中的已有会话日志，重放事件恢复 nextSeq 与待办，自动忽略末尾残缺行。
func OpenInDir(dir, id string) (*Log, error) {
	if err := validateSessionID(id); err != nil {
		return nil, err
	}
	logPath := filepath.Join(dir, id+".jsonl")
	f, err := os.OpenFile(logPath, os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("session: 打开会话日志 %s 失败: %w", logPath, err)
	}

	events, validEndOffset, truncatedTail, err := readEventsRecover(f)
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("session: 恢复会话日志 %s 失败: %w", logPath, err)
	}

	// 若末尾存在异常退出导致的残缺行，截断回最后一个完整换行处，避免后续追加拼接出坏行。
	if truncatedTail {
		if err := f.Truncate(validEndOffset); err != nil {
			_ = f.Close()
			return nil, fmt.Errorf("session: 清理末尾残缺行失败: %w", err)
		}
		if err := f.Sync(); err != nil {
			_ = f.Close()
			return nil, fmt.Errorf("session: 同步清理后的日志失败: %w", err)
		}
	}

	if _, err := f.Seek(0, io.SeekEnd); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("session: 定位日志末尾失败: %w", err)
	}

	// 若最后一行有效记录未以换行结尾，补写换行以确保后续追加独立成行。
	if validEndOffset > 0 && !truncatedTail {
		if endsWithNewline, err := fileEndsWithNewline(f, validEndOffset); err == nil && !endsWithNewline {
			if _, err := f.Write([]byte{'\n'}); err != nil {
				_ = f.Close()
				return nil, fmt.Errorf("session: 补写换行失败: %w", err)
			}
			if err := f.Sync(); err != nil {
				_ = f.Close()
				return nil, fmt.Errorf("session: 同步换行失败: %w", err)
			}
		}
	}

	l := &Log{
		id:      id,
		dir:     dir,
		path:    logPath,
		file:    f,
		events:  events,
		nextSeq: 1,
	}
	l.rebuildStateLocked()
	return l, nil
}

// Append 追加一条事件并立即刷盘（Sync），返回已分配单调递增序号的事件。
func (l *Log) Append(eventType string, data any) (Event, error) {
	if strings.TrimSpace(eventType) == "" {
		return Event{}, errors.New("session: 事件类型不能为空")
	}

	rawData, err := marshalEventData(data)
	if err != nil {
		return Event{}, err
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	if l.closed || l.file == nil {
		return Event{}, ErrLogClosed
	}

	ev := Event{
		Seq:  l.nextSeq,
		TS:   time.Now().UnixMilli(),
		Type: eventType,
		Data: rawData,
	}
	line, err := json.Marshal(ev)
	if err != nil {
		return Event{}, fmt.Errorf("session: 编码事件失败: %w", err)
	}
	line = append(line, '\n')

	if _, err := l.file.Write(line); err != nil {
		return Event{}, fmt.Errorf("session: 写入事件日志失败: %w", err)
	}
	if err := l.file.Sync(); err != nil {
		return Event{}, fmt.Errorf("session: 刷新事件日志失败: %w", err)
	}

	l.events = append(l.events, cloneEvent(ev))
	l.nextSeq++
	l.applyEventStateLocked(ev)

	return cloneEvent(ev), nil
}

// Events 返回序号严格大于 afterSeq 的事件副本列表；afterSeq <= 0 时返回全部事件。
func (l *Log) Events(afterSeq int64) []Event {
	l.mu.RLock()
	defer l.mu.RUnlock()

	out := make([]Event, 0, len(l.events))
	for _, ev := range l.events {
		if afterSeq <= 0 || ev.Seq > afterSeq {
			out = append(out, cloneEvent(ev))
		}
	}
	return out
}

// Fork 复制当前会话中 seq <= targetSeq 的事件至新会话，重写首行 session.meta 的 parent_id 与 fork_seq。
// targetSeq <= 0 时默认分叉至当前最新序号。
func (l *Log) Fork(newID string, targetSeq int64) (*Log, error) {
	if err := validateSessionID(newID); err != nil {
		return nil, err
	}

	l.mu.RLock()
	if len(l.events) == 0 {
		l.mu.RUnlock()
		return nil, fmt.Errorf("%w: 源会话 %q 无可分叉事件", ErrInvalidForkSeq, l.id)
	}
	maxSeq := l.events[len(l.events)-1].Seq
	if targetSeq <= 0 {
		targetSeq = maxSeq
	}
	if targetSeq > maxSeq {
		l.mu.RUnlock()
		return nil, fmt.Errorf("%w: 目标序号 %d 超过最大序号 %d", ErrInvalidForkSeq, targetSeq, maxSeq)
	}

	copied := make([]Event, 0, len(l.events))
	for _, ev := range l.events {
		if ev.Seq <= targetSeq {
			copied = append(copied, cloneEvent(ev))
		}
	}
	srcID := l.id
	dir := l.dir
	baseMeta := l.meta
	l.mu.RUnlock()

	if len(copied) == 0 {
		return nil, fmt.Errorf("%w: 序号 %d 之前无事件", ErrInvalidForkSeq, targetSeq)
	}

	// 重写首行 session.meta，记录新会话 ID、父会话 ID 与分叉序号。
	actualForkSeq := copied[len(copied)-1].Seq
	newMeta := baseMeta
	if copied[0].Type == EventSessionMeta {
		var parsed SessionMeta
		if err := copied[0].DecodeData(&parsed); err == nil {
			newMeta = parsed
		}
	}
	newMeta.SessionID = newID
	newMeta.ParentID = srcID
	newMeta.ForkSeq = actualForkSeq

	metaRaw, err := json.Marshal(newMeta)
	if err != nil {
		return nil, fmt.Errorf("session: 编码分叉 session.meta 失败: %w", err)
	}

	if copied[0].Type == EventSessionMeta {
		copied[0].TS = time.Now().UnixMilli()
		copied[0].Data = metaRaw
	} else {
		metaEv := Event{
			Seq:  1,
			TS:   time.Now().UnixMilli(),
			Type: EventSessionMeta,
			Data: metaRaw,
		}
		copied = append([]Event{metaEv}, copied...)
	}

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("session: 创建会话目录 %s 失败: %w", dir, err)
	}

	newPath := filepath.Join(dir, newID+".jsonl")
	f, err := os.OpenFile(newPath, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("session: 创建分叉日志 %s 失败: %w", newPath, err)
	}

	var buf bytes.Buffer
	for _, ev := range copied {
		line, err := json.Marshal(ev)
		if err != nil {
			_ = f.Close()
			_ = os.Remove(newPath)
			return nil, fmt.Errorf("session: 编码分叉事件 %d 失败: %w", ev.Seq, err)
		}
		buf.Write(line)
		buf.WriteByte('\n')
	}

	if _, err := f.Write(buf.Bytes()); err != nil {
		_ = f.Close()
		_ = os.Remove(newPath)
		return nil, fmt.Errorf("session: 写入分叉日志失败: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(newPath)
		return nil, fmt.Errorf("session: 刷新分叉日志失败: %w", err)
	}

	forked := &Log{
		id:      newID,
		dir:     dir,
		path:    newPath,
		file:    f,
		events:  copied,
		nextSeq: 1,
	}
	forked.rebuildStateLocked()
	return forked, nil
}

// Fork 打开默认目录中的源会话并分叉为新会话，随后关闭源会话句柄。
func Fork(srcID, newID string, targetSeq int64) (*Log, error) {
	return ForkInDir(SessionsDir(), srcID, newID, targetSeq)
}

// ForkInDir 打开指定目录中的源会话并分叉为新会话，随后关闭源会话句柄。
func ForkInDir(dir, srcID, newID string, targetSeq int64) (*Log, error) {
	src, err := OpenInDir(dir, srcID)
	if err != nil {
		return nil, err
	}
	defer src.Close()
	return src.Fork(newID, targetSeq)
}

// ID 返回会话 ID。
func (l *Log) ID() string { return l.id }

// Path 返回会话日志文件的绝对或相对路径。
func (l *Log) Path() string { return l.path }

// Meta 返回当前会话元信息副本。
func (l *Log) Meta() SessionMeta {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.meta
}

// Todos 返回当前会话待办清单副本。
func (l *Log) Todos() []TodoItem {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return slices.Clone(l.todos)
}

// NextSeq 返回下一条待分配的事件序号。
func (l *Log) NextSeq() int64 {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.nextSeq
}

// LastSeq 返回已写入的最大事件序号；无事件时返回 0。
func (l *Log) LastSeq() int64 {
	l.mu.RLock()
	defer l.mu.RUnlock()
	if len(l.events) == 0 {
		return 0
	}
	return l.events[len(l.events)-1].Seq
}

// Close 关闭底层日志文件句柄。
func (l *Log) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil
	}
	l.closed = true
	if l.file != nil {
		err := l.file.Close()
		l.file = nil
		return err
	}
	return nil
}

func (l *Log) rebuildStateLocked() {
	var maxSeq int64
	l.todos = nil
	for _, ev := range l.events {
		if ev.Seq > maxSeq {
			maxSeq = ev.Seq
		}
		l.applyEventStateLocked(ev)
	}
	l.nextSeq = maxSeq + 1
}

func (l *Log) applyEventStateLocked(ev Event) {
	switch ev.Type {
	case EventSessionMeta:
		var meta SessionMeta
		if err := ev.DecodeData(&meta); err == nil {
			if meta.SessionID == "" {
				meta.SessionID = l.id
			}
			l.meta = meta
		}
	case EventTodoUpdated:
		var todo TodoUpdated
		if err := ev.DecodeData(&todo); err == nil {
			l.todos = slices.Clone(todo.Items)
		}
	}
}

// readEventsRecover 逐行读取 JSONL 事件，忽略文件末尾因异常退出残缺的不完整行。
// 若文件中间出现无法解析的损坏行，返回明确错误。
func readEventsRecover(r io.Reader) (events []Event, validEndOffset int64, truncatedTail bool, err error) {
	br := bufio.NewReaderSize(r, 64*1024)
	var offset int64
	lineNo := 0

	for {
		rawLine, readErr := br.ReadBytes('\n')
		if len(rawLine) == 0 && readErr == io.EOF {
			break
		}
		if readErr != nil && readErr != io.EOF {
			return nil, 0, false, readErr
		}

		lineNo++
		lineLen := int64(len(rawLine))
		trimmed := bytes.TrimSpace(rawLine)
		if len(trimmed) == 0 {
			offset += lineLen
			if !truncatedTail {
				validEndOffset = offset
			}
			if readErr == io.EOF {
				break
			}
			continue
		}

		var ev Event
		if uErr := json.Unmarshal(trimmed, &ev); uErr != nil {
			// 检查后续是否还有非空白数据：若已到达文件末尾（或之后全是空白），视为末尾残缺行并忽略。
			rest, tailErr := io.ReadAll(br)
			if tailErr != nil && tailErr != io.EOF {
				return nil, 0, false, tailErr
			}
			if len(bytes.TrimSpace(rest)) == 0 {
				truncatedTail = true
				break
			}
			return nil, 0, false, fmt.Errorf("第 %d 行 JSON 解析失败: %w", lineNo, uErr)
		}

		if ev.Seq <= 0 || ev.Type == "" {
			rest, tailErr := io.ReadAll(br)
			if tailErr != nil && tailErr != io.EOF {
				return nil, 0, false, tailErr
			}
			if len(bytes.TrimSpace(rest)) == 0 {
				truncatedTail = true
				break
			}
			return nil, 0, false, fmt.Errorf("第 %d 行事件缺少必要字段 seq/type", lineNo)
		}

		events = append(events, ev)
		offset += lineLen
		validEndOffset = offset

		if readErr == io.EOF {
			break
		}
	}

	return events, validEndOffset, truncatedTail, nil
}

func fileEndsWithNewline(f *os.File, size int64) (bool, error) {
	if size <= 0 {
		return true, nil
	}
	var b [1]byte
	if _, err := f.ReadAt(b[:], size-1); err != nil {
		return false, err
	}
	return b[0] == '\n', nil
}

func marshalEventData(data any) (json.RawMessage, error) {
	if data == nil {
		return json.RawMessage("{}"), nil
	}
	if raw, ok := data.(json.RawMessage); ok {
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 {
			return json.RawMessage("{}"), nil
		}
		if !json.Valid(trimmed) {
			return nil, errors.New("session: 事件负载不是合法 JSON")
		}
		return bytes.Clone(trimmed), nil
	}
	b, err := json.Marshal(data)
	if err != nil {
		return nil, fmt.Errorf("session: 编码事件负载失败: %w", err)
	}
	return json.RawMessage(b), nil
}

func cloneEvent(ev Event) Event {
	return Event{
		Seq:  ev.Seq,
		TS:   ev.TS,
		Type: ev.Type,
		Data: bytes.Clone(ev.Data),
	}
}

func validateSessionID(id string) error {
	if strings.TrimSpace(id) == "" || id != strings.TrimSpace(id) {
		return fmt.Errorf("%w: %q", ErrInvalidSessionID, id)
	}
	if strings.ContainsAny(id, `/\:*?"<>|`) || strings.Contains(id, "..") {
		return fmt.Errorf("%w: %q", ErrInvalidSessionID, id)
	}
	return nil
}
