package worksetup

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

var categories = []string{"编码规范", "架构设计", "数据字典", "需求分析", "运维文档", "开发文档", "归档", "数据备份"}

func (p *plan) group(id, label, detail string, files map[string][]byte) {
	state := "ready"
	if len(files) > 0 {
		state = "pending"
	}
	p.files[id] = files
	p.item(id, "项目基础", label, detail, state)
}

func (p *plan) foundation() error {
	old, err := readOptional(filepath.Join(p.root, "CLAUDE.md"))
	if err != nil {
		return err
	}
	p.docs = "Document"
	for _, dir := range []string{"Document", "docs", "Documentation", "文档"} {
		if isDir(filepath.Join(p.root, dir)) {
			p.docs = dir
			break
		}
	}
	if m := regexp.MustCompile("([\\p{L}0-9_.-]+)/(?:开发文档|架构设计|编码规范)/").FindSubmatch(old); m != nil && filepath.IsLocal(string(m[1])) && string(m[1]) != "." {
		p.docs = string(m[1])
	}
	docs := map[string][]byte{}
	for _, cat := range categories {
		dir := p.docs + "/" + cat
		if cat == "数据备份" {
			if !exists(filepath.Join(p.root, dir, "README.md")) {
				docs[dir+"/README.md"] = []byte("# 数据备份\n\n仅用于本地数据库快照与生产数据导出，建议按 YYYYMMDDHHMM-用途 命名。快照不进版本库。\n")
			}
		} else if !isDir(filepath.Join(p.root, dir)) {
			docs[dir+"/.gitkeep"] = nil
		}
	}
	p.group("docs", "文档目录", p.docs+" · 八类项目文档", docs)
	hub := map[string][]byte{}
	for _, dir := range []string{".lhub/skills", ".lhub/agents"} {
		if !isDir(filepath.Join(p.root, dir)) {
			hub[dir+"/.gitkeep"] = nil
		}
	}
	p.group("hub", "共享技能与智能体", ".lhub/skills · .lhub/agents", hub)
	state := "ready"
	if len(old) == 0 {
		state = "pending"
	} else {
		for _, title := range headings {
			if !strings.Contains(string(old), "## "+title) {
				state = "pending"
			}
		}
	}
	p.refreshGuide = state == "ready"
	p.item("guide", "项目基础", "生成或更新 CLAUDE.md", "补齐标准章节，更新文档索引，保留自定义章节", state)
	p.item("ai", "项目基础", "使用默认模型分析项目", "发送目录、技术栈和文档索引，仅生成简介与技术栈", "optional")
	shells := map[string][]byte{}
	for _, name := range []string{"AGENTS.md", "GEMINI.md"} {
		text, err := readOptional(filepath.Join(p.root, name))
		if err != nil {
			return err
		}
		if !strings.Contains(string(text), "CLAUDE.md") {
			if len(text) == 0 {
				text = []byte("# " + strings.TrimSuffix(name, ".md") + "\n")
			}
			shells[name] = append(text, []byte("\n本项目统一遵循 [CLAUDE.md](./CLAUDE.md)。开始处理任务前请先阅读并按其规范执行。\n")...)
		}
	}
	p.group("shells", "多工具入口", "AGENTS.md · GEMINI.md", shells)
	p.ignore = []string{p.docs + "/数据备份/*", "!" + p.docs + "/数据备份/README.md"}
	for _, repo := range p.report.Outer {
		p.ignore = append(p.ignore, "/"+escapeIgnore(repo)+"/")
	}
	for _, c := range clients {
		for _, link := range c.links {
			p.ignore = append(p.ignore, "/"+link)
		}
	}
	p.mounts()
	data, err := readOptional(filepath.Join(p.root, ".gitignore"))
	if err != nil {
		return err
	}
	lines := strings.Split(strings.ReplaceAll(string(data), "\r", ""), "\n")
	var missing []string
	for _, rule := range p.ignore {
		if !slices.Contains(lines, rule) {
			missing = append(missing, rule)
		}
	}
	ignore := map[string][]byte{}
	if len(missing) > 0 {
		if len(data) > 0 && !strings.HasSuffix(string(data), "\n") {
			data = append(data, '\n')
		}
		ignore[".gitignore"] = append(data, []byte(strings.Join(missing, "\n")+"\n")...)
	}
	p.group("ignore", "补全 .gitignore", "排除数据快照、工具连接点及独立子仓库", ignore)
	return nil
}

func escapeIgnore(s string) string {
	return strings.NewReplacer("[", "\\[", "*", "\\*", "?", "\\?").Replace(s)
}

var headings = []string{"项目简介", "代码结构与技术栈", "文档存放约定", "工作约束", "规范文档索引"}

func (p *plan) guide(summarize Summarize) ([]byte, string, error) {
	old, err := readOptional(filepath.Join(p.root, "CLAUDE.md"))
	if err != nil {
		return nil, "", err
	}
	entries, err := os.ReadDir(p.root)
	if err != nil {
		return nil, "", err
	}
	var structure, index []string
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || slices.Contains([]string{"node_modules", "dist", "bin", "vendor", p.docs}, name) {
			continue
		}
		if entry.IsDir() {
			structure = append(structure, "- "+name+"/")
		}
		if !entry.IsDir() && !slices.Contains([]string{"go.mod", "package.json", "pyproject.toml", "pom.xml", "Cargo.toml"}, name) {
			continue
		}
		dir := ""
		if entry.IsDir() {
			dir = name + "/"
		}
		for _, pair := range []struct{ file, stack string }{{"go.mod", "Go"}, {"package.json", "Node.js"}, {"pyproject.toml", "Python"}, {"pom.xml", "Java"}, {"Cargo.toml", "Rust"}} {
			if (dir != "" || name == pair.file) && exists(filepath.Join(p.root, dir, pair.file)) {
				structure = append(structure, "- "+dir+pair.file+" · "+pair.stack)
			}
		}
	}
	if len(structure) == 0 {
		structure = []string{"暂未识别工程入口。"}
	}
	if err := p.checkPath(p.docs); err != nil {
		return nil, "", err
	}
	for _, cat := range categories {
		dir := filepath.Join(p.root, p.docs, cat)
		var docs []string
		if cat != "归档" && cat != "数据备份" {
			err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, e error) error {
				if os.IsNotExist(e) {
					return nil
				}
				if e != nil {
					return e
				}
				if d.Type().IsRegular() && strings.EqualFold(filepath.Ext(path), ".md") {
					rel, _ := filepath.Rel(p.root, path)
					docs = append(docs, filepath.ToSlash(rel))
				}
				return nil
			})
			if err != nil {
				return nil, "", err
			}
		}
		if len(docs) == 0 {
			docs = []string{"暂缺"}
		}
		index = append(index, "- "+cat+"："+strings.Join(docs, "、"))
	}
	sections := []string{filepath.Base(p.root) + " 项目。", strings.Join(structure, "\n"), fmt.Sprintf("项目文档统一放在 %s/ 下。开发过程记录放在 %s/开发文档/，完结后移入 %s/归档/。数据备份仅保留在本机。", p.docs, p.docs, p.docs), "CLAUDE.md 是项目唯一说明入口。项目专属技能与智能体统一维护在 .lhub/skills/ 和 .lhub/agents/，各工具通过 Junction 共享。", strings.Join(index, "\n")}
	if len(p.report.Outer) > 0 {
		sections[3] += "\n独立子仓库仅供读取，未经明确指示不得修改或提交：" + strings.Join(p.report.Outer, "、")
	}
	model := ""
	if summarize != nil {
		text, m, e := summarize(p.ctx, strings.Join(sections, "\n"))
		if e != nil {
			return nil, "", e
		}
		a, b, ok := strings.Cut(text, "---")
		if !ok || strings.TrimSpace(a) == "" || strings.TrimSpace(b) == "" || strings.Contains(text, "## ") {
			return nil, "", fmt.Errorf("模型返回格式不符，请重试或取消模型分析")
		}
		sections[0], sections[1], model = strings.TrimSpace(a), strings.TrimSpace(b), m
	}
	// 仅替换明确选中更新的标准章节，保留用户自定义章节和原有工作约束。
	text := string(old)
	for i, title := range headings {
		key := "## " + title
		at := regexp.MustCompile("(?m)^" + key + "[ \\t]*\\r?$").FindStringIndex(text)
		if at == nil {
			text = strings.TrimRight(text, "\r\n") + "\n\n" + key + "\n\n" + sections[i] + "\n"
			continue
		}
		end := len(text)
		if next := regexp.MustCompile("(?m)^#{1,2} ").FindStringIndex(text[at[1]:]); next != nil {
			end = at[1] + next[0]
		}
		body := text[at[1]:end]
		if i < 2 && model != "" || i == 4 && p.refreshGuide {
			text = text[:at[1]] + "\n\n" + sections[i] + "\n\n" + text[end:]
		} else if i == 3 && !strings.Contains(body, ".lhub/skills/") {
			text = text[:end] + "\n" + sections[i] + "\n\n" + text[end:]
		}
	}
	return []byte(strings.TrimLeft(text, "\r\n")), model, nil
}
