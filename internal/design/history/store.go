// Package history 将可重放的源码与按修订编号的记录分开保存，同一稿件内相同内容只存一份。
package history

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/design/catalog"
)

// Store 由同一 daemon 的历史、构建和预览服务共用，锁覆盖单稿的校验、复制与发布。
type Store struct {
	catalog      *catalog.Store
	locks        sync.Map
	confirmLocks sync.Map
}

func New(c *catalog.Store) *Store { return &Store{catalog: c} }

// confirmationLock 串行化同一工作区内不同稿件的确认记录读改写，避免互相覆盖。
func (s *Store) confirmationLock(workspace string) *sync.Mutex {
	key := strings.ToLower(filepath.Clean(strings.TrimSpace(workspace)))
	value, _ := s.confirmLocks.LoadOrStore(key, &sync.Mutex{})
	return value.(*sync.Mutex)
}

// Version 的两个目录仅供读取。未关联静态构建时 ArtifactDir 为空。
type Version struct {
	Manifest catalog.Manifest `json:"manifest"`
	Digest   string           `json:"digest"`
	// SavedAt 为快照发布时的 Unix 毫秒时间。
	SavedAt     int64  `json:"savedAt"`
	Dir         string `json:"-"`
	ArtifactDir string `json:"-"`
}

type draft struct {
	catalog.Record
	root string
}

func (s *Store) open(ctx context.Context, workspace, id string) (draft, func(), error) {
	// 先限定工作区与有效 ID，等待其他写者后重新读取修订。
	rec, err := s.catalog.Info(ctx, workspace, id)
	if err != nil {
		return draft{}, nil, err
	}
	value, _ := s.locks.LoadOrStore(id, &sync.Mutex{})
	lock := value.(*sync.Mutex)
	lock.Lock()
	rec, err = s.catalog.Info(ctx, rec.WorkspacePath, id)
	if err != nil {
		lock.Unlock()
		return draft{}, nil, err
	}
	root := filepath.Join(rec.Dir, ".history")
	if err := checkPath(root, true); err != nil {
		lock.Unlock()
		return draft{}, nil, err
	}
	return draft{rec, root}, lock.Unlock, nil
}

func (d draft) expect(revision int) error {
	if revision < 1 {
		return catalog.ErrInvalid
	}
	if d.Manifest.Revision != revision {
		return fmt.Errorf("%w: 当前修订为 %d，请重新查询稿件", catalog.ErrConflict, d.Manifest.Revision)
	}
	return nil
}

func (s *Store) unchanged(ctx context.Context, d draft) error {
	now, err := s.catalog.Info(ctx, d.WorkspacePath, d.Manifest.ID)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(d.Record, now) {
		return catalog.ErrConflict
	}
	return nil
}

func (d draft) versionPath(revision int) string {
	return filepath.Join(d.root, fmt.Sprintf("v%d.json", revision))
}

func (d draft) artifactPath(revision int) string {
	return filepath.Join(d.root, fmt.Sprintf("artifact-%d", revision))
}

func (d draft) version(revision int) (Version, error) {
	if revision < 1 {
		return Version{}, catalog.ErrInvalid
	}
	if revision > d.Manifest.Revision {
		return Version{}, catalog.ErrNotFound
	}
	path := d.versionPath(revision)
	if err := checkPath(path, false); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Version{}, catalog.ErrNotFound
		}
		return Version{}, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Version{}, err
	}
	var v Version
	if err := json.Unmarshal(data, &v); err != nil {
		return Version{}, err
	}
	if _, err := hex.DecodeString(v.Digest); err != nil || len(v.Digest) != hex.EncodedLen(sha256.Size) || v.Manifest.ID != d.Manifest.ID || v.Manifest.Revision != revision {
		return Version{}, catalog.ErrInvalid
	}
	v.Dir = filepath.Join(d.root, v.Digest)
	if err := checkPath(v.Dir, true); err != nil {
		return Version{}, err
	}
	artifact := d.artifactPath(revision)
	if err := checkPath(artifact, true); err == nil {
		v.ArtifactDir = artifact
	} else if !errors.Is(err, os.ErrNotExist) {
		return Version{}, err
	}
	return v, nil
}

func (v Version) copyTo(ctx context.Context, dst string) (fileSet, error) {
	files, err := scan(ctx, v.Dir, dst, true)
	if err != nil {
		return nil, err
	}
	digest, err := files.digest(v.Manifest)
	if err != nil {
		return nil, err
	}
	if digest != v.Digest {
		return nil, fmt.Errorf("%w: 历史源码摘要不匹配", catalog.ErrConflict)
	}
	return files, nil
}

// Resolve 为历史预览解析指定版本，不回退到当前工作目录。
func (s *Store) Resolve(ctx context.Context, workspace, id string, revision int) (Version, error) {
	d, unlock, err := s.open(ctx, workspace, id)
	if err != nil {
		return Version{}, err
	}
	defer unlock()
	return d.version(revision)
}

// AttachArtifact 只接受运行器交付的构建目录，按构建时的源码摘要绑定，拒绝迟到的覆盖。
func (s *Store) AttachArtifact(ctx context.Context, workspace, id string, revision int, digest, dir string) (string, error) {
	d, unlock, err := s.open(ctx, workspace, id)
	if err != nil {
		return "", err
	}
	defer unlock()
	v, err := d.version(revision)
	if err != nil {
		return "", err
	}
	if digest != v.Digest || v.ArtifactDir != "" {
		return "", catalog.ErrConflict
	}
	// 构建根误指向稿件或其祖先会把暂存目录递归复制进自身。
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	if rel, err := filepath.Rel(dir, d.root); err == nil && filepath.IsLocal(rel) {
		return "", catalog.ErrUnsafePath
	}
	stage, err := os.MkdirTemp(d.root, ".build-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage)
	if _, err := scan(ctx, dir, stage, false); err != nil {
		return "", err
	}
	dst := d.artifactPath(revision)
	if err := publishDir(stage, dst); err != nil {
		return "", err
	}
	return dst, nil
}

func (d draft) versions() ([]Version, error) {
	entries, err := os.ReadDir(d.root)
	if err != nil {
		return nil, err
	}
	versions := make([]Version, 0)
	for _, entry := range entries {
		name := entry.Name()
		revision, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(name, "v"), ".json"))
		if err != nil || name != filepath.Base(d.versionPath(revision)) || revision > d.Manifest.Revision {
			continue
		}
		v, err := d.version(revision)
		if err != nil {
			return nil, err
		}
		versions = append(versions, v)
	}
	sort.Slice(versions, func(i, j int) bool { return versions[i].Manifest.Revision > versions[j].Manifest.Revision })
	return versions, nil
}

// 首次封存沿用 S01 分配的当前修订。其后仅源码变化或显式恢复时推进修订。
func (s *Store) publish(ctx context.Context, d draft, m catalog.Manifest, digest string) (catalog.Record, error) {
	path := d.versionPath(m.Revision)
	data, err := json.Marshal(Version{Manifest: m, Digest: digest, SavedAt: time.Now().UnixMilli()})
	if err != nil {
		return catalog.Record{}, err
	}
	tmp, err := os.CreateTemp(d.root, ".version-")
	if err != nil {
		return catalog.Record{}, err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if err := errors.Join(err, tmp.Close()); err != nil {
		return catalog.Record{}, err
	}
	if err := s.unchanged(ctx, d); err != nil {
		return catalog.Record{}, err
	}
	// 修订记录先就位，目录清单递增后才可见。失败时只撤回本次尚未生效的记录。
	if err := os.Link(tmp.Name(), path); err != nil {
		if errors.Is(err, os.ErrExist) {
			return catalog.Record{}, catalog.ErrConflict
		}
		return catalog.Record{}, err
	}
	if m.Revision == d.Manifest.Revision {
		return d.Record, nil
	}
	rec, err := s.catalog.Update(ctx, d.WorkspacePath, d.Manifest.ID, func(current *catalog.Manifest) error {
		if !reflect.DeepEqual(*current, d.Manifest) {
			return catalog.ErrConflict
		}
		*current = m
		return nil
	})
	if err != nil {
		return catalog.Record{}, errors.Join(err, os.Remove(path))
	}
	return rec, nil
}

func (s *Store) snapshot(ctx context.Context, d draft) (catalog.Record, fileSet, error) {
	files, err := scan(ctx, d.Dir, "", true)
	if err != nil {
		return catalog.Record{}, nil, err
	}
	m := d.Manifest
	digest, err := files.digest(m)
	if err != nil {
		return catalog.Record{}, nil, err
	}
	v, err := d.version(m.Revision)
	exists := err == nil
	if err != nil && !errors.Is(err, catalog.ErrNotFound) {
		return catalog.Record{}, nil, err
	}
	if err := d.saveObject(ctx, files, digest); err != nil {
		return catalog.Record{}, nil, err
	}
	if exists && v.Digest == digest {
		return d.Record, files, s.unchanged(ctx, d)
	}
	if exists {
		m.Revision++
	}
	rec, err := s.publish(ctx, d, m, digest)
	return rec, files, err
}

func (d draft) saveObject(ctx context.Context, files fileSet, digest string) error {
	object := filepath.Join(d.root, digest)
	stage := ""
	if err := checkPath(object, true); errors.Is(err, os.ErrNotExist) {
		stage, err = os.MkdirTemp(d.root, ".source-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(stage)
	} else if err != nil {
		return err
	} else {
		existing := Version{Manifest: d.Manifest, Digest: digest, Dir: object}
		if _, err := existing.copyTo(ctx, ""); err != nil {
			return err
		}
	}
	// 外部编辑器不受稿件锁约束。首次入库比对复制结果，复用历史对象时重读工作区。
	fresh, err := scan(ctx, d.Dir, stage, true)
	if err != nil {
		return err
	}
	if !maps.Equal(files, fresh) {
		return catalog.ErrConflict
	}
	if stage == "" {
		return nil
	}
	return publishDir(stage, object)
}

func (s *Store) Snapshot(ctx context.Context, workspace, id string, expectedRevision int) (catalog.Record, error) {
	d, unlock, err := s.open(ctx, workspace, id)
	if err != nil {
		return catalog.Record{}, err
	}
	defer unlock()
	if err := d.expect(expectedRevision); err != nil {
		return catalog.Record{}, err
	}
	rec, _, err := s.snapshot(ctx, d)
	return rec, err
}
