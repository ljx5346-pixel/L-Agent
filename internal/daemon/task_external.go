package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/cliaccount"
	"github.com/ljx5346-pixel/L-Agent/internal/executor"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
)

func externalTemplateHash(tpl executor.Template) string {
	raw, _ := json.Marshal(tpl)
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

// externalArguments 目录坐标可以包含模板名。执行器已经提供命令，{coord} 处只展开剩余参数。
func externalArguments(name, coord string) string {
	coord = strings.TrimSpace(coord)
	if len(coord) > 0 && strings.Fields(coord)[0] == name {
		return strings.TrimSpace(coord[len(name):])
	}
	return coord
}

func validateExternalCandidate(tpl executor.Template, key api.ModelCandidateKey) error {
	if _, err := exec.LookPath(tpl.Command); err != nil {
		return fmt.Errorf("执行器命令不可用：%s", tpl.Command)
	}
	args := externalArguments(key.Executor, key.Coord)
	if args == "" || utf8.RuneCountInString(args) > api.TaskMaxCoordLen {
		return fmt.Errorf("目录执行坐标缺失或过长")
	}
	usesCoord := func(args []string) bool {
		return slices.Contains(args, "{coord}") || slices.Contains(args, "{{coord}}")
	}
	if !usesCoord(tpl.Args) || len(tpl.StdinArgs) > 0 && !usesCoord(tpl.StdinArgs) {
		return fmt.Errorf("模板未绑定档位坐标")
	}
	return executor.ValidateCoord(args)
}

// checkExternalAccountBinding 核对外部 CLI 执行器的渠道与账号覆盖是否可确认绑定。
// 外部 CLI 只允许使用能确认的本机登录身份，不擅自切换全局账号；WSL 模板无法确认本机 Windows 凭证。
func checkExternalAccountBinding(ctx context.Context, d *deps, tpl executor.Template, key api.ModelCandidateKey, excludeRunID string) error {
	provider := strings.ToLower(strings.TrimSpace(key.Provider))
	accountID := strings.TrimSpace(key.AccountID)
	name := strings.TrimSpace(key.Executor)
	tool := strings.ToLower(name)
	if provider == "" && accountID == "" {
		return nil
	}
	if provider != "" && provider != tool {
		return fmt.Errorf("外部执行器 %s 不支持绑定渠道 %s，渠道不可用", name, key.Provider)
	}
	if accountID == "" {
		if !cliaccount.SupportsBinding(tool) {
			return fmt.Errorf("外部执行器 %s 不支持单独绑定渠道 %s，渠道不可用", name, key.Provider)
		}
		return nil
	}
	if tpl.WSL {
		return fmt.Errorf("外部执行器 %s 运行在 WSL 环境，无法确认绑定本机账号 %s，渠道不可用", name, accountID)
	}
	return checkCLIAccountBinding(ctx, d, tool, accountID, excludeRunID)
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
