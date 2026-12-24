package llm

import (
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync"
)

var (
	// ErrUnknownTier 表示请求的模型档位未在路由表中配置。
	ErrUnknownTier = errors.New("llm: 未知的模型档位")
	// ErrUnknownEndpoint 表示档位引用的模型端点未配置。
	ErrUnknownEndpoint = errors.New("llm: 未知的模型端点")
	// ErrUnsupportedProtocol 表示端点声明了不受支持的协议类型。
	ErrUnsupportedProtocol = errors.New("llm: 不支持的模型协议")
)

// ResolvedTier 是档位经路由解析后的完整模型参数。
type ResolvedTier struct {
	Name          string
	Endpoint      string
	Protocol      string
	Model         string
	Reasoning     string
	ContextWindow int
}

// Router 按端点配置与档位配置解析模型档位，返回对应的 Client 与 ResolvedTier。
type Router struct {
	mu        sync.RWMutex
	endpoints map[string]EndpointConfig
	tiers     map[string]TierConfig
	clients   map[string]Client
}

// NewRouter 创建模型档位路由器，内部复制配置映射以避免外部后续变更造成竞态。
func NewRouter(endpoints map[string]EndpointConfig, tiers map[string]TierConfig) *Router {
	return &Router{
		endpoints: maps.Clone(endpoints),
		tiers:     maps.Clone(tiers),
		clients:   make(map[string]Client, len(endpoints)),
	}
}

// Reload 用新的端点与档位表替换当前配置，并清空已缓存的客户端，
// 使后续解析立即使用新配置；nil 接收者忽略调用。
func (r *Router) Reload(endpoints map[string]EndpointConfig, tiers map[string]TierConfig) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.endpoints = maps.Clone(endpoints)
	r.tiers = maps.Clone(tiers)
	r.clients = make(map[string]Client, len(endpoints))
	r.mu.Unlock()
}

// Resolve 解析指定档位，返回对应端点的 Client 与拼装后的 ResolvedTier。
// 存在 channel 时模型名拼装为 <channel>/<model>，并保留 reasoning 与 context_window。
// 未知档位返回包装 ErrUnknownTier 的错误。
func (r *Router) Resolve(tier string) (Client, ResolvedTier, error) {
	if r == nil {
		return nil, ResolvedTier{}, fmt.Errorf("%w: %q", ErrUnknownTier, tier)
	}

	r.mu.RLock()
	tierCfg, ok := r.tiers[tier]
	if !ok {
		r.mu.RUnlock()
		return nil, ResolvedTier{}, fmt.Errorf("%w: %q", ErrUnknownTier, tier)
	}
	epCfg, epOK := r.endpoints[tierCfg.Endpoint]
	client := r.clients[tierCfg.Endpoint]
	r.mu.RUnlock()

	if !epOK {
		return nil, ResolvedTier{}, fmt.Errorf("%w: %q", ErrUnknownEndpoint, tierCfg.Endpoint)
	}

	if client == nil {
		created, err := newEndpointClient(epCfg)
		if err != nil {
			return nil, ResolvedTier{}, err
		}
		r.mu.Lock()
		if existing := r.clients[tierCfg.Endpoint]; existing != nil {
			client = existing
		} else {
			r.clients[tierCfg.Endpoint] = created
			client = created
		}
		r.mu.Unlock()
	}

	model := strings.TrimSpace(tierCfg.Model)
	if ch := strings.TrimSpace(tierCfg.Channel); ch != "" {
		model = ch + "/" + model
	}

	return client, ResolvedTier{
		Name:          tier,
		Endpoint:      tierCfg.Endpoint,
		Protocol:      epCfg.Protocol,
		Model:         model,
		Reasoning:     tierCfg.Reasoning,
		ContextWindow: tierCfg.ContextWindow,
	}, nil
}

func newEndpointClient(cfg EndpointConfig) (Client, error) {
	switch strings.ToLower(strings.TrimSpace(cfg.Protocol)) {
	case ProtocolOpenAI:
		return NewOpenAIClient(cfg), nil
	case ProtocolAnthropic:
		return NewAnthropicClient(cfg), nil
	default:
		return nil, fmt.Errorf("%w: %q", ErrUnsupportedProtocol, cfg.Protocol)
	}
}
