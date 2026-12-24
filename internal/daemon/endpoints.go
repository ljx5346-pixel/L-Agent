package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/llm"
	"github.com/ljx5346-pixel/L-Agent/internal/paths"
	"github.com/ljx5346-pixel/L-Agent/internal/providers/ledger"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// endpointIDPattern 是官方端点 ID 的合法字符集；ID 同时参与凭据引用名，禁止分隔符与控制字符。
var endpointIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)

// endpointService 管理可视化配置的官方 API 端点：加密保存 API Key、探测连通性、
// 拉取模型目录与查询官方余额，并向会话服务提供动态解密 Key 的官方客户端。
type endpointService struct {
	statelessService
	d      *deps
	logger *slog.Logger
	repo   store.OfficialEndpointRepo
	creds  store.CredentialStore
	// sessions 由 daemon 在装配阶段注入，供 config.migrate_local 热重载路由并返回档位。
	sessions *sessionService
	// providers 由 daemon 在装配阶段注入，用于取得共享 Token 账本。
	providers *providerService
	// 端点配置或密钥变更后不能复用旧账号的余额。
	balanceMu sync.RWMutex
	balances  map[string]endpointBalanceSnapshot
}

// newEndpointService 创建官方端点管理服务；仓储与 DPAPI 凭据库在构造时即就绪。
func newEndpointService(d *deps) *endpointService {
	return &endpointService{
		d:      d,
		logger: d.logger.With("module", "endpoints"),
		repo:   d.db.OfficialEndpoints(),
		creds:  store.NewCredentialStore(paths.Home()),
	}
}

func (*endpointService) Name() string { return "endpoints" }

// SetSessions 注入会话服务；daemon 在装配阶段调用一次。
func (s *endpointService) SetSessions(sessions *sessionService) {
	s.sessions = sessions
}

// SetProviders 注入渠道中心服务；daemon 在装配阶段调用一次。
func (s *endpointService) SetProviders(providers *providerService) {
	s.providers = providers
}

// ledgerService 返回共享 Token 账本；未注入时返回 nil。
func (s *endpointService) ledgerService() *ledger.Service {
	if s.providers == nil {
		return nil
	}
	s.providers.mu.Lock()
	defer s.providers.mu.Unlock()
	return s.providers.ledger
}

// enabledModelOptions 返回已启用且已配置 Key 的官方端点及其模型清单。
func (s *endpointService) enabledModelOptions(ctx context.Context) ([]api.OfficialEndpointModels, error) {
	rows, err := s.repo.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]api.OfficialEndpointModels, 0, len(rows))
	for _, ep := range rows {
		if !ep.Enabled || !s.hasKey(ep) {
			continue
		}
		models := make([]api.SessionModelOption, 0, len(ep.Models))
		for _, m := range ep.Models {
			name := m.Name
			if name == "" {
				name = m.ID
			}
			reasoning := m.Reasoning
			if reasoning == "" {
				reasoning = ep.DefaultReasoning
			}
			models = append(models, api.SessionModelOption{
				ID:            "official:" + ep.ID + "/" + m.ID,
				Name:          name,
				ContextWindow: m.ContextWindow,
				Reasoning:     reasoning,
			})
		}
		out = append(out, api.OfficialEndpointModels{
			EndpointID: ep.ID,
			Name:       ep.Name,
			Protocol:   ep.Protocol,
			BaseURL:    ep.BaseURL,
			Models:     models,
		})
	}
	return out, nil
}

// officialCredentialRef 返回官方端点 API Key 的 DPAPI 凭据引用名。
func officialCredentialRef(id string) string {
	return "official-" + id
}

// endpointNotFound 返回 -32060：官方端点不存在。
func endpointNotFound(id string) error {
	return codedError{code: api.ErrEndpointNotFound, msg: fmt.Sprintf("官方端点 %s 不存在", id)}
}

// endpointByID 读取官方端点，并把不存在映射为 -32060。
func (s *endpointService) endpointByID(ctx context.Context, id string) (store.OfficialEndpoint, error) {
	ep, err := s.repo.Get(ctx, strings.TrimSpace(id))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return store.OfficialEndpoint{}, endpointNotFound(id)
		}
		return store.OfficialEndpoint{}, mapStoreError(err)
	}
	return ep, nil
}

// loadAPIKey 解密读取端点保存的 API Key；未配置时返回空串与 nil。
func (s *endpointService) loadAPIKey(ep store.OfficialEndpoint) (string, error) {
	ref := strings.TrimSpace(ep.CredentialRef)
	if ref == "" || !s.creds.Exists(ref) {
		return "", nil
	}
	raw, err := s.creds.Load(ref)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(raw)), nil
}

// hasKey 判断端点是否已保存 API Key。
func (s *endpointService) hasKey(ep store.OfficialEndpoint) bool {
	ref := strings.TrimSpace(ep.CredentialRef)
	return ref != "" && s.creds.Exists(ref)
}

// maskAPIKey 返回 API Key 的脱敏摘要，供界面展示。
func maskAPIKey(key string) string {
	key = strings.TrimSpace(key)
	if key == "" {
		return ""
	}
	runes := []rune(key)
	if len(runes) <= 8 {
		return "****"
	}
	return string(runes[:4]) + "****" + string(runes[len(runes)-4:])
}

func (s *endpointService) RegisterRPC(r *rpc.Router) {
	rpc.Register(r, api.EndpointsList, func(ctx context.Context, _ *rpc.Conn, _ api.Empty) (api.EndpointsListResult, error) {
		return s.list(ctx)
	})
	rpc.Register(r, api.EndpointsSave, func(ctx context.Context, _ *rpc.Conn, p api.EndpointsSaveParams) (api.OfficialEndpointInfo, error) {
		return s.save(ctx, p)
	})
	rpc.Register(r, api.EndpointsDelete, func(ctx context.Context, _ *rpc.Conn, p api.EndpointsDeleteParams) (api.Empty, error) {
		return api.Empty{}, s.delete(ctx, p)
	})
	rpc.Register(r, api.EndpointsTest, func(ctx context.Context, _ *rpc.Conn, p api.EndpointsTestParams) (api.EndpointsTestResult, error) {
		return s.test(ctx, p)
	})
	rpc.Register(r, api.EndpointsModels, func(ctx context.Context, _ *rpc.Conn, p api.EndpointsModelsParams) (api.EndpointsModelsResult, error) {
		return s.models(ctx, p)
	})
	rpc.Register(r, api.EndpointsBalance, func(ctx context.Context, _ *rpc.Conn, p api.EndpointsBalanceParams) (api.EndpointsBalanceResult, error) {
		return s.balance(ctx, p)
	})
	rpc.Register(r, api.ConfigMigrateLocal, func(context.Context, *rpc.Conn, api.Empty) (api.TiersListResult, error) {
		return s.migrateLocal()
	})
}

// list 返回全部已配置官方端点（仅含 Key 摘要）与内置只读模板清单。
func (s *endpointService) list(ctx context.Context) (api.EndpointsListResult, error) {
	rows, err := s.repo.List(ctx)
	if err != nil {
		return api.EndpointsListResult{}, mapStoreError(err)
	}
	res := api.EndpointsListResult{
		Endpoints: make([]api.OfficialEndpointInfo, 0, len(rows)),
		Templates: make([]api.OfficialEndpointTemplate, 0),
	}
	for _, ep := range rows {
		res.Endpoints = append(res.Endpoints, s.toAPIEndpoint(ep))
	}
	for _, tpl := range store.OfficialEndpointTemplates() {
		res.Templates = append(res.Templates, api.OfficialEndpointTemplate{
			ID:               tpl.ID,
			Name:             tpl.Name,
			Preset:           tpl.Preset,
			Protocol:         tpl.Protocol,
			BaseURL:          tpl.BaseURL,
			Models:           toAPIOfficialModels(tpl.Models),
			DefaultReasoning: tpl.DefaultReasoning,
			SupportsBalance:  tpl.SupportsBalance,
		})
	}
	return res, nil
}

// toAPIEndpoint 把仓库行转为对外结构；API Key 只暴露 has_key 与 masked_key，不返回明文。
func (s *endpointService) toAPIEndpoint(ep store.OfficialEndpoint) api.OfficialEndpointInfo {
	hasKey := s.hasKey(ep)
	masked := ""
	if hasKey {
		if key, err := s.loadAPIKey(ep); err == nil {
			masked = maskAPIKey(key)
		}
	}
	return api.OfficialEndpointInfo{
		ID:               ep.ID,
		Name:             ep.Name,
		Preset:           ep.Preset,
		Protocol:         ep.Protocol,
		BaseURL:          ep.BaseURL,
		Enabled:          ep.Enabled,
		HasKey:           hasKey,
		MaskedKey:        masked,
		Models:           toAPIOfficialModels(ep.Models),
		DefaultReasoning: ep.DefaultReasoning,
		SupportsBalance:  ep.SupportsBalance,
		CreatedAt:        ep.CreatedAt,
		UpdatedAt:        ep.UpdatedAt,
	}
}

func toAPIOfficialModels(models []store.OfficialEndpointModel) []api.OfficialEndpointModel {
	out := make([]api.OfficialEndpointModel, 0, len(models))
	for _, m := range models {
		out = append(out, api.OfficialEndpointModel{
			ID:            m.ID,
			Name:          m.Name,
			ContextWindow: m.ContextWindow,
			Reasoning:     m.Reasoning,
		})
	}
	return out
}

func toStoreOfficialModels(models []api.OfficialEndpointModel) []store.OfficialEndpointModel {
	out := make([]store.OfficialEndpointModel, 0, len(models))
	for _, m := range models {
		out = append(out, store.OfficialEndpointModel{
			ID:            strings.TrimSpace(m.ID),
			Name:          strings.TrimSpace(m.Name),
			ContextWindow: m.ContextWindow,
			Reasoning:     strings.TrimSpace(m.Reasoning),
		})
	}
	return out
}

// save 新建或更新官方端点：传入空 apiKey 且为编辑已有端点时保留原加密凭据，
// 传入新 apiKey 时覆盖加密保存；明文 Key 不落库也不进入配置。
func (s *endpointService) save(ctx context.Context, p api.EndpointsSaveParams) (api.OfficialEndpointInfo, error) {
	id := strings.TrimSpace(p.ID)
	if !endpointIDPattern.MatchString(id) {
		return api.OfficialEndpointInfo{}, rpc.InvalidParams(fmt.Sprintf("端点 id 不合法：%q（只允许字母、数字、下划线、点与短横线）", p.ID))
	}
	protocol := strings.ToLower(strings.TrimSpace(p.Protocol))
	if protocol == "" {
		protocol = store.EndpointProtocolOpenAI
	}
	switch protocol {
	case store.EndpointProtocolOpenAI, store.EndpointProtocolAnthropic:
	default:
		return api.OfficialEndpointInfo{}, rpc.InvalidParams(fmt.Sprintf("protocol 只接受 openai 或 anthropic，实际为 %q", p.Protocol))
	}
	baseURL := strings.TrimRight(strings.TrimSpace(p.BaseURL), "/")
	if baseURL == "" {
		return api.OfficialEndpointInfo{}, rpc.InvalidParams("baseUrl 不能为空")
	}
	if u, err := url.Parse(baseURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return api.OfficialEndpointInfo{}, rpc.InvalidParams("baseUrl 必须是合法的 http(s) 地址")
	}

	existing, err := s.repo.Get(ctx, id)
	isNew := errors.Is(err, store.ErrNotFound)
	if err != nil && !isNew {
		return api.OfficialEndpointInfo{}, mapStoreError(err)
	}

	preset := strings.ToLower(strings.TrimSpace(p.Preset))
	if preset == "" {
		if !isNew {
			preset = existing.Preset
		} else {
			preset = protocol
		}
	}

	ep := store.OfficialEndpoint{
		ID:        id,
		Name:      strings.TrimSpace(p.Name),
		Preset:    preset,
		Protocol:  protocol,
		BaseURL:   baseURL,
		Enabled:   true,
		CreatedAt: existing.CreatedAt,
	}
	if isNew {
		ep.CredentialRef = officialCredentialRef(id)
		if tpl, ok := templateByID(preset, id); ok {
			if ep.Name == "" {
				ep.Name = tpl.Name
			}
			ep.Models = tpl.Models
			ep.DefaultReasoning = tpl.DefaultReasoning
			ep.SupportsBalance = tpl.SupportsBalance
		}
	} else {
		ep.Name = existing.Name
		ep.CredentialRef = existing.CredentialRef
		if ep.CredentialRef == "" {
			ep.CredentialRef = officialCredentialRef(id)
		}
		ep.Enabled = existing.Enabled
		ep.Models = existing.Models
		ep.DefaultReasoning = existing.DefaultReasoning
		ep.SupportsBalance = existing.SupportsBalance
	}
	if name := strings.TrimSpace(p.Name); name != "" {
		ep.Name = name
	}
	if ep.Name == "" {
		ep.Name = id
	}
	if p.Enabled != nil {
		ep.Enabled = *p.Enabled
	}
	if p.Models != nil {
		ep.Models = toStoreOfficialModels(p.Models)
	}
	if ep.Models == nil {
		ep.Models = []store.OfficialEndpointModel{}
	}
	if r := strings.TrimSpace(p.DefaultReasoning); r != "" {
		ep.DefaultReasoning = r
	}
	if p.SupportsBalance != nil {
		ep.SupportsBalance = *p.SupportsBalance
	}

	if key := strings.TrimSpace(p.APIKey); key != "" {
		if err := s.creds.Save(ep.CredentialRef, []byte(key)); err != nil {
			return api.OfficialEndpointInfo{}, rpc.InternalError(fmt.Sprintf("加密保存 API Key 失败：%v", err))
		}
	}

	saved, err := s.repo.Save(ctx, ep)
	if err != nil {
		return api.OfficialEndpointInfo{}, mapStoreError(err)
	}
	return s.toAPIEndpoint(saved), nil
}

// templateByID 按 ID 或预设标识匹配内置模板。
func templateByID(preset, id string) (store.OfficialEndpoint, bool) {
	for _, tpl := range store.OfficialEndpointTemplates() {
		if tpl.ID == id || tpl.Preset == preset {
			return tpl, true
		}
	}
	return store.OfficialEndpoint{}, false
}

// delete 删除官方端点并清理对应加密凭据。
func (s *endpointService) delete(ctx context.Context, p api.EndpointsDeleteParams) error {
	id := strings.TrimSpace(p.ID)
	if id == "" {
		return rpc.InvalidParams("id 不能为空")
	}
	ep, err := s.repo.Get(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return endpointNotFound(id)
		}
		return mapStoreError(err)
	}
	if err := s.repo.Delete(ctx, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return endpointNotFound(id)
		}
		return mapStoreError(err)
	}
	if ref := strings.TrimSpace(ep.CredentialRef); ref != "" {
		if err := s.creds.Delete(ref); err != nil {
			s.logger.Warn("清理官方端点凭据失败", "endpoint", id, "err", err)
		}
	}
	return nil
}

// test 使用保存的或临时传入的参数探测上游连通性；探测失败以结果里的 error 字段返回。
func (s *endpointService) test(ctx context.Context, p api.EndpointsTestParams) (api.EndpointsTestResult, error) {
	protocol := strings.ToLower(strings.TrimSpace(p.Protocol))
	baseURL := strings.TrimSpace(p.BaseURL)
	apiKey := strings.TrimSpace(p.APIKey)
	if id := strings.TrimSpace(p.ID); id != "" {
		ep, err := s.endpointByID(ctx, id)
		if err != nil {
			return api.EndpointsTestResult{}, err
		}
		if protocol == "" {
			protocol = ep.Protocol
		}
		if baseURL == "" {
			baseURL = ep.BaseURL
		}
		if apiKey == "" {
			key, keyErr := s.loadAPIKey(ep)
			if keyErr != nil {
				return api.EndpointsTestResult{Models: []string{}, Error: keyErr.Error()}, nil
			}
			apiKey = key
		}
	}
	if protocol == "" {
		protocol = store.EndpointProtocolOpenAI
	}
	if err := validateEndpointURL(baseURL); err != nil {
		return api.EndpointsTestResult{Models: []string{}, Error: err.Error()}, nil
	}
	start := time.Now()
	models, err := fetchModels(ctx, protocol, baseURL, apiKey)
	latency := time.Since(start).Milliseconds()
	if err != nil {
		return api.EndpointsTestResult{OK: false, LatencyMs: latency, Models: []string{}, Error: err.Error()}, nil
	}
	return api.EndpointsTestResult{OK: true, LatencyMs: latency, Models: models, Error: ""}, nil
}

// models 拉取指定官方端点的上游模型清单。
func (s *endpointService) models(ctx context.Context, p api.EndpointsModelsParams) (api.EndpointsModelsResult, error) {
	id := strings.TrimSpace(p.ID)
	if id == "" {
		return api.EndpointsModelsResult{}, rpc.InvalidParams("id 不能为空")
	}
	ep, err := s.endpointByID(ctx, id)
	if err != nil {
		return api.EndpointsModelsResult{}, err
	}
	key, err := s.loadAPIKey(ep)
	if err != nil {
		return api.EndpointsModelsResult{Models: []string{}, Error: err.Error()}, nil
	}
	models, err := fetchModels(ctx, ep.Protocol, ep.BaseURL, key)
	if err != nil {
		return api.EndpointsModelsResult{Models: []string{}, Error: err.Error()}, nil
	}
	return api.EndpointsModelsResult{Models: models}, nil
}

// balance 查询支持余额的官方端点账户余额（如 DeepSeek /user/balance）。
func (s *endpointService) balance(ctx context.Context, p api.EndpointsBalanceParams) (api.EndpointsBalanceResult, error) {
	id := strings.TrimSpace(p.ID)
	if id == "" {
		return api.EndpointsBalanceResult{}, rpc.InvalidParams("id 不能为空")
	}
	ep, err := s.endpointByID(ctx, id)
	if err != nil {
		return api.EndpointsBalanceResult{}, err
	}
	if !ep.SupportsBalance {
		return api.EndpointsBalanceResult{}, rpc.InvalidParams(fmt.Sprintf("官方端点 %s 不支持余额查询", ep.ID))
	}
	key, err := s.loadAPIKey(ep)
	if err != nil {
		return api.EndpointsBalanceResult{Balances: []api.EndpointBalance{}, Error: err.Error()}, nil
	}
	if key == "" {
		return api.EndpointsBalanceResult{Balances: []api.EndpointBalance{}, Error: "尚未配置 API Key"}, nil
	}
	result, err := fetchBalance(ctx, ep.BaseURL, key)
	if err == nil && result.Error == "" {
		s.balanceMu.Lock()
		if s.balances == nil {
			s.balances = make(map[string]endpointBalanceSnapshot)
		}
		s.balances[id] = endpointBalanceSnapshot{ep.UpdatedAt, result}
		s.balanceMu.Unlock()
	}
	return result, err
}

// migrateLocal 把残留的外部 DSH 档位改写为本机 myagent 端点，热重载路由并返回档位信息。
func (s *endpointService) migrateLocal() (api.TiersListResult, error) {
	if err := s.d.cfg.MigrateTiersToLocal(); err != nil {
		return api.TiersListResult{}, mapStoreError(err)
	}
	if s.sessions != nil {
		s.sessions.reloadRouter()
		return s.sessions.tiers(), nil
	}
	return api.TiersListResult{Items: []api.TierInfo{}}, nil
}

// validateEndpointURL 校验端点基址必须是合法的 http(s) 地址。
func validateEndpointURL(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return errors.New("baseUrl 不能为空")
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("baseUrl 必须是合法的 http(s) 地址：%q", raw)
	}
	return nil
}

// endpointHTTPClient 是探测与余额查询使用的短超时客户端。
func endpointHTTPClient() *http.Client {
	return &http.Client{Timeout: 20 * time.Second}
}

// fetchModels 拉取上游模型列表，兼容 OpenAI（{base}/models）与 Anthropic（{base}/v1/models）。
func fetchModels(ctx context.Context, protocol, baseURL, apiKey string) ([]string, error) {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		return nil, errors.New("baseUrl 不能为空")
	}
	endpoint := base + "/models"
	if strings.EqualFold(protocol, store.EndpointProtocolAnthropic) {
		if strings.HasSuffix(base, "/v1") {
			endpoint = base + "/models"
		} else {
			endpoint = base + "/v1/models"
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("构造请求失败：%w", err)
	}
	if strings.EqualFold(protocol, store.EndpointProtocolAnthropic) {
		req.Header.Set("anthropic-version", "2023-06-01")
		if apiKey != "" {
			req.Header.Set("x-api-key", apiKey)
		}
	} else if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := endpointHTTPClient().Do(req)
	if err != nil {
		return nil, fmt.Errorf("连接上游失败：%w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("读取响应失败：%w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		summary := strings.TrimSpace(string(raw))
		if len([]rune(summary)) > 200 {
			summary = string([]rune(summary)[:200])
		}
		return nil, fmt.Errorf("上游返回 HTTP %d：%s", resp.StatusCode, summary)
	}
	var payload struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("解析模型列表失败：%w", err)
	}
	models := make([]string, 0, len(payload.Data))
	for _, m := range payload.Data {
		if id := strings.TrimSpace(m.ID); id != "" {
			models = append(models, id)
		}
	}
	return models, nil
}

// fetchBalance 查询 OpenAI 兼容官方账户余额（DeepSeek GET {base}/user/balance）。
func fetchBalance(ctx context.Context, baseURL, apiKey string) (api.EndpointsBalanceResult, error) {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	base = strings.TrimSuffix(base, "/v1")
	if base == "" {
		return api.EndpointsBalanceResult{}, rpc.InvalidParams("baseUrl 不能为空")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/user/balance", nil)
	if err != nil {
		return api.EndpointsBalanceResult{}, rpc.InternalError(fmt.Sprintf("构造余额查询请求失败：%v", err))
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := endpointHTTPClient().Do(req)
	if err != nil {
		return api.EndpointsBalanceResult{Balances: []api.EndpointBalance{}, Error: fmt.Sprintf("连接上游失败：%v", err)}, nil
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return api.EndpointsBalanceResult{Balances: []api.EndpointBalance{}, Error: fmt.Sprintf("读取响应失败：%v", err)}, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return api.EndpointsBalanceResult{Balances: []api.EndpointBalance{}, Error: fmt.Sprintf("上游返回 HTTP %d：%s", resp.StatusCode, strings.TrimSpace(string(raw)))}, nil
	}
	var payload struct {
		IsAvailable  bool `json:"is_available"`
		BalanceInfos []struct {
			Currency        string `json:"currency"`
			TotalBalance    string `json:"total_balance"`
			GrantedBalance  string `json:"granted_balance"`
			ToppedUpBalance string `json:"topped_up_balance"`
		} `json:"balance_infos"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return api.EndpointsBalanceResult{Balances: []api.EndpointBalance{}, Error: fmt.Sprintf("解析余额响应失败：%v", err)}, nil
	}
	res := api.EndpointsBalanceResult{
		IsAvailable: payload.IsAvailable,
		Balances:    make([]api.EndpointBalance, 0, len(payload.BalanceInfos)),
	}
	for _, b := range payload.BalanceInfos {
		res.Balances = append(res.Balances, api.EndpointBalance{
			Currency:        b.Currency,
			TotalBalance:    b.TotalBalance,
			GrantedBalance:  b.GrantedBalance,
			ToppedUpBalance: b.ToppedUpBalance,
		})
	}
	return res, nil
}

// officialClient 是官方端点的 llm.Client：每次发起请求前动态解密读取 API Key，
// 构造对应协议的客户端并把上游模型名改写为真实模型 ID。
type officialClient struct {
	svc       *endpointService
	ledger    *ledger.Service
	ep        store.OfficialEndpoint
	modelID   string
	taskID    string
	taskTitle string
}

func (c *officialClient) Stream(ctx context.Context, req llm.ChatRequest) (llm.Stream, error) {
	apiKey, err := c.svc.loadAPIKey(c.ep)
	if err != nil {
		return nil, fmt.Errorf("读取官方端点 %s 的 API Key 失败：%w", c.ep.ID, err)
	}
	cfg := llm.EndpointConfig{
		Protocol: c.ep.Protocol,
		BaseURL:  c.ep.BaseURL,
		APIKey:   apiKey,
	}
	var inner llm.Client
	switch strings.ToLower(strings.TrimSpace(c.ep.Protocol)) {
	case llm.ProtocolOpenAI:
		inner = llm.NewOpenAIClient(cfg)
	case llm.ProtocolAnthropic:
		inner = llm.NewAnthropicClient(cfg)
	default:
		return nil, fmt.Errorf("官方端点 %s 不支持协议 %q", c.ep.ID, c.ep.Protocol)
	}
	req.Model = c.modelID
	started := time.Now()
	stream, err := inner.Stream(ctx, req)
	if err != nil {
		if c.ledger != nil {
			_ = c.ledger.RecordComm(context.Background(), ledger.CommRecord{
				Source:     ledger.CommSourceOfficial,
				Provider:   "official:" + c.ep.ID,
				Model:      c.modelID,
				TaskID:     c.taskID,
				TaskTitle:  c.taskTitle,
				TaskSource: ledger.TaskSourceSession,
				ErrorMsg:   err.Error(),
				DurationMs: time.Since(started).Milliseconds(),
			})
		}
		return nil, err
	}
	if c.ledger == nil {
		return stream, nil
	}
	return &officialMeteredStream{
		inner:     stream,
		ledger:    c.ledger,
		provider:  "official:" + c.ep.ID,
		model:     c.modelID,
		taskID:    c.taskID,
		taskTitle: c.taskTitle,
		svc:       c.svc,
		started:   started,
	}, nil
}

// officialMeteredStream 在流结束后把用量写入账本，provider 记为 official:<epID>。
type officialMeteredStream struct {
	inner     llm.Stream
	ledger    *ledger.Service
	provider  string
	model     string
	taskID    string
	taskTitle string
	svc       *endpointService
	started   time.Time
	usage     *llm.Usage
	firstSeen bool
	ttftMs    int64
	streamErr error
	recorded  bool
}

func (s *officialMeteredStream) Next() (llm.StreamEvent, error) {
	ev, err := s.inner.Next()
	if err == nil {
		if ev.Type == llm.EventUsage && ev.Usage != nil {
			s.usage = ev.Usage
		}
		if !s.firstSeen && isContentEventType(ev.Type) {
			s.firstSeen = true
			s.ttftMs = time.Since(s.started).Milliseconds()
		}
		return ev, nil
	}
	if !errors.Is(err, io.EOF) {
		s.streamErr = err
	}
	s.record()
	return ev, err
}

func (s *officialMeteredStream) Close() error {
	s.record()
	return s.inner.Close()
}

func (s *officialMeteredStream) record() {
	if s.recorded || s.ledger == nil {
		return
	}
	s.recorded = true
	usage := llm.Usage{}
	if s.usage != nil {
		usage = *s.usage
	}
	errMsg := ""
	if s.streamErr != nil {
		errMsg = s.streamErr.Error()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.ledger.RecordComm(ctx, ledger.CommRecord{
		Source:     ledger.CommSourceOfficial,
		Provider:   s.provider,
		Model:      s.model,
		TaskID:     s.taskID,
		TaskTitle:  s.taskTitle,
		TaskSource: ledger.TaskSourceSession,
		ErrorMsg:   errMsg,
		TTFTMs:     s.ttftMs,
		DurationMs: time.Since(s.started).Milliseconds(),
		Usage:      usage,
	}); err != nil && s.svc != nil {
		s.svc.logger.Warn("记录官方端点用量失败", "provider", s.provider, "model", s.model, "err", err)
	}
}

// isContentEventType 判断流事件是否为模型开始产出内容，用于首字延迟计时。
func isContentEventType(eventType string) bool {
	switch eventType {
	case llm.EventTextDelta, llm.EventReasoningDelta, llm.EventToolCallStart, llm.EventToolCallDelta:
		return true
	default:
		return false
	}
}
