package tools

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// globDefaultLimit 与 grepDefaultMaxMatches 分别限制单次 glob 与 grep 的返回条数，避免结果淹没上下文。
const (
	globDefaultLimit      = 500
	grepDefaultMaxMatches = 200
)

// skipDirs 是 glob 与 grep 遍历时始终跳过的目录名。
var skipDirs = map[string]struct{}{
	".git": {}, "node_modules": {},
}

type globTool struct{ ts *toolset }

func (t *globTool) Name() string { return ToolGlob }

func (t *globTool) Description() string {
	return "按 glob 模式查找文件，支持 ** 递归匹配；跳过 .git 与 node_modules，结果按修改时间倒序。"
}

func (t *globTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "pattern": { "type": "string", "description": "glob 模式；不含 / 时匹配任意层级下的文件名" },
    "path": { "type": "string", "description": "搜索根目录，默认工作目录" }
  },
  "required": ["pattern"]
}`)
}

func (t *globTool) Execute(_ context.Context, raw json.RawMessage) (string, error) {
	var args struct {
		Pattern string `json:"pattern"`
		Path    string `json:"path"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	if err := requireText("pattern", args.Pattern); err != nil {
		return "", err
	}

	matcher, err := newGlobMatcher(args.Pattern)
	if err != nil {
		return "", err
	}
	root := t.ts.resolve(args.Path)

	type hit struct {
		path    string
		modTime int64
	}
	var hits []hit
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			// 单个条目不可访问时跳过，不中断整次遍历。
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if path != root {
				if _, skip := skipDirs[d.Name()]; skip {
					return fs.SkipDir
				}
			}
			return nil
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return nil
		}
		if !matcher.match(filepath.ToSlash(rel)) {
			return nil
		}
		info, infoErr := d.Info()
		if infoErr != nil {
			return nil
		}
		hits = append(hits, hit{path: path, modTime: info.ModTime().UnixNano()})
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("遍历目录 %s 失败: %w", root, err)
	}

	slices.SortFunc(hits, func(a, b hit) int {
		if a.modTime != b.modTime {
			if a.modTime > b.modTime {
				return -1
			}
			return 1
		}
		return strings.Compare(a.path, b.path)
	})

	if len(hits) == 0 {
		return fmt.Sprintf("未找到匹配 %q 的文件。", args.Pattern), nil
	}

	var b strings.Builder
	shown := len(hits)
	if shown > globDefaultLimit {
		shown = globDefaultLimit
	}
	for _, h := range hits[:shown] {
		b.WriteString(h.path)
		b.WriteByte('\n')
	}
	if len(hits) > shown {
		fmt.Fprintf(&b, "... 共 %d 个文件，仅显示前 %d 个 ...\n", len(hits), shown)
	}
	return b.String(), nil
}

type grepTool struct{ ts *toolset }

func (t *grepTool) Name() string { return ToolGrep }

func (t *grepTool) Description() string {
	return "用正则表达式在文件或目录中搜索内容，跳过二进制文件与 .git；支持 glob 过滤、忽略大小写、上下文行与最大匹配数。"
}

func (t *grepTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "pattern": { "type": "string", "description": "Go 正则表达式" },
    "encoding": ` + textEncodingSchema + `,
    "path": { "type": "string", "description": "搜索的文件或目录，默认工作目录" },
    "glob": { "type": "string", "description": "只搜索匹配该 glob 模式的文件" },
    "case_insensitive": { "type": "boolean", "description": "忽略大小写" },
    "context_lines": { "type": "integer", "description": "每个匹配前后附带的上下文行数，默认 0" },
    "max_matches": { "type": "integer", "description": "最多返回的匹配条数，默认 200" }
  },
  "required": ["pattern"]
}`)
}

func (t *grepTool) Execute(_ context.Context, raw json.RawMessage) (string, error) {
	var args struct {
		Pattern         string `json:"pattern"`
		Encoding        string `json:"encoding"`
		Path            string `json:"path"`
		Glob            string `json:"glob"`
		CaseInsensitive bool   `json:"case_insensitive"`
		ContextLines    int    `json:"context_lines"`
		MaxMatches      int    `json:"max_matches"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	if err := requireText("pattern", args.Pattern); err != nil {
		return "", err
	}
	if err := validateEncoding(args.Encoding); err != nil {
		return "", err
	}
	if args.ContextLines < 0 {
		args.ContextLines = 0
	}
	if args.MaxMatches <= 0 {
		args.MaxMatches = grepDefaultMaxMatches
	}

	expr := args.Pattern
	if args.CaseInsensitive {
		expr = "(?i)" + expr
	}
	re, err := regexp.Compile(expr)
	if err != nil {
		return "", fmt.Errorf("正则表达式非法: %w", err)
	}

	var matcher *globMatcher
	if strings.TrimSpace(args.Glob) != "" {
		matcher, err = newGlobMatcher(args.Glob)
		if err != nil {
			return "", err
		}
	}

	root := t.ts.resolve(args.Path)
	info, err := os.Stat(root)
	if err != nil {
		return "", err
	}

	var (
		out     strings.Builder
		total   int
		scanned int
	)
	scan := func(path string) error {
		if total >= args.MaxMatches {
			return nil
		}
		if matcher != nil {
			rel, relErr := filepath.Rel(root, path)
			if relErr != nil {
				rel = filepath.Base(path)
			}
			if !matcher.match(filepath.ToSlash(rel)) {
				return nil
			}
		}
		scanned++
		n, scanErr := grepFile(&out, path, re, args.ContextLines, args.MaxMatches-total, args.Encoding)
		total += n
		return scanErr
	}

	if info.IsDir() {
		err = filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				if d != nil && d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				if path != root {
					if _, skip := skipDirs[d.Name()]; skip {
						return fs.SkipDir
					}
				}
				return nil
			}
			return scan(path)
		})
		if err != nil {
			return "", fmt.Errorf("遍历目录 %s 失败: %w", root, err)
		}
	} else if err := scan(root); err != nil {
		return "", err
	}

	if total == 0 {
		return fmt.Sprintf("未找到匹配 %q 的内容（已扫描 %d 个文件）。", args.Pattern, scanned), nil
	}
	if total >= args.MaxMatches {
		fmt.Fprintf(&out, "\n... 已达到最大匹配数 %d，结果可能不完整 ...\n", args.MaxMatches)
	}
	return out.String(), nil
}

// grepFile 扫描单个文件并把命中行及其上下文写入 out，返回命中条数。
func grepFile(out *strings.Builder, path string, re *regexp.Regexp, contextLines, budget int, encoding string) (int, error) {
	if budget <= 0 {
		return 0, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return 0, nil
	}
	defer f.Close()

	reader, err := textReader(f, encoding)
	if err != nil {
		return 0, nil
	}

	var (
		lines    []string
		matchIdx []int
		lineNo   int
	)
	// 单行上限放宽到 4 MiB，避免超长日志行导致整次扫描失败。
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line, err := reader.decode(scanner.Bytes())
		if err != nil {
			return 0, nil
		}
		if re.MatchString(line) {
			matchIdx = append(matchIdx, lineNo)
			if len(matchIdx) >= budget {
				lines = append(lines, line)
				break
			}
		}
		lines = append(lines, line)
		lineNo++
	}
	if err := scanner.Err(); err != nil {
		return 0, nil
	}
	if len(matchIdx) == 0 {
		return 0, nil
	}

	// 按行号顺序输出，lastPrinted 防止相邻匹配的上下文行重复输出。
	lastPrinted := -1
	for _, idx := range matchIdx {
		start := idx - contextLines
		if start < 0 {
			start = 0
		}
		end := idx + contextLines
		if end > len(lines)-1 {
			end = len(lines) - 1
		}
		for i := start; i <= end; i++ {
			if i <= lastPrinted {
				continue
			}
			sep := "-"
			if i == idx {
				sep = ":"
			}
			fmt.Fprintf(out, "%s:%d%s %s\n", path, i+1, sep, lines[i])
			lastPrinted = i
		}
	}
	return len(matchIdx), nil
}

// globMatcher 把 glob 模式编译为正则后匹配相对路径（以 / 分隔）。
type globMatcher struct {
	re         *regexp.Regexp
	basenameOn bool
}

// newGlobMatcher 编译 glob 模式；不含 / 的模式按文件名在任意层级匹配。
func newGlobMatcher(pattern string) (*globMatcher, error) {
	p := strings.TrimSpace(pattern)
	p = strings.ReplaceAll(p, `\`, "/")
	p = strings.TrimPrefix(p, "./")

	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(p); i++ {
		c := p[i]
		switch c {
		case '*':
			if i+1 < len(p) && p[i+1] == '*' {
				i++
				if i+1 < len(p) && p[i+1] == '/' {
					// **/ 可匹配零层或多层目录。
					i++
					b.WriteString("(?:[^/]+/)*")
				} else {
					b.WriteString(".*")
				}
				continue
			}
			b.WriteString("[^/]*")
		case '?':
			b.WriteString("[^/]")
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString("$")

	re, err := regexp.Compile(b.String())
	if err != nil {
		return nil, fmt.Errorf("glob 模式非法: %w", err)
	}
	return &globMatcher{re: re, basenameOn: !strings.Contains(p, "/")}, nil
}

func (m *globMatcher) match(relPath string) bool {
	if m == nil {
		return true
	}
	if m.basenameOn {
		if m.re.MatchString(filepath.Base(relPath)) {
			return true
		}
	}
	return m.re.MatchString(relPath)
}
