package daemon

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// sessionWindow 只在会话详情或执行时解析目录，避免会话列表为每条记录分别访问渠道。
func (s *sessionService) sessionWindow(ctx context.Context, row store.Session) int {
	cfg := s.d.cfg.Get()
	tier, ok := cfg.Tiers[row.Tier]
	if !ok {
		tier = cfg.Tiers[cfg.LLM.DefaultTier]
	}
	model := strings.TrimSpace(row.ModelID)
	if model == "" {
		if tier.Endpoint != store.MyAgentEndpointName {
			return tier.ContextWindow
		}
		model = strings.TrimSpace(tier.Model)
		if channel := strings.TrimSpace(tier.Channel); channel != "" {
			model = channel + "/" + model
		}
	}
	s.mu.Lock()
	endpoints, engine := s.endpoints, s.engine
	s.mu.Unlock()
	if strings.HasPrefix(model, "official:") {
		id, real, valid := strings.Cut(strings.TrimPrefix(model, "official:"), "/")
		if valid && endpoints != nil {
			if ep, err := endpoints.endpointByID(ctx, id); err == nil {
				for _, m := range ep.Models {
					if m.ID == real && m.ContextWindow > 0 {
						return m.ContextWindow
					}
				}
			}
		}
		return tier.ContextWindow
	}
	var last api.SessionLastRoute
	// 旧记录没有请求模型键，聚合目录仍会按渠道和真实模型双重匹配。
	if json.Unmarshal(row.LastRouteJSON, &last) != nil || (last.RequestedModel != "" && last.RequestedModel != model) {
		last = api.SessionLastRoute{}
	}
	if engine != nil {
		if limit := engine.ContextWindow(ctx, model, last.Provider, last.Model); limit > 0 {
			return limit
		}
	}
	if last.RequestedModel == model && last.ContextWindow > 0 {
		return last.ContextWindow
	}
	return tier.ContextWindow
}

func (s *sessionService) activeWindow(ctx context.Context, row store.Session) int {
	if n := s.runningWindow(row.ID); n > 0 {
		return n
	}
	return s.sessionWindow(ctx, row)
}

// 状态广播也在开始执行前触发，不在这条路径阻塞等待远端模型目录。
func (s *sessionService) runningWindow(id string) int {
	if run := s.run(id); run != nil {
		if runner := run.currentRunner(); runner != nil {
			return runner.ContextWindow()
		}
	}
	return 0
}

// ContextWindow 由每个模型客户端单独持有，选路后的变更从下一步的压缩检查开始生效。
func (c *sessionModelClient) ContextWindow() int {
	if n := c.routedWindow.Load(); n > 0 {
		return int(n)
	}
	return c.resolved.contextWindow
}
