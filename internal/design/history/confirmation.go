package history

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/design/catalog"
	"github.com/ljx5346-pixel/L-Agent/internal/paths"
)

// Confirmed 记录工作区内某份稿件（方案）当前被用户确认的不可变修订。
// 确认只引用已封存的修订号与源码摘要，不复制源码，也不随当前稿推进自动改变。
type Confirmed struct {
	// SchemeID 是稿件（方案）的稳定 ID；同一分叉方案组内各方案各自独立确认。
	SchemeID string `json:"schemeId"`
	Name     string `json:"name"`
	// Revision 是已封存并获用户确认的修订号，与 SchemeID 共同定位不可变快照。
	Revision int    `json:"revision"`
	Digest   string `json:"digest"`
	// ConfirmedAt 是用户确认时间，Unix 毫秒。
	ConfirmedAt int64 `json:"confirmedAt"`
}

type confirmationFile struct {
	Version int                  `json:"version"`
	Schemes map[string]Confirmed `json:"schemes"`
}

const (
	confirmationVersion  = 1
	confirmationsDirName = "confirmations"
)

// confirmationPath 按工作区真实根路径散列定位确认记录，独立稿归属独立槽位，
// 避免不同工作区相同 ID 互相覆盖，也不把确认记录写进稿件源码目录。
func (s *Store) confirmationPath(workspace string) (string, error) {
	home := paths.Home()
	if strings.TrimSpace(home) == "" {
		return "", fmt.Errorf("%w: 设计数据目录未就绪", catalog.ErrInvalid)
	}
	base := strings.TrimSpace(workspace)
	if base == "" {
		base = "\x00standalone"
	} else if abs, err := filepath.Abs(base); err == nil {
		base = abs
	}
	if resolved, err := filepath.EvalSymlinks(base); err == nil {
		base = resolved
	}
	key := sha256Hex(strings.ToLower(filepath.Clean(base)))
	return filepath.Join(home, "design", confirmationsDirName, key+".json"), nil
}

func sha256Hex(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func (s *Store) readConfirmations(workspace string) (confirmationFile, string, error) {
	path, err := s.confirmationPath(workspace)
	if err != nil {
		return confirmationFile{}, "", err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return confirmationFile{Version: confirmationVersion, Schemes: map[string]Confirmed{}}, path, nil
		}
		return confirmationFile{}, path, err
	}
	var file confirmationFile
	if err := json.Unmarshal(raw, &file); err != nil {
		return confirmationFile{}, path, fmt.Errorf("%w: 确认记录损坏", catalog.ErrConflict)
	}
	if file.Schemes == nil {
		file.Schemes = map[string]Confirmed{}
	}
	return file, path, nil
}

// Confirm 把指定稿件已封存的 revision 记录为用户确认的不可变修订。
// 当前稿若有未封存改动会先封存再确认当前修订；显式指定历史 revision 时只确认该已封存修订，
// 不跟随最新稿；校验失败、冲突或写入失败均保留上次确认不变。
func (s *Store) Confirm(ctx context.Context, workspace, id string, expectedRevision, revision int) (Confirmed, error) {
	d, unlock, err := s.open(ctx, workspace, id)
	if err != nil {
		return Confirmed{}, err
	}
	defer unlock()

	var target Version
	if revision <= 0 {
		if err := d.expect(expectedRevision); err != nil {
			return Confirmed{}, err
		}
		rec, _, snapErr := s.snapshot(ctx, d)
		if snapErr != nil {
			return Confirmed{}, snapErr
		}
		// snapshot 可能在内容变化时推进修订号，后续按新修订校验快照存在。
		d.Record = rec
		target, err = d.version(rec.Manifest.Revision)
		if err != nil {
			return Confirmed{}, err
		}
	} else {
		if expectedRevision > 0 && expectedRevision != d.Manifest.Revision {
			return Confirmed{}, fmt.Errorf("%w: 当前修订为 %d，请重新查询稿件", catalog.ErrConflict, d.Manifest.Revision)
		}
		target, err = d.version(revision)
		if err != nil {
			return Confirmed{}, err
		}
		if _, copyErr := target.copyTo(ctx, ""); copyErr != nil {
			return Confirmed{}, copyErr
		}
	}

	lock := s.confirmationLock(d.WorkspacePath)
	lock.Lock()
	defer lock.Unlock()

	file, path, err := s.readConfirmations(d.WorkspacePath)
	if err != nil {
		return Confirmed{}, err
	}
	// 同一稿件重复确认同一修订保持幂等，不重写文件；不同修订才覆盖为新确认。
	if existing, ok := file.Schemes[d.Manifest.ID]; ok && existing.Revision == target.Manifest.Revision && existing.Digest == target.Digest {
		return existing, nil
	}
	confirmed := Confirmed{
		SchemeID:    d.Manifest.ID,
		Name:        d.Manifest.Name,
		Revision:    target.Manifest.Revision,
		Digest:      target.Digest,
		ConfirmedAt: time.Now().UnixMilli(),
	}
	file.Version = confirmationVersion
	file.Schemes[d.Manifest.ID] = confirmed
	if err := s.writeConfirmations(path, file); err != nil {
		return Confirmed{}, err
	}
	return confirmed, nil
}

// Confirmations 读取指定工作区全部方案当前已确认的不可变修订；未记录时返回空映射。
func (s *Store) Confirmations(ctx context.Context, workspace string) (map[string]Confirmed, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	file, _, err := s.readConfirmations(workspace)
	if err != nil {
		return nil, err
	}
	out := make(map[string]Confirmed, len(file.Schemes))
	for id, confirmed := range file.Schemes {
		out[id] = confirmed
	}
	return out, nil
}

// Unconfirm 取消指定方案当前的确认记录；方案原本未确认时视为幂等成功。
// 不影响已保存的历史快照本身，只移除“该修订已被用户认定为不可变定稿”这一标记，
// 用户可随时针对同一方案重新调用 Confirm 认定新的修订。
func (s *Store) Unconfirm(ctx context.Context, workspace, id string) error {
	d, unlock, err := s.open(ctx, workspace, id)
	if err != nil {
		return err
	}
	defer unlock()

	lock := s.confirmationLock(d.WorkspacePath)
	lock.Lock()
	defer lock.Unlock()

	file, path, err := s.readConfirmations(d.WorkspacePath)
	if err != nil {
		return err
	}
	if _, ok := file.Schemes[d.Manifest.ID]; !ok {
		return nil
	}
	delete(file.Schemes, d.Manifest.ID)
	file.Version = confirmationVersion
	return s.writeConfirmations(path, file)
}

func (s *Store) writeConfirmations(path string, file confirmationFile) error {
	raw, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".confirmed-")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

// ResolveConfirmed 读取指定稿件当前确认的修订，并核对该修订快照仍存在且摘要一致；
// 未确认、稿件已不存在或快照失效时返回 catalog.ErrNotFound，不回退到最新稿。
func (s *Store) ResolveConfirmed(ctx context.Context, workspace, id string) (Version, Confirmed, error) {
	d, unlock, err := s.open(ctx, workspace, id)
	if err != nil {
		return Version{}, Confirmed{}, err
	}
	defer unlock()
	file, _, err := s.readConfirmations(d.WorkspacePath)
	if err != nil {
		return Version{}, Confirmed{}, err
	}
	confirmed, ok := file.Schemes[d.Manifest.ID]
	if !ok || confirmed.Revision < 1 {
		return Version{}, Confirmed{}, fmt.Errorf("%w: 稿件尚未确认定稿修订", catalog.ErrNotFound)
	}
	v, err := d.version(confirmed.Revision)
	if err != nil {
		if errors.Is(err, catalog.ErrNotFound) {
			return Version{}, Confirmed{}, fmt.Errorf("%w: 已确认修订 v%d 的快照不存在", catalog.ErrNotFound, confirmed.Revision)
		}
		return Version{}, Confirmed{}, err
	}
	if v.Digest != confirmed.Digest {
		return Version{}, Confirmed{}, fmt.Errorf("%w: 已确认修订 v%d 的摘要与快照不一致", catalog.ErrConflict, confirmed.Revision)
	}
	return v, confirmed, nil
}
