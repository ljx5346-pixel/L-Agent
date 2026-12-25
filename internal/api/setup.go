package api

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

var WorkspaceSetup = Method[SetupRequest, SetupReport]{"workspace.setup"}

const MCPName = "L"
const SetupMCP = MCPName + " MCP"

type SetupRequest struct {
	Path string `json:"path"`
	// 检测和保存偏好都不会执行项目变更。
	Action string `json:"action"`
	// 每个客户端单独授权，replace- 前缀仅用于确认替换同名冲突项。
	Selected    []string          `json:"selected,omitempty"`
	Preferences *SetupPreferences `json:"preferences,omitempty"`
}

type SetupPreferences struct {
	Disabled bool     `json:"disabled"`
	Ignored  []string `json:"ignored"`
	// 默认取消勾选的操作，按操作标识跨项目复用。
	Excluded []string `json:"excluded"`
}

type SetupItem struct {
	ID     string `json:"id"`
	Group  string `json:"group"`
	Label  string `json:"label"`
	Detail string `json:"detail"`
	// ready 已就绪，pending 可执行，conflict 需明确选择，optional 为可选操作，blocked 仅提示。
	State string `json:"state"`
}

type SetupReport struct {
	Mode        string           `json:"mode"`
	Outer       []string         `json:"outer"`
	Items       []SetupItem      `json:"items"`
	Preferences SetupPreferences `json:"preferences"`
	Log         []string         `json:"log"`
}

// SystemFeaturesGet 读取内置功能的默认档位配置；只读，不接受任何写操作。
var SystemFeaturesGet = Method[Empty, SystemFeaturesResult]{"system_features.get"}

// SystemFeaturesSet 写入内置功能的默认档位配置；写入前校验档位存在。
var SystemFeaturesSet = Method[SystemFeaturesSetParams, Empty]{"system_features.set"}

// SystemFeaturesResult 是 system_features.get 的返回结果。
type SystemFeaturesResult struct {
	// ExecutorAdminTier 是下发器管理会话使用的档位，对应 YAML system_features.executor_admin.tier。
	ExecutorAdminTier string `json:"executorAdminTier"`
	// Tiers 是当前可选档位名，按字典序排列，供前端下拉联动使用。
	Tiers []string `json:"tiers"`
}

// SystemFeaturesSetParams 是 system_features.set 的参数。
type SystemFeaturesSetParams struct {
	// ExecutorAdminTier 是下发器管理会话要使用的档位名，须存在于 tiers。
	ExecutorAdminTier string `json:"executorAdminTier"`
}

// ReadSystemFeatures 返回当前内置功能默认档位与可选档位列表。
func ReadSystemFeatures(cfg *store.ConfigFile) SystemFeaturesResult {
	c := cfg.Get()
	names := slices.Sorted(maps.Keys(c.Tiers))
	return SystemFeaturesResult{
		ExecutorAdminTier: c.SystemFeatures.ExecutorAdmin.Tier,
		Tiers:             names,
	}
}

// SaveSystemFeatures 写入下发器管理会话的默认档位。
// 写入前先做与 store 侧 validate() 相同的存在性校验，避免把不存在的档位名写进 config.yaml。
func SaveSystemFeatures(cfg *store.ConfigFile, p SystemFeaturesSetParams) error {
	tier := strings.TrimSpace(p.ExecutorAdminTier)
	if _, ok := cfg.Get().Tiers[tier]; !ok {
		return fmt.Errorf("%w: system_features.executor_admin.tier 未在 tiers 中定义，实际为 %q",
			store.ErrInvalidConfig, p.ExecutorAdminTier)
	}
	return cfg.Update(func(c *store.Config) {
		c.SystemFeatures.ExecutorAdmin.Tier = tier
	})
}
