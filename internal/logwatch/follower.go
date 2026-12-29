package logwatch

import (
	"bytes"
	"io"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	// 默认环形缓冲容量（行），日志窗口只保留最近若干行供快照读取。
	defaultBufferSize = 2000
	// 默认轮询间隔，外部工具写入通常不伴随可用的文件通知，轮询兜底保证增量可见。
	defaultPollInterval = 200 * time.Millisecond
	readChunkSize       = 32 * 1024
)

// utf8BOM 是 UTF-8 BOM 字节序列，文件首行解析前需剥除。
var utf8BOM = [3]byte{0xEF, 0xBB, 0xBF}

// Options 是跟随器的构造参数。
type Options struct {
	// Path 为被跟随的日志文件路径；为空时跟随器只接受 PushRawLine 内存直推。
	Path string
	// RunID 与 StreamID 是可选关联标识，仅用于元数据与日志归属，不参与解析。
	RunID    string
	StreamID string
	// Format 为日志来源格式，缺省按 auto 逐行判定。
	Format Format
	// BufferSize 为环形缓冲保留的最大行数，缺省 2000。
	BufferSize int
	// PollInterval 为文件轮询间隔，缺省 200 毫秒。
	PollInterval time.Duration
	// OnLine 在新增日志行时回调，回调在跟随器内部串行调用，不可在回调中调用 Close。
	OnLine func(Line)
	// OnStatus 在跟随状态变更时回调。
	OnStatus func(Status)
}

// Follower 实时跟随单个日志文件，并支持不经磁盘的内存直推。
// 所有公开方法并发安全；Close 返回后后台协程已退出，不再产生回调。
type Follower struct {
	path     string
	runID    string
	streamID string
	interval time.Duration
	onLine   func(Line)
	onStatus func(Status)

	parseMu sync.Mutex
	parser  Parser

	// emitMu 串行化「入缓冲 + 回调」，保证回调顺序与序号顺序一致，且回调中可安全调用 Lines。
	emitMu sync.Mutex

	mu       sync.Mutex
	lines    []Line
	capacity int
	nextSeq  int64
	status   Status
	started  bool
	closed   bool

	stop     chan struct{}
	stopOnce sync.Once
	wg       sync.WaitGroup

	file     *os.File
	fileInfo os.FileInfo
	offset   int64
	pending  []byte
}

// NewFollower 按参数创建跟随器；此时尚未启动后台协程，需显式调用 Start。
func NewFollower(opts Options) *Follower {
	format := opts.Format
	if format == "" {
		format = FormatAuto
	}
	capacity := opts.BufferSize
	if capacity <= 0 {
		capacity = defaultBufferSize
	}
	interval := opts.PollInterval
	if interval <= 0 {
		interval = defaultPollInterval
	}
	initial := StatusWaiting
	if opts.Path == "" {
		initial = StatusFollowing
	}
	return &Follower{
		path:     opts.Path,
		runID:    opts.RunID,
		streamID: opts.StreamID,
		interval: interval,
		onLine:   opts.OnLine,
		onStatus: opts.OnStatus,
		parser:   NewParser(format),
		capacity: capacity,
		status:   initial,
		stop:     make(chan struct{}),
	}
}

// Start 启动后台跟随协程；无文件路径时只把状态置为 following，不再启动协程。
func (f *Follower) Start() {
	f.mu.Lock()
	if f.closed || f.started {
		f.mu.Unlock()
		return
	}
	f.started = true
	if f.path == "" {
		f.mu.Unlock()
		return
	}
	f.wg.Add(1)
	f.mu.Unlock()

	go f.run()
}

// Status 返回当前跟随状态。
func (f *Follower) Status() Status {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.status
}

// RunID 返回跟随器关联的运行标识，未关联时为空串。
func (f *Follower) RunID() string { return f.runID }

// StreamID 返回跟随器关联的流标识，未关联时为空串。
func (f *Follower) StreamID() string { return f.streamID }

// LastSeq 返回当前已分配的最大序号；尚无日志行时为 0，客户端据此衔接 tail 与实时推送。
func (f *Follower) LastSeq() int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.nextSeq
}

// Lines 返回序号严格大于 afterSeq 的缓冲行，最多 limit 条；limit <= 0 时返回全部命中行。
func (f *Follower) Lines(afterSeq int64, limit int) []Line {
	f.mu.Lock()
	defer f.mu.Unlock()

	out := make([]Line, 0, len(f.lines))
	for _, line := range f.lines {
		if line.Seq <= afterSeq {
			continue
		}
		out = append(out, line)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out
}

// PushRawLine 把内存中的一段原始输出直接喂入解析器，不经过磁盘轮询。
// 文本可含多行，按换行拆分后逐行解析；跟随器已关闭时静默丢弃。
func (f *Follower) PushRawLine(raw string) {
	f.mu.Lock()
	closed := f.closed
	f.mu.Unlock()
	if closed {
		return
	}

	var lines []Line
	f.parseMu.Lock()
	for _, part := range splitLines(raw) {
		lines = append(lines, f.parser.Parse(part)...)
	}
	f.parseMu.Unlock()

	f.emit(lines)
}

// Close 停止跟随并等待后台协程退出，可重复调用。
func (f *Follower) Close() {
	f.stopOnce.Do(func() {
		f.mu.Lock()
		f.closed = true
		f.mu.Unlock()

		close(f.stop)
		f.wg.Wait()
		f.closeFile()

		f.emitMu.Lock()
		f.mu.Lock()
		f.status = StatusClosed
		f.mu.Unlock()
		if f.onStatus != nil {
			f.onStatus(StatusClosed)
		}
		f.emitMu.Unlock()
	})
}

func (f *Follower) run() {
	defer f.wg.Done()
	ticker := time.NewTicker(f.interval)
	defer ticker.Stop()

	for {
		f.pollOnce()
		select {
		case <-f.stop:
			return
		case <-ticker.C:
		}
	}
}

// pollOnce 执行一轮文件状态检查与增量读取。
func (f *Follower) pollOnce() {
	info, err := os.Stat(f.path)
	if err != nil || info.IsDir() {
		// 文件尚未出现或已被移除：回到等待状态，下一轮继续探测
		f.closeFile()
		f.setStatus(StatusWaiting)
		return
	}

	if f.file == nil || !os.SameFile(f.fileInfo, info) {
		// 文件首次出现或被重建：换句柄并从头读取
		f.closeFile()
		if err := f.openFile(info); err != nil {
			f.setStatus(StatusError)
			return
		}
		f.setStatus(StatusFollowing)
	} else if info.Size() < f.offset {
		// 文件被截断：丢弃未完成行缓冲并从头重读
		f.resetToStart()
	}

	f.readAvailable()
}

func (f *Follower) openFile(info os.FileInfo) error {
	file, err := os.Open(f.path)
	if err != nil {
		return err
	}
	f.file = file
	f.fileInfo = info
	f.pending = nil
	f.offset = 0
	f.skipBOM()
	return nil
}

// resetToStart 把读取位置回退到文件开头并重新识别 BOM。
func (f *Follower) resetToStart() {
	f.pending = nil
	f.offset = 0
	f.skipBOM()
}

// skipBOM 在文件开头存在 UTF-8 BOM 时把读取位置后移 3 字节。
func (f *Follower) skipBOM() {
	if f.file == nil {
		return
	}
	var head [3]byte
	n, err := f.file.ReadAt(head[:], 0)
	if err != nil && err != io.EOF {
		return
	}
	if n == len(head) && head == utf8BOM {
		f.offset = int64(len(head))
	}
}

// readAvailable 从当前偏移读到文件末尾，把完整行交给解析器，未以换行结尾的残段留待下一轮。
func (f *Follower) readAvailable() {
	if f.file == nil {
		return
	}
	buf := make([]byte, readChunkSize)
	for {
		n, err := f.file.ReadAt(buf, f.offset)
		if n > 0 {
			f.offset += int64(n)
			f.pending = append(f.pending, buf[:n]...)
			f.consumeLines()
		}
		if err != nil {
			if err != io.EOF {
				f.setStatus(StatusError)
			}
			return
		}
		if n == 0 {
			return
		}
	}
}

const (
	// maxPendingLineBytes 限制单行未换行残段的最大字节数，避免无换行大输出导致内存无界增长。
	maxPendingLineBytes = 4 * 1024 * 1024
	// maxRetainedPendingCap 限制残段切片保留的底层数组容量，避免超长行之后永久钉住大数组。
	maxRetainedPendingCap = 64 * 1024
)

// consumeLines 切出 f.pending 中的完整行并解析入缓冲。
func (f *Follower) consumeLines() {
	var lines []Line
	f.parseMu.Lock()
	for {
		idx := bytes.IndexByte(f.pending, '\n')
		if idx < 0 {
			if len(f.pending) >= maxPendingLineBytes {
				raw := strings.TrimSuffix(string(f.pending[:maxPendingLineBytes]), "\r")
				f.pending = f.pending[maxPendingLineBytes:]
				lines = append(lines, f.parser.Parse(raw)...)
				continue
			}
			break
		}
		raw := strings.TrimSuffix(string(f.pending[:idx]), "\r")
		f.pending = f.pending[idx+1:]
		lines = append(lines, f.parser.Parse(raw)...)
	}
	if len(f.pending) == 0 {
		f.pending = nil
	} else if cap(f.pending) > maxRetainedPendingCap && len(f.pending) < cap(f.pending)/4 {
		compact := make([]byte, len(f.pending))
		copy(compact, f.pending)
		f.pending = compact
	}
	f.parseMu.Unlock()

	f.emit(lines)
}

func (f *Follower) closeFile() {
	if f.file != nil {
		_ = f.file.Close()
		f.file = nil
		f.fileInfo = nil
	}
}

func (f *Follower) setStatus(status Status) {
	f.emitMu.Lock()
	defer f.emitMu.Unlock()

	f.mu.Lock()
	if f.closed || f.status == status {
		f.mu.Unlock()
		return
	}
	f.status = status
	f.mu.Unlock()

	if f.onStatus != nil {
		f.onStatus(status)
	}
}

// emit 为日志行分配序号、写入环形缓冲并回调；关闭后的行直接丢弃。
func (f *Follower) emit(lines []Line) {
	if len(lines) == 0 {
		return
	}

	f.emitMu.Lock()
	defer f.emitMu.Unlock()

	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return
	}
	now := time.Now()
	out := make([]Line, 0, len(lines))
	for _, line := range lines {
		f.nextSeq++
		line.Seq = f.nextSeq
		// 接收时间与来源时间分开记录：来源未提供时间时 Timestamp 保持零值，不伪造当前时间。
		line.ReceivedAt = now
		f.lines = append(f.lines, line)
		out = append(out, line)
	}
	if extra := len(f.lines) - f.capacity; extra > 0 {
		f.lines = append([]Line(nil), f.lines[extra:]...)
	}
	f.mu.Unlock()

	if f.onLine != nil {
		for _, line := range out {
			f.onLine(line)
		}
	}
}
