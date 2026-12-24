package daemon

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

const (
	// sliceListDir 是切片清单在项目根下的相对目录（见项目 CLAUDE.md 文档存放约定）。
	sliceListDir = "Document/开发文档"
	// sliceArchiveDir 是已归档切片清单所在目录，其下每个子目录是一个归档批次。
	sliceArchiveDir = "Document/归档"
	// slicePollInterval 是已查询工作目录的清单文件轮询间隔。
	slicePollInterval = 3 * time.Second
	// sliceTitleLimit 是缺省任务标题的字数上限（按码点计）。
	sliceTitleLimit = 24
)

// 切片清单表格与委派详情索引的列名，用于按表头定位列而非依赖固定列序。
const (
	colSliceID      = "编号"
	colOrder        = "执行序"
	colDescription  = "切片描述"
	colDirStack     = "目录/技术栈"
	colFileScope    = "文件范围"
	colAgent        = "Agent"
	colGranularity  = "粒度"
	colCategory     = "任务类别"
	colModel        = "模型"
	colCoord        = "执行坐标"
	colStatus       = "状态"
	colRemark       = "备注"
	colDetailFile   = "详情文件"
	listIDPrefix    = "**切片清单编号：**"
	statusPlacehold = "—"
)

// sliceRow 是切片流水表中的一行。
type sliceRow struct {
	id          string
	order       int
	description string
	dirStack    string
	fileScope   string
	agent       string
	granularity int
	category    string
	model       string
	coord       string
	status      string
	remark      string
}

// sliceListDoc 是一份已解析的切片清单。
type sliceListDoc struct {
	listID   string
	fileName string
	filePath string
	slices   []sliceRow
	// details 是切片编号到委派详情文件绝对路径的映射。
	details map[string]string
	// archived 表示清单来自 Document/归档/<批次>/；archiveName 是批次目录名。
	archived    bool
	archiveName string
}

// sliceService 提供切片清单查询，并在清单文件变化时发布 slices.changed。
type sliceService struct {
	d      *deps
	logger *slog.Logger

	mu    sync.Mutex
	watch map[string]map[string]int64
	stop  chan struct{}
	wg    sync.WaitGroup

	stopOnce sync.Once
}

// newSliceService 创建切片清单服务。
func newSliceService(d *deps) *sliceService {
	return &sliceService{
		d:      d,
		logger: d.logger.With("module", "slices"),
		watch:  make(map[string]map[string]int64),
		stop:   make(chan struct{}),
	}
}

func (*sliceService) Name() string { return "slices" }

// Start 启动已查询工作目录的清单文件轮询协程。
func (s *sliceService) Start(context.Context) error {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.poll()
	}()
	return nil
}

// Stop 结束轮询协程。
func (s *sliceService) Stop(context.Context) error {
	s.stopOnce.Do(func() { close(s.stop) })
	s.wg.Wait()
	return nil
}

func (s *sliceService) RegisterRPC(r *rpc.Router) {
	rpc.Register(r, api.SlicesList, func(ctx context.Context, _ *rpc.Conn, p api.SlicesListParams) (api.SlicesListResult, error) {
		return s.list(ctx, p)
	})
}

// list 扫描工作目录下的切片清单，叠加每个切片最近一次下发记录。
func (s *sliceService) list(ctx context.Context, p api.SlicesListParams) (api.SlicesListResult, error) {
	wsPath, err := normalizeWorkspace(p.WorkspacePath)
	if err != nil {
		return api.SlicesListResult{}, err
	}
	docs, err := loadAllSliceLists(wsPath)
	if err != nil {
		s.logger.Warn("扫描切片清单失败", "workspace", wsPath, "err", err)
	}
	s.watchWorkspace(wsPath)

	res := api.SlicesListResult{Items: make([]api.SliceList, 0, len(docs))}
	for _, doc := range docs {
		list := api.SliceList{
			ListID:      doc.listID,
			FileName:    doc.fileName,
			FilePath:    doc.filePath,
			Archived:    doc.archived,
			ArchiveName: doc.archiveName,
			Slices:      make([]api.SliceEntry, 0, len(doc.slices)),
		}
		for _, row := range doc.slices {
			entry := api.SliceEntry{
				ID:          row.id,
				Order:       row.order,
				Description: row.description,
				DirStack:    row.dirStack,
				FileScope:   row.fileScope,
				Agent:       row.agent,
				Granularity: row.granularity,
				Category:    row.category,
				Model:       row.model,
				Coord:       row.coord,
				Status:      row.status,
				Remark:      row.remark,
				DetailPath:  doc.details[row.id],
			}
			// 仅有完整清单编号与切片标识时才关联切片视图；缺任一项不查询，避免把普通任务算到切片上。
			if strings.TrimSpace(doc.listID) != "" && strings.TrimSpace(row.id) != "" {
				latest, latestErr := s.d.dispatches.LatestByTaskKeyInWorkspace(ctx, wsPath, dispatchTaskKey(wsPath, doc.listID, row.id))
				switch {
				case latestErr == nil:
					rec := toDispatchRecord(latest, readResultJSON(latest.ResultPath))
					entry.LatestRun = &rec
				case !errors.Is(latestErr, store.ErrNotFound):
					s.logger.Warn("读取切片最近下发记录失败", "workspace", wsPath, "slice", row.id, "err", latestErr)
				}
			}
			list.Slices = append(list.Slices, entry)
		}
		res.Items = append(res.Items, list)
	}
	return res, nil
}

// watchWorkspace 登记一个待轮询的工作目录并记录当前清单文件快照。
func (s *sliceService) watchWorkspace(wsPath string) {
	s.mu.Lock()
	s.watch[wsPath] = sliceFileSignature(wsPath)
	s.mu.Unlock()
}

// poll 定时比对已登记目录的清单文件快照，变化时发布 slices.changed。
func (s *sliceService) poll() {
	ticker := time.NewTicker(slicePollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-ticker.C:
		}

		s.mu.Lock()
		dirs := make([]string, 0, len(s.watch))
		for dir := range s.watch {
			dirs = append(dirs, dir)
		}
		s.mu.Unlock()

		// 快照采集在服务锁外执行，避免磁盘枚举期间阻塞 slices.list 的登记。
		for _, dir := range dirs {
			s.mu.Lock()
			prev := s.watch[dir]
			s.mu.Unlock()

			next := sliceFileSignature(dir)
			if sameSignature(prev, next) {
				continue
			}
			// 只在快照确实变化时回写登记表并发布事件，避免无变化时重复通知。
			s.mu.Lock()
			s.watch[dir] = next
			s.mu.Unlock()
			s.d.bus.Publish(api.TopicSlicesChanged, api.SlicesChangedEvent{WorkspacePath: dir})
		}
	}
}

// sameSignature 比较两份清单文件快照是否一致（文件名与修改时间全部相同）。
func sameSignature(a, b map[string]int64) bool {
	if len(a) != len(b) {
		return false
	}
	for name, mod := range a {
		if other, ok := b[name]; !ok || other != mod {
			return false
		}
	}
	return true
}

// sliceFileSignature 采集目录下全部切片清单文件的修改时间。
func sliceFileSignature(wsPath string) map[string]int64 {
	out := make(map[string]int64)
	addSliceSignature(out, filepath.Join(wsPath, filepath.FromSlash(sliceListDir)), "")
	archiveRoot := filepath.Join(wsPath, filepath.FromSlash(sliceArchiveDir))
	if batches, err := os.ReadDir(archiveRoot); err == nil {
		for _, batch := range batches {
			if batch.IsDir() {
				addSliceSignature(out, filepath.Join(archiveRoot, batch.Name()), batch.Name()+"/")
			}
		}
	}
	return out
}

// addSliceSignature 把 dir 下切片清单文件的修改时间写入 out，键带 prefix 以区分批次。
func addSliceSignature(out map[string]int64, dir, prefix string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !isSliceListName(name) {
			continue
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			continue
		}
		out[prefix+name] = info.ModTime().UnixMilli()
	}
}

// isSliceListName 判断文件名是否符合 切片清单-*.md。
func isSliceListName(name string) bool {
	return strings.HasPrefix(name, "切片清单-") && strings.HasSuffix(strings.ToLower(name), ".md")
}

// loadSliceLists 读取并解析工作目录下的全部切片清单，按文件名排序返回。
func loadSliceLists(wsPath string) ([]sliceListDoc, error) {
	dir := filepath.Join(wsPath, filepath.FromSlash(sliceListDir))
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}

	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !isSliceListName(entry.Name()) {
			continue
		}
		names = append(names, entry.Name())
	}
	slices.Sort(names)

	docs := make([]sliceListDoc, 0, len(names))
	for _, name := range names {
		path := filepath.Join(dir, name)
		raw, readErr := os.ReadFile(path)
		if readErr != nil {
			continue
		}
		docs = append(docs, parseSliceList(name, path, string(raw)))
	}
	return docs, nil
}

// loadArchivedSliceLists 读取 Document/归档/<批次>/ 下的切片清单，按批次目录名（带时间戳）升序。
func loadArchivedSliceLists(wsPath string) []sliceListDoc {
	root := filepath.Join(wsPath, filepath.FromSlash(sliceArchiveDir))
	batches, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var docs []sliceListDoc
	for _, batch := range batches {
		if !batch.IsDir() {
			continue
		}
		dir := filepath.Join(root, batch.Name())
		entries, readErr := os.ReadDir(dir)
		if readErr != nil {
			continue
		}
		var names []string
		for _, entry := range entries {
			if !entry.IsDir() && isSliceListName(entry.Name()) {
				names = append(names, entry.Name())
			}
		}
		slices.Sort(names)
		for _, name := range names {
			path := filepath.Join(dir, name)
			raw, rerr := os.ReadFile(path)
			if rerr != nil {
				continue
			}
			doc := parseSliceList(name, path, string(raw))
			doc.archived, doc.archiveName = true, batch.Name()
			docs = append(docs, doc)
		}
	}
	return docs
}

// loadAllSliceLists 返回已归档清单（在前）与进行中清单（在后）。
func loadAllSliceLists(wsPath string) ([]sliceListDoc, error) {
	active, err := loadSliceLists(wsPath)
	return append(loadArchivedSliceLists(wsPath), active...), err
}

// parseSliceList 解析一份切片清单：清单编号、切片流水表与委派详情索引。
func parseSliceList(fileName, filePath, content string) sliceListDoc {
	doc := sliceListDoc{fileName: fileName, filePath: filePath, details: make(map[string]string)}
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")

	for _, line := range lines {
		if idx := strings.Index(line, listIDPrefix); idx >= 0 {
			doc.listID = strings.Trim(strings.TrimSpace(line[idx+len(listIDPrefix):]), "`* ")
			break
		}
	}

	baseDir := filepath.Dir(filePath)
	for _, table := range parseTables(lines) {
		switch {
		case table.hasColumns(colSliceID, colDescription):
			doc.slices = append(doc.slices, table.sliceRows()...)
		case table.hasColumns(colSliceID, colDetailFile):
			for _, row := range table.rows {
				id := row[table.column(colSliceID)]
				rel := row[table.column(colDetailFile)]
				if id == "" || rel == "" {
					continue
				}
				doc.details[id] = filepath.Join(baseDir, filepath.FromSlash(rel))
			}
		}
	}
	return doc
}

// sliceRows 把表格数据行转换为切片行。
func (t mdTable) sliceRows() []sliceRow {
	out := make([]sliceRow, 0, len(t.rows))
	for _, row := range t.rows {
		get := func(col string) string {
			i := t.column(col)
			if i < 0 || i >= len(row) {
				return ""
			}
			return row[i]
		}
		id := get(colSliceID)
		if id == "" {
			continue
		}
		out = append(out, sliceRow{
			id:          id,
			order:       parseOrder(get(colOrder)),
			description: get(colDescription),
			dirStack:    get(colDirStack),
			fileScope:   get(colFileScope),
			agent:       get(colAgent),
			granularity: parseOrder(get(colGranularity)),
			category:    get(colCategory),
			model:       get(colModel),
			coord:       get(colCoord),
			status:      get(colStatus),
			remark:      get(colRemark),
		})
	}
	return out
}

// parseOrder 解析执行序与粒度列；占位符或非数字返回 0。
func parseOrder(raw string) int {
	text := strings.TrimSpace(raw)
	if text == "" || text == statusPlacehold {
		return 0
	}
	n, err := strconv.Atoi(text)
	if err != nil {
		return 0
	}
	return n
}

// mdTable 是一段 Markdown 表格：表头与数据行。
type mdTable struct {
	header []string
	rows   [][]string
}

// column 返回表头中该列的下标，不存在时返回 -1。
func (t mdTable) column(name string) int {
	for i, h := range t.header {
		if h == name {
			return i
		}
	}
	return -1
}

// hasColumns 判断表头是否同时包含全部给定列名。
func (t mdTable) hasColumns(names ...string) bool {
	for _, name := range names {
		if t.column(name) < 0 {
			return false
		}
	}
	return true
}

// parseTables 从 Markdown 文本中提取全部表格，跳过表头下的分隔行。
func parseTables(lines []string) []mdTable {
	var (
		tables []mdTable
		cur    *mdTable
	)
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if !strings.HasPrefix(line, "|") {
			if cur != nil {
				tables = append(tables, *cur)
				cur = nil
			}
			continue
		}
		cells := splitRow(line)
		switch {
		case cur == nil:
			// 表格首行即表头；单元格去掉 Markdown 强调符号，便于按列名匹配。
			cur = &mdTable{header: cleanHeader(cells)}
		case isSeparatorRow(cells):
			// 表头与数据行之间的分隔行不参与数据。
		default:
			cur.rows = append(cur.rows, cells)
		}
	}
	if cur != nil {
		tables = append(tables, *cur)
	}
	return tables
}

// splitRow 按竖线切分表格行并去掉首尾竖线与单元格空白。
func splitRow(line string) []string {
	inner := strings.TrimPrefix(line, "|")
	inner = strings.TrimSuffix(inner, "|")
	parts := strings.Split(inner, "|")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		out = append(out, strings.TrimSpace(p))
	}
	return out
}

// cleanHeader 去掉表头单元格中的强调符号与空白。
func cleanHeader(cells []string) []string {
	out := make([]string, 0, len(cells))
	for _, c := range cells {
		out = append(out, strings.TrimSpace(strings.Trim(c, "*` ")))
	}
	return out
}

// isSeparatorRow 判断一行是否为表格分隔行（如 |---|---|）。
func isSeparatorRow(cells []string) bool {
	if len(cells) == 0 {
		return false
	}
	for _, c := range cells {
		trimmed := strings.Trim(c, ":- ")
		if trimmed != "" {
			return false
		}
		if !strings.Contains(c, "-") {
			return false
		}
	}
	return true
}

// findSliceTitle 从项目切片清单中取该切片描述并压成单行 ≤24 字，作为缺省任务标题。
func findSliceTitle(project, listID, sliceID string) string {
	docs, err := loadSliceLists(project)
	if err != nil {
		return ""
	}
	for _, doc := range docs {
		if doc.listID != "" && doc.listID != listID {
			continue
		}
		for _, row := range doc.slices {
			if row.id != sliceID {
				continue
			}
			return compressTitle(row.description)
		}
	}
	return ""
}

// findSliceCoord 从项目切片清单中取该切片的执行坐标原文；找不到时返回空串。
// 坐标原样返回，切分为参数的动作留给 executor 包统一处理。
func findSliceCoord(project, listID, sliceID string) string {
	docs, err := loadSliceLists(project)
	if err != nil {
		return ""
	}
	for _, doc := range docs {
		if doc.listID != "" && doc.listID != listID {
			continue
		}
		for _, row := range doc.slices {
			if row.id != sliceID {
				continue
			}
			return strings.TrimSpace(row.coord)
		}
	}
	return ""
}

// compressTitle 把切片描述压成单行并截断到 24 字（含省略号），超长以省略号收尾。
func compressTitle(desc string) string {
	text := strings.ReplaceAll(desc, "<br>", " ")
	text = strings.ReplaceAll(text, "<br/>", " ")
	text = strings.ReplaceAll(text, "<br />", " ")
	text = strings.Join(strings.Fields(text), " ")
	if text == "" {
		return ""
	}
	runes := []rune(text)
	if len(runes) <= sliceTitleLimit {
		return text
	}
	// 省略号占 1 字，正文只保留前 sliceTitleLimit-1 字，保证标题总长不超过上限。
	return string(runes[:sliceTitleLimit-1]) + "…"
}
