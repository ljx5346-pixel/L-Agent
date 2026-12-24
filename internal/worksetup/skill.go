package worksetup

import (
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/ljx5346-pixel/L-Agent"
	"gopkg.in/yaml.v3"
)

const skillPath = ".lhub/skills/l-design/SKILL.md"

// 版本只认技能头部的三段数字，避免把正文中的示例版本当成升级依据。
func skillVersion(text string) (string, []int) {
	head, _, ok := strings.Cut(strings.TrimPrefix(text, "---\n"), "\n---\n")
	var doc struct {
		Name     string
		Metadata struct{ Version string }
	}
	if !ok || !strings.HasPrefix(text, "---\n") || yaml.Unmarshal([]byte(head), &doc) != nil || doc.Name != "l-design" {
		return "", nil
	}
	parts := strings.Split(doc.Metadata.Version, ".")
	if len(parts) != 3 {
		return "", nil
	}
	v := make([]int, 3)
	for i, s := range parts {
		value, err := strconv.Atoi(s)
		if err != nil || value < 0 || strconv.Itoa(value) != s {
			return "", nil
		}
		v[i] = value
	}
	return doc.Metadata.Version, v
}

func (p *plan) designSkill() error {
	normalize := func(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }
	template := normalize(myagent.DesignSkill)
	version, want := skillVersion(template)
	if want == nil {
		return fmt.Errorf("内置 l-design 技能版本无效")
	}
	label := "l-design · v" + version
	if err := p.checkPath(skillPath); err != nil {
		p.item("design-skill", "项目基础", label, err.Error(), "blocked")
		return nil
	}
	old, err := readOptional(filepath.Join(p.root, skillPath))
	if err != nil {
		return err
	}
	key, state, detail := "design-skill", "pending", skillPath
	if old != nil {
		text := normalize(string(old))
		current, have := skillVersion(text)
		// 不知道旧版是否经过项目定制，所有覆盖操作必须单独勾选，绝不降级。
		switch {
		case text == template:
			state = "ready"
		case have == nil:
			state = "conflict"
			detail = "已有未标明版本的技能，勾选后替换 · " + skillPath
		case slices.Compare(have, want) > 0:
			state = "ready"
			label = "l-design · v" + current
			detail = "项目版本较新，保留原文件 · " + skillPath
		case slices.Compare(have, want) < 0:
			state = "conflict"
			detail = "v" + current + " → v" + version + "，勾选后替换旧版及本地修改 · " + skillPath
		default:
			state = "optional"
			detail = "同版本有本地修改，勾选后恢复内置版本 · " + skillPath
		}
		if state != "ready" {
			key = "replace-design-skill"
		}
	}
	p.item(key, "项目基础", label, detail, state)
	if state != "ready" {
		p.files[key] = map[string][]byte{skillPath: []byte(template)}
		p.original[skillPath] = old
	}
	return nil
}
