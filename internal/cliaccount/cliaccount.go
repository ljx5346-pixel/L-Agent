// Package cliaccount 负责 claude、codex 两个 CLI 工具登录凭证文件的整体快照与覆盖，
// 供账号切换功能使用。两者的登录态都落在普通文件里（不是系统密钥环），可以安全地整体
// 备份/覆盖；agy 的登录态走系统密钥环，不在本包范围内。
package cliaccount

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// 工具标识，取值须与 store.CLIAccountTool* 一致。
const (
	Claude = "claude"
	Codex  = "codex"
)

// ErrUnsupportedTool 表示工具标识不在本包支持范围内。
var ErrUnsupportedTool = errors.New("cliaccount: 不支持的工具标识")

// CredentialPath 返回该工具登录凭证在本机的落盘路径。
// claude 把配置与登录态合并存在 <home>/.claude.json 一个文件里；
// codex 优先使用 CODEX_HOME，默认目录为 <home>/.codex。
func CredentialPath(tool string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("cliaccount: 读取用户目录失败: %w", err)
	}
	switch tool {
	case Claude:
		return filepath.Join(home, ".claude.json"), nil
	case Codex:
		if dir := os.Getenv("CODEX_HOME"); dir != "" {
			return filepath.Join(dir, "auth.json"), nil
		}
		return filepath.Join(home, ".codex", "auth.json"), nil
	default:
		return "", fmt.Errorf("%w: %s", ErrUnsupportedTool, tool)
	}
}

// Backup 读取该工具当前生效的凭证文件原始内容；文件不存在时返回 (nil, nil)，
// 表示当前本机未登录该工具，调用方据此判断不可保存为账号快照。
func Backup(tool string) ([]byte, error) {
	path, err := CredentialPath(tool)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("cliaccount: 读取 %s 凭证文件失败: %w", tool, err)
	}
	return data, nil
}

// Restore 把 data 整体写回该工具的凭证文件：先写临时文件再原子改名，
// 避免进程中途被打断时留下半截覆盖的凭证文件。
func Restore(tool string, data []byte) error {
	path, err := CredentialPath(tool)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("cliaccount: 创建 %s 凭证目录失败: %w", tool, err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return fmt.Errorf("cliaccount: 写入 %s 临时凭证文件失败: %w", tool, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("cliaccount: 覆盖 %s 凭证文件失败: %w", tool, err)
	}
	return nil
}

type codexAuth struct {
	Tokens struct {
		Account string `json:"account_id"`
		Owner   string `json:"login_owner_id"`
		Access  string `json:"access_token"`
	} `json:"tokens"`
}

type claudeConfig struct {
	OAuthAccount struct {
		AccountUUID      string `json:"accountUuid"`
		OrganizationUUID string `json:"organizationUuid"`
		EmailAddress     string `json:"emailAddress"`
	} `json:"oauthAccount"`
}

// SupportsBinding 报告指定 CLI 工具是否支持核对本机登录身份以确认账号绑定。
func SupportsBinding(tool string) bool {
	return tool == Claude || tool == Codex
}

// SameAccount 判断两份凭证快照是否对应同一登录账号。只比较非敏感身份字段，不返回认证材料。
func SameAccount(tool string, a, b []byte) bool {
	switch tool {
	case Codex:
		return SameCodexAccount(a, b)
	case Claude:
		return SameClaudeAccount(a, b)
	default:
		return false
	}
}

// SameClaudeAccount 判断两份 ~/.claude.json 快照是否属于同一 Claude 登录身份。
// 仅比对非敏感的 oauthAccount 标识字段；字段缺失且原文不同时保守返回 false。
func SameClaudeAccount(a, b []byte) bool {
	if bytes.Equal(a, b) {
		return len(a) > 0
	}
	var x, y claudeConfig
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	if x.OAuthAccount.AccountUUID != "" || y.OAuthAccount.AccountUUID != "" {
		if x.OAuthAccount.AccountUUID == "" || x.OAuthAccount.AccountUUID != y.OAuthAccount.AccountUUID {
			return false
		}
		if x.OAuthAccount.OrganizationUUID != "" || y.OAuthAccount.OrganizationUUID != "" {
			return x.OAuthAccount.OrganizationUUID == y.OAuthAccount.OrganizationUUID
		}
		return true
	}
	if x.OAuthAccount.EmailAddress != "" && strings.EqualFold(x.OAuthAccount.EmailAddress, y.OAuthAccount.EmailAddress) {
		return true
	}
	return false
}

// SameCodexAccount 同一登录人可以切换多个工作区，令牌刷新后仍需同时匹配登录人和工作区。
func SameCodexAccount(a, b []byte) bool {
	if bytes.Equal(a, b) {
		return len(a) > 0
	}
	var x, y codexAuth
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	return x.Tokens.Account != "" && x.Tokens.Account == y.Tokens.Account &&
		x.Tokens.Owner != "" && x.Tokens.Owner == y.Tokens.Owner
}

// CodexPlan 只用于展示。切换工作区后 ID 令牌可能仍显示个人套餐，访问令牌才对应所选工作区。
func CodexPlan(data []byte) string {
	var auth codexAuth
	if json.Unmarshal(data, &auth) != nil {
		return ""
	}
	parts := strings.Split(auth.Tokens.Access, ".")
	if len(parts) != 3 {
		return ""
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var claims struct {
		Auth struct {
			Plan string `json:"chatgpt_plan_type"`
		} `json:"https://api.openai.com/auth"`
	}
	if json.Unmarshal(raw, &claims) != nil {
		return ""
	}
	return claims.Auth.Plan
}
