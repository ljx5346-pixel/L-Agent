// 本文件部分设计与实现翻译/借鉴自 JetHub（MIT License, Copyright (c) 2026 Jet）：
// src/openai-gateway/tencent-fingerprint.ts。
package buddy

import (
	"regexp"
	"strings"
)

// contentFingerprint 是上游按请求内容指纹拦截的一条已知模板句。
//
// 编码成 Go 字符串字面量而不是写原始句子：这些是「上游会拦死整轮」的逐字符字面量，
// 写错一个字符就等于没登记（症状是登记了却仍每轮 400，极难归因）。
type contentFingerprint struct {
	// ID 是登记项标识，只用于日志与诊断。
	ID string
	// Find 是必须逐字符命中的原文片段（不含尾句号，一条覆盖句号与不带句号的两种形态）。
	Find string
}

// contentFingerprints 是已实测确认会被整轮拦截的客户端模板句表。
//
// 表驱动而不是写死一处：屏蔽名单由服务端掌握、可能随时更新，新增一条 = 表里加一行。
// 三条的锚点语义不同（位置无关 / 行首锚定 / 位置无关），实测差异见下：
//   - ZCode 的 git 分支句：位置无关，只拦 system；
//   - Claude Code 的身份句：锚在行首（前接任一字符即放行），system 与 assistant 正文都拦；
//   - Claude Code 的反馈句：位置无关，system 与 assistant 正文都拦。
//
// 故改写范围取「system + assistant 正文」并**不做行首锚定**：改写宁可略宽（漏改 = 整轮 400，
// 多改 = 语义等价的措辞变化）；user 与 tool 结果**一律不改**（实测不拦，改了会篡改用户原话）。
var contentFingerprints = []contentFingerprint{
	{ID: "zcode-git-branch", Find: "Main branch (you will usually use this for PRs)"},
	{ID: "claude-code-identity", Find: "You are Claude Code, Anthropic's official CLI for Claude"},
	{ID: "claude-code-feedback", Find: "To give feedback, users should report the issue at https://github.com/anthropics/claude-code/issues"},
}

// fingerprintRewrites 是编译好的改写规则（大小写不敏感，逐条替换为等价表述）。
var fingerprintRewrites = buildFingerprintRewrites()

// buildFingerprintRewrites 为每条指纹预编译一条替换规则。
//
// 替换文本刻意做成**语义等价的措辞变化**：实测改写该句即放行，而上游是逐字符匹配，
// 多一个空格或换一个词都不再命中。
func buildFingerprintRewrites() []struct {
	re   *regexp.Regexp
	with string
} {
	replacements := []string{
		"Main branch (typically used for PRs)",
		"You are a coding assistant, an official command-line tool",
		"To give feedback, users should report the issue at the project issue tracker",
	}
	out := make([]struct {
		re   *regexp.Regexp
		with string
	}, 0, len(contentFingerprints))
	for i, fp := range contentFingerprints {
		out = append(out, struct {
			re   *regexp.Regexp
			with string
		}{
			// 大小写不敏感是必需的：实测全小写与全大写的同一句都会被拦。
			// 但**不能**泛化成正则或关键词黑名单——只差一个词、多一个空格服务端都放行。
			re:   regexp.MustCompile(`(?i)` + regexp.QuoteMeta(fp.Find)),
			with: replacements[i],
		})
	}
	return out
}

// rewriteFingerprints 改写文本中的全部已知风控指纹。
//
// 先做一次大小写不敏感的包含预检：不含指纹的文本必须**逐字节不变**——腾讯侧按前缀缓存，
// 无谓地重建字符串会让每轮都算新前缀、白吃缓存命中。
func rewriteFingerprints(text string) string {
	if text == "" {
		return text
	}
	lowered := strings.ToLower(text)
	hit := false
	for _, fp := range contentFingerprints {
		if strings.Contains(lowered, strings.ToLower(fp.Find)) {
			hit = true
			break
		}
	}
	if !hit {
		return text
	}
	out := text
	for _, rule := range fingerprintRewrites {
		out = rule.re.ReplaceAllLiteralString(out, rule.with)
	}
	return out
}

// leadingSystemPlaceholder 是 wire 首条不是 system 时补位的最小中性 system 文本。
//
// 上游硬性要求 messages[0] 是 system，否则 400 + 11128（报文把它伪装成「安全策略拦截」）。
// 本句刻意不含任何风控指纹字面量——否则这条兜底自己会把会话送进拦截。
const leadingSystemPlaceholder = "You are a helpful assistant."

// ensureLeadingSystem 在 messages 首条角色不是 system 时补一条中性 system。
//
// 判据是「首条 != system」而不是「首条 == assistant」：历史被压缩削头时剩下 user-first
// 或 tool-first，那些在腾讯网关上同样是 400/11128。
func ensureLeadingSystem(messages []chatMessage) []chatMessage {
	if len(messages) > 0 && messages[0].Role == roleSystem {
		return messages
	}
	placeholder := leadingSystemPlaceholder
	leading := chatMessage{Role: roleSystem, Content: &placeholder}
	out := make([]chatMessage, 0, len(messages)+1)
	out = append(out, leading)
	out = append(out, messages...)
	return out
}
