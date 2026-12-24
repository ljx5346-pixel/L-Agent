//go:build windows

package store

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"unsafe"

	"golang.org/x/sys/windows"
)

// ErrCredentialNotFound 表示凭据文件不存在，由 daemon 层映射为账号不存在类错误。
var ErrCredentialNotFound = errors.New("凭据文件不存在")

// safeRefPattern 是凭据引用名的合法字符集；引用名同时充当文件名，故禁止分隔符与控制字符。
var safeRefPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.@-]{0,127}$`)

// CredentialStore 以 Windows DPAPI（当前用户范围）加密保存账号凭据 JSON。
// 每条凭据落 <HOME>/credentials/<safe_ref>.dpapi，写入走临时文件改名，避免留下半截密文。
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
	name, err := s.path(ref)
	if err != nil {
		return err
	}
	if len(plaintext) == 0 {
		return errors.New("凭据内容不能为空")
	}
	enc, err := protectData(plaintext)
	if err != nil {
		return fmt.Errorf("加密凭据 %s: %w", ref, err)
	}
	if err := writeFileAtomic(name, enc); err != nil {
		return fmt.Errorf("写入凭据 %s: %w", ref, err)
	}
	return nil
}

func (s *credentialStore) Load(ref string) ([]byte, error) {
	name, err := s.path(ref)
	if err != nil {
		return nil, err
	}
	enc, err := os.ReadFile(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s", ErrCredentialNotFound, ref)
	}
	if err != nil {
		return nil, fmt.Errorf("读取凭据 %s: %w", ref, err)
	}
	out, err := unprotectData(enc)
	if err != nil {
		return nil, fmt.Errorf("解密凭据 %s: %w", ref, err)
	}
	return out, nil
}

func (s *credentialStore) Delete(ref string) error {
	name, err := s.path(ref)
	if err != nil {
		return err
	}
	if err := os.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("删除凭据 %s: %w", ref, err)
	}
	return nil
}

func (s *credentialStore) Exists(ref string) bool {
	name, err := s.path(ref)
	if err != nil {
		return false
	}
	info, err := os.Stat(name)
	return err == nil && !info.IsDir()
}

// protectData 以当前用户作用域调用 CryptProtectData，返回密文副本；
// 密文只能由同一用户在同一台机器上解密，换用户或换机器都无法还原。
func protectData(plaintext []byte) ([]byte, error) {
	in := blobOf(plaintext)
	var out windows.DataBlob
	if err := windows.CryptProtectData(&in, nil, nil, 0, nil, 0, &out); err != nil {
		return nil, err
	}
	return consumeBlob(&out), nil
}

// unprotectData 以当前用户范围调用 CryptUnprotectData，返回明文副本。
func unprotectData(ciphertext []byte) ([]byte, error) {
	in := blobOf(ciphertext)
	var out windows.DataBlob
	if err := windows.CryptUnprotectData(&in, nil, nil, 0, nil, 0, &out); err != nil {
		return nil, err
	}
	return consumeBlob(&out), nil
}

// blobOf 把 Go 切片包装为 DATA_BLOB；空切片指向 nil，长度为零。
func blobOf(b []byte) windows.DataBlob {
	if len(b) == 0 {
		return windows.DataBlob{}
	}
	return windows.DataBlob{Size: uint32(len(b)), Data: &b[0]}
}

// consumeBlob 拷贝出 DATA_BLOB 的内容并释放其内存，避免调用方持有 unsafe 视图。
func consumeBlob(b *windows.DataBlob) []byte {
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(b.Data)))
	if b.Size == 0 || b.Data == nil {
		return nil
	}
	out := make([]byte, b.Size)
	copy(out, unsafe.Slice(b.Data, b.Size))
	return out
}
