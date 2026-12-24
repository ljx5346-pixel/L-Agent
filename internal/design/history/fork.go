package history

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"

	"github.com/ljx5346-pixel/L-Agent/internal/design/catalog"
)

const forkKey = "forkSource"

func origin(m catalog.Manifest) catalog.Source {
	if m.Source.Kind == "fork" {
		return m.Source
	}
	var src catalog.Source
	if json.Unmarshal(m.Extra[forkKey], &src) == nil && src.Kind == "fork" {
		return src
	}
	return catalog.Source{}
}

type Scheme struct {
	Manifest catalog.Manifest
	Origin   catalog.Source
}

type Detail struct {
	catalog.Record
	Versions []Version
	Schemes  []Scheme
}

func (s *Store) Info(ctx context.Context, workspace, id string) (Detail, error) {
	d, unlock, err := s.open(ctx, workspace, id)
	if err != nil {
		return Detail{}, err
	}
	defer unlock()
	versions, err := d.versions()
	if err != nil {
		return Detail{}, err
	}
	records, err := s.catalog.List(ctx, d.WorkspacePath)
	if err != nil {
		return Detail{}, err
	}
	// 仅在当前工作区构建双向关系，避免按来源 ID 到其他工作区查找。
	links := make(map[string][]string)
	for _, rec := range records {
		child, parent := rec.Manifest.ID, origin(rec.Manifest).DesignID
		if parent != "" {
			links[child] = append(links[child], parent)
			links[parent] = append(links[parent], child)
		}
	}
	seen := map[string]bool{id: true}
	queue := []string{id}
	for len(queue) > 0 {
		node := queue[0]
		queue = queue[1:]
		for _, next := range links[node] {
			if !seen[next] {
				seen[next] = true
				queue = append(queue, next)
			}
		}
	}
	detail := Detail{Record: d.Record, Versions: versions}
	for _, rec := range records {
		if seen[rec.Manifest.ID] {
			detail.Schemes = append(detail.Schemes, Scheme{rec.Manifest, origin(rec.Manifest)})
		}
	}
	return detail, nil
}

// Fork 借用隔离的稿库生成稳定 ID，待源码、副本快照和清单均就位后整目录发布。
func (s *Store) Fork(ctx context.Context, workspace, id string, expectedRevision, revision int, name string) (catalog.Record, error) {
	d, unlock, err := s.open(ctx, workspace, id)
	if err != nil {
		return catalog.Record{}, err
	}
	defer unlock()
	if err := d.expect(expectedRevision); err != nil {
		return catalog.Record{}, err
	}
	v, err := d.version(revision)
	if err != nil {
		return catalog.Record{}, err
	}
	stage, err := os.MkdirTemp(d.root, ".fork-")
	if err != nil {
		return catalog.Record{}, err
	}
	defer os.RemoveAll(stage)
	tmp := catalog.NewWithHome(func() string { return stage })
	m := v.Manifest
	if strings.TrimSpace(name) == "" {
		name = d.Manifest.Name
	}
	rec, err := tmp.Create(ctx, "", catalog.CreateInput{Name: name, Framework: m.Framework, Language: m.Language,
		AdaptMode: m.AdaptMode, TargetPackage: m.TargetPackage, PackageManager: m.PackageManager,
		Styling: m.Styling, Entry: m.Entry, Pages: m.Pages, Options: m.Options})
	if err != nil {
		return catalog.Record{}, err
	}
	if _, err := v.copyTo(ctx, rec.Dir); err != nil {
		return catalog.Record{}, err
	}
	rec.Manifest.Source = catalog.Source{Kind: "fork", DesignID: id, Revision: revision}
	rec.Manifest.Extra = maps.Clone(m.Extra)
	delete(rec.Manifest.Extra, forkKey)
	data, err := json.MarshalIndent(rec.Manifest, "", "  ")
	if err != nil {
		return catalog.Record{}, err
	}
	if err := os.WriteFile(rec.ManifestPath, append(data, '\n'), 0600); err != nil {
		return catalog.Record{}, err
	}
	if _, err := New(tmp).Snapshot(ctx, "", rec.Manifest.ID, rec.Manifest.Revision); err != nil {
		return catalog.Record{}, err
	}
	if err := s.unchanged(ctx, d); err != nil {
		return catalog.Record{}, err
	}
	dst := filepath.Join(filepath.Dir(d.Dir), filepath.Base(rec.Dir))
	if err := publishDir(rec.Dir, dst); err != nil {
		return catalog.Record{}, err
	}
	rec.WorkspacePath, rec.Dir, rec.ManifestPath = d.WorkspacePath, dst, filepath.Join(dst, catalog.ManifestFileName)
	return rec, nil
}
