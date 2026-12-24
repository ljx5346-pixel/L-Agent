// 思考档位对照表与服务端聚合模型/供应商模型视图。
//
// 翻译/借鉴自 JetHub（MIT License, Copyright (c) 2026 Jet）的
// openai-gateway/effort-view.ts 与 reasoning-ladder.ts。
package gateway

import (
	"context"
	"sort"
	"strings"

	"github.com/ljx5346-pixel/L-Agent/internal/providers/aggregate"
)

// canonicalReasoningEfforts 是 OpenAI 协议侧通用的 8 个规范档位名，顺序由弱到强。
var canonicalReasoningEfforts = []string{
	"none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra",
}

// canonicalEffortLabels 是规范档位 → 中文展示名的对照表
// （对照 JetHub aggregate-adapter.ts:3776-3786 的 AGGREGATE_EFFORT_LABELS，
// 来源为 Qoder IDE 的 i18n 词条，与 canonicalReasoningEfforts 一一对应、不多不少）。
//
// 客户端**直接渲染 `efforts[].name`**（不做本地化、不查字典）⇒ 名字必须由服务端给全，
// 否则界面会直接显示 `xhigh` 这类英文 id。未登记的档位一律回退为 id 本身
// （对照 JetHub 同处注释：宁可显示英文原值，也不猜一个可能错译的中文）。
var canonicalEffortLabels = map[string]string{
	"none":    "关闭思考",
	"minimal": "最小",
	"low":     "低",
	"medium":  "中",
	"high":    "高",
	"xhigh":   "极高",
	"max":     "最大",
	"ultra":   "最强",
}

// effortLabelFor 返回档位的中文展示名；未登记的档位回退为 id 本身。
func effortLabelFor(id string) string {
	if label, ok := canonicalEffortLabels[id]; ok {
		return label
	}
	return id
}

// effortView 是一个模型的思考档位机读视图。
type effortView struct {
	Efforts       []effortRow
	Default       string
	OpenAIEfforts []string
}

type effortRow struct {
	ID        string
	Name      string
	Canonical string
}

type effortResolution struct {
	Requested string
	Outcome   string
	Applied   string
}

// canonicalReasoningEffortFor 反查某个真实档位在 OpenAI 规范名里应写成哪个。
// 未登记且不是规范名的档位返回空串。
func canonicalReasoningEffortFor(effort string) string {
	for _, canonical := range canonicalReasoningEfforts {
		if canonical == effort {
			return effort
		}
	}
	rank, ok := aggregate.ReasoningRankOf(effort)
	if !ok {
		return ""
	}
	wantOff := rank == 0
	best := ""
	bestDistance := 0
	bestRank := 0
	for _, canonical := range canonicalReasoningEfforts {
		canonicalRank, ok := aggregate.ReasoningRankOf(canonical)
		if !ok {
			continue
		}
		if (canonicalRank == 0) != wantOff {
			continue
		}
		distance := canonicalRank - rank
		if distance < 0 {
			distance = -distance
		}
		if best == "" || distance < bestDistance || (distance == bestDistance && canonicalRank > bestRank) {
			best = canonical
			bestDistance = distance
			bestRank = canonicalRank
		}
	}
	return best
}

// buildEffortView 构造模型的档位视图；未声明档位时返回 nil。
func buildEffortView(declared []string, defaultEffort string) *effortView {
	if len(declared) == 0 {
		return nil
	}
	rows := make([]effortRow, 0, len(declared))
	seenCanonical := make(map[string]struct{}, len(declared))
	openAIEfforts := make([]string, 0, len(declared))
	hasDefault := false
	for _, id := range declared {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		canonical := canonicalReasoningEffortFor(id)
		rows = append(rows, effortRow{ID: id, Name: effortLabelFor(id), Canonical: canonical})
		if canonical != "" {
			if _, dup := seenCanonical[canonical]; !dup {
				seenCanonical[canonical] = struct{}{}
				openAIEfforts = append(openAIEfforts, canonical)
			}
		}
		if id == defaultEffort {
			hasDefault = true
		}
	}
	if len(rows) == 0 {
		return nil
	}
	view := &effortView{Efforts: rows, OpenAIEfforts: openAIEfforts}
	if hasDefault {
		view.Default = defaultEffort
	}
	return view
}

// effortResolutions 计算 8 个规范名逐一打到模型上的结局。
func effortResolutions(declared []string) []effortResolution {
	out := make([]effortResolution, 0, len(canonicalReasoningEfforts))
	for _, requested := range canonicalReasoningEfforts {
		if len(declared) == 0 {
			out = append(out, effortResolution{Requested: requested, Outcome: "ignored"})
			continue
		}
		outcome, applied := aggregate.TranslateReasoningEffort(requested, declared)
		out = append(out, effortResolution{Requested: requested, Outcome: outcome, Applied: applied})
	}
	return out
}

// gatewayModel 是网关对外暴露的一个模型条目。
type gatewayModel struct {
	ID               string
	Name             string
	Provider         string
	Model            string
	SupportsVision   bool
	SupportsTools    bool
	ContextWindow    int
	ReasoningEfforts []string
	DefaultEffort    string
}

// collectGatewayModels 从聚合快照收集网关暴露的模型，按供应商分组。
func (s *Server) collectGatewayModels(snap aggregate.Snapshot) []gatewayModel {
	out := make([]gatewayModel, 0, len(snap.Models))
	for _, m := range snap.Models {
		var supportsVision bool
		var supportsTools bool
		var contextWindow int
		for _, c := range m.Candidates {
			if c.State != aggregate.StateAllowed {
				continue
			}
			info := s.modelInfoOf(snap, c.Provider, c.RealID)
			if info == nil {
				continue
			}
			if modelSupportsVision(info.InputModalities) {
				supportsVision = true
			}
			if info.SupportsTools {
				supportsTools = true
			}
			if info.ContextWindow > contextWindow {
				contextWindow = info.ContextWindow
			}
		}
		out = append(out, gatewayModel{
			ID:               aggregate.RoutePrefix + "/" + m.ID,
			Name:             m.Name,
			Provider:         aggregate.RoutePrefix,
			Model:            m.ID,
			SupportsVision:   supportsVision,
			SupportsTools:    supportsTools,
			ContextWindow:    contextWindow,
			ReasoningEfforts: canonicalReasoningEfforts,
			DefaultEffort:    "high",
		})
	}
	for _, cat := range snap.Providers {
		if !cat.Enabled || !cat.Available {
			continue
		}
		for _, m := range cat.Models {
			name := m.DisplayName
			if name == "" {
				name = m.ID
			}
			out = append(out, gatewayModel{
				ID:               cat.Provider + "/" + m.ID,
				Name:             name,
				Provider:         cat.Provider,
				Model:            m.ID,
				SupportsVision:   modelSupportsVision(m.InputModalities),
				SupportsTools:    m.SupportsTools,
				ContextWindow:    m.ContextWindow,
				ReasoningEfforts: m.ReasoningEfforts,
				DefaultEffort:    m.DefaultReasoningEffort,
			})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// modelInfoOf 在快照的供应商目录里查找指定真实模型的能力信息。
func (s *Server) modelInfoOf(snap aggregate.Snapshot, provider, modelID string) *modelInfoView {
	for _, cat := range snap.Providers {
		if cat.Provider != provider {
			continue
		}
		for _, m := range cat.Models {
			if m.ID != modelID {
				continue
			}
			return &modelInfoView{
				InputModalities:        m.InputModalities,
				SupportsTools:          m.SupportsTools,
				ContextWindow:          m.ContextWindow,
				ReasoningEfforts:       m.ReasoningEfforts,
				DefaultReasoningEffort: m.DefaultReasoningEffort,
			}
		}
	}
	return nil
}

type modelInfoView struct {
	InputModalities        []string
	SupportsTools          bool
	ContextWindow          int
	ReasoningEfforts       []string
	DefaultReasoningEffort string
}

// modelSupportsVision 判断模型声明的输入模态是否包含 image。
func modelSupportsVision(modalities []string) bool {
	for _, m := range modalities {
		if strings.EqualFold(strings.TrimSpace(m), "image") {
			return true
		}
	}
	return false
}

// ModelEntry 是网关暴露的一个模型条目，供 RPC 清单与只读端点共用。
type ModelEntry struct {
	ID             string `json:"id"`
	Provider       string `json:"provider"`
	Model          string `json:"model"`
	Name           string `json:"name"`
	SupportsVision bool   `json:"supports_vision"`
	SupportsTools  bool   `json:"supports_tools"`
	ContextWindow  int    `json:"context_window"`
}

// ProviderModelGroup 是按供应商分组的模型清单。
type ProviderModelGroup struct {
	Provider    string       `json:"provider"`
	DisplayName string       `json:"displayName"`
	Models      []ModelEntry `json:"models"`
}

// Models 返回网关当前暴露的模型清单，按供应商分组并带 supports_vision 标记。
func (s *Server) Models(ctx context.Context) ([]ProviderModelGroup, error) {
	snap, err := s.engine.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	models := s.collectGatewayModels(snap)
	displayNames := make(map[string]string, len(snap.Providers)+1)
	displayNames[aggregate.RoutePrefix] = "聚合"
	for _, cat := range snap.Providers {
		displayNames[cat.Provider] = cat.DisplayName
	}
	groups := make(map[string]*ProviderModelGroup)
	order := make([]string, 0, len(models))
	for _, m := range models {
		group, ok := groups[m.Provider]
		if !ok {
			group = &ProviderModelGroup{
				Provider:    m.Provider,
				DisplayName: displayNames[m.Provider],
				Models:      make([]ModelEntry, 0, 4),
			}
			if group.DisplayName == "" {
				group.DisplayName = m.Provider
			}
			groups[m.Provider] = group
			order = append(order, m.Provider)
		}
		group.Models = append(group.Models, ModelEntry{
			ID:             m.ID,
			Provider:       m.Provider,
			Model:          m.Model,
			Name:           m.Name,
			SupportsVision: m.SupportsVision,
			SupportsTools:  m.SupportsTools,
			ContextWindow:  m.ContextWindow,
		})
	}
	sort.Strings(order)
	out := make([]ProviderModelGroup, 0, len(order))
	for _, provider := range order {
		out = append(out, *groups[provider])
	}
	return out, nil
}

// EffortItem 是模型声明的一个思考档位及其规范名写法。
type EffortItem struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Canonical string `json:"canonical,omitempty"`
}

// EffortResolution 描述一个规范档位打到模型上的结局。
type EffortResolution struct {
	Requested string `json:"requested"`
	Outcome   string `json:"outcome"`
	Applied   string `json:"applied,omitempty"`
}

// ModelEfforts 是一个模型的思考档位映射对照条目。
type ModelEfforts struct {
	ID            string             `json:"id"`
	Efforts       []EffortItem       `json:"efforts"`
	Default       string             `json:"default,omitempty"`
	OpenAIEfforts []string           `json:"openai_efforts"`
	Resolutions   []EffortResolution `json:"resolutions"`
}

// Efforts 返回全部模型的思考档位对照表与规范档位名清单。
func (s *Server) Efforts(ctx context.Context) ([]ModelEfforts, []string, error) {
	snap, err := s.engine.Snapshot(ctx)
	if err != nil {
		return nil, nil, err
	}
	models := s.collectGatewayModels(snap)
	out := make([]ModelEfforts, 0, len(models))
	for _, m := range models {
		entry := ModelEfforts{
			ID:            m.ID,
			Efforts:       []EffortItem{},
			OpenAIEfforts: []string{},
			Resolutions:   []EffortResolution{},
		}
		view := buildEffortView(m.ReasoningEfforts, m.DefaultEffort)
		if view != nil {
			for _, row := range view.Efforts {
				entry.Efforts = append(entry.Efforts, EffortItem{ID: row.ID, Name: row.Name, Canonical: row.Canonical})
			}
			entry.OpenAIEfforts = view.OpenAIEfforts
			entry.Default = view.Default
		}
		for _, r := range effortResolutions(m.ReasoningEfforts) {
			entry.Resolutions = append(entry.Resolutions, EffortResolution{
				Requested: r.Requested,
				Outcome:   r.Outcome,
				Applied:   r.Applied,
			})
		}
		out = append(out, entry)
	}
	canonical := append([]string(nil), canonicalReasoningEfforts...)
	return out, canonical, nil
}
