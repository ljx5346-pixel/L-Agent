package api

// 任务受理入口的校验与分页约定，供 RPC 与状态服务共用。
// 这些常量只描述参数边界与请求键格式，不承载任何业务语义。
const (
	// TaskDefaultListLimit 是 task.list 未指定 limit 时的返回条数。
	TaskDefaultListLimit = 50
	// TaskMaxListLimit 是 task.list 单次可返回的最大条数，超过即拒绝而非截断。
	TaskMaxListLimit = 200
	// TaskMaxListOffset 是分页偏移上限，避免超大偏移压垮 SQLite 全表扫描。
	TaskMaxListOffset = 100000
	// TaskMaxRequestIDLen 是请求键的最大长度（按码点计）。
	TaskMaxRequestIDLen = 128
	// TaskMaxTitleLen 是任务标题的最大长度（按码点计）。
	TaskMaxTitleLen = 200
	// TaskMaxPromptLen 是提示词正文的最大长度（按码点计）。
	TaskMaxPromptLen = 200000
	// TaskMaxCoordLen 是执行坐标的最大长度（按码点计）。
	TaskMaxCoordLen = 2000
	// TaskMaxMetadataBytes 是业务元数据 JSON 的最大字节数。
	TaskMaxMetadataBytes = 4096
	// TaskMaxTimeoutSec 是空闲超时秒数的上限，防止误填超大值。
	TaskMaxTimeoutSec = 86400
	// TaskResultModeText 是内置文本结果模式；它是唯一无需额外约定的结果模式。
	TaskResultModeText = "text"
	// TaskResultModeDevPro 是 dev-pro 六字段结构化结果模式。
	TaskResultModeDevPro = "dev-pro"
	// TaskResultModeJSONSchema 是调用方显式给出 JSON Schema 的结构化结果模式。
	TaskResultModeJSONSchema = "json_schema"
	// TaskMaxResultSchemaBytes 是自定义 JSON Schema 的最大字节数。
	TaskMaxResultSchemaBytes = 65536
)

// TaskRequestIDPattern 是请求键允许的字符集合：字母数字、点、下划线、连字符与冒号，1..TaskMaxRequestIDLen 个码点。
// 请求键来自调用方，拒绝包含空白、路径分隔符与控制字符的取值。
const TaskRequestIDPattern = `^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`

// TaskStatusActive 返回状态是否仍属活动（排队或运行中），供过滤与取消判定复用。
func TaskStatusActive(status string) bool {
	return status == DispatchStatusQueued || status == DispatchStatusRunning
}
