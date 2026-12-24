// 迁移来源的只读加载：DSH 的 state.json、凭据文件、Token 账本、任务明细、
// 自动签到配置与微信通讯录。本文件只做读取与解析，绝不写回任何来源文件。
package migrate

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// sourceFile 描述一个迁移来源文件的读取状态。
type sourceFile struct {
	// Path 是来源文件（或目录）的绝对路径。
	Path string
	// Exists 表示来源是否存在且可读。
	Exists bool
	// Note 是不可导入内容的说明，正常时为空串。
	Note string
}

// dshState 是 ~/.dsh/jet-hub/state.json 中本迁移关心的字段。
type dshState struct {
	Accounts            []dshAccount                          `json:"accounts"`
	AggregateOrderMode  string                                `json:"aggregateOrderMode"`
	AggregateMerges     map[string]map[string]string          `json:"aggregateMerges"`
	AggregateAllowed    map[string]map[string]map[string]bool `json:"aggregateAllowed"`
	AggregateRejections map[string]map[string]map[string]bool `json:"aggregateRejections"`
	AggregateOrder      map[string][]string                   `json:"aggregateOrder"`
	ProviderOrder       []string                              `json:"providerOrder"`
	ProviderClosed      map[string]bool                       `json:"providerClosed"`
}

// dshAccount 是 state.json 中的一个渠道账号条目；凭据正文不在其中，只有 credentialRef。
type dshAccount struct {
	ID              string           `json:"id"`
	Provider        string           `json:"provider"`
	Nickname        string           `json:"nickname"`
	Enabled         bool             `json:"enabled"`
	CredentialRef   string           `json:"credentialRef"`
	Refreshable     bool             `json:"refreshable"`
	CreatedAt       int64            `json:"createdAt"`
	ExpiresAt       int64            `json:"expiresAt"`
	ModelRateLimits map[string]int64 `json:"modelRateLimits"`
	Quota           json.RawMessage  `json:"quota"`
	LastError       string           `json:"lastError"`
	Status          string           `json:"status"`
}

// dshCredentials 是 ~/.dsh/.credentials.yaml 的已识别结构：refs 下按引用名存放凭据正文。
type dshCredentials struct {
	Refs map[string]string `yaml:"refs"`
}

// dshLedger 是 ~/.dsh/jet-hub/token-ledger.json 的已识别结构。
type dshLedger struct {
	Days map[string]map[string]dshLedgerEntry `json:"days"`
}

// dshLedgerEntry 是某个日期下一组「渠道|账号|模型」的用量汇总。
type dshLedgerEntry struct {
	Requests         int64 `json:"requests"`
	InputTokens      int64 `json:"inputTokens"`
	OutputTokens     int64 `json:"outputTokens"`
	CacheReadTokens  int64 `json:"cacheReadTokens"`
	CacheWriteTokens int64 `json:"cacheWriteTokens"`
}

// dshTaskLine 是 token-tasks 目录下 JSONL 的一行；只消费 t 为 call 的行。
type dshTaskLine struct {
	T        string `json:"t"`
	Ts       int64  `json:"ts"`
	Key      string `json:"key"`
	Label    string `json:"label"`
	Provider string `json:"provider"`
	Model    string `json:"model"`
	// Via 是该真实模型对应的逻辑模型名，与 token-ledger 的模型键口径一致。
	Via    string `json:"via"`
	In     int64  `json:"in"`
	Out    int64  `json:"out"`
	CacheR int64  `json:"cr"`
	CacheW int64  `json:"cw"`
}

// taskGroup 是某个任务身份在某一天下按渠道与模型聚合后的一行任务用量。
// 按天聚合是为了在写任务账本时能从按日账本中剔除同一笔用量，避免重复记账。
type taskGroup struct {
	// Day 是记账日期，格式 YYYY-MM-DD。
	Day      string
	TaskID   string
	Title    string
	Provider string
	Model    string
	In       int64
	Out      int64
	CacheR   int64
	CacheW   int64
	Requests int64
	FirstTs  int64
	LastTs   int64
}

// dshAutoCheckin 是 ~/.dsh/jet-hub/auto-checkin.json 的已识别结构。
type dshAutoCheckin struct {
	Enabled          bool             `json:"enabled"`
	LastDate         string           `json:"lastDate"`
	LastResult       string           `json:"lastResult"`
	LastAt           int64            `json:"lastAt"`
	Channels         []dshCheckinItem `json:"channels"`
	ProviderDisabled []string         `json:"providerDisabled"`
}

// dshCheckinItem 是自动签到中的一个渠道条目。
type dshCheckinItem struct {
	Provider string `json:"provider"`
	Text     string `json:"text"`
}

// dshContacts 是 ~/skills/chatbot-contacts/contacts.json 的已识别结构。
type dshContacts struct {
	BaseURL  string       `json:"baseUrl"`
	Contacts []dshContact `json:"contacts"`
}

// dshContact 是一条微信通讯录。
type dshContact struct {
	Name     string   `json:"name"`
	Aliases  []string `json:"aliases"`
	Channel  string   `json:"channel"`
	BotID    string   `json:"botId"`
	TargetID string   `json:"targetId"`
}

// sources 汇总一次迁移的全部来源读取结果。
type sources struct {
	opts Options

	state    sourceFile
	creds    sourceFile
	ledger   sourceFile
	tasks    sourceFile
	auto     sourceFile
	contacts sourceFile

	stateData    dshState
	credsRefs    map[string]string
	ledgerData   dshLedger
	taskGroups   []taskGroup
	autoData     dshAutoCheckin
	contactsData dshContacts

	warnings []string
}

// warn 记录一条跳过或降级原因，供迁移汇总如实回显。
func (s *sources) warn(format string, args ...any) {
	s.warnings = append(s.warnings, fmt.Sprintf(format, args...))
}

// loadSources 读取全部迁移来源；单个来源缺失或损坏只记录说明，不中断整体迁移。
func loadSources(opts Options) (*sources, error) {
	o, err := opts.resolve()
	if err != nil {
		return nil, err
	}
	src := &sources{opts: o, credsRefs: map[string]string{}}

	src.state = sourceFile{Path: filepath.Join(o.SourceDir, "jet-hub", "state.json")}
	if exists, err := loadJSON(src.state.Path, &src.stateData); err != nil {
		src.state.Note = err.Error()
		src.warn("读取 %s 失败：%v", src.state.Path, err)
	} else {
		src.state.Exists = exists
	}

	src.creds = sourceFile{Path: filepath.Join(o.SourceDir, ".credentials.yaml")}
	if exists, err := loadYAML(src.creds.Path, &dshCredentials{Refs: src.credsRefs}); err != nil {
		src.creds.Note = err.Error()
		src.warn("读取 %s 失败：%v", src.creds.Path, err)
	} else {
		src.creds.Exists = exists
	}

	src.ledger = sourceFile{Path: filepath.Join(o.SourceDir, "jet-hub", "token-ledger.json")}
	if exists, err := loadJSON(src.ledger.Path, &src.ledgerData); err != nil {
		src.ledger.Note = err.Error()
		src.warn("读取 %s 失败：%v", src.ledger.Path, err)
	} else {
		src.ledger.Exists = exists
	}

	src.tasks = sourceFile{Path: filepath.Join(o.SourceDir, "jet-hub", "token-tasks")}
	groups, files, err := loadTaskGroups(src.tasks.Path)
	switch {
	case err != nil:
		src.tasks.Note = err.Error()
		src.warn("读取 %s 失败：%v", src.tasks.Path, err)
	case files == 0:
		src.tasks.Note = "尚无任务用量文件"
	default:
		src.tasks.Exists = true
		src.taskGroups = groups
	}

	src.auto = sourceFile{Path: filepath.Join(o.SourceDir, "jet-hub", "auto-checkin.json")}
	if exists, err := loadJSON(src.auto.Path, &src.autoData); err != nil {
		src.auto.Note = err.Error()
		src.warn("读取 %s 失败：%v", src.auto.Path, err)
	} else {
		src.auto.Exists = exists
	}

	src.contacts = sourceFile{Path: o.ContactsFile}
	if exists, err := loadJSON(src.contacts.Path, &src.contactsData); err != nil {
		src.contacts.Note = err.Error()
		src.warn("读取 %s 失败：%v", src.contacts.Path, err)
	} else {
		src.contacts.Exists = exists
	}
	return src, nil
}

// loadJSON 读取并解析 JSON 文件；文件不存在返回 exists=false，解析失败返回错误。
func loadJSON(path string, dst any) (bool, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("读取 %s: %w", path, err)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return false, nil
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return true, fmt.Errorf("解析 %s: %w", path, err)
	}
	return true, nil
}

// loadYAML 读取并解析 YAML 文件；文件不存在返回 exists=false。
func loadYAML(path string, dst any) (bool, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("读取 %s: %w", path, err)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return false, nil
	}
	if err := yaml.Unmarshal(raw, dst); err != nil {
		return true, fmt.Errorf("解析 %s: %w", path, err)
	}
	return true, nil
}

// loadTaskGroups 聚合 token-tasks 目录下全部 JSONL 的任务用量；返回聚合结果与读取的文件数。
// 单行损坏只跳过该行，避免一处写坏让整段历史用量无法迁移。
func loadTaskGroups(dir string) ([]taskGroup, int, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, 0, nil
		}
		return nil, 0, fmt.Errorf("读取目录 %s: %w", dir, err)
	}
	byKey := map[string]*taskGroup{}
	order := make([]string, 0, 64)
	files := 0
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(strings.ToLower(entry.Name()), ".jsonl") {
			continue
		}
		files++
		if err := scanTaskFile(filepath.Join(dir, entry.Name()), byKey, &order); err != nil {
			return nil, files, err
		}
	}
	groups := make([]taskGroup, 0, len(order))
	for _, k := range order {
		groups = append(groups, *byKey[k])
	}
	return groups, files, nil
}

// scanTaskFile 解析单个任务 JSONL，把 t 为 call 的行累加进 byKey。
func scanTaskFile(path string, byKey map[string]*taskGroup, order *[]string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("打开 %s: %w", path, err)
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var rec dshTaskLine
		if err := json.Unmarshal(line, &rec); err != nil {
			continue
		}
		if rec.T != "call" || rec.Key == "" || rec.Provider == "" || rec.Model == "" {
			continue
		}
		day := store.DayString(rec.Ts)
		if day == "" {
			continue
		}
		k := day + "\x00" + rec.Key + "\x00" + rec.Provider + "\x00" + rec.Model
		g, ok := byKey[k]
		if !ok {
			g = &taskGroup{
				Day:      day,
				TaskID:   rec.Key,
				Title:    rec.Label,
				Provider: rec.Provider,
				Model:    rec.Model,
				FirstTs:  rec.Ts,
			}
			byKey[k] = g
			*order = append(*order, k)
		}
		if g.Title == "" && rec.Label != "" {
			g.Title = rec.Label
		}
		g.In += rec.In
		g.Out += rec.Out
		g.CacheR += rec.CacheR
		g.CacheW += rec.CacheW
		g.Requests++
		if rec.Ts > 0 {
			if g.FirstTs == 0 || rec.Ts < g.FirstTs {
				g.FirstTs = rec.Ts
			}
			if rec.Ts > g.LastTs {
				g.LastTs = rec.Ts
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("读取 %s: %w", path, err)
	}
	return nil
}
