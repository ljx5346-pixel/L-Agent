package worksetup

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

func (p *plan) powershell(script string, input any) error {
	raw, err := json.Marshal(input)
	if err != nil {
		return err
	}
	cmd := command(p.ctx, p.root, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", "$ErrorActionPreference='Stop'; $data=ConvertFrom-Json -InputObject $env:LHUB_INPUT; "+script)
	cmd.Env = append(os.Environ(), "LHUB_INPUT="+string(raw))
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w %s", err, out)
	}
	return nil
}

func (p *plan) mounts() {
	for _, client := range clients {
		for _, name := range client.links {
			label := client.label
			if client.id == "other" {
				label = strings.TrimPrefix(filepath.Dir(name), ".")
			}
			p.link(name, filepath.Join(p.root, ".lhub", filepath.Base(name)), label)
		}
	}
	seen := map[string]bool{}
	for _, repo := range p.report.Outer {
		for _, folder := range []string{".agents/skills", ".claude/skills", ".lhub/skills"} {
			base := filepath.Join(p.root, repo, folder)
			dirs, _ := os.ReadDir(base)
			for _, d := range dirs {
				if !d.IsDir() || seen[d.Name()] {
					continue
				}
				seen[d.Name()] = true
				name := ".lhub/skills/" + d.Name()
				p.ignore = append(p.ignore, "/"+escapeIgnore(name))
				p.link(name, filepath.Join(base, d.Name()), repo)
			}
		}
	}
}

func (p *plan) link(name, target, label string) {
	full := filepath.Join(p.root, name)
	state := "pending"
	detail := name + " → " + target
	info, err := os.Lstat(full)
	if err == nil {
		state = "blocked"
		// Windows 的 Junction 在新版 Go 中标为不规则文件，仍可用 Readlink 读取目标。
		if info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			dest, e := os.Readlink(full)
			if e == nil && strings.EqualFold(filepath.Clean(dest), filepath.Clean(target)) {
				state = "ready"
			} else {
				detail = name + " · 已有其他连接，保留原目标"
			}
		} else {
			detail = name + " · 已有实体目录或文件，保留原内容"
			if info.IsDir() && !strings.HasPrefix(name, ".lhub/") && !exists(filepath.Join(full, ".git")) {
				key := "migrate-" + name
				p.item(key, "工具挂载", label+" · 迁移 "+filepath.Base(name), name+" → .lhub，移动未跟踪内容并挂载，不自动提交原有文件", "conflict")
				p.local[key] = func() error { return p.migrate(name, target) }
				return
			}
		}
	} else if !os.IsNotExist(err) {
		state = "blocked"
		detail = err.Error()
	}
	key := "link-" + name
	p.item(key, "工具挂载", label+" · "+filepath.Base(name), detail, state)
	if state != "pending" {
		return
	}
	p.local[key] = func() error {
		if err := p.checkPath(name); err != nil {
			return err
		}
		if !isDir(target) {
			return fmt.Errorf("缺少来源 %s，请先创建共享目录", target)
		}
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			return err
		}
		if p.repo {
			if err := p.excludeLocal(name); err != nil {
				return err
			}
		}
		return p.junction(full, target)
	}
}

func (p *plan) junction(full, target string) error {
	return p.powershell("New-Item -ItemType Junction -Path $data.path -Target $data.target | Out-Null", map[string]string{"path": full, "target": target})
}

// 克隆的旧项目可能缺少忽略规则，恢复挂载只能补到本机仓库私有的排除文件。
func (p *plan) excludeLocal(name string) error {
	tracked, err := p.git("ls-files", "--", name)
	if err != nil {
		return err
	}
	if tracked != "" {
		return fmt.Errorf("保留 Git 已跟踪路径 %s", name)
	}
	if _, err = p.git("check-ignore", "-q", "--", name); err == nil {
		return nil
	}
	path, err := p.git("rev-parse", "--git-path", "info/exclude")
	if err != nil {
		return err
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(p.root, path)
	}
	old, err := readOptional(path)
	if err != nil {
		return err
	}
	rule := "/" + escapeIgnore(name)
	if !slices.Contains(strings.Split(string(old), "\n"), rule) {
		return save(path, append(old, []byte("\n"+rule+"\n")...))
	}
	return nil
}

func (p *plan) environment() {
	for _, tool := range []string{"git", "LogWatcher", "wt.exe"} {
		_, err := exec.LookPath(tool)
		state, detail := "ready", "已安装"
		if err != nil {
			state, detail = "blocked", "未安装"
		}
		p.item("check-"+tool, "本机环境", tool, detail, state)
	}
}
