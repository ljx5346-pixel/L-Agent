package logwatch

import (
	"encoding/json"
	"strings"
)

// pendingCall 保存一次工具调用在开始事件中给出的摘要与结构化信息，
// 供只有完成事件或完成事件晚于开始事件到达时回填配对。
type pendingCall struct {
	summary string
	detail  *Detail
}

// empty 报告结构化信息是否没有任何确有依据的字段。
func (d *Detail) empty() bool {
	return d == nil || (d.Command == "" && d.Output == "" && d.ExitCode == nil &&
		len(d.Files) == 0 && d.Patch == "" && d.DurationMs == nil && d.Usage == nil)
}

// clone 复制结构化信息，避免调用方修改共享的挂起调用记录。
func (d *Detail) clone() *Detail {
	if d == nil {
		return nil
	}
	out := *d
	if d.ExitCode != nil {
		v := *d.ExitCode
		out.ExitCode = &v
	}
	if d.DurationMs != nil {
		v := *d.DurationMs
		out.DurationMs = &v
	}
	if len(d.Files) > 0 {
		out.Files = append([]string(nil), d.Files...)
	}
	if d.Usage != nil {
		u := *d.Usage
		out.Usage = &u
	}
	return &out
}

// mergeDetail 以 base 为底合并 over 中确有依据的字段，两者都为空时返回 nil。
func mergeDetail(base, over *Detail) *Detail {
	if base == nil && over == nil {
		return nil
	}
	out := base.clone()
	if out == nil {
		out = &Detail{}
	}
	if over != nil {
		if over.Command != "" {
			out.Command = over.Command
		}
		if over.Output != "" {
			out.Output = over.Output
		}
		if over.ExitCode != nil {
			v := *over.ExitCode
			out.ExitCode = &v
		}
		if len(over.Files) > 0 {
			out.Files = normalizeFiles(append(out.Files, over.Files...))
		}
		if over.Patch != "" {
			out.Patch = over.Patch
		}
		if over.DurationMs != nil {
			v := *over.DurationMs
			out.DurationMs = &v
		}
		if over.Usage != nil {
			u := *over.Usage
			out.Usage = &u
		}
	}
	if out.empty() {
		return nil
	}
	return out
}

func int64Ptr(v int64) *int64 { return &v }

// durationMsPtr 只在来源确实给出正耗时的时候返回指针，缺失或为零时留空，不伪造零值。
func durationMsPtr(ms int64) *int64 {
	if ms <= 0 {
		return nil
	}
	return int64Ptr(ms)
}

// durationPtr 规范化来源直接给出的毫秒指针；nil 或非正值视为未提供。
func durationPtr(ms *int64) *int64 {
	if ms == nil || *ms <= 0 {
		return nil
	}
	v := *ms
	return &v
}

// durationFromSeconds 把事件以秒为单位的耗时换算为毫秒；缺失或非正值视为未提供。
func durationFromSeconds(seconds *float64) *int64 {
	if seconds == nil || *seconds <= 0 {
		return nil
	}
	ms := int64(*seconds*1000 + 0.5)
	if ms <= 0 {
		return nil
	}
	return int64Ptr(ms)
}

// normalizeFiles 去除空白与重复路径，保留首次出现的顺序。
func normalizeFiles(files []string) []string {
	if len(files) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(files))
	out := make([]string, 0, len(files))
	for _, f := range files {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		key := strings.ToLower(f)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, f)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// commandDetail 把工具参数中的原始命令包装为结构化信息。
func commandDetail(command string) *Detail {
	command = strings.TrimSpace(command)
	if command == "" {
		return nil
	}
	return &Detail{Command: command}
}

// detailFromArgs 从工具调用参数中提取确有依据的命令、文件路径与补丁字段。
// 参数不是对象或没有任何可识别字段时返回 nil，不推断未提供的字段。
func detailFromArgs(args json.RawMessage) *Detail {
	obj := decodeArgsObject(args)
	if obj == nil {
		return nil
	}
	d := &Detail{}
	if cmd := stringField(obj, "command", "CommandLine", "cmd", "shell_command"); cmd != "" {
		d.Command = cmd
	}
	if files := extractFiles(obj); len(files) > 0 {
		d.Files = files
	}
	if patch := stringField(obj, "patch", "diff", "patch_text"); patch != "" {
		d.Patch = patch
	}
	if d.empty() {
		return nil
	}
	return d
}

// decodeArgsObject 解码工具参数对象；Kimi 等协议的 arguments 是字符串化的 JSON，先解包再解析。
func decodeArgsObject(args json.RawMessage) map[string]json.RawMessage {
	trimmed := strings.TrimSpace(string(args))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal([]byte(trimmed), &obj); err == nil && obj != nil {
		return obj
	}
	var text string
	if err := json.Unmarshal([]byte(trimmed), &text); err != nil {
		return nil
	}
	text = strings.TrimSpace(text)
	if text == "" || !strings.HasPrefix(text, "{") {
		return nil
	}
	if err := json.Unmarshal([]byte(text), &obj); err != nil || obj == nil {
		return nil
	}
	return obj
}

// stringField 按候选键顺序读取字符串字段；值为字符串数组时按空白拼接。
func stringField(obj map[string]json.RawMessage, keys ...string) string {
	for _, key := range keys {
		raw, ok := obj[key]
		if !ok {
			continue
		}
		var s string
		if err := json.Unmarshal(raw, &s); err == nil {
			if strings.TrimSpace(s) != "" {
				return s
			}
			continue
		}
		var list []string
		if err := json.Unmarshal(raw, &list); err == nil && len(list) > 0 {
			return strings.Join(list, " ")
		}
	}
	return ""
}

// extractFiles 从参数中收集文件路径：兼容单个路径字段、路径数组与文件对象数组。
func extractFiles(obj map[string]json.RawMessage) []string {
	var files []string
	for _, key := range []string{"file_path", "path", "Path", "file", "filename", "target_file", "absolute_path", "filePath"} {
		if v := stringField(obj, key); v != "" {
			files = append(files, v)
		}
	}
	for _, key := range []string{"files", "paths", "file_paths"} {
		raw, ok := obj[key]
		if !ok {
			continue
		}
		var list []string
		if err := json.Unmarshal(raw, &list); err == nil {
			files = append(files, list...)
			continue
		}
		var objects []map[string]json.RawMessage
		if err := json.Unmarshal(raw, &objects); err == nil {
			for _, item := range objects {
				if v := stringField(item, "path", "file_path", "file", "name"); v != "" {
					files = append(files, v)
				}
			}
		}
	}
	return normalizeFiles(files)
}

// usageFromCodex 把 codex turn.completed 的用量字段转为统一结构；未提供的字段保持零值。
func usageFromCodex(u *codexUsage) *Usage {
	if u == nil {
		return nil
	}
	out := &Usage{
		InputTokens:     u.InputTokens,
		OutputTokens:    u.OutputTokens,
		CacheReadTokens: u.CachedInputTokens,
		ReasoningTokens: u.ReasoningOutputTokens,
	}
	if *out == (Usage{}) {
		return nil
	}
	return out
}

// usageFromClaude 把 Claude Code 的 usage 字段转为统一结构。
func usageFromClaude(u *claudeUsage) *Usage {
	if u == nil {
		return nil
	}
	out := &Usage{
		InputTokens:      u.InputTokens,
		OutputTokens:     u.OutputTokens,
		CacheReadTokens:  firstNonZeroInt64(u.CacheReadInputTokens, u.CacheReadTokens),
		CacheWriteTokens: firstNonZeroInt64(u.CacheCreationInputTokens, u.CacheWriteTokens),
	}
	if *out == (Usage{}) {
		return nil
	}
	return out
}

// usageFromAgy 把 agy 的 usage 字段转为统一结构。
func usageFromAgy(u *agyUsage) *Usage {
	if u == nil {
		return nil
	}
	out := &Usage{
		InputTokens:     u.InputTokens,
		OutputTokens:    u.OutputTokens,
		ReasoningTokens: u.ThinkingTokens,
		TotalTokens:     u.TotalTokens,
	}
	if *out == (Usage{}) {
		return nil
	}
	return out
}

func firstNonZeroInt64(values ...int64) int64 {
	for _, v := range values {
		if v != 0 {
			return v
		}
	}
	return 0
}
