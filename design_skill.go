// Package myagent 将仓库中的项目技能作为唯一模板嵌入发行程序。
package myagent

import _ "embed"

//go:embed .lhub/skills/l-design/SKILL.md
var DesignSkill string
