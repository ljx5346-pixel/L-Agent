package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/executor"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// externalPlan 保存外部执行器在受理阶段独立解析后的模板与执行坐标。
type externalPlan struct {
	template  executor.Template
	coord     string
	tier      string
	modelID   string
	reasoning string
}

// resolveExternalPlan 校验外部执行器模板并独立解析执行坐标：
// 不要求本机 tiers 中存在同名档位，也不受默认档位缺失影响；
// 优先使用请求中的 coord，其次回落到切片清单坐标或显式外部 modelId。
// 模板从 executor_templates 表按名称查，每次直查库、不做内存缓存。
func resolveExternalPlan(ctx context.Context, templates store.ExecutorRepo, executorName, project, listID, sliceID string, req dispatchRequest) (externalPlan, error) {
	tpl, ok, lookupErr := executor.LookupTemplate(ctx, templates, executorName)
	if lookupErr != nil {
		return externalPlan{}, rpc.InternalError(fmt.Sprintf("查询执行器模板 %q 失败：%v", executorName, lookupErr))
	}
	if !ok {
		return externalPlan{}, rpc.NewError(api.ErrExecutorTemplateNotFound,
			fmt.Sprintf("执行器模板 %q 未在 executor_templates 表中定义", executorName))
	}

	coord := strings.TrimSpace(req.Coord)
	if utf8.RuneCountInString(coord) > api.TaskMaxCoordLen {
		return externalPlan{}, rpc.InvalidParams(fmt.Sprintf("coord 超过 %d 字上限", api.TaskMaxCoordLen))
	}
	if coord == "" && listID != "" && sliceID != "" {
		coord = findSliceCoord(project, listID, sliceID)
	}

	modelSource := strings.TrimSpace(req.ModelSource)
	modelID := strings.TrimSpace(req.ModelID)
	reasoning := strings.TrimSpace(req.Reasoning)
	if modelSource != "" && !strings.EqualFold(modelSource, store.ModelSourceTier) {
		return externalPlan{}, rpc.InvalidParams(fmt.Sprintf("外部执行器模板 %s 不使用 L 模型来源 %q，请通过 coord 指定执行坐标", executorName, modelSource))
	}
	if coord == "" && modelID != "" {
		if utf8.RuneCountInString(modelID) > api.TaskMaxCoordLen {
			return externalPlan{}, rpc.InvalidParams(fmt.Sprintf("modelId 超过 %d 字上限", api.TaskMaxCoordLen))
		}
		if strings.ContainsAny(modelID, " \t\r\n\"") {
			coord = fmt.Sprintf("--model %q", modelID)
		} else {
			coord = "--model " + modelID
		}
	}

	if err := executor.ValidateCoord(coord); err != nil {
		return externalPlan{}, rpc.InvalidParams(err.Error())
	}

	return externalPlan{
		template:  tpl,
		coord:     coord,
		tier:      strings.TrimSpace(req.Tier),
		modelID:   modelID,
		reasoning: reasoning,
	}, nil
}

// prepareExternalExecution 按模板与结果契约准备外部执行器的 schema 文件与提示词正文：
// 普通文本任务不生成 schema 文件、不追加结构化输出约束；
// dev-pro 与 json_schema 模式在模板支持 {schema} 时落盘契约文件，并在提示词未含约束时补充说明。
func prepareExternalExecution(logPath string, tpl executor.Template, prompt string, contract *executor.ResultContract) (string, string, error) {
	resolvedTpl, usesSchema := executor.ResolveTaskTemplate(tpl, contract)
	schemaPath := ""
	if usesSchema {
		var err error
		if contract != nil && contract.Mode() == executor.ResultModeJSONSchema {
			schemaPath, err = ensureContractSchema(logPath, contract.SchemaJSON())
		} else {
			schemaPath, err = ensureResultSchema(filepath.Dir(logPath))
		}
		if err != nil {
			return "", "", rpc.InternalError(err.Error())
		}
	}
	preparedPrompt := executor.PrepareExternalPrompt(prompt, resolvedTpl, contract, dispatchSchemaNotice)
	return schemaPath, preparedPrompt, nil
}

// ensureContractSchema 把自定义 JSON Schema 写入按 run 隔离的文件，供 {schema} 占位符引用。
func ensureContractSchema(logPath string, schema json.RawMessage) (string, error) {
	stem := strings.TrimSuffix(logPath, filepath.Ext(logPath))
	if stem == "" {
		stem = filepath.Join(filepath.Dir(logPath), "task")
	}
	path := stem + "-schema.json"
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", fmt.Errorf("创建结果 schema 目录失败：%v", err)
	}
	if err := os.WriteFile(path, schema, 0o600); err != nil {
		return "", fmt.Errorf("写入结果 schema 失败：%v", err)
	}
	return path, nil
}

// externalStderrDetail 提取外部执行器终态事件里的错误摘要，优先保留进程真实 stderr 尾行。
func externalStderrDetail(outcome *executor.ExternalOutcome, runErr error) string {
	if outcome != nil && strings.TrimSpace(outcome.StderrTail) != "" {
		return compactErrorText(outcome.StderrTail)
	}
	if outcome != nil && outcome.Err != nil {
		return stderrDetail(outcome.Err)
	}
	return stderrDetail(runErr)
}

func compactErrorText(raw string) string {
	text := strings.Join(strings.Fields(raw), " ")
	const limit = 300
	if runes := []rune(text); len(runes) > limit {
		return string(runes[:limit]) + "…"
	}
	return text
}
