package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/executor"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
)

// normalizeResultContract 校验结果模式与自定义 JSON Schema 并编译结果契约。
// 空模式按文本处理；提供 resultSchema 但未给模式时按 json_schema 处理；
// 未知模式返回 -32054，非法自定义约束返回参数错误，二者都在发起模型调用前拒绝。
func normalizeResultContract(mode string, schema json.RawMessage) (*executor.ResultContract, error) {
	trimmed := strings.ToLower(strings.TrimSpace(mode))
	hasSchema := len(bytes.TrimSpace(schema)) > 0
	if hasSchema {
		if trimmed == "" {
			trimmed = api.TaskResultModeJSONSchema
		} else if trimmed != api.TaskResultModeJSONSchema {
			return nil, rpc.InvalidParams(fmt.Sprintf("结果模式 %s 不接受 resultSchema，只有 json_schema 模式可以附带自定义约束", trimmed))
		}
	}
	if trimmed == "" {
		trimmed = api.TaskResultModeText
	}
	switch trimmed {
	case api.TaskResultModeText, api.TaskResultModeDevPro, api.TaskResultModeJSONSchema:
	default:
		return nil, rpc.ResultModeUnsupported("结果模式 " + trimmed + " 不受支持，只接受 text、dev-pro 或 json_schema")
	}
	if len(bytes.TrimSpace(schema)) > api.TaskMaxResultSchemaBytes {
		return nil, rpc.InvalidParams(fmt.Sprintf("resultSchema 超过 %d 字节上限", api.TaskMaxResultSchemaBytes))
	}
	contract, err := executor.ParseResultContract(trimmed, schema)
	if err != nil {
		if errors.Is(err, executor.ErrInvalidContract) {
			return nil, rpc.InvalidParams(err.Error())
		}
		return nil, rpc.InvalidParams(err.Error())
	}
	return contract, nil
}

// storedResultContract 从持久化记录恢复结果契约；旧记录未保存结果模式时按 dev-pro 六字段处理。
func storedResultContract(mode, schema string) (*executor.ResultContract, error) {
	trimmed := strings.TrimSpace(mode)
	if trimmed == "" {
		trimmed = api.TaskResultModeDevPro
	}
	return normalizeResultContract(trimmed, json.RawMessage(schema))
}

// contractResultSchema 返回需要随任务记录持久化的自定义 JSON Schema 文本；其他模式为空串。
func contractResultSchema(contract *executor.ResultContract) string {
	if contract == nil || contract.Mode() != executor.ResultModeJSONSchema {
		return ""
	}
	return string(contract.SchemaJSON())
}
