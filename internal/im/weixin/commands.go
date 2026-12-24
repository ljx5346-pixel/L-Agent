// 翻译自 @xmanrui/dsh-im（MIT License, Copyright (c) 2026 xmanrui）的
// src/channels/weixin/weixin-bridge.mjs 与 src/channels/shared/{command-catalog,*-command}.mjs。
package weixin

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const helpText = `微信已连接 MyAgent。可发送文字、图片、文件或带转写文字的语音。
/new [标题]  开启新会话
/reset  重置上下文并保留编号
/clear  清空上下文，保留会话和历史
/compact  压缩较早上下文
/plan [说明]  进入计划模式，/plan off 退出
/goal [目标]  查看或设置目标，支持 clear、edit、pause、resume
/history [数量]  查看最近历史，默认 3 条，最多 5 条
/workspace 或 /ws [序号或绝对路径]  查看或切换工作区
/workspacelist、/workspaces、/wsl  列出工作区
/conv、/conversation、/thread [序号或绝对路径|clear]  查看、设置或清除专属工作区
/sessionlist 或 /sessions [工作区序号或绝对路径]  列出会话
/sessionlist [--all] [--limit N] [--archived]  跨工作区默认每组 10 条
/session 或 /sess 会话 ID、当前工作区序号或标题关键词  绑定会话
/sessionarchive 或 /sessarchive ID [--stop]  归档，序号只做预览
/ls 或 /list  本聊天的会话编号
/go 编号 [提问]、/prev [提问]、/next [提问]  切换会话
/drop 编号或 all  移除记录，保留宿主会话
/title [编号] [新标题]  查看或设置标题
/fork [标题]  分支当前会话
/tail 或 /peek [编号] [条数]  预览问答，默认 5 条
/models  查看模型列表
/model [序号或 provider/model] [推理等级ID]  查看或切换模型
/reasoninglist 或 /reasonings  查看推理等级
/reasoning [序号、等级ID或 --default]  查看或切换推理等级
/presetlist 或 /presets  列出 Agent Preset
/preset [序号、ID、id:数字或 --default]  查看或设置新会话的预设
/stop  停止任务
/steer 补充指令  纠偏当前任务
/batch  开始批量输入，最多 10 条文字
/send  提交当前批次
/cancel  取消当前批次
/status  检查连接
/version  查看版本
/help  显示帮助`

var aliases = map[string]string{"ws": "workspace", "workspaces": "workspacelist", "wsl": "workspacelist", "conversation": "conv", "thread": "conv", "sessions": "sessionlist", "sess": "session", "sessarchive": "sessionarchive", "list": "ls", "peek": "tail", "reasonings": "reasoninglist", "presets": "presetlist"}

func splitFirst(s string) (string, string) {
	if j := strings.IndexFunc(s, unicode.IsSpace); j >= 0 {
		return s[:j], strings.TrimSpace(s[j:])
	}
	return s, ""
}

func parseCommand(text string) (string, string) {
	if !strings.HasPrefix(text, "/") {
		return "", ""
	}
	cmd, arg := splitFirst(text[1:])
	cmd = strings.ToLower(cmd)
	if alias := aliases[cmd]; alias != "" {
		cmd = alias
	}
	if cmd == "" {
		cmd = "/"
	}
	return cmd, arg
}

func fastCommand(cmd string) bool {
	switch cmd {
	case "history", "clear", "reset", "stop", "steer", "version", "model", "models", "reasoning", "reasoninglist", "preset", "presetlist":
		return true
	}
	return false
}

func digits(s string) bool { return s != "" && strings.Trim(s, "0123456789") == "" }
func number(s string) int {
	if !digits(s) {
		return 0
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0
	}
	return n
}

func validSessionID(s string) bool {
	return s != "" && utf8.RuneCountInString(s) <= 256 && !hasUnsafeIDRune(s) && strings.IndexFunc(s, unicode.IsSpace) < 0
}

const noSession = "当前聊天尚未绑定会话，请先发送消息或使用 /session 绑定会话。"
const waitingMessage = "当前任务正在等待你的回答或审批。请先处理当前请求，或者发送 /stop 停止任务。"
const staleMessage = "会话、工作区或机器人状态已发生变化，请重试。"
const unknownCommand = "未知命令，请发送 /help 查看帮助。"

func unsupported(cmd string) string { return "当前宿主暂不支持 /" + cmd + " 命令。" }
func usage(cmd string) string       { return "用法：/" + cmd + "（不带参数）" }

func (b *Bridge) command(m *inbound) error {
	var text, ask string
	if len(m.images)+len(m.files) > 0 {
		text = "/" + m.cmd + " 仅支持文字命令，请移除图片或文件后重试。"
	} else {
		switch m.cmd {
		case "help", "status", "version":
			if m.arg != "" {
				text = usage(m.cmd)
				break
			}
			switch m.cmd {
			case "help":
				text = helpText
			case "version":
				text = "dsh-im v" + weixinPluginVersion
				if b.host.Version != "" {
					text = b.host.Version
				}
			case "status":
				if err := b.host.EnsureRunning(b.ctx); err != nil {
					return err
				}
				text = "微信与 MyAgent 连接正常。"
			}
		case "stop", "steer":
			var stopped bool
			var err error
			text, stopped, err = b.control(m)
			if err != nil {
				return err
			}
			if stopped {
				b.closeInteractions(m.key)
				return b.send(m.destination, text, true)
			}
		case "history":
			text = b.history(m, b.State.SessionFor(m.key), false, 0)
		case "compact", "plan", "goal", "clear":
			text = b.execute(m)
		default:
			text, ask = b.sessionCommand(m)
		}
	}
	if fastCommand(m.cmd) {
		return b.outOfBand(m, text)
	}
	if err := b.send(m.destination, text, true); err != nil {
		return err
	}
	if ask != "" {
		// 切换后附带的提问只作为本次导航的后续内容，不能递归执行斜杠命令。
		follow := *m
		follow.text, follow.cmd, follow.arg, follow.quote = ask, "", "", nil
		return b.prompt(&follow)
	}
	return nil
}

func (b *Bridge) control(m *inbound) (string, bool, error) {
	s := b.scope(m.key, b.State.SessionFor(m.key))
	if m.cmd == "steer" {
		if m.arg == "" {
			return "用法：/steer <补充指令>", false, nil
		}
		if m.waiting {
			return waitingMessage, false, nil
		}
		if s.SessionID == "" {
			return noSession, false, nil
		}
		if b.host.Steer == nil {
			return unsupported(m.cmd), false, nil
		}
		ok, err := b.host.Steer(b.ctx, s, m.enhance(m.arg))
		if err != nil {
			return "", false, err
		}
		if ok {
			return "已提交补充指令，Agent 会在下一步读取。", false, nil
		}
		return "任务已结束，没有正在运行的任务，无法补充指令。请直接发送消息开始新任务。", false, nil
	}
	if m.arg != "" {
		return usage("stop"), false, nil
	}
	if s.SessionID != "" {
		if b.host.Stop == nil {
			return unsupported(m.cmd), false, nil
		}
		ok, err := b.host.Stop(b.ctx, s, nil)
		if err != nil {
			return "", false, err
		}
		if ok {
			return "已请求停止当前任务。", true, nil
		}
		unavailable, stopped := false, false
		for _, e := range b.State.DeferredEntries() {
			if e.Key != m.key || e.Status != "pending" {
				continue
			}
			switch b.processDeferred(e, true, false) {
			case "stopped":
				stopped = true
			case "unavailable":
				unavailable = true
			}
		}
		if stopped {
			return "已请求停止后台任务。", true, nil
		}
		if unavailable {
			return "无法安全停止后台任务，请在桌面端查看并停止对应任务。", false, nil
		}
	}
	return "当前聊天没有正在运行的任务。", false, nil
}

var compacted = regexp.MustCompile(`^Compacted (\d+) history items \(~(\d+) tokens\)\.$`)
var compactResults = map[string]string{
	"No compactable history yet.": "暂无可压缩的历史记录。",
	"Compaction cancelled.":       "上下文压缩已取消。",
	"Compaction is unavailable because this process has an active compaction, or the agent is not idle.":                                                  "当前会话正在生成回复或执行压缩，请稍后重试。",
	"The history selected for compaction changed before it could be replaced. The conversation is unchanged; the attempt is recorded in the session log.": "压缩期间会话历史发生变化，本次未修改会话，请重试。",
	"Compaction could not produce a useful summary. The conversation is unchanged; the attempt is recorded in the session log.":                           "未能生成有效的压缩摘要，本次未修改会话。",
	"Compaction did not finish cleanly; some session history may have changed. Inspect the current session state before retrying.":                        "上下文压缩未正常完成，部分会话历史可能已变化，请检查会话后再重试。",
	"Compaction finished, but the session could not be saved.":                                                                                            "上下文已压缩，但会话保存失败。",
}

func busyCommand(cmd string) string {
	return "当前会话正在生成回复或等待交互，请先完成交互或发送 /stop，再执行 /" + cmd + "。"
}

func (b *Bridge) execute(m *inbound) string {
	if (m.cmd == "compact" || m.cmd == "clear") && m.arg != "" {
		return usage(m.cmd)
	}
	if m.cmd == "clear" && (m.busy || m.waiting) {
		return busyCommand(m.cmd)
	}
	s := b.scope(m.key, b.State.SessionFor(m.key))
	if s.SessionID == "" {
		return noSession
	}
	if b.host.Execute == nil {
		return unsupported(m.cmd)
	}
	line := strings.TrimSpace("/" + m.cmd + " " + m.arg)
	text, err := b.host.Execute(b.ctx, s, line)
	if err != nil {
		switch extractErrorCode(err) {
		case "commands-unavailable", "harness-api-not-found":
			return unsupported(m.cmd)
		case "session-not-found", "session/not-found":
			return "当前聊天绑定的会话已不存在，请发送新消息开启会话。"
		case "agent-busy", "pending-interaction":
			return busyCommand(m.cmd)
		case "workspace-session-stale", "workspace-bot-not-found":
			return staleMessage
		case "cancelled":
			return "操作已取消。"
		}
		return "/" + m.cmd + " 执行失败，请稍后重试。"
	}
	text = strings.TrimSpace(text)
	if m.cmd == "clear" {
		return "当前会话上下文已清空，Session 绑定和历史记录仍保留。"
	}
	if m.cmd == "compact" {
		if v := compactResults[text]; v != "" {
			return v
		}
		if compacted.MatchString(text) {
			return compacted.ReplaceAllString(text, "已压缩 $1 条历史记录（约 $2 个 token）。")
		}
		if text == "" {
			return "上下文压缩完成。"
		}
	}
	if text == "" {
		return "/" + m.cmd + " 已执行。"
	}
	return text
}

func visibleHistory(rows []HistoryMessage, tail bool) []HistoryMessage {
	var out []HistoryMessage
	for _, row := range rows {
		if row.Role == "user" {
			if cmd, _ := parseCommand(strings.TrimSpace(row.Text)); !tail && cmd == "history" {
				continue
			}
			if tail {
				for _, tag := range []string{"dsh_im_source", "dsh_im_source_guidance", "dsh_im_reply_to"} {
					if strings.HasPrefix(row.Text, "<"+tag+">") {
						if _, after, ok := strings.Cut(row.Text, "</"+tag+">"); ok {
							row.Text = strings.TrimSpace(after)
						}
					}
				}
			}
		} else if row.Role != "assistant" || row.Reason != "completed" || row.Interrupted {
			continue
		}
		row.Text = cleanText(row.Text)
		if row.Text == "" {
			row.Text = "本条没有可预览的文字。"
		}
		if tail && len(out) > 0 && out[len(out)-1].Role == row.Role {
			out[len(out)-1].Text += "\n" + row.Text
			continue
		}
		out = append(out, row)
	}
	return out
}

func (b *Bridge) history(m *inbound, id string, tail bool, count int) string {
	// /history 只读三页，每页五十条。/tail 允许读取更多页，仍受十秒总时限限制。
	pages := 3
	if tail {
		pages = 100
	} else {
		count = 3
		if m.arg != "" {
			if !digits(m.arg) || strings.Trim(m.arg, "0") == "" {
				return "用法：/history [数量]（默认 3 条，最多 5 条）"
			}
			count = min(number(m.arg), 5)
			if count == 0 {
				count = 5
			}
		}
	}
	if id == "" {
		return noSession
	}
	if b.host.History == nil {
		return unsupported(m.cmd)
	}
	ctx, cancel := context.WithTimeout(b.ctx, 10*time.Second)
	defer cancel()
	rows, more, err := b.readHistory(ctx, b.scope(m.key, id), 50, pages, func(r []HistoryMessage) bool { return len(visibleHistory(r, tail)) >= count })
	if err != nil {
		if missingSession(err) {
			return "当前聊天绑定的会话已不存在，请重新绑定会话。"
		}
		if errors.Is(err, context.DeadlineExceeded) || extractErrorCode(err) == "harness-timeout" {
			return "读取历史超时，请稍后重试。"
		}
		if extractErrorCode(err) == "workspace-session-stale" {
			return staleMessage
		}
		return "暂时无法读取会话历史，请稍后重试。"
	}
	rows = visibleHistory(rows, tail)
	if len(rows) == 0 {
		if more {
			return "本次有限读取中未找到可预览的历史消息。"
		}
		return "当前会话暂无可预览的历史消息。"
	}
	rows = rows[max(0, len(rows)-count):]
	label := func(row HistoryMessage) string {
		if row.Role == "user" {
			return "用户"
		}
		return "助手"
	}
	if tail {
		lines := []string{fmt.Sprintf("会话最近 %d 条（仅显示提问与回答）：", len(rows))}
		// 预览倒序展示，长列表压成单行，总预算四千字符。
		chars, maxLines := 300, 3
		if count > 10 {
			chars, maxLines = 100, 1
		}
		size := utf8.RuneCountInString(lines[0])
		for j := len(rows) - 1; j >= 0; j-- {
			parts := strings.Split(rows[j].Text, "\n")
			body := truncateRunes(strings.Join(parts[:min(maxLines, len(parts))], "\n"), chars)
			if body != rows[j].Text {
				body += "…"
			}
			block := label(rows[j]) + "\n" + body
			size += utf8.RuneCountInString(block) + 2
			if size > 4000 {
				lines = append(lines, fmt.Sprintf("… 还有 %d 条更早的消息。", j+1))
				break
			}
			lines = append(lines, block)
		}
		return strings.Join(lines, "\n\n")
	}
	lines := []string{fmt.Sprintf("会话历史｜%s｜最近 %d 条", truncateRunes(display(id), 12), len(rows))}
	for j, row := range rows {
		text := truncateRunes(row.Text, 500)
		if text != row.Text {
			text = truncateRunes(text, 495) + "（已截断）"
		}
		lines = append(lines, fmt.Sprintf("%d. %s\n%s", j+1, label(row), text))
	}
	if len(rows) < count && more {
		lines = append(lines, "本次有限读取中仅找到以上可预览消息。")
	}
	return strings.Join(lines, "\n\n") + "\n\n以上为历史记录，不是本次新回复。"
}

func (b *Bridge) sessionCommand(m *inbound) (string, string) {
	b.binding.Lock()
	defer b.binding.Unlock()
	s := b.scope(m.key, b.State.SessionFor(m.key))
	switch m.cmd {
	case "new", "reset":
		replace := 0
		if m.cmd == "reset" {
			if m.arg != "" {
				return usage(m.cmd), ""
			}
			if m.busy || m.waiting {
				return busyCommand(m.cmd), ""
			}
			replace = ringEntry(b.State.RingFor(m.key), s.SessionID, 0).N
		}
		if _, err := b.create(s, m.arg, true, replace); err != nil {
			return "暂时无法创建新会话，原绑定未修改，请稍后重试。", ""
		}
		if m.cmd == "reset" && s.SessionID != "" {
			return "当前会话上下文已重置（编号保持不变）。旧会话可用 /session " + s.SessionID + " 重新绑定。", ""
		}
		return "已开启新会话。请发送你的问题。", ""
	case "workspace", "workspacelist", "conv", "sessionlist", "session", "sessionarchive":
		return b.workspaceCommand(m, s), ""
	case "model", "models", "reasoning", "reasoninglist":
		return b.modelCommand(m, s), ""
	case "preset", "presetlist":
		return b.presetCommand(m, s), ""
	case "ls", "go", "prev", "next", "drop", "title", "fork", "tail":
		return b.navigate(m, s)
	default:
		return unknownCommand, ""
	}
}

func ringEntry(r *SessionRing, id string, n int) SessionRingEntry {
	if r != nil {
		for _, e := range r.Entries {
			if id != "" && e.SessionID == id || n > 0 && e.N == n {
				return e
			}
		}
	}
	return SessionRingEntry{}
}

func entryTitle(e SessionRingEntry) string {
	if name := display(e.Title); name != "" {
		return name
	}
	return "无标题"
}

func (b *Bridge) navigate(m *inbound, s SessionScope) (string, string) {
	r := b.State.RingFor(s.Key)
	current := ringEntry(r, s.SessionID, 0)
	if s.SessionID != "" && current.N == 0 {
		info, _ := b.host.Lookup(b.ctx, s)
		added, err := b.State.EnsureSessionRing(s.Key, s.SessionID, EnsureRingOptions{Title: info.Title})
		if err != nil || added == nil {
			return "无法登记当前会话，请稍后重试。", ""
		}
		current = added.Entry
		_, _ = b.State.AppendRing(s.Key, current.N)
		r = b.State.RingFor(s.Key)
	}
	if r == nil {
		empty := NewEmptySessionRing()
		r = &empty
	}
	first, rest := splitFirst(m.arg)
	n := number(first)
	e := ringEntry(r, "", n)
	unknown := fmt.Sprintf("没有编号为 %d 的会话。用 /ls 查看列表。", n)
	switch m.cmd {
	case "title":
		title := m.arg
		if digits(first) {
			if e.N == 0 {
				return unknown, ""
			}
			title = rest
		} else {
			e = current
		}
		if title == "" {
			if e.N == 0 {
				return noSession, ""
			}
			if e.Title == "" {
				if info, err := b.host.Lookup(b.ctx, b.scope(m.key, e.SessionID)); err == nil {
					e.Title = info.Title
				}
			}
			return fmt.Sprintf("会话 %d：%s", e.N, entryTitle(e)), ""
		}
		title = display(title)
		if title == "" {
			return "会话标题不能为空。", ""
		}
		if e.N == 0 {
			if _, err := b.State.SetPendingTitle(s.Key, title); err != nil {
				return "无法保存新会话标题。", ""
			}
			return "已记住新会话标题「" + title + "」，将在下一条消息创建会话时应用。", ""
		}
		if b.host.Rename == nil {
			return unsupported(m.cmd), ""
		}
		if err := b.host.Rename(b.ctx, b.scope(s.Key, e.SessionID), title); err != nil {
			return "暂时无法重命名会话，请稍后重试。", ""
		}
		_, _ = b.State.RenameSessionRing(s.Key, e.N, title)
		_, _ = b.State.MarkSessionRingUserTitled(s.Key, e.N)
		return "已将会话标题改为「" + title + "」。", ""
	case "drop":
		if strings.EqualFold(m.arg, "all") || m.arg == "*" {
			if current.N == 0 {
				return "当前聊天尚未绑定会话，无法确定保留哪条，未移除任何记录。", ""
			}
			removed, err := b.State.DropSessionRingAllExcept(s.Key, current.N)
			if err != nil {
				return "移除会话记录失败。", ""
			}
			return fmt.Sprintf("已移除 %d 条记录，保留当前会话 %d，宿主中的会话未删除。", removed, current.N), ""
		}
		if n == 0 || rest != "" {
			return "用法：/drop 会话编号或 all", ""
		}
		if e.N == 0 {
			return unknown, ""
		}
		if e.N == current.N {
			return "不能移除当前会话，请先切换到其他会话。", ""
		}
		if ok, err := b.State.DropSessionRing(s.Key, n); !ok || err != nil {
			return "移除会话记录失败。", ""
		}
		return fmt.Sprintf("已从会话列表移除编号 %d，宿主中的会话未删除。", n), ""
	case "tail":
		id := s.SessionID
		count := 5
		args := strings.Fields(m.arg)
		if len(args) > 0 && strings.EqualFold(args[len(args)-1], "file") {
			return "当前渠道不支持发送文件。", ""
		}
		if len(args) > 2 || len(args) == 2 && !digits(args[1]) || len(args) > 0 && n == 0 {
			return "用法：/tail [编号] [条数]", ""
		}
		if len(args) > 0 {
			if e.N == 0 {
				return unknown, ""
			}
			id = e.SessionID
		}
		if len(args) > 1 {
			count = min(50, max(1, number(args[1])))
		}
		return b.history(m, id, true, count), ""
	case "fork":
		if current.N == 0 {
			return noSession, ""
		}
		if b.host.Fork == nil {
			return unsupported(m.cmd), ""
		}
		child, err := b.host.Fork(b.ctx, s)
		if err != nil {
			if code := extractErrorCode(err); code == "fork-unavailable" || code == "session/fork-unavailable" {
				return "当前会话还没有已完成的回合，无法分支。", ""
			}
			return "暂时无法分支会话，请稍后重试。", ""
		}
		if b.bind(s, child) != nil {
			return "分支出的子会话无法绑定，请重试。", ""
		}
		title := sessionTitle(m.arg)
		if title == "" {
			title = entryTitle(current) + " (fork)"
		}
		b.recordSession(s.Key, child, title, m.arg != "", 0)
		return fmt.Sprintf("已从会话 %d 分支到会话 %d：%s", current.N, ringEntry(b.State.RingFor(s.Key), child, 0).N, title), ""
	}
	if len(r.Entries) == 0 {
		return "此聊天还没有会话，发送 /new 创建第一个。", ""
	}
	back, forward := SessionRingBackTarget(r), SessionRingForwardTarget(r)
	available := func(v SessionRingEntry) bool {
		info, err := b.host.Lookup(b.ctx, b.scope(s.Key, v.SessionID))
		if err != nil {
			return !missingSession(err) && extractErrorCode(err) != "session-archived"
		}
		return info.ID != "" && !info.Archived
	}
	fromStack := false
	switch m.cmd {
	case "ls":
		if m.arg != "" {
			return usage("ls"), ""
		}
		lines := []string{"会话（/go N）："}
		entries := r.Entries
		// 列表窗口最多二十项，当前会话始终可见。
		if len(entries) > 20 {
			entries = slices.Clone(entries[len(entries)-20:])
			if current.N != 0 && !slices.ContainsFunc(entries, func(v SessionRingEntry) bool { return v.N == current.N }) {
				entries = append(entries, current)
			}
			lines = append(lines, fmt.Sprintf("仅显示最近 20 条及当前会话，共 %d 条。", len(r.Entries)))
		}
		for _, v := range entries {
			marker := ""
			if v.N == current.N {
				marker += "●"
			}
			if back != nil && v.N == *back {
				marker += "←"
			}
			if forward != nil && v.N == *forward {
				marker += "→"
			}
			info, err := b.host.Lookup(b.ctx, b.scope(s.Key, v.SessionID))
			if missingSession(err) || err == nil && (info.ID == "" || info.Archived) {
				marker += "✕"
			}
			if v.Title == "" {
				v.Title = info.Title
			}
			lines = append(lines, fmt.Sprintf("%s%d. %s", marker, v.N, entryTitle(v)))
		}
		return strings.Join(lines, "\n"), ""
	case "go":
		if n == 0 {
			return "用法：/go 会话编号（用 /ls 查看编号）。", ""
		}
		if e.N == 0 {
			return unknown, ""
		}
	case "prev", "next":
		rest = m.arg
		target := back
		if m.cmd == "next" {
			target = forward
		}
		e = SessionRingEntry{}
		if target != nil {
			e = ringEntry(r, "", *target)
			fromStack = e.N != 0 && available(e)
		}
		if !fromStack {
			// 访问栈失效或到底后，按最后活动时间补选可用记录。
			entries := slices.Clone(r.Entries)
			at := func(v SessionRingEntry) int64 {
				if v.LastSeenAt != nil {
					return *v.LastSeenAt
				}
				return 0
			}
			slices.SortStableFunc(entries, func(x, y SessionRingEntry) int {
				if at(x) > at(y) {
					return -1
				}
				if at(x) < at(y) {
					return 1
				}
				return 0
			})
			if m.cmd == "next" {
				slices.Reverse(entries)
			}
			e = SessionRingEntry{}
			for _, v := range entries {
				if v.N != current.N && available(v) {
					e = v
					break
				}
			}
			if e.N == 0 {
				if m.cmd == "prev" {
					return "此聊天没有更早的会话。", ""
				}
				return "此聊天没有更晚的会话。", ""
			}
		}
	}
	if b.host.Bind == nil {
		return unsupported(m.cmd), ""
	}
	if !available(e) {
		return fmt.Sprintf("编号 %d 的会话已不存在或已归档。如需移除请发送 /drop %d。", e.N, e.N), ""
	}
	if _, err := b.adopt(s, e.SessionID, false); err != nil {
		return "暂时无法切换会话，请稍后重试。", ""
	}
	if m.cmd == "go" {
		_, _ = b.State.NavigateRing(s.Key, e.N)
	} else if fromStack {
		_, _ = b.State.StepRingTo(s.Key, e.N)
	} else {
		_, _ = b.State.AppendRing(s.Key, e.N)
	}
	return fmt.Sprintf("已切换到会话 %d（%s）。", e.N, entryTitle(e)), rest
}

func (b *Bridge) adopt(s SessionScope, id string, allowArchived bool) (SessionInfo, error) {
	target := s
	target.SessionID = id
	target.RequireLive = !allowArchived || s.RequireLive
	info, err := b.host.Bind(b.ctx, target)
	if err != nil {
		return info, err
	}
	if info.ID != id || target.RequireLive && info.Archived || !s.Current() {
		return info, staleSession()
	}
	if info.Workspace != "" && !strings.EqualFold(filepath.Clean(info.Workspace), filepath.Clean(s.Workspace)) {
		if target.RequireWorkspace {
			return info, staleSession()
		}
		if _, err = b.work.SetConversationWorkspace(s.BotID, s.Key, info.Workspace); err != nil {
			return info, err
		}
		s = b.scope(s.Key, s.SessionID)
	}
	if err = b.bind(s, id); err != nil {
		return info, err
	}
	result, err := b.State.EnsureSessionRing(s.Key, id, EnsureRingOptions{Title: info.Title})
	if err == nil && allowArchived && result != nil {
		_, err = b.State.AppendRing(s.Key, result.Entry.N)
	}
	return info, err
}

// clearOverride 必须删除覆盖关系，即使默认目录恰好等于当前目录，之后也要跟随默认值。
func (w *WorkspaceStore) clearOverride(bot, key string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, ok := w.workspaces[bot]; !ok {
		return staleSession()
	}
	old, ok := w.conversationWorkspaces[bot][key]
	if !ok {
		return nil
	}
	delete(w.conversationWorkspaces[bot], key)
	if err := w.persistLocked(); err != nil {
		w.conversationWorkspaces[bot][key] = old
		return err
	}
	w.convGenerations[bot+"\x00"+key] = w.nextConvGeneration
	w.nextConvGeneration++
	return nil
}

func (b *Bridge) workspacePaths(s SessionScope) ([]string, error) {
	paths := []string{s.Workspace}
	if b.host.Workspaces != nil {
		var err error
		paths, err = b.host.Workspaces(b.ctx, s)
		if err != nil {
			return nil, err
		}
	}
	var out []string
	for _, path := range append(paths, s.Workspace, b.work.WorkspaceFor(s.BotID)) {
		if !filepath.IsAbs(path) || hasUnsafeIDRune(path) || len(path) > 4096 {
			continue
		}
		path = filepath.Clean(path)
		if !slices.ContainsFunc(out, func(p string) bool { return strings.EqualFold(p, path) }) {
			out = append(out, path)
		}
	}
	return out, nil
}

func (b *Bridge) workspaceCommand(m *inbound, s SessionScope) string {
	if m.cmd == "session" || m.cmd == "sessionarchive" {
		return b.selectSession(m, s)
	}
	if m.cmd == "workspacelist" && m.arg != "" {
		return usage(m.cmd)
	}
	if m.cmd == "conv" && (strings.EqualFold(m.arg, "clear") || strings.EqualFold(m.arg, "--default")) {
		if b.work.clearOverride(s.BotID, s.Key) != nil || b.State.ClearSession(s.Key) != nil {
			return "暂时无法清除对话专属工作区，请稍后重试。"
		}
		return "已清除对话专属工作区，当前使用默认工作区：" + b.work.WorkspaceFor(s.BotID)
	}
	arg := m.arg
	all, archived, limit := false, false, 0
	if m.cmd == "sessionlist" && strings.HasPrefix(arg, "--") {
		usage := "用法：/sessionlist [工作区序号或绝对路径] 或 /sessionlist [--all] [--limit N] [--archived]"
		for arg != "" {
			var flag string
			flag, arg = splitFirst(arg)
			switch strings.ToLower(flag) {
			case "--all":
				if all {
					return usage
				}
				all = true
			case "--archived":
				if archived {
					return usage
				}
				archived = true
			case "--limit":
				if limit != 0 {
					return usage
				}
				var raw string
				raw, arg = splitFirst(arg)
				limit = number(raw)
				if limit <= 0 || limit > 9007199254740991 {
					return usage
				}
			default:
				return usage
			}
		}
		if all && limit == 0 {
			limit = 10
		}
	}
	var paths []string
	if all || digits(arg) || arg == "" && m.cmd != "sessionlist" {
		var err error
		paths, err = b.workspacePaths(s)
		if err != nil && m.cmd != "conv" {
			return "暂时无法读取工作区列表，请稍后重试。"
		}
	}
	selected := s.Workspace
	if digits(arg) {
		pos := number(arg)
		if pos < 1 || pos > len(paths) {
			return "工作区序号不存在，请先执行 /workspacelist。"
		}
		selected = paths[pos-1]
	} else if arg != "" {
		if len(arg) > 4096 || hasUnsafeIDRune(arg) || !filepath.IsAbs(arg) {
			return "工作区必须是有效的绝对路径。"
		}
		path, err := ValidateWorkspacePath(arg)
		if err != nil {
			return "工作区路径不存在或不是目录。"
		}
		selected = path
	}
	if !s.Current() {
		return staleMessage
	}
	if m.cmd == "sessionlist" {
		if !all {
			paths = []string{selected}
		}
		return b.listSessions(s, paths, limit, archived)
	}
	if arg == "" {
		lines := []string{"当前工作区：" + s.Workspace}
		if m.cmd == "conv" {
			if b.work.HasConversationWorkspaceOverride(s.BotID, s.Key) {
				lines = append(lines, "已显式绑定。发送 /conv clear 可清除。")
			} else {
				lines = append(lines, "当前跟随机器人默认工作区。")
			}
		}
		for j, path := range paths {
			lines = append(lines, fmt.Sprintf("%d. %s", j+1, path))
		}
		return strings.Join(lines, "\n")
	}
	var err error
	if m.cmd == "conv" {
		_, err = b.work.SetConversationWorkspace(s.BotID, s.Key, selected)
		if err == nil {
			err = b.State.ClearSession(s.Key)
		}
	} else {
		_, err = b.work.SetWorkspace(s.BotID, selected, nil)
		if err == nil {
			err = b.State.ClearSessions()
		}
	}
	if err != nil {
		return "工作区切换失败，请稍后重试。"
	}
	return "工作区已切换为：" + selected
}

func (b *Bridge) sessionsAt(s SessionScope, path string) ([]SessionInfo, error) {
	s.Workspace = path
	s.SessionID = ""
	list, err := b.host.Sessions(b.ctx, s)
	if err != nil {
		return nil, err
	}
	if !s.Current() {
		return nil, staleSession()
	}
	var out []SessionInfo
	for _, v := range list {
		if !validSessionID(v.ID) || v.Workspace != "" && !strings.EqualFold(filepath.Clean(v.Workspace), filepath.Clean(path)) {
			continue
		}
		v.Workspace = path
		v.Title = display(v.Title)
		if v.Title == "" {
			v.Title = "暂无标题"
		}
		out = append(out, v)
	}
	return out, nil
}

func (b *Bridge) listSessions(s SessionScope, paths []string, limit int, archived bool) string {
	if b.host.Sessions == nil {
		return unsupported("sessionlist")
	}
	var lines []string
	skipped := 0
	for _, path := range paths {
		items, err := b.sessionsAt(s, path)
		if err != nil {
			skipped++
			continue
		}
		lines = append(lines, path)
		n, hidden := 0, 0
		for _, v := range items {
			if v.Archived {
				hidden++
				continue
			}
			n++
			if limit > 0 && n > limit {
				continue
			}
			marker := ""
			if v.ID == s.SessionID {
				marker = "●"
			}
			lines = append(lines, fmt.Sprintf("%s%d. %s\nID：%s", marker, n, v.Title, v.ID))
		}
		if n == 0 {
			lines = append(lines, "该工作区暂无可用会话。")
		}
		if limit > 0 && n > limit {
			lines = append(lines, fmt.Sprintf("共 %d 个，显示前 %d 个，可用 --limit N 调整。", n, limit))
		}
		if hidden > 0 {
			if !archived {
				lines = append(lines, fmt.Sprintf("已隐藏 %d 条归档会话，用 --archived 查看。", hidden))
				continue
			}
			lines = append(lines, "归档会话（只能用完整 Session ID 绑定）：")
			for _, v := range items {
				if v.Archived {
					lines = append(lines, v.Title+"\nID："+v.ID)
				}
			}
		}
	}
	if skipped > 0 {
		lines = append(lines, fmt.Sprintf("%d 个工作区暂时无法读取，未包含在汇总中。", skipped))
	}
	if len(lines) == 0 {
		return "暂无可用会话。"
	}
	return strings.Join(lines, "\n")
}

func (b *Bridge) selectSession(m *inbound, s SessionScope) string {
	id, flag := splitFirst(m.arg)
	archive := m.cmd == "sessionarchive"
	stop := strings.EqualFold(flag, "--stop") || strings.EqualFold(flag, "-stop")
	if archive {
		if !validSessionID(id) || flag != "" && !stop || strings.HasPrefix(id, "-") {
			return "用法：/sessionarchive 会话ID [--stop]，序号只做预览。"
		}
		if b.host.Archive == nil || b.host.Sessions == nil {
			return unsupported(m.cmd)
		}
	} else {
		if !validSessionID(id) || flag != "" {
			return "用法：/session 会话ID、当前工作区序号或标题关键词"
		}
		if b.host.Bind == nil {
			return unsupported(m.cmd)
		}
	}
	titleMatch := false
	if digits(id) {
		if b.host.Sessions == nil {
			return "当前机器人暂不支持按序号绑定，请使用完整会话 ID。"
		}
		list, err := b.sessionsAt(s, s.Workspace)
		if err != nil {
			return "暂时无法获取会话列表，请稍后重试。"
		}
		live := slices.DeleteFunc(list, func(v SessionInfo) bool { return v.Archived })
		n := number(id)
		if n <= 0 || n > len(live) {
			return "会话序号不存在，请先执行 /sessionlist 查看序号。"
		}
		target := live[n-1]
		s.RequireWorkspace = true
		s.RequireLive = true
		if archive {
			return fmt.Sprintf("按序号归档只做预览。序号 %d 当前对应「%s」\n工作区：%s\n确认归档请发送 /sessionarchive %s", n, target.Title, target.Workspace, target.ID)
		}
		id = target.ID
	} else if archive {
		if id == s.SessionID {
			return "这是本对话当前绑定的会话，请先 /new 或绑定其他会话，再归档它。"
		}
		target := s
		target.SessionID = id
		info, err := b.host.Lookup(b.ctx, target)
		if err == nil && info.Archived {
			return "该会话已经归档。"
		}
		if !s.Current() {
			return staleMessage
		}
		if err = b.host.Archive(b.ctx, target, stop); err != nil {
			switch extractErrorCode(err) {
			case "agent-busy", "turn-blocked":
				return "该会话仍有任务在运行，请先 /stop，或使用 /sessionarchive <目标> --stop。"
			case "session-archived":
				return "该会话已经归档。"
			case "harness-api-not-found":
				return unsupported(m.cmd)
			}
			return "暂时无法归档该会话，请稍后重试。"
		}
		return "已归档会话：" + display(info.Title) + "\nID：" + id
	} else if b.host.Sessions != nil && !strings.HasPrefix(strings.ToLower(id), "session-") && utf8.RuneCountInString(id) <= 120 {
		paths, err := b.workspacePaths(s)
		incomplete, exact := err != nil, false
		var live, old []SessionInfo
		for _, path := range paths {
			list, err := b.sessionsAt(s, path)
			if err != nil {
				incomplete = true
				continue
			}
			for _, v := range list {
				if v.ID == id {
					exact = true
					break
				}
				if !strings.Contains(strings.ToLower(v.Title), strings.ToLower(id)) {
					continue
				}
				if v.Archived {
					old = append(old, v)
				} else {
					live = append(live, v)
				}
			}
			if exact {
				break
			}
		}
		if !exact {
			// 只有完整搜索后当前工作区唯一的活动会话可按标题接管，其他情况展示候选 ID。
			if !incomplete && len(live) == 1 && strings.EqualFold(live[0].Workspace, s.Workspace) {
				id = live[0].ID
				titleMatch = true
			} else if len(live)+len(old) > 0 {
				msg := "匹配到多个会话，请改用完整 ID 绑定。"
				if len(live) == 0 {
					live = old
					msg = "匹配到归档会话，请使用完整 ID 绑定。"
				} else if incomplete {
					msg = "部分工作区无法读取，请使用完整 ID 绑定。"
				} else if len(live) == 1 {
					msg = "匹配的会话位于其他工作区，请使用完整 ID 绑定。"
				}
				for _, v := range live[:min(len(live), 10)] {
					msg += "\n" + v.Title + " · " + v.Workspace + "\nID：" + v.ID
				}
				if len(live) > 10 {
					msg += "\n仅显示前 10 个，请使用更精确的关键词。"
				}
				return msg
			}
		}
	}
	if !s.Current() {
		return staleMessage
	}
	if titleMatch {
		s.RequireWorkspace = true
		s.RequireLive = true
		target := s
		target.SessionID = id
		info, err := b.host.Lookup(b.ctx, target)
		if err != nil || info.ID != id || info.Archived || info.Workspace != "" && !strings.EqualFold(info.Workspace, s.Workspace) {
			return staleMessage
		}
	}
	info, err := b.adopt(s, id, true)
	if err != nil {
		if missingSession(err) {
			return "未找到对应会话，请发送 /sessionlist --all 查看完整 ID。"
		}
		return "暂时无法绑定该会话，请检查工作区和会话 ID。"
	}
	archived := "否"
	if info.Archived {
		archived = "是"
	}
	return fmt.Sprintf("当前聊天已绑定会话：\n工作区：%s\n标题：%s\nID：%s\n归档：%s\n发送 /history 查看最近对话。", b.work.ConversationWorkspaceFor(s.BotID, s.Key), display(info.Title), id, archived)
}

func choiceList(items []Choice) string {
	var lines []string
	for j, v := range items {
		line := fmt.Sprintf("%d. %s %s", j+1, v.ID, display(v.Name))
		if v.Description != "" {
			line += " — " + display(v.Description)
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

type presetSnapshot struct {
	ids     []string
	expires time.Time
}

func (b *Bridge) presetCommand(m *inbound, s SessionScope) string {
	if m.cmd == "presetlist" && m.arg != "" {
		return usage(m.cmd)
	}
	current := b.work.AgentPresetFor(s.BotID)
	if current == "" {
		current = "跟随宿主默认"
	}
	if m.cmd == "preset" && m.arg == "" {
		return "当前机器人的 Agent Preset：" + current
	}
	if b.host.Presets == nil {
		return unsupported(m.cmd)
	}
	items, err := b.host.Presets(b.ctx, s)
	if err != nil {
		return "暂时无法获取 Agent Preset 列表，请稍后重试。"
	}
	if m.cmd == "presetlist" {
		// 预设序号只对应本聊天最近展示的列表，最多缓存 256 份，十五分钟后失效。
		now := time.Now()
		oldest := ""
		for k, v := range b.presets {
			if !now.Before(v.expires) {
				delete(b.presets, k)
				continue
			}
			if oldest == "" || v.expires.Before(b.presets[oldest].expires) {
				oldest = k
			}
		}
		if len(b.presets) >= 256 {
			delete(b.presets, oldest)
		}
		snap := presetSnapshot{expires: now.Add(15 * time.Minute)}
		for _, item := range items {
			snap.ids = append(snap.ids, item.ID)
		}
		b.presets[s.Key] = snap
		return "当前预设：" + current + "\n" + choiceList(items) + "\n使用 /preset 序号或 /preset id:数字，/preset --default 恢复默认。"
	}
	id := m.arg
	if digits(id) {
		snap, ok := b.presets[s.Key]
		if !ok || time.Now().After(snap.expires) {
			return "请先执行 /presetlist，再按列表序号选择 Agent Preset。"
		}
		pos := number(id)
		if pos < 1 || pos > len(snap.ids) {
			return "Agent Preset 序号不存在，请重新执行 /presetlist。"
		}
		id = snap.ids[pos-1]
	} else if strings.HasPrefix(strings.ToLower(id), "id:") && digits(id[3:]) {
		id = id[3:]
	} else if strings.EqualFold(id, "--default") {
		id = ""
	}
	if id != "" {
		if NormalizeAgentPresetID(id) == "" {
			return "用法：/preset [序号、完整ID、id:数字或 --default]"
		}
		if !slices.ContainsFunc(items, func(v Choice) bool { return v.ID == id }) {
			return "Agent Preset 不存在或当前不可用，请重新执行 /presetlist。"
		}
	}
	if !s.Current() {
		return staleMessage
	}
	if b.work.SetAgentPreset(s.BotID, id) != nil {
		return "Agent Preset 修改失败，请稍后重试。"
	}
	if id == "" {
		id = "跟随宿主默认"
	}
	return "新会话的 Agent Preset 已设置为：" + id + "。已有会话不变，发送 /new 后生效。"
}

func (b *Bridge) modelCommand(m *inbound, s SessionScope) string {
	list := m.cmd == "models" || m.cmd == "reasoninglist"
	reasoning := strings.HasPrefix(m.cmd, "reasoning")
	if list && m.arg != "" {
		return usage(m.cmd)
	}
	requested, effort := splitFirst(m.arg)
	if reasoning && effort != "" {
		return "用法：/reasoning [序号、等级ID或 --default]"
	}
	if !reasoning && requested != "" && (!digits(requested) && (!strings.Contains(requested, "/") || strings.HasPrefix(requested, "/") || strings.HasSuffix(requested, "/")) || len(strings.Fields(effort)) > 1) {
		return "用法：/model <序号或 provider/model> [推理等级ID]"
	}
	if requested != "" && m.waiting {
		return waitingMessage
	}
	if b.host.Models == nil {
		return unsupported(m.cmd)
	}
	if s.SessionID != "" {
		info, err := b.host.Lookup(b.ctx, s)
		if err != nil && !missingSession(err) {
			return "暂时无法获取当前会话，请稍后重试。"
		}
		if info.ID == "" || info.Archived {
			if !s.Current() || b.State.ClearSession(s.Key) != nil {
				return staleMessage
			}
			s.SessionID = ""
		} else if requested != "" && info.Running {
			return "当前任务正在运行，请等待完成或先发送 /stop。"
		}
	}
	if s.SessionID == "" && (reasoning || m.cmd == "model" && requested == "") {
		return noSession
	}
	catalog, err := b.host.Models(b.ctx, s)
	if err != nil {
		return "暂时无法获取模型和推理等级，请稍后重试。"
	}
	if m.cmd == "models" {
		lines := []string{"可用模型："}
		for j, item := range catalog.Models {
			lines = append(lines, fmt.Sprintf("%d. %s/%s %s", j+1, item.Provider, item.Model, display(item.Name)))
		}
		return strings.Join(lines, "\n")
	}
	selection := catalog.Current
	var model *ModelOption
	for j, v := range catalog.Models {
		if !reasoning && requested != "" {
			if number(requested) == j+1 || requested == v.Provider+"/"+v.Model {
				model = &v
				selection = ModelSelection{Provider: v.Provider, Model: v.Model}
				break
			}
		} else if selection.Provider == v.Provider && selection.Model == v.Model {
			model = &v
			break
		}
	}
	if model == nil {
		return "没有找到模型，请发送 /models 查看可用模型。"
	}
	describe := func(v ModelSelection) string {
		level := v.ReasoningEffort
		if level == "" {
			level = model.DefaultEffort
		}
		if level == "" {
			level = "默认"
		}
		return v.Provider + "/" + v.Model + "\n推理等级：" + level
	}
	if list {
		if len(model.Efforts) == 0 {
			return "当前模型未提供可选的推理等级。"
		}
		return describe(selection) + "\n" + choiceList(model.Efforts)
	}
	if requested == "" {
		return "当前模型：" + describe(selection)
	}
	if b.host.SelectModel == nil {
		return unsupported(m.cmd)
	}
	if reasoning {
		effort = requested
		if strings.EqualFold(effort, "--default") {
			effort = ""
		} else if !slices.ContainsFunc(model.Efforts, func(v Choice) bool { return v.ID == effort }) {
			if n := number(effort); n > 0 && n <= len(model.Efforts) {
				effort = model.Efforts[n-1].ID
			}
		}
	}
	if effort != "" && !slices.ContainsFunc(model.Efforts, func(v Choice) bool { return v.ID == effort }) {
		return "模型不支持该推理等级，请使用 /reasoninglist 查看可选等级。"
	}
	selection.ReasoningEffort = effort
	target := s
	if !s.Current() {
		return staleMessage
	}
	if s.SessionID == "" {
		// 显式选择模型不继承可能已失效的机器人默认模型，回读确认成功后才绑定新会话。
		target.SessionID, err = b.host.Create(b.ctx, s, nil, b.work.AgentPresetFor(s.BotID))
		if err != nil || !validSessionID(target.SessionID) {
			return "暂时无法创建新会话，请稍后重试。"
		}
	}
	if err = b.host.SelectModel(b.ctx, target, selection); err != nil {
		return "模型或推理等级切换失败，请确认模型可用且会话空闲。"
	}
	applied, err := b.host.Models(b.ctx, target)
	v := applied.Current
	if err != nil || v.Provider != selection.Provider || v.Model != selection.Model || v.ReasoningEffort != effort && !(effort == "" && v.ReasoningEffort == model.DefaultEffort) {
		return "模型或推理等级切换未获确认，请重新查询。"
	}
	if !s.Current() || b.State.SessionFor(s.Key) != s.SessionID {
		return staleMessage
	}
	if s.SessionID == "" && b.bind(s, target.SessionID) != nil {
		return staleMessage
	}
	return "模型已切换为：" + describe(v)
}
