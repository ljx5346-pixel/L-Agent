//go:build !windows

package store

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
)

// ErrCredentialNotFound 表示凭据文件不存在，由 daemon 层映射为账号不存在类错误。
var ErrCredentialNotFound = errors.New("凭据文件不存在")

// errCredentialUnsupported 是非 Windows 构建的占位错误：DPAPI 只在 Windows 上提供。
var errCredentialUnsupported = errors.New("凭据加密仅支持 Windows（DPAPI）")

// safeRefPattern 是凭据引用名的合法字符集；引用名同时充当文件名，故禁止分隔符与控制字符。
var safeRefPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.@-]{0,127}$`)

// CredentialStore 以平台提供的用户态加密保存账号凭据 JSON。
// Windows 上由 credentials_windows.go 用 DPAPI 实现；其余平台只保留占位实现，保证跨平台可静态检查。
type CredentialStore interface {
	// Save 加密并覆盖写入 ref 对应的凭据；ref 非法时返回错误。
	Save(ref string, plaintext []byte) error
	// Load 读取并解密 ref 对应的凭据；文件不存在时返回包装 ErrCredentialNotFound 的错误。
	Load(ref string) ([]byte, error)
	// Delete 删除 ref 对应的凭据；文件不存在不视为错误。
	Delete(ref string) error
	// Exists 判断 ref 对应的凭据文件是否存在。
	Exists(ref string) bool
}

// NewCredentialStore 以数据根目录 home 创建凭据仓库，凭据目录为 <home>/credentials。
// 服务进程传 paths.Home() 即 <MYAGENT_HOME>/credentials；离线迁移工具可传待校验的目录。
func NewCredentialStore(home string) CredentialStore {
	return &credentialStore{dir: filepath.Join(home, "credentials")}
}

type credentialStore struct {
	dir string
}

// path 返回 ref 对应的密文文件路径，ref 非法时返回错误。
func (s *credentialStore) path(ref string) (string, error) {
	if !safeRefPattern.MatchString(ref) {
		return "", fmt.Errorf("凭据引用名不合法: %q", ref)
	}
	return filepath.Join(s.dir, ref+".dpapi"), nil
}

func (s *credentialStore) Save(ref string, plaintext []byte) error {
	if _, err := s.path(ref); err != nil {
		return err
	}
	if len(plaintext) == 0 {
		return errors.New("凭据内容不能为空")
	}
	return errCredentialUnsupported
}

func (s *credentialStore) Load(ref string) ([]byte, error) {
	name, err := s.path(ref)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(name); errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s", ErrCredentialNotFound, ref)
	}
	return nil, errCredentialUnsupported
}

func (s *credentialStore) Delete(ref string) error {
	if _, err := s.path(ref); err != nil {
		return err
	}
	return errCredentialUnsupported
}

func (s *credentialStore) Exists(ref string) bool {
	name, err := s.path(ref)
	if err != nil {
		return false
	}
	info, err := os.Stat(name)
	return err == nil && !info.IsDir()
}
