// Package worksetup 在工作区打开时只构造操作清单，收到确认后重新探测并执行所选项。
package worksetup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/paths"
)

type Summarize func(context.Context, string) (string, string, error)

type plan struct {
	ctx          context.Context
	root, docs   string
	original     map[string][]byte
	repo         bool
	refreshGuide bool
	report       api.SetupReport
	files        map[string]map[string][]byte
	mcpChanges   []mcpChange
	local        map[string]func() error
	ignore       []string
}

// 多窗口可能同时更新同一项目和 L 的偏好设置。
var setupLock sync.Mutex

func Run(ctx context.Context, req api.SetupRequest, summarize Summarize) (api.SetupReport, error) {
	setupLock.Lock()
	defer setupLock.Unlock()
	p := &plan{ctx: ctx, root: filepath.Clean(req.Path), files: map[string]map[string][]byte{}, local: map[string]func() error{}}
	p.original = map[string][]byte{}
	home, err := os.UserHomeDir()
	if err != nil {
		return p.report, err
	}
	if !filepath.IsAbs(req.Path) || !isDir(p.root) {
		return p.report, fmt.Errorf("工作目录无效")
	}
	if strings.EqualFold(filepath.Clean(home), p.root) {
		return p.report, fmt.Errorf("不能将用户主目录作为项目初始化，请打开具体项目目录")
	}
	prefPath := filepath.Join(paths.Home(), "workspace-setup.json")
	if req.Action == "preferences" && req.Preferences != nil {
		data, e := json.MarshalIndent(req.Preferences, "", "  ")
		if e != nil {
			return p.report, e
		}
		if err = save(prefPath, data); err != nil {
			return p.report, err
		}
	}
	data, err := readOptional(prefPath)
	if err != nil {
		return p.report, err
	}
	if len(data) > 0 {
		if err = json.Unmarshal(data, &p.report.Preferences); err != nil {
			return p.report, err
		}
	}
	if req.Action == "auto" && (p.report.Preferences.Disabled || slices.ContainsFunc(p.report.Preferences.Ignored, func(path string) bool { return strings.EqualFold(path, p.root) })) {
		p.report.Mode = "ignored"
		return p.report, nil
	}
	if err = p.scan(); err != nil {
		return p.report, err
	}
	switch req.Action {
	case "inspect", "preferences", "auto":
		return p.report, nil
	case "init", "repair", "mount", "apply":
		if req.Action == "mount" && !isDir(filepath.Join(p.root, ".lhub")) {
			return p.report, fmt.Errorf("缺少 .lhub，请先初始化项目")
		}
	default:
		return p.report, fmt.Errorf("未知操作")
	}
	selected := map[string]bool{}
	for _, item := range p.report.Items {
		if item.State != "pending" && item.State != "conflict" && item.State != "optional" && item.ID != "guide" {
			continue
		}
		if req.Action == "mount" && projectGroup(item.Group) {
			continue
		}
		if req.Selected == nil && req.Action != "apply" {
			selected[item.ID] = (item.State == "pending" || item.ID == "commit") && !slices.Contains(p.report.Preferences.Excluded, item.ID)
		} else {
			selected[item.ID] = slices.Contains(req.Selected, item.ID)
		}
	}
	err = p.apply(selected, summarize)
	if err != nil && len(p.report.Log) > 0 {
		return p.report, fmt.Errorf("%w\n已执行的操作：\n%s", err, strings.Join(p.report.Log, "\n"))
	}
	return p.report, err
}

func exists(path string) bool { _, err := os.Lstat(path); return err == nil }
func isDir(path string) bool  { s, e := os.Stat(path); return e == nil && s.IsDir() }
func readOptional(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return data, err
}

func save(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".lhub-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func (p *plan) item(id, group, label, detail, state string) {
	p.report.Items = append(p.report.Items, api.SetupItem{ID: id, Group: group, Label: label, Detail: detail, State: state})
}
func (p *plan) log(message string) { p.report.Log = append(p.report.Log, message) }

func projectGroup(group string) bool {
	return group == "项目基础" || group == api.SetupMCP || group == "Git"
}

func (p *plan) scan() error {
	p.repo = exists(filepath.Join(p.root, ".git"))
	entries, err := os.ReadDir(p.root)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() && exists(filepath.Join(p.root, e.Name(), ".git")) {
			p.report.Outer = append(p.report.Outer, e.Name())
		}
	}
	p.report.Mode = "ready"
	if !isDir(filepath.Join(p.root, ".lhub")) {
		p.report.Mode = "init"
	}
	if err = p.foundation(); err != nil {
		return err
	}
	if err = p.designSkill(); err != nil {
		return err
	}
	p.environment()
	for _, c := range clients {
		if c.config != "" {
			p.scanMCP(c)
		}
	}
	nested := false
	if !p.repo {
		for dir := filepath.Dir(p.root); ; dir = filepath.Dir(dir) {
			if exists(filepath.Join(dir, ".git")) {
				// 外层底座自成仓库，不能把底座文件提交到上级仓库。
				nested = len(p.report.Outer) == 0
				break
			}
			if dir == filepath.Dir(dir) {
				break
			}
		}
		if nested {
			p.item("git", "Git", "位于其他仓库内", "请打开仓库根目录，避免嵌套建仓", "blocked")
		} else {
			p.item("git", "Git", "初始化 Git 仓库", "创建 main 分支", "pending")
		}
	}
	for _, item := range p.report.Items {
		if item.State != "pending" && item.State != "conflict" {
			continue
		}
		if projectGroup(item.Group) || strings.HasPrefix(item.ID, "migrate-") {
			if p.report.Mode != "init" {
				p.report.Mode = "repair"
			}
		} else if p.report.Mode == "ready" {
			p.report.Mode = "mount"
		}
	}
	if !nested {
		p.item("commit", "Git", "自动提交本次项目变更", "仅提交本轮生成的项目文件，不推送", "optional")
	}
	return nil
}

func (p *plan) apply(on map[string]bool, summarize Summarize) error {
	writes := map[string][]byte{}
	for id, group := range p.files {
		if on[id] {
			for name, data := range group {
				writes[name] = data
			}
		}
	}
	if err := p.mergeMCP(on, writes); err != nil {
		return err
	}
	model := ""
	if !on["ai"] {
		summarize = nil
	}
	if on["guide"] {
		guide, m, e := p.guide(summarize)
		if e != nil {
			return e
		}
		model = m
		writes["CLAUDE.md"] = guide
	}
	var files []string
	for name, data := range writes {
		if err := p.checkPath(name); err != nil {
			return err
		}
		old, err := readOptional(filepath.Join(p.root, name))
		if err != nil {
			return err
		}
		if before, ok := p.original[name]; ok && !bytes.Equal(old, before) {
			return fmt.Errorf("项目配置已变更，请重新检测：%s", name)
		}
		if old != nil && bytes.Equal(old, data) {
			delete(writes, name)
			continue
		}
		files = append(files, name)
	}
	slices.Sort(files)
	if on["commit"] && len(files) > 0 {
		if !p.repo && !on["git"] {
			return fmt.Errorf("自动提交前请先勾选建仓")
		}
		if err := p.checkGit(files); err != nil {
			return err
		}
	}
	if err := p.ctx.Err(); err != nil {
		return err
	}
	if on["git"] {
		if _, err := p.git("init", "-b", "main"); err != nil {
			return err
		}
		p.repo = true
		p.log("已创建 Git 仓库")
	}
	if on["commit"] && len(files) > 0 {
		// 先验证提交身份，避免写完底座才发现 Git 尚未配置。
		if _, err := p.git("var", "GIT_AUTHOR_IDENT"); err != nil {
			return err
		}
		if _, err := p.git("var", "GIT_COMMITTER_IDENT"); err != nil {
			return err
		}
	}
	for _, name := range files {
		// 分析项目可能耗时较长，写入前再次核对配置与技能内容。
		if before, ok := p.original[name]; ok {
			current, err := readOptional(filepath.Join(p.root, name))
			if err != nil || !bytes.Equal(before, current) {
				return fmt.Errorf("文件已变更，请重新检测：%s", name)
			}
		}
		if err := save(filepath.Join(p.root, name), writes[name]); err != nil {
			return err
		}
		p.log("已写入 " + name)
	}
	var failures []error
	for _, item := range p.report.Items {
		if run := p.local[item.ID]; on[item.ID] && run != nil {
			if err := run(); err != nil {
				failures = append(failures, fmt.Errorf("%s：%w", item.Label, err))
			} else {
				p.log("已完成 " + item.Group + " · " + item.Label)
			}
		}
	}
	if on["commit"] {
		// 挂载期间用户可能再次编辑这些文件，禁止把并发改动带进提交。
		for _, name := range files {
			data, err := os.ReadFile(filepath.Join(p.root, name))
			if err != nil || !bytes.Equal(data, writes[name]) {
				return fmt.Errorf("文件已变更，未自动提交：%s", name)
			}
		}
		if err := p.commit(files, model); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// 项目文件不能经已有挂载点写进子仓库或工作区之外。
func (p *plan) checkPath(name string) error {
	if !filepath.IsLocal(name) {
		return fmt.Errorf("路径超出项目范围：%s", name)
	}
	dir := p.root
	for _, part := range strings.Split(filepath.ToSlash(name), "/") {
		dir = filepath.Join(dir, part)
		info, err := os.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 || isDir(dir) && exists(filepath.Join(dir, ".git")) {
			return fmt.Errorf("保留现有连接或子仓库：%s", dir)
		}
	}
	return nil
}
