package executor

import (
	"maps"
	"slices"
	"strings"
)

// TemplateUsesSchema 报告执行器模板是否声明了 schema 约束或引用了 {schema} 占位符。
func TemplateUsesSchema(tpl Template) bool {
	return tpl.RequireSchema || referencesPlaceholder(tpl, phSchema)
}

// ValidateCoord 校验整段外部执行坐标的引号配对，供任务受理阶段在入库前拦截非法参数。
func ValidateCoord(coord string) error {
	_, err := splitCoord(coord)
	return err
}

// ResolveTaskTemplate 结合模板与任务结果契约生成本次执行使用的参数模板，返回修改后的副本与是否需要 schema 文件。
// 普通文本任务（contract 非空且非结构化）会移除 args 与 stdin_args 中的 schema 参数及其取值，
// 保留长提示词回退、stdin、WSL 路径与其余自定义参数不变；contract 为 nil 时按旧 dev-pro 约定保留 schema。
func ResolveTaskTemplate(tpl Template, contract *ResultContract) (Template, bool) {
	resolved := cloneTemplate(tpl)
	structured := contract == nil || contract.Structured()
	if !structured {
		resolved.RequireSchema = false
		resolved.Args = stripSchemaArgs(resolved.Args)
		resolved.StdinArgs = stripSchemaArgs(resolved.StdinArgs)
		return resolved, false
	}
	return resolved, TemplateUsesSchema(resolved)
}

// PrepareExternalPrompt 按结果契约与模板能力调整外部执行器的输入提示词：
// 普通文本任务保持原文；结构化任务若正文尚未携带 schema 约束（如 task.submit 或 kimi 等无 CLI schema 参数的模板），
// 则按契约补充输出约束段落，保证模型获知目标结构。
func PrepareExternalPrompt(prompt string, tpl Template, contract *ResultContract, legacyNotice string) string {
	if contract == nil || !contract.Structured() {
		return prompt
	}
	if strings.Contains(prompt, "## 结构化输出约束") {
		return prompt
	}
	if legacyNotice != "" && strings.Contains(prompt, legacyNotice) {
		return prompt
	}
	return AppendContractSystemPrompt(prompt, contract)
}

// cloneTemplate 深拷贝模板切片与环境变量映射，避免任务级裁剪影响共享注册表。
func cloneTemplate(tpl Template) Template {
	out := tpl
	out.Args = slices.Clone(tpl.Args)
	out.StdinArgs = slices.Clone(tpl.StdinArgs)
	out.Env = maps.Clone(tpl.Env)
	return out
}

// stripSchemaArgs 从参数表模板中移除 {schema} 占位符及其前导参数名（如 --json-schema {schema}、--output-schema={schema}），
// 其余参数、占位符及分隔符保持原有顺序。
func stripSchemaArgs(args []string) []string {
	if len(args) == 0 {
		return nil
	}
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if containsPlaceholder(arg, phSchema) {
			continue
		}
		if i+1 < len(args) && isSchemaFlag(arg) && containsPlaceholder(args[i+1], phSchema) {
			i++
			continue
		}
		out = append(out, arg)
	}
	return out
}

func isSchemaFlag(arg string) bool {
	return strings.HasPrefix(arg, "-") && arg != "-" && arg != "--" && !strings.Contains(arg, "=")
}
