package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/logwatch"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

const (
	// defaultTailLimit 是 logwatch.tail 未指定行数时返回的行数上限。
	defaultTailLimit = 500
	// streamIDPrefix 是日志跟随流标识的前缀，后接自增序号。
	streamIDPrefix = "log-"
	// maxRetainedFinishedStreams 是内存中最多保留的已完成托管日志流数量，超限时按最久未访问淘汰。
	maxRetainedFinishedStreams = 32
	// finishedDetachedIdleTTL 是已结束且已解除观察的托管流在 detached 表中的最大保留时长。
	finishedDetachedIdleTTL = 15 * time.Minute
	// implicitStreamIdleTTL 是由 task.logs.tail 隐式打开的非托管文件流的最大空闲时长。
	implicitStreamIdleTTL = 10 * time.Minute
	// logwatchReapInterval 是后台清理过期/空闲日志流的巡检周期。
	logwatchReapInterval = 2 * time.Minute
)

// logStream 是一条日志跟随流：元数据 + 底层跟随器。
// 元数据与读游标由自身的 mu 保护，与服务的流表锁分开，避免读取元数据时阻塞登记与关闭。
type logStream struct {
	// seq 是登记顺序，用于 logwatch.list 的稳定排序。
	seq uint64
	f   *logwatch.Follower
	// managed 表示该流由托管运行经 openPush 登记，运行中关闭订阅不销毁流本体，以便重新查看。
	managed bool

	mu         sync.Mutex
	meta       api.LogStreamMeta
	nextSeq    int64
	finished   bool
	implicit   bool
	lastAccess time.Time
}

func (st *logStream) touch() {
	st.mu.Lock()
	st.lastAccess = time.Now()
	st.mu.Unlock()
}

func (st *logStream) markFinished() {
	st.mu.Lock()
	st.finished = true
	st.lastAccess = time.Now()
	st.mu.Unlock()
}

func (st *logStream) isFinished() bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.finished
}

func (st *logStream) setImplicit() {
	st.mu.Lock()
	st.implicit = true
	st.lastAccess = time.Now()
	st.mu.Unlock()
}

func (st *logStream) accessState() (finished, implicit bool, lastAccess time.Time) {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.finished, st.implicit, st.lastAccess
}

// setStatus 更新流的跟随状态。
func (st *logStream) setStatus(status logwatch.Status) {
	st.mu.Lock()
	st.meta.Status = string(status)
	st.mu.Unlock()
}

// advance 把下一行游标推进到已推送的最新行序号。
func (st *logStream) advance(seq int64) {
	st.mu.Lock()
	st.nextSeq = seq
	st.mu.Unlock()
}

// id 返回流标识。
func (st *logStream) id() string {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.meta.StreamID
}

// runID 返回流关联的下发运行标识。
func (st *logStream) runID() string {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.meta.RunID
}

// snapshot 返回流的元数据副本，NextSeq 取下一行序号。
func (st *logStream) snapshot() api.LogStreamMeta {
	st.mu.Lock()
	defer st.mu.Unlock()
	meta := st.meta
	meta.NextSeq = st.nextSeq + 1
	return meta
}

// pushStreamParams 是自动登记内存直推日志流的参数，供 dispatchService 使用。
type pushStreamParams struct {
	// Path 是日志文件的展示路径；内存直推流不由跟随器读盘，只用于展示与查询。
	Path string
	// Format 是解析格式，为空按 auto 处理。
	Format        logwatch.Format
	Title         string
	WorkspacePath string
	RunID         string
}

// logwatchService 管理日志跟随流表，把新增行与状态变化经事件总线推送出去。
type logwatchService struct {
	d      *deps
	logger *slog.Logger

	mu      sync.Mutex
	streams map[string]*logStream
	// byRun 记录 runId 到托管流标识的映射，便于按运行定位日志而不重复登记。
	byRun map[string]string
	// detached 存放已关闭观察但仍归属托管运行的流：任务继续直推，重新查看时按 runId 恢复。
	detached map[string]*logStream
	nextSeq  uint64
	stopped  bool
	stopCh   chan struct{}
}

// newLogwatchService 创建日志跟随服务。
func newLogwatchService(d *deps) *logwatchService {
	return &logwatchService{
		d:        d,
		logger:   d.logger.With("module", "logwatch"),
		streams:  make(map[string]*logStream),
		byRun:    make(map[string]string),
		detached: make(map[string]*logStream),
		stopCh:   make(chan struct{}),
	}
}

func (*logwatchService) Name() string { return "logwatch" }

func (s *logwatchService) Start(ctx context.Context) error {
	go s.reapLoop(ctx)
	return nil
}

// Stop 关闭全部跟随器，防止后台轮询协程泄漏。
func (s *logwatchService) Stop(context.Context) error {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return nil
	}
	s.stopped = true
	if s.stopCh != nil {
		close(s.stopCh)
	}
	streams := make([]*logStream, 0, len(s.streams))
	for _, stream := range s.streams {
		streams = append(streams, stream)
	}
	for _, stream := range s.detached {
		streams = append(streams, stream)
	}
	s.streams = make(map[string]*logStream)
	s.byRun = make(map[string]string)
	s.detached = make(map[string]*logStream)
	s.mu.Unlock()

	// 关闭动作在锁外执行：跟随器的状态回调会回写本服务，持锁关闭会自锁。
	for _, stream := range streams {
		stream.f.Close()
	}
	return nil
}

func (s *logwatchService) RegisterRPC(r *rpc.Router) {
	rpc.Register(r, api.LogwatchOpen, func(_ context.Context, _ *rpc.Conn, p api.LogwatchOpenParams) (api.LogStreamMeta, error) {
		return s.open(p)
	})
	rpc.Register(r, api.LogwatchClose, func(_ context.Context, _ *rpc.Conn, p api.LogwatchCloseParams) (api.Empty, error) {
		return api.Empty{}, s.close(p.StreamID)
	})
	rpc.Register(r, api.LogwatchList, func(_ context.Context, _ *rpc.Conn, p api.LogwatchListParams) (api.LogwatchListResult, error) {
		return s.list(p)
	})
	rpc.Register(r, api.LogwatchTail, func(_ context.Context, _ *rpc.Conn, p api.LogwatchTailParams) (api.LogwatchTailResult, error) {
		return s.tail(p)
	})
	// 任务日志观测：托管运行复用直推流，独立观察按路径跟随文件。
	rpc.Register(r, api.TaskLogsOpen, func(_ context.Context, _ *rpc.Conn, p api.TaskLogsOpenParams) (api.LogStreamMeta, error) {
		return s.taskLogsOpen(p)
	})
	rpc.Register(r, api.TaskLogsTail, func(_ context.Context, _ *rpc.Conn, p api.TaskLogsTailParams) (api.LogwatchTailResult, error) {
		return s.taskLogsTail(p)
	})
	rpc.Register(r, api.TaskLogsClose, func(_ context.Context, _ *rpc.Conn, p api.TaskLogsCloseParams) (api.Empty, error) {
		return api.Empty{}, s.taskLogsClose(p)
	})
}

// open 按路径打开一条日志跟随流；文件尚不存在时跟随器进入 waiting 状态等待其出现。
func (s *logwatchService) open(p api.LogwatchOpenParams) (api.LogStreamMeta, error) {
	rawPath := strings.TrimSpace(p.Path)
	if rawPath == "" {
		return api.LogStreamMeta{}, rpc.InvalidParams("path 不能为空")
	}
	path, err := store.NormalizePath(rawPath)
	if err != nil {
		return api.LogStreamMeta{}, rpc.InvalidParams(err.Error())
	}
	format, err := parseLogFormat(p.Format)
	if err != nil {
		return api.LogStreamMeta{}, err
	}

	wsPath := ""
	if raw := strings.TrimSpace(p.WorkspacePath); raw != "" {
		if wsPath, err = store.NormalizePath(raw); err != nil {
			return api.LogStreamMeta{}, rpc.InvalidParams(err.Error())
		}
	}

	title := strings.TrimSpace(p.Title)
	if title == "" {
		title = filepath.Base(path)
	}
	// 托管运行已由 openPush 登记直推流：按 runId 复用同一条流，避免文件跟随与直推并存导致重复。
	if runID := strings.TrimSpace(p.RunID); runID != "" {
		if streamID, ok := s.lookupByRun(runID); ok {
			if stream := s.lookupStream(streamID); stream != nil {
				meta := stream.snapshot()
				if wsPath != "" && meta.WorkspacePath != "" && !strings.EqualFold(meta.WorkspacePath, wsPath) {
					return api.LogStreamMeta{}, rpc.InvalidParams("工作区与日志流不一致，拒绝跨工作区访问日志")
				}
			}
			s.resumeDetached(streamID)
			if stream := s.lookupStream(streamID); stream != nil {
				return stream.snapshot(), nil
			}
		}
	}
	return s.register(logwatch.Options{Path: path, Format: format}, api.LogStreamMeta{
		Path:          path,
		Format:        string(format),
		Title:         title,
		WorkspacePath: wsPath,
		RunID:         strings.TrimSpace(p.RunID),
	}, false)
}

// openPush 自动登记一条内存直推流，供下发服务把会话事件即时推给日志窗口。
// 该流不读盘：日志文件由下发服务自己写入，避免同一份内容被跟随器二次读取产生重复行。
func (s *logwatchService) openPush(p pushStreamParams) (string, error) {
	format := p.Format
	if format == "" {
		format = logwatch.FormatAuto
	}
	title := strings.TrimSpace(p.Title)
	if title == "" {
		title = filepath.Base(p.Path)
	}
	// 同一运行只登记一条流：已关闭观察的流按 runId 恢复，避免重复登记导致内容重复。
	if existing, ok := s.lookupByRun(p.RunID); ok {
		if stream := s.lookupStream(existing); stream != nil && stream.managed {
			s.resumeDetached(existing)
			return existing, nil
		}
	}
	meta, err := s.register(logwatch.Options{Format: format, RunID: p.RunID}, api.LogStreamMeta{
		Path:          p.Path,
		Format:        string(format),
		Title:         title,
		WorkspacePath: p.WorkspacePath,
		RunID:         p.RunID,
	}, true)
	if err != nil {
		return "", err
	}
	return meta.StreamID, nil
}

// resumeDetached 把已关闭观察的托管流重新挂回活动表；流不在 detached 中时返回 false。
func (s *logwatchService) resumeDetached(streamID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	stream := s.detached[streamID]
	if stream == nil {
		return false
	}
	delete(s.detached, streamID)
	s.streams[streamID] = stream
	return true
}

// register 创建并启动跟随器，把新增行与状态变化接到事件总线上。
func (s *logwatchService) register(opts logwatch.Options, meta api.LogStreamMeta, managed bool) (api.LogStreamMeta, error) {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return api.LogStreamMeta{}, rpc.InternalError("服务正在关闭，不接受新的日志跟随流")
	}
	s.nextSeq++
	seq := s.nextSeq
	streamID := streamIDPrefix + strconv.FormatUint(seq, 10)
	stream := &logStream{seq: seq, managed: managed}
	s.mu.Unlock()

	meta.StreamID = streamID
	stream.mu.Lock()
	stream.meta = meta
	stream.mu.Unlock()

	opts.OnLine = func(line logwatch.Line) {
		s.emitLine(stream, line)
	}
	opts.OnStatus = func(status logwatch.Status) {
		s.emitStatus(stream, status)
	}

	follower := logwatch.NewFollower(opts)
	stream.f = follower
	stream.setStatus(follower.Status())

	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		follower.Close()
		return api.LogStreamMeta{}, rpc.InternalError("服务正在关闭，不接受新的日志跟随流")
	}
	s.streams[streamID] = stream
	if meta.RunID != "" {
		s.byRun[meta.RunID] = streamID
	}
	s.mu.Unlock()

	follower.Start()
	meta = stream.snapshot()

	// 广播一次初始状态，客户端据 waiting/following 决定是否先展示占位。
	s.d.bus.Publish(api.TopicLogwatchStatus, api.LogwatchStatusEvent{
		StreamID: meta.StreamID,
		Status:   meta.Status,
	})
	return meta, nil
}

// emitLine 记录流内序号并发布 logwatch.line。
func (s *logwatchService) emitLine(stream *logStream, line logwatch.Line) {
	stream.advance(line.Seq)
	s.d.bus.Publish(api.TopicLogwatchLine, api.LogwatchLineEvent{
		StreamID: stream.id(),
		Line:     toAPILogLine(line),
	})
}

// emitStatus 更新流状态并发布 logwatch.status。
func (s *logwatchService) emitStatus(stream *logStream, status logwatch.Status) {
	stream.setStatus(status)
	s.d.bus.Publish(api.TopicLogwatchStatus, api.LogwatchStatusEvent{
		StreamID: stream.id(),
		Status:   string(status),
	})
}

// pushLine 把内存中的一段原始输出直推到指定跟随流；流不存在时静默忽略。
func (s *logwatchService) pushLine(streamID, raw string) {
	stream := s.lookupStream(streamID)
	if stream == nil {
		return
	}
	stream.f.PushRawLine(raw)
}

// followerOf 返回指定跟随流的跟随器，供外部执行器把输出行直推给日志窗口；
// 流不存在时返回 nil 与 false。调用方只能调用其 PushRawLine，不得关闭该跟随器。
func (s *logwatchService) followerOf(streamID string) (*logwatch.Follower, bool) {
	if strings.TrimSpace(streamID) == "" {
		return nil, false
	}
	stream := s.lookupStream(streamID)
	if stream == nil {
		return nil, false
	}
	return stream.f, true
}

// lookupStream 在活动流与已关闭观察的托管流中查找指定标识。
func (s *logwatchService) lookupStream(streamID string) *logStream {
	s.mu.Lock()
	defer s.mu.Unlock()
	if stream := s.streams[streamID]; stream != nil {
		return stream
	}
	return s.detached[streamID]
}

// lookupByRun 返回运行标识对应的托管流标识，未关联时返回空串与 false。
func (s *logwatchService) lookupByRun(runID string) (string, bool) {
	if strings.TrimSpace(runID) == "" {
		return "", false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	id, ok := s.byRun[runID]
	if !ok {
		return "", false
	}
	if s.streams[id] == nil && s.detached[id] == nil {
		return "", false
	}
	return id, true
}

// lookupByPath 返回同一工作区下按路径登记的独立跟随流，供重新订阅时复用。
func (s *logwatchService) lookupByPath(workspace, path string) *logStream {
	normalized, err := store.NormalizePath(path)
	if err != nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, stream := range s.streams {
		if stream.managed {
			continue
		}
		meta := stream.snapshot()
		if strings.EqualFold(meta.Path, normalized) && strings.EqualFold(meta.WorkspacePath, workspace) {
			return stream
		}
	}
	return nil
}

// closeStream 关闭并移除一条跟随流；流不存在时静默返回，供下发服务的中止路径调用。
func (s *logwatchService) closeStream(streamID string) {
	s.mu.Lock()
	stream := s.streams[streamID]
	delete(s.streams, streamID)
	if stream == nil {
		stream = s.detached[streamID]
		delete(s.detached, streamID)
	}
	if stream != nil {
		if runID := stream.runID(); runID != "" {
			if s.byRun[runID] == streamID {
				delete(s.byRun, runID)
			}
		}
	}
	s.mu.Unlock()
	if stream != nil {
		stream.f.Close()
	}
}

// markRunFinished 标记指定下发运行的托管日志流已结束，并在超出保留上限时淘汰最久未访问的已完成流。
func (s *logwatchService) markRunFinished(runID string) {
	id, ok := s.lookupByRun(runID)
	if !ok {
		return
	}
	if stream := s.lookupStream(id); stream != nil {
		stream.markFinished()
	}
	s.reapStreams(time.Now())
}

func (s *logwatchService) reapLoop(ctx context.Context) {
	ticker := time.NewTicker(logwatchReapInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.stopCh:
			return
		case now := <-ticker.C:
			s.reapStreams(now)
		}
	}
}

// reapStreams 回收空闲超时的隐式跟随流、过期的已完成 detached 托管流以及超出上限的已完成流。
func (s *logwatchService) reapStreams(now time.Time) {
	type finishedCandidate struct {
		id         string
		stream     *logStream
		inDetached bool
		lastAccess time.Time
	}

	var toClose []*logStream
	var finishedList []finishedCandidate

	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	removeLocked := func(id string, st *logStream, inDetached bool) {
		if inDetached {
			delete(s.detached, id)
		} else {
			delete(s.streams, id)
		}
		if runID := st.runID(); runID != "" && s.byRun[runID] == id {
			delete(s.byRun, runID)
		}
		toClose = append(toClose, st)
	}

	for id, st := range s.detached {
		fin, _, last := st.accessState()
		if fin && !last.IsZero() && now.Sub(last) >= finishedDetachedIdleTTL {
			removeLocked(id, st, true)
			continue
		}
		if fin {
			finishedList = append(finishedList, finishedCandidate{id: id, stream: st, inDetached: true, lastAccess: last})
		}
	}
	for id, st := range s.streams {
		fin, imp, last := st.accessState()
		if imp && !st.managed && !last.IsZero() && now.Sub(last) >= implicitStreamIdleTTL {
			removeLocked(id, st, false)
			continue
		}
		if st.managed && fin {
			finishedList = append(finishedList, finishedCandidate{id: id, stream: st, inDetached: false, lastAccess: last})
		}
	}

	if len(finishedList) > maxRetainedFinishedStreams {
		// 优先淘汰 detached 中更久未访问的已完成流，其次淘汰活动表中最久未访问的已完成流。
		slices.SortFunc(finishedList, func(a, b finishedCandidate) int {
			if a.inDetached != b.inDetached {
				if a.inDetached {
					return -1
				}
				return 1
			}
			if a.lastAccess.Before(b.lastAccess) {
				return -1
			}
			if a.lastAccess.After(b.lastAccess) {
				return 1
			}
			return 0
		})
		excess := len(finishedList) - maxRetainedFinishedStreams
		for i := 0; i < excess; i++ {
			c := finishedList[i]
			removeLocked(c.id, c.stream, c.inDetached)
		}
	}
	s.mu.Unlock()

	for _, st := range toClose {
		st.f.Close()
	}
}

// close 实现 logwatch.close，流不存在时返回 -32031。
// 运行中的托管流只解除观察，不关闭跟随器，任务继续运行且可重新查看；
// 已结束的托管流在客户端显式关闭时直接销毁释放内存。
func (s *logwatchService) close(streamID string) error {
	id := strings.TrimSpace(streamID)
	if id == "" {
		return rpc.InvalidParams("streamId 不能为空")
	}
	s.mu.Lock()
	stream, ok := s.streams[id]
	keepDetached := ok && stream.managed && !stream.isFinished()
	if keepDetached {
		delete(s.streams, id)
		s.detached[id] = stream
	} else if ok {
		delete(s.streams, id)
		if runID := stream.runID(); runID != "" {
			if s.byRun[runID] == id {
				delete(s.byRun, runID)
			}
		}
	}
	s.mu.Unlock()
	if !ok {
		return logwatchNotFound(id)
	}
	if keepDetached {
		return nil
	}
	stream.f.Close()
	return nil
}

type namedStream struct {
	seq  uint64
	meta api.LogStreamMeta
}

// list 按登记顺序返回跟随流元数据；workspacePath 非空时只返回该目录下的流。
func (s *logwatchService) list(p api.LogwatchListParams) (api.LogwatchListResult, error) {
	wsPath := ""
	if raw := strings.TrimSpace(p.WorkspacePath); raw != "" {
		normalized, err := store.NormalizePath(raw)
		if err != nil {
			return api.LogwatchListResult{}, rpc.InvalidParams(err.Error())
		}
		wsPath = normalized
	}

	s.mu.Lock()
	streams := make([]*logStream, 0, len(s.streams))
	for _, stream := range s.streams {
		streams = append(streams, stream)
	}
	s.mu.Unlock()

	// 快照在服务锁外采集：流元数据由流自身的锁保护，无需嵌套加锁。
	items := make([]namedStream, 0, len(streams))
	for _, stream := range streams {
		meta := stream.snapshot()
		if wsPath != "" && meta.WorkspacePath != wsPath {
			continue
		}
		items = append(items, namedStream{seq: stream.seq, meta: meta})
	}
	slices.SortFunc(items, func(a, b namedStream) int {
		switch {
		case a.seq < b.seq:
			return -1
		case a.seq > b.seq:
			return 1
		}
		return 0
	})

	res := api.LogwatchListResult{Items: make([]api.LogStreamMeta, 0, len(items))}
	for _, item := range items {
		res.Items = append(res.Items, item.meta)
	}
	return res, nil
}

// tail 返回序号大于 afterSeq 的缓冲行，limit 非正数时取默认上限。
func (s *logwatchService) tail(p api.LogwatchTailParams) (api.LogwatchTailResult, error) {
	id := strings.TrimSpace(p.StreamID)
	if id == "" {
		return api.LogwatchTailResult{}, rpc.InvalidParams("streamId 不能为空")
	}
	stream := s.lookupStream(id)
	if stream == nil {
		return api.LogwatchTailResult{}, logwatchNotFound(id)
	}
	stream.touch()

	return logTailPage(stream.f, p.AfterSeq, p.Limit)
}

// logTailPage 按编码后的字节数分页。Codex 的多行输出会逐行携带完整报文，单靠行数无法保证 RPC 帧可写。
func logTailPage(f *logwatch.Follower, afterSeq int64, limit int) (api.LogwatchTailResult, error) {
	if limit <= 0 {
		limit = defaultTailLimit
	}
	lines := f.Lines(afterSeq, limit)
	res := api.LogwatchTailResult{Lines: make([]api.LogLine, 0, len(lines))}
	// 给 JSON-RPC 外层和数组分隔符预留空间。
	remaining := rpc.MaxFrameSize - 4096
	for _, line := range lines {
		item := toAPILogLine(line)
		data, err := json.Marshal(item)
		if err != nil {
			return api.LogwatchTailResult{}, err
		}
		remaining -= len(data) + 1
		if remaining < 0 {
			if len(res.Lines) == 0 {
				return api.LogwatchTailResult{}, rpc.InternalError(fmt.Sprintf("日志第 %d 行超过 RPC 帧上限", line.Seq))
			}
			res.HasMore = true
			break
		}
		res.Lines = append(res.Lines, item)
	}
	return res, nil
}

// parseLogFormat 校验并转换日志格式取值，为空按 auto 处理。
func parseLogFormat(raw string) (logwatch.Format, error) {
	switch logwatch.Format(strings.ToLower(strings.TrimSpace(raw))) {
	case "", logwatch.FormatAuto:
		return logwatch.FormatAuto, nil
	case logwatch.FormatCodex:
		return logwatch.FormatCodex, nil
	case logwatch.FormatClaude:
		return logwatch.FormatClaude, nil
	case logwatch.FormatAgy:
		return logwatch.FormatAgy, nil
	case logwatch.FormatAgyWSL:
		return logwatch.FormatAgyWSL, nil
	case logwatch.FormatKimi:
		return logwatch.FormatKimi, nil
	case logwatch.FormatMyAgent:
		return logwatch.FormatMyAgent, nil
	case logwatch.FormatPlain:
		return logwatch.FormatPlain, nil
	case logwatch.FormatRaw:
		return logwatch.FormatRaw, nil
	}
	return "", rpc.InvalidParams(fmt.Sprintf("format 只接受 auto、codex、claude、agy、agy-wsl、kimi、myagent、plain 或 raw，实际为 %q", raw))
}

// toAPILogLine 把跟随包解析出的日志行转换为对外结构。
func toAPILogLine(line logwatch.Line) api.LogLine {
	var ts, receivedAt int64
	if !line.Timestamp.IsZero() {
		ts = line.Timestamp.UnixMilli()
	}
	if !line.ReceivedAt.IsZero() {
		receivedAt = line.ReceivedAt.UnixMilli()
	}
	return api.LogLine{
		Seq:        line.Seq,
		Timestamp:  ts,
		ReceivedAt: receivedAt,
		Level:      string(line.Level),
		Kind:       string(line.Kind),
		Summary:    line.Summary,
		Raw:        line.Raw,
		IsError:    line.IsError,
		Detail:     toAPILogDetail(line.Detail),
	}
}

// toAPILogDetail 把日志结构化信息转换为对外结构；没有确有依据的字段时返回 nil。
func toAPILogDetail(d *logwatch.Detail) *api.LogLineDetail {
	if d == nil {
		return nil
	}
	out := &api.LogLineDetail{
		Command:    d.Command,
		Output:     d.Output,
		ExitCode:   d.ExitCode,
		Files:      append([]string(nil), d.Files...),
		Patch:      d.Patch,
		DurationMs: d.DurationMs,
	}
	if d.Usage != nil {
		out.Usage = &api.LogTokenUsage{
			InputTokens:      d.Usage.InputTokens,
			OutputTokens:     d.Usage.OutputTokens,
			CacheReadTokens:  d.Usage.CacheReadTokens,
			CacheWriteTokens: d.Usage.CacheWriteTokens,
			ReasoningTokens:  d.Usage.ReasoningTokens,
			TotalTokens:      d.Usage.TotalTokens,
		}
	}
	if out.Command == "" && out.Output == "" && out.ExitCode == nil && len(out.Files) == 0 &&
		out.Patch == "" && out.DurationMs == nil && out.Usage == nil {
		return nil
	}
	return out
}

// normalizeWorkspace 归一化工作目录并校验其为现存目录，失败映射为对应 RPC 错误。
func normalizeWorkspace(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", rpc.InvalidParams("workspacePath 不能为空")
	}
	p, err := store.NormalizePath(path)
	if err != nil {
		return "", rpc.InvalidParams(err.Error())
	}
	info, statErr := os.Stat(p)
	if statErr != nil || !info.IsDir() {
		return "", rpc.PathNotDir(fmt.Sprintf("工作目录不存在或不是目录：%s", p))
	}
	return p, nil
}
