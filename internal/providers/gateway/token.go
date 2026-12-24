// 网关访问令牌的读取、生成与脱敏。
//
// 借鉴自 JetHub（MIT License, Copyright (c) 2026 Jet）的 openai-gateway/auth.ts。
package gateway

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// tokenPrefix 是访问令牌的固定前缀，便于在日志与配置里一眼识别。
const tokenPrefix = "ma-"

// tokenRandomBytes 是随机部分的字节数；base64url 编码后定长 43 位，
// 定长让「文件里是我们写的东西」这件事可以被机械判定，从而把损坏与用户自己换过区分开。
const tokenRandomBytes = 32

// tokenPattern 是本程序生成的令牌形态；不符合该形态的既有内容一律报错而不静默更换：
// 静默换新会让所有已配置的客户端同时 401，而客户端只看到一句 unauthorized，无从判断原因。
var tokenPattern = regexp.MustCompile(`^ma-[A-Za-z0-9_-]{43}$`)

// TokenSource 描述令牌的来源与本体。
type TokenSource struct {
	// Value 是令牌本体。
	Value string
	// Path 是令牌文件路径。
	Path string
	// Created 表示本次调用新生成了令牌。
	Created bool
}

// expandUserHome 展开路径开头的 ~ 为当前用户主目录。
func expandUserHome(p string) string {
	if p == "~" {
		return userHomeDir()
	}
	if strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		return filepath.Join(userHomeDir(), p[2:])
	}
	return p
}

func userHomeDir() string {
	if h, err := os.UserHomeDir(); err == nil && h != "" {
		return h
	}
	return os.Getenv("USERPROFILE")
}

// LoadOrCreateToken 读取令牌文件；文件不存在或内容为空时生成一个 32 字节随机令牌并原子写入。
// 内容有值但不符合本程序生成的形态时报错，提示删除文件后重建，避免已配置的客户端集体失效。
func LoadOrCreateToken(path string) (TokenSource, error) {
	file := expandUserHome(strings.TrimSpace(path))
	if file == "" {
		return TokenSource{}, errors.New("网关令牌文件路径不能为空")
	}

	stored := ""
	if raw, err := os.ReadFile(file); err == nil {
		stored = strings.TrimSpace(string(raw))
	} else if !errors.Is(err, os.ErrNotExist) {
		return TokenSource{}, fmt.Errorf("读取网关令牌文件 %s: %w", file, err)
	}

	if stored != "" {
		if !tokenPattern.MatchString(stored) {
			return TokenSource{}, fmt.Errorf(
				"网关令牌文件内容异常（不是本程序生成的形态）：%s；如需更换请删除该文件后重新启动网关", file)
		}
		return TokenSource{Value: stored, Path: file}, nil
	}

	buf := make([]byte, tokenRandomBytes)
	if _, err := rand.Read(buf); err != nil {
		return TokenSource{}, fmt.Errorf("生成网关令牌: %w", err)
	}
	token := tokenPrefix + base64.RawURLEncoding.EncodeToString(buf)

	if err := writeTokenAtomic(file, token); err != nil {
		// 并发启动时另一进程可能已经落盘，优先复用它，避免出现两个都有效却互相冲突的令牌。
		if raw, readErr := os.ReadFile(file); readErr == nil {
			existing := strings.TrimSpace(string(raw))
			if tokenPattern.MatchString(existing) {
				return TokenSource{Value: existing, Path: file}, nil
			}
		}
		return TokenSource{}, err
	}
	return TokenSource{Value: token, Path: file, Created: true}, nil
}

// writeTokenAtomic 先写同目录临时文件再改名覆盖，权限 0600；进程中断不会留下半截令牌。
func writeTokenAtomic(path, token string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("创建令牌目录 %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return fmt.Errorf("创建令牌临时文件: %w", err)
	}
	tmpName := tmp.Name()
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return fmt.Errorf("设置令牌文件权限: %w", err)
	}
	if _, err := tmp.WriteString(token); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return fmt.Errorf("写入令牌临时文件: %w", err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("关闭令牌临时文件: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("改名覆盖令牌文件 %s: %w", path, err)
	}
	return nil
}

// MaskToken 返回脱敏后的令牌：保留前缀与末 4 位，其余以 * 代替。
func MaskToken(token string) string {
	if token == "" {
		return ""
	}
	const tail = 4
	if len(token) <= len(tokenPrefix)+tail {
		return tokenPrefix + strings.Repeat("*", len(token))
	}
	return tokenPrefix + strings.Repeat("*", len(token)-len(tokenPrefix)-tail) + token[len(token)-tail:]
}
