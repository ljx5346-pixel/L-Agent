// Package migrate 实现从 DSH（~/.dsh）到 MyAgent 的只读幂等迁移：
// 渠道启停与聚合配置、渠道凭据、Token 账本与任务用量、自动签到配置与微信通讯录。
//
// 迁移全程只读取来源文件，绝不修改、移动或删除 ~/.dsh 与 ~/skills 下的任何文件；
// 重复执行同一份来源时按已导入标记跳过，不产生重复用量。
package migrate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// 迁移结果状态取值，与 api.MigrateRunResult.Status 对齐。
const (
	StatusDone    = "done"
	StatusPartial = "partial"
)

// markerProvider 是写入 refresh_logs 的迁移标记行所用的伪渠道标识：
// 该表既有的 provider 筛选能力用来按天判定「这一段是否已经导入过」。
const markerProvider = "migrate"

// 迁移标记的明细前缀，用于在重复执行时精确判定已导入区段。
const (
	markerAggregate   = "aggregate"
	markerLedgerDay   = "ledger-day:"
	markerTaskDay     = "task-day:"
	markerAutomations = "automations"
	markerContacts    = "contacts"
)

// 迁移标记行写入 refresh_logs 的动作与结果取值，与 api.RefreshActionMigrate 保持一致。
const (
	actionMigrate = "migrate"
	statusOK      = "ok"
)

// 目标渠道标识，与 api.ProviderIDs 的顺序一致；迁移只导入这 6 家。
var targetProviders = []string{"workbuddy", "buddy", "qwenwork", "trae", "codearts", "raccoon"}

// Options 配置一次迁移；零值字段按约定补齐为 DSH 与本机 MyAgent 的缺省位置。
type Options struct {
	// SourceDir 是 DSH 数据根目录，含 jet-hub 与 .credentials.yaml，缺省 ~/.dsh。
	SourceDir string
	// ContactsFile 是 DSH 微信通讯录，缺省 ~/skills/chatbot-contacts/contacts.json。
	ContactsFile string
	// Now 可注入时钟，缺省 time.Now。
	Now func() time.Time
}

// resolve 补齐缺省路径并校验来源目录，返回可直接使用的选项副本。
func (o Options) resolve() (Options, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		home = os.Getenv("USERPROFILE")
	}
	if strings.TrimSpace(o.SourceDir) == "" {
		o.SourceDir = filepath.Join(home, ".dsh")
	}
	if abs, absErr := filepath.Abs(o.SourceDir); absErr == nil {
		o.SourceDir = abs
	}
	if strings.TrimSpace(o.ContactsFile) == "" {
		o.ContactsFile = filepath.Join(home, "skills", "chatbot-contacts", "contacts.json")
	}
	if abs, absErr := filepath.Abs(o.ContactsFile); absErr == nil {
		o.ContactsFile = abs
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return o, nil
}

// SourcePreview 是一个迁移来源的只读预览。
type SourcePreview struct {
	// Name 是来源标识，取 state、credentials、token-ledger、token-tasks、auto-checkin 或 contacts。
	Name string
	// Path 是来源文件（或目录）的绝对路径。
	Path string
	// Exists 表示来源是否存在。
	Exists bool
	// Items 是预计（或实际）导入的条目数。
	Items int
	// Note 是对不可导入内容的说明，正常时为空串。
	Note string
}

// PreviewResult 是一次只读预览的结果，不产生任何写入。
type PreviewResult struct {
	Sources []SourcePreview
	// Providers 是预计导入的渠道启停条目数。
	Providers int
	// Accounts 是预计导入的账号数。
	Accounts int
	// LedgerDays 是预计导入的账本日期数。
	LedgerDays int
	// Automations 是预计导入的自动化任务草稿数。
	Automations int
	// Contacts 是预计导入的通讯录条目数。
	Contacts int
}

// RunResult 是一次迁移执行的结果摘要。
type RunResult struct {
	// Status 取 done 或 partial：存在跳过或降级原因时为 partial。
	Status string
	// Providers、Accounts、LedgerDays、Automations、Contacts 是各区段实际完成的条目数。
	Providers   int
	Accounts    int
	LedgerDays  int
	Automations int
	Contacts    int
	// Warnings 是逐条收集的跳过或降级原因。
	Warnings []string
}

// Plan 是一次迁移的只读计划：来源读取结果与逐项条目，供 Preview 与 Run 共用。
type Plan struct {
	opts  Options
	src   *sources
	items planItems
}

// planItems 是计划中各区段将导入的条目。
type planItems struct {
	providers   []providerPlan
	accounts    []accountPlan
	ledgerDays  []ledgerDayPlan
	taskRows    []taskGroup
	automations []store.ImportedRecord
	contacts    []store.ImportedRecord
}

// providerPlan 是一家渠道的启停与排序计划。
type providerPlan struct {
	Provider   string
	Enabled    bool
	OrderIndex int
	// SkipReason 非空表示该条目被跳过。
	SkipReason string
}

// accountPlan 是一个渠道账号的导入计划。
type accountPlan struct {
	Account store.ProviderAccount
	// Credential 是来源凭据原文；为空表示来源缺少凭据，账号需重新登录。
	Credential []byte
	// CredentialNote 是凭据缺失或不可用时的说明。
	CredentialNote string
}

// ledgerDayPlan 是某一来源日期要导入的按日用量。
type ledgerDayPlan struct {
	Day string
	// Rows 按 provider + model 汇总的用量。
	Rows []store.DailyUsage
	// Total 是该日目标渠道的用量合计，用于预览展示。
	Total store.LedgerUsage
}

// Prepare 读取全部迁移来源并生成只读计划，不写任何文件与数据库。
func Prepare(opts Options) (*Plan, error) {
	o, err := opts.resolve()
	if err != nil {
		return nil, err
	}
	src, err := loadSources(o)
	if err != nil {
		return nil, err
	}
	p := &Plan{opts: o, src: src}
	p.items.providers = buildProviderPlans(src)
	p.items.accounts = buildAccountPlans(src)
	p.items.ledgerDays = buildLedgerPlans(src)
	p.items.taskRows = src.taskGroups
	p.items.automations = buildAutomationRecords(src)
	p.items.contacts = buildContactRecords(src)
	return p, nil
}

// Preview 返回只读预览：逐项列出迁移来源与预计导入的条目数，不产生任何写入。
func Preview(_ context.Context, opts Options) (PreviewResult, error) {
	p, err := Prepare(opts)
	if err != nil {
		return PreviewResult{}, err
	}
	return p.preview(), nil
}

// preview 由计划汇总出预览结果。
func (p *Plan) preview() PreviewResult {
	src := p.src

	ledgerItems, taskItems, ledgerDays := countLedger(p.items.ledgerDays, p.items.taskRows)
	providers := countPlanned(p.items.providers)

	res := PreviewResult{
		Providers:   providers,
		Accounts:    len(p.items.accounts),
		LedgerDays:  ledgerDays,
		Automations: len(p.items.automations),
		Contacts:    len(p.items.contacts),
		Sources: []SourcePreview{
			{
				Name:   "state",
				Path:   src.state.Path,
				Exists: src.state.Exists,
				Items:  providers,
				Note:   joinNotes(src.state.Note, providerSkipNote(p.items.providers)),
			},
			{
				Name:   "credentials",
				Path:   src.creds.Path,
				Exists: src.creds.Exists,
				Items:  countWithCredential(p.items.accounts),
				Note:   joinNotes(src.creds.Note, credentialSkipNote(p.items.accounts)),
			},
			{
				Name:   "token-ledger",
				Path:   src.ledger.Path,
				Exists: src.ledger.Exists,
				Items:  ledgerItems,
				Note:   joinNotes(src.ledger.Note, nonTargetLedgerNote(src)),
			},
			{
				Name:   "token-tasks",
				Path:   src.tasks.Path,
				Exists: src.tasks.Exists,
				Items:  taskItems,
				Note:   src.tasks.Note,
			},
			{
				Name:   "auto-checkin",
				Path:   src.auto.Path,
				Exists: src.auto.Exists,
				Items:  len(p.items.automations),
				Note:   src.auto.Note,
			},
			{
				Name:   "contacts",
				Path:   src.contacts.Path,
				Exists: src.contacts.Exists,
				Items:  len(p.items.contacts),
				Note:   src.contacts.Note,
			},
		},
	}
	return res
}

// RunWithDB 是 Run 的便捷重载：直接接收已打开的 state.db，内部取渠道与账本仓储。
// 与文档约定的 Run(ctx, db, creds, opts) 签名一致，供 daemon 与命令行共同使用。
func RunWithDB(ctx context.Context, db *store.DB, creds store.CredentialStore, opts Options) (RunResult, error) {
	if db == nil {
		return RunResult{}, errors.New("迁移需要已打开的 state.db")
	}
	return Run(ctx, db.Providers(), db.Ledger(), creds, opts)
}

// Run 执行迁移：读取来源、按已导入标记跳过重复区段，并把结果写入 state.db 与凭据目录。
// 任一区段失败只记录降级原因并继续后续区段，返回的 Warnings 如实反映跳过项。
func Run(ctx context.Context, repo store.ProviderRepo, ledgerRepo store.LedgerRepo, creds store.CredentialStore, opts Options) (RunResult, error) {
	if repo == nil {
		return RunResult{}, errors.New("迁移需要渠道仓储")
	}
	if ledgerRepo == nil {
		return RunResult{}, errors.New("迁移需要账本仓储")
	}
	if creds == nil {
		return RunResult{}, errors.New("迁移需要凭据仓库")
	}
	p, err := Prepare(opts)
	if err != nil {
		return RunResult{}, err
	}

	markers := loadMarkers(ctx, repo)

	res := RunResult{Status: StatusDone}
	res.Warnings = append(res.Warnings, p.src.warnings...)

	res.Providers = p.runProviders(ctx, repo, markers, &res.Warnings)
	accountCount, accountWarnings := p.runAccounts(ctx, repo, creds)
	res.Accounts = accountCount
	res.Warnings = append(res.Warnings, accountWarnings...)
	res.LedgerDays = p.runLedger(ctx, ledgerRepo, repo, markers, &res.Warnings)
	res.Automations = p.runAutomations(ctx, repo, markers, &res.Warnings)
	res.Contacts = p.runContacts(ctx, repo, markers, &res.Warnings)

	if len(res.Warnings) > 0 {
		res.Status = StatusPartial
	}
	return res, nil
}

// ===== 计划构建 =====

// buildProviderPlans 由 state.json 推导 6 家渠道的启停与排序。
func buildProviderPlans(src *sources) []providerPlan {
	order := make(map[string]int, len(targetProviders))
	for i, id := range targetProviders {
		order[id] = i
	}
	// providerOrder 是 DSH 的界面排序；仅对目标渠道生效，缺项按内置顺序补齐。
	for i, id := range src.stateData.ProviderOrder {
		if _, ok := order[id]; ok {
			order[id] = i
		}
	}

	plans := make([]providerPlan, 0, len(targetProviders))
	for _, id := range targetProviders {
		plan := providerPlan{Provider: id, Enabled: true, OrderIndex: order[id]}
		// providerClosed 中的渠道在 DSH 被整体关闭；目标渠道命中时按停用导入。
		if src.stateData.ProviderClosed[id] {
			plan.Enabled = false
		}
		if !src.state.Exists {
			plan.SkipReason = "state.json 缺失，按缺省启用导入"
		}
		plans = append(plans, plan)
	}
	return plans
}

// buildAccountPlans 由 state.json 的账号列表与凭据文件推导 6 家渠道的账号导入计划。
func buildAccountPlans(src *sources) []accountPlan {
	plans := make([]accountPlan, 0, len(src.stateData.Accounts))
	for _, acc := range src.stateData.Accounts {
		if !isTargetProvider(acc.Provider) {
			continue
		}
		id := strings.TrimSpace(acc.ID)
		if id == "" {
			continue
		}
		plan := accountPlan{
			Account: store.ProviderAccount{
				ID:             id,
				Provider:       acc.Provider,
				Nickname:       acc.Nickname,
				Enabled:        acc.Enabled,
				CredentialRef:  store.DefaultAccountCredentialRef(id),
				Refreshable:    acc.Refreshable,
				Status:         accountStatus(acc),
				LastError:      acc.LastError,
				CreatedAt:      acc.CreatedAt,
				ExpiresAt:      acc.ExpiresAt,
				RateLimitsJSON: rateLimitsJSON(acc.ModelRateLimits),
				QuotaJSON:      quotaJSON(acc.Quota),
				MetaJSON:       metaJSON(acc),
			},
		}
		raw, ok := src.credsRefs[strings.TrimSpace(acc.CredentialRef)]
		if !ok || strings.TrimSpace(raw) == "" {
			plan.CredentialNote = fmt.Sprintf("账号 %s 在来源没有凭据，需在渠道中心重新登录", id)
			if plan.Account.Status == store.AccountStatusOK {
				plan.Account.Status = store.AccountStatusInvalid
			}
			plans = append(plans, plan)
			continue
		}
		cred := []byte(strings.TrimSpace(raw))
		if !json.Valid(cred) {
			plan.CredentialNote = fmt.Sprintf("账号 %s 的来源凭据不是合法 JSON，需重新登录", id)
			if plan.Account.Status == store.AccountStatusOK {
				plan.Account.Status = store.AccountStatusInvalid
			}
			plans = append(plans, plan)
			continue
		}
		plan.Credential = cred
		plans = append(plans, plan)
	}
	return plans
}

// buildLedgerPlans 由 token-ledger.json 汇总出按日期、渠道与模型的用量计划。
// 按日账本是来源用量的唯一权威口径，因此这里原样导入全量；
// 任务明细另走任务账本（见 runLedger），两边不会重复计入同一次请求。
func buildLedgerPlans(src *sources) []ledgerDayPlan {
	if len(src.ledgerData.Days) == 0 {
		return nil
	}
	byDay := make(map[string][]store.DailyUsage, len(src.ledgerData.Days))
	days := make([]string, 0, len(src.ledgerData.Days))
	for day, entries := range src.ledgerData.Days {
		rows := make([]store.DailyUsage, 0, len(entries))
		for key, entry := range entries {
			provider, model, ok := parseLedgerKey(key)
			if !ok || !isTargetProvider(provider) {
				continue
			}
			rows = append(rows, store.DailyUsage{
				Day:      day,
				Provider: provider,
				Model:    model,
				LedgerUsage: store.LedgerUsage{
					Requests:         entry.Requests,
					InputTokens:      entry.InputTokens,
					OutputTokens:     entry.OutputTokens,
					CacheReadTokens:  entry.CacheReadTokens,
					CacheWriteTokens: entry.CacheWriteTokens,
				},
			})
		}
		if len(rows) == 0 {
			continue
		}
		sort.SliceStable(rows, func(i, j int) bool {
			if rows[i].Provider != rows[j].Provider {
				return rows[i].Provider < rows[j].Provider
			}
			return rows[i].Model < rows[j].Model
		})
		byDay[day] = rows
		days = append(days, day)
	}
	sort.Strings(days)

	plans := make([]ledgerDayPlan, 0, len(days))
	for _, day := range days {
		var total store.LedgerUsage
		for _, row := range byDay[day] {
			total = total.Add(row.LedgerUsage)
		}
		plans = append(plans, ledgerDayPlan{Day: day, Rows: byDay[day], Total: total})
	}
	return plans
}

// buildAutomationRecords 把自动签到配置转成一条自动化任务草稿。
func buildAutomationRecords(src *sources) []store.ImportedRecord {
	if !src.auto.Exists {
		return nil
	}
	payload, err := json.Marshal(map[string]any{
		"source":           "dsh/jet-hub/auto-checkin.json",
		"enabled":          src.autoData.Enabled,
		"lastDate":         src.autoData.LastDate,
		"lastResult":       src.autoData.LastResult,
		"lastAt":           src.autoData.LastAt,
		"channels":         src.autoData.Channels,
		"providerDisabled": src.autoData.ProviderDisabled,
	})
	if err != nil {
		return nil
	}
	return []store.ImportedRecord{{
		ID:          "dsh-auto-checkin",
		Name:        "DSH 自动签到",
		Enabled:     src.autoData.Enabled,
		PayloadJSON: payload,
		UpdatedAt:   src.autoData.LastAt,
	}}
}

// buildContactRecords 把微信通讯录转成导入条目，ID 优先取 targetId，其次取名称。
func buildContactRecords(src *sources) []store.ImportedRecord {
	if !src.contacts.Exists {
		return nil
	}
	out := make([]store.ImportedRecord, 0, len(src.contactsData.Contacts))
	for i, c := range src.contactsData.Contacts {
		name := strings.TrimSpace(c.Name)
		id := strings.TrimSpace(c.TargetID)
		if id == "" {
			id = strings.TrimSpace(c.BotID)
		}
		if id == "" {
			id = fmt.Sprintf("contact-%d", i+1)
		}
		payload, err := json.Marshal(map[string]any{
			"source":   "dsh/skills/chatbot-contacts",
			"name":     c.Name,
			"aliases":  c.Aliases,
			"channel":  c.Channel,
			"botId":    c.BotID,
			"targetId": c.TargetID,
			"baseUrl":  src.contactsData.BaseURL,
		})
		if err != nil {
			continue
		}
		out = append(out, store.ImportedRecord{
			ID:          id,
			Name:        name,
			Enabled:     true,
			PayloadJSON: payload,
		})
	}
	return out
}

// ===== 各区段写入 =====

// runProviders 写入 6 家渠道的启停与排序，返回实际写入的条目数。
func (p *Plan) runProviders(ctx context.Context, repo store.ProviderRepo, markers map[string]bool, warnings *[]string) int {
	written := 0
	for _, plan := range p.items.providers {
		if plan.SkipReason != "" {
			*warnings = append(*warnings, plan.SkipReason)
		}
		if err := repo.SetConfig(ctx, store.ProviderConfig{
			Provider:     plan.Provider,
			Enabled:      plan.Enabled,
			OrderIndex:   plan.OrderIndex,
			SettingsJSON: json.RawMessage(`{}`),
		}); err != nil {
			*warnings = append(*warnings, fmt.Sprintf("写入渠道 %s 启停失败：%v", plan.Provider, err))
			continue
		}
		written++
	}

	// 聚合路由：保留来源的排序模式与四张表，未在来源出现的表保持默认空对象。
	if p.src.state.Exists && !markers[markerAggregate] {
		if err := p.saveAggregate(ctx, repo); err != nil {
			*warnings = append(*warnings, fmt.Sprintf("写入聚合路由配置失败：%v", err))
		} else {
			p.mark(ctx, repo, markerAggregate, "导入聚合路由配置", "")
		}
	}
	return written
}

// saveAggregate 把来源的聚合路由配置清洗后写入 aggregate_settings。
func (p *Plan) saveAggregate(ctx context.Context, repo store.ProviderRepo) error {
	settings, err := repo.Aggregate(ctx)
	if err != nil {
		return err
	}
	state := p.src.stateData
	if mode := normalizeOrderMode(state.AggregateOrderMode); mode != "" {
		settings.OrderMode = mode
	}
	// 只保留指向 6 家目标渠道的候选归属，其余渠道在 MyAgent 不存在。
	settings.Merges = filterMerges(state.AggregateMerges)
	settings.Allowed = filterFlagTable(state.AggregateAllowed)
	settings.Rejections = filterFlagTable(state.AggregateRejections)
	settings.Order = filterOrder(state.AggregateOrder)
	_, err = repo.SaveAggregate(ctx, settings)
	return err
}

// runAccounts 加密保存账号凭据并写入账号元数据，返回实际写入的账号数与降级原因。
func (p *Plan) runAccounts(ctx context.Context, repo store.ProviderRepo, creds store.CredentialStore) (int, []string) {
	written := 0
	var warnings []string
	for _, plan := range p.items.accounts {
		if len(plan.Credential) > 0 {
			if err := creds.Save(plan.Account.CredentialRef, plan.Credential); err != nil {
				warnings = append(warnings, fmt.Sprintf("账号 %s 凭据加密写入失败：%v", plan.Account.ID, err))
				continue
			}
		} else if plan.CredentialNote != "" {
			warnings = append(warnings, plan.CredentialNote)
		}
		if _, err := repo.UpsertAccount(ctx, plan.Account); err != nil {
			warnings = append(warnings, fmt.Sprintf("写入账号 %s 失败：%v", plan.Account.ID, err))
			continue
		}
		written++
	}
	// 来源里被排除的供应商账号如实记录，便于用户核对缺口。
	skipped := skippedProviders(p.src.stateData.Accounts)
	if skipped != "" {
		warnings = append(warnings, "未迁移的供应商账号（不在本轮 6 家范围内）："+skipped)
	}
	return written, warnings
}

// runLedger 幂等导入按日用量与任务用量，返回实际导入的按日账本日期数。
// 按日账本是来源用量的权威口径，导入全量；任务明细走任务账本，用量置零，
// 因为同一笔请求已在按日账本中计过一次，否则合计会翻倍。
func (p *Plan) runLedger(ctx context.Context, ledgerRepo store.LedgerRepo, repo store.ProviderRepo, markers map[string]bool, warnings *[]string) int {
	days := 0

	// 任务用量按天幂等写入；用量置零，只承载任务身份与首末时间。
	for _, day := range p.sortedTaskDays() {
		key := markerTaskDay + day
		if markers[key] {
			continue
		}
		failed := false
		rows := 0
		for _, g := range p.items.taskRows {
			if g.Day != day {
				continue
			}
			if err := ledgerRepo.RecordUsage(ctx, store.UsageInput{
				Day:      day,
				Provider: g.Provider,
				Model:    g.Model,
				TaskID:   g.TaskID,
				Title:    g.Title,
				Usage:    store.LedgerUsage{},
				Ts:       g.LastTs,
			}); err != nil {
				*warnings = append(*warnings, fmt.Sprintf("导入 %s 的任务 %s 用量失败：%v", day, g.TaskID, err))
				failed = true
				continue
			}
			rows++
		}
		if failed {
			continue
		}
		p.mark(ctx, repo, key, fmt.Sprintf("导入 %s 的任务用量（%d 行）", day, rows), "")
	}

	// 按日账本只写扣除任务部分后的剩余额度。
	for _, day := range p.items.ledgerDays {
		key := markerLedgerDay + day.Day
		if markers[key] {
			continue
		}
		failed := false
		for _, row := range day.Rows {
			if err := ledgerRepo.RecordUsage(ctx, store.UsageInput{
				Day:      day.Day,
				Provider: row.Provider,
				Model:    row.Model,
				Usage:    row.LedgerUsage,
				Ts:       dayTs(day.Day),
			}); err != nil {
				*warnings = append(*warnings, fmt.Sprintf("导入 %s 的 %s/%s 用量失败：%v",
					day.Day, row.Provider, row.Model, err))
				failed = true
			}
		}
		if failed {
			continue
		}
		days++
		p.mark(ctx, repo, key, fmt.Sprintf("导入 %s 的按日用量（%d 行）", day.Day, len(day.Rows)), "")
	}
	return days
}

// sortedTaskDays 返回任务用量覆盖的日期，升序。
func (p *Plan) sortedTaskDays() []string {
	seen := make(map[string]struct{}, len(p.items.taskRows))
	for _, g := range p.items.taskRows {
		seen[g.Day] = struct{}{}
	}
	days := make([]string, 0, len(seen))
	for day := range seen {
		days = append(days, day)
	}
	sort.Strings(days)
	return days
}

// runAutomations 幂等写入自动化任务草稿，返回写入条目数。
func (p *Plan) runAutomations(ctx context.Context, repo store.ProviderRepo, markers map[string]bool, warnings *[]string) int {
	if len(p.items.automations) == 0 {
		return 0
	}
	if err := repo.UpsertImportedAutomations(ctx, p.items.automations); err != nil {
		*warnings = append(*warnings, fmt.Sprintf("写入自动化任务草稿失败：%v", err))
		return 0
	}
	if !markers[markerAutomations] {
		p.mark(ctx, repo, markerAutomations, fmt.Sprintf("导入自动签到配置（%d 条）", len(p.items.automations)), "")
	}
	return len(p.items.automations)
}

// runContacts 幂等写入微信通讯录，返回写入条目数。
func (p *Plan) runContacts(ctx context.Context, repo store.ProviderRepo, markers map[string]bool, warnings *[]string) int {
	if len(p.items.contacts) == 0 {
		return 0
	}
	if err := repo.UpsertImportedContacts(ctx, p.items.contacts); err != nil {
		*warnings = append(*warnings, fmt.Sprintf("写入微信通讯录失败：%v", err))
		return 0
	}
	if !markers[markerContacts] {
		p.mark(ctx, repo, markerContacts, fmt.Sprintf("导入微信通讯录（%d 条）", len(p.items.contacts)), "")
	}
	return len(p.items.contacts)
}

// ===== 标记与工具函数 =====

// loadMarkers 读取全部导入标记，返回已导入区段的键集合。
func loadMarkers(ctx context.Context, repo store.ProviderRepo) map[string]bool {
	markers := make(map[string]bool, 16)
	logs, err := repo.ListRefreshLogs(ctx, store.RefreshLogFilter{Provider: markerProvider, Limit: 5000})
	if err != nil {
		return markers
	}
	for _, entry := range logs {
		if key := markerKey(entry.Detail); key != "" {
			markers[key] = true
		}
	}
	return markers
}

// markerKey 从标记行的 detail 中解析区段键；非本次迁移写入的行返回空串。
func markerKey(detail string) string {
	const prefix = "marker="
	idx := strings.Index(detail, prefix)
	if idx < 0 {
		return ""
	}
	rest := detail[idx+len(prefix):]
	if end := strings.IndexAny(rest, " \t"); end >= 0 {
		rest = rest[:end]
	}
	return strings.TrimSpace(rest)
}

// mark 追加一条迁移标记行；写入失败只影响下一次重复执行的跳过判定，不影响本次结果。
func (p *Plan) mark(ctx context.Context, repo store.ProviderRepo, key, summary, detail string) {
	full := "marker=" + key
	if detail != "" {
		full += " " + detail
	}
	_, _ = repo.AppendRefreshLog(ctx, store.RefreshLog{
		Ts:       p.opts.Now().UnixMilli(),
		Provider: markerProvider,
		Action:   actionMigrate,
		Status:   statusOK,
		Summary:  summary,
		Detail:   full,
	})
}

// parseLedgerKey 解析 "direct|<provider>|<account>|<model>" 形式的账本键。
func parseLedgerKey(key string) (provider, model string, ok bool) {
	parts := strings.Split(key, "|")
	if len(parts) < 4 {
		return "", "", false
	}
	provider = strings.TrimSpace(parts[1])
	model = strings.TrimSpace(parts[3])
	if provider == "" || model == "" {
		return "", "", false
	}
	return provider, model, true
}

// isTargetProvider 判断渠道是否在本轮迁移范围内。
func isTargetProvider(provider string) bool {
	for _, id := range targetProviders {
		if id == provider {
			return true
		}
	}
	return false
}

// accountStatus 由来源状态与到期时间推导账号状态。
func accountStatus(acc dshAccount) string {
	switch acc.Status {
	case store.AccountStatusOK, store.AccountStatusExpired, store.AccountStatusInvalid,
		store.AccountStatusDisabled, store.AccountStatusRefreshing:
		return acc.Status
	}
	if !acc.Enabled {
		return store.AccountStatusDisabled
	}
	if acc.ExpiresAt > 0 && acc.ExpiresAt < time.Now().UnixMilli() {
		return store.AccountStatusExpired
	}
	return store.AccountStatusOK
}

// rateLimitsJSON 把来源的模型限流快照编码为 rate_limits_json。
func rateLimitsJSON(limits map[string]int64) json.RawMessage {
	if len(limits) == 0 {
		return json.RawMessage(`{}`)
	}
	raw, err := json.Marshal(limits)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return raw
}

// quotaJSON 透传来源的额度快照；为空或非对象时给空对象。
func quotaJSON(raw json.RawMessage) json.RawMessage {
	if !json.Valid(raw) || len(raw) == 0 {
		return json.RawMessage(`{}`)
	}
	return raw
}

// metaJSON 保留来源中除凭据外的少量元信息，供界面核对。
func metaJSON(acc dshAccount) json.RawMessage {
	meta := map[string]any{"source": "dsh/jet-hub/state.json"}
	if acc.CredentialRef != "" {
		meta["dshCredentialRef"] = acc.CredentialRef
	}
	if acc.ModelRateLimits != nil {
		meta["modelRateLimits"] = acc.ModelRateLimits
	}
	raw, err := json.Marshal(meta)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return raw
}

// normalizeOrderMode 把来源的排序模式归一为 aggregate_settings 的取值；未知值返回空串表示不改。
func normalizeOrderMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case store.AggregateOrderManual:
		return store.AggregateOrderManual
	case store.AggregateOrderExpiry:
		return store.AggregateOrderExpiry
	default:
		return ""
	}
}

// filterMerges 只保留目标渠道的合并映射。
func filterMerges(in map[string]map[string]string) json.RawMessage {
	out := make(map[string]map[string]string, len(in))
	for provider, byRealID := range in {
		if !isTargetProvider(provider) || len(byRealID) == 0 {
			continue
		}
		out[provider] = byRealID
	}
	return mustJSON(out)
}

// filterFlagTable 只保留目标渠道的门控表条目。
func filterFlagTable(in map[string]map[string]map[string]bool) json.RawMessage {
	out := make(map[string]map[string]map[string]bool, len(in))
	for key, byProvider := range in {
		kept := make(map[string]map[string]bool, len(byProvider))
		for provider, byRealID := range byProvider {
			if !isTargetProvider(provider) || len(byRealID) == 0 {
				continue
			}
			filtered := make(map[string]bool, len(byRealID))
			for realID, flag := range byRealID {
				if flag {
					filtered[realID] = true
				}
			}
			if len(filtered) > 0 {
				kept[provider] = filtered
			}
		}
		if len(kept) > 0 {
			out[key] = kept
		}
	}
	return mustJSON(out)
}

// filterOrder 只保留仍存在的候选键（渠道必须在 6 家范围内）。
func filterOrder(in map[string][]string) json.RawMessage {
	out := make(map[string][]string, len(in))
	for key, list := range in {
		kept := make([]string, 0, len(list))
		for _, item := range list {
			provider, _, ok := strings.Cut(item, "/")
			if !ok || !isTargetProvider(strings.TrimSpace(provider)) {
				continue
			}
			kept = append(kept, item)
		}
		if len(kept) > 0 {
			out[key] = kept
		}
	}
	return mustJSON(out)
}

// mustJSON 编码为 JSON，失败时回落到空对象。
func mustJSON(v any) json.RawMessage {
	raw, err := json.Marshal(v)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return raw
}

// dayTs 返回某个 YYYY-MM-DD 当天的末尾毫秒时间戳，作为该日用量行的记账时间。
func dayTs(day string) int64 {
	d, err := time.ParseInLocation(time.DateOnly, day, time.Local)
	if err != nil {
		return 0
	}
	return d.Add(24*time.Hour - time.Millisecond).UnixMilli()
}

// countPlanned 统计不被跳过的渠道条目数。
func countPlanned(plans []providerPlan) int {
	n := 0
	for _, plan := range plans {
		if plan.SkipReason == "" {
			n++
		}
	}
	return n
}

// countWithCredential 统计来源带凭据的账号数。
func countWithCredential(plans []accountPlan) int {
	n := 0
	for _, plan := range plans {
		if len(plan.Credential) > 0 {
			n++
		}
	}
	return n
}

// countLedger 汇总账本明细行数、任务行数与账本日期数。
func countLedger(days []ledgerDayPlan, tasks []taskGroup) (ledgerRows, taskRows, dayCount int) {
	for _, day := range days {
		ledgerRows += len(day.Rows)
	}
	return ledgerRows, len(tasks), len(days)
}

// nonTargetLedgerNote 说明账本中被排除的非目标渠道行。
func nonTargetLedgerNote(src *sources) string {
	excluded := make(map[string]struct{})
	for _, entries := range src.ledgerData.Days {
		for key := range entries {
			provider, _, ok := parseLedgerKey(key)
			if !ok || isTargetProvider(provider) {
				continue
			}
			excluded[provider] = struct{}{}
		}
	}
	if len(excluded) == 0 {
		return ""
	}
	names := make([]string, 0, len(excluded))
	for name := range excluded {
		names = append(names, name)
	}
	sort.Strings(names)
	return "已跳过非目标渠道的账本行：" + strings.Join(names, "、")
}

// providerSkipNote 汇总渠道条目的跳过原因。
func providerSkipNote(plans []providerPlan) string {
	notes := make([]string, 0, len(plans))
	for _, plan := range plans {
		if plan.SkipReason != "" {
			notes = append(notes, plan.SkipReason)
		}
	}
	return strings.Join(dedupStrings(notes), "；")
}

// credentialSkipNote 汇总账号凭据缺失的说明。
func credentialSkipNote(plans []accountPlan) string {
	notes := make([]string, 0, len(plans))
	for _, plan := range plans {
		if plan.CredentialNote != "" {
			notes = append(notes, plan.CredentialNote)
		}
	}
	if len(notes) == 0 {
		return ""
	}
	return fmt.Sprintf("%d 个账号缺少可用凭据，需重新登录", len(notes))
}

// joinNotes 把两条说明拼成一条，忽略空串。
func joinNotes(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	default:
		return a + "；" + b
	}
}

// dedupStrings 去重并保持顺序。
func dedupStrings(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}

// skippedProviders 返回来源账号里不在 6 家范围内的供应商名（去重排序后拼接）。
func skippedProviders(accounts []dshAccount) string {
	seen := make(map[string]struct{})
	for _, acc := range accounts {
		if acc.Provider == "" || isTargetProvider(acc.Provider) {
			continue
		}
		seen[acc.Provider] = struct{}{}
	}
	names := make([]string, 0, len(seen))
	for name := range seen {
		names = append(names, name)
	}
	sort.Strings(names)
	return strings.Join(names, "、")
}
