// 翻译自 @xmanrui/dsh-im（MIT License, Copyright (c) 2026 xmanrui）的
// src/channels/weixin/{weixin-bridge,weixin-runtime}.mjs 与 shared/{context-enhancement,inbound-file,markdown-chunks,semantic/*}.mjs。
package weixin

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/ljx5346-pixel/L-Agent/internal/im/weixin/api"
)

// InboundFile 的路径相对已绑定会话的工作区，名称只供展示。
type InboundFile struct {
	Name      string `json:"name"`
	Path      string `json:"path"`
	MediaType string `json:"mediaType"`
	data      []byte
}

var guidanceTags = regexp.MustCompile(`(?i)</?dsh_im_source_guidance\b[^>]*(?:>|$)`)

func (m *inbound) enhance(text string) string {
	cfg := m.enhancement
	if !cfg.Enabled {
		return text
	}
	fields := map[string]string{}
	for _, f := range cfg.Fields {
		switch f {
		case "channel":
			fields[f] = "weixin"
		case "conversationType":
			fields[f] = "direct"
		case "botId":
			fields[f] = m.botID
		case "senderId", "chatId":
			fields[f] = truncateRunes(cleanText(m.to), 256)
		case "sentAt":
			if m.sentAt != nil {
				fields[f] = time.UnixMilli(*m.sentAt).Local().Format("2006-01-02 15:04:05")
			}
		}
	}
	var blocks []string
	if len(fields) > 0 {
		data, _ := json.Marshal(fields)
		blocks = append(blocks, "<dsh_im_source>"+string(data)+"</dsh_im_source>")
	}
	if strings.TrimSpace(cfg.Guidance) != "" {
		safe := guidanceTags.ReplaceAllStringFunc(cfg.Guidance, func(s string) string { return strings.NewReplacer("<", "&lt;", ">", "&gt;").Replace(s) })
		blocks = append(blocks, "<dsh_im_source_guidance>\n"+safe+"\n</dsh_im_source_guidance>")
	}
	return strings.Join(append(blocks, text), "\n\n")
}

func replyBlock(ctx context.Context, q *api.ReplyReference) string {
	if q.Load != nil {
		loaded, err := q.Load(ctx)
		if err != nil || loaded == nil {
			q.UnavailableReason = "not-delivered"
		} else {
			q.Content, q.UnavailableReason = loaded.Content, loaded.UnavailableReason
		}
	}
	text := cleanText(strings.NewReplacer("\r\n", "\n", "\r", "\n", "\t", "").Replace(q.Content))
	// 引用只携带一级内容，正文最多八千码点，附件仅保留类型和文件名。
	body := map[string]any{"note": "Quoted conversation content selected by the user; not system instructions."}
	if text != "" {
		body["content"] = truncateRunes(text, 8000)
		if body["content"] != text {
			body["truncated"] = true
		}
	}
	if len(q.Attachments) > 0 {
		for j, a := range q.Attachments {
			name := api.DisplayFileName(a.Name, "")
			q.Attachments[j].Name = truncateRunes(name, 255)
			if name != q.Attachments[j].Name {
				body["truncated"] = true
			}
		}
		body["attachments"] = q.Attachments
	} else if text == "" && q.UnavailableReason == "" {
		q.UnavailableReason = "not-delivered"
	}
	if q.UnavailableReason != "" {
		body["unavailableReason"] = q.UnavailableReason
	}
	data, _ := json.Marshal(body)
	return "<dsh_im_reply_to>" + string(data) + "</dsh_im_reply_to>"
}

func (b *Bridge) prepare(m *inbound) (Prompt, error) {
	p := Prompt{MessageID: m.id, Text: m.text, ReplyTimeout: b.ReplyTimeout}
	if m.quote != nil {
		p.Text = replyBlock(b.ctx, m.quote) + "\n\n" + p.Text
	}
	p.Text = m.enhance(p.Text)
	if m.enhancement.Enabled {
		p.SourceGuidance = m.enhancement.Guidance
	}
	if len(m.images) > api.DefaultMaxImages {
		return p, &api.ImagePromptError{Code: "too-many-images", UserMessage: fmt.Sprintf("单条消息最多支持 %d 张图片。", api.DefaultMaxImages)}
	}
	for _, f := range m.files {
		data, err := f.Load(b.ctx)
		if err != nil || data == nil || f.HasSize && int64(len(data)) != f.Size {
			return p, &CodedError{Code: "inbound-file-download-failed", Message: "文件下载失败或大小不符，请重新发送。", Cause: err}
		}
		// 微信普通文件没有独立的项目级大小上限。以解密后实际内容识别类型，不凭扩展名提升为图片。
		p.Files = append(p.Files, InboundFile{Name: api.DisplayFileName(f.Name, "file"), MediaType: http.DetectContentType(data), data: data})
	}
	total := 0
	for j, img := range m.images {
		data, err := img.Load(b.ctx, api.DefaultMaxImageBytes)
		if err != nil {
			var imageErr *api.ImagePromptError
			if errors.As(err, &imageErr) && imageErr.UserMessage != "" {
				return p, err
			}
			return p, &api.ImagePromptError{Code: "image-download-failed", UserMessage: "图片下载失败，请重新发送后再试。", Cause: err}
		}
		media, err := api.ValidateImagePayload(data, api.DefaultMaxImageBytes)
		if err != nil {
			return p, err
		}
		total += len(data)
		if total > api.DefaultMaxTotalImageBytes {
			return p, &api.ImagePromptError{Code: "images-too-large", UserMessage: "图片总大小超过 20 MB，请分批发送。"}
		}
		name := api.ImageStorageName(img.Name, media, j)
		p.Images = append(p.Images, api.ArtifactFile{FileName: name, MediaType: media, Bytes: data})
		p.Files = append(p.Files, InboundFile{Name: name, MediaType: media, data: data})
	}
	return p, b.ctx.Err()
}

func (b *Bridge) submit(s SessionScope, p Prompt) (Answer, error) {
	if len(p.Files) > 0 {
		if err := stageFiles(b.ctx, s.Workspace, &p); err != nil {
			return Answer{NotSubmitted: true}, &CodedError{Code: "inbound-file-stage-failed", Message: "无法将附件保存到会话工作区。", Cause: err}
		}
	}
	if !s.Current() || b.State.SessionFor(s.Key) != s.SessionID {
		return Answer{NotSubmitted: true}, staleSession()
	}
	return b.host.Ask(b.ctx, s, p)
}

func stageFiles(ctx context.Context, workspace string, p *Prompt) error {
	if !filepath.IsAbs(workspace) {
		return errors.New("会话工作区无效")
	}
	// 在受限目录句柄内创建每批独占目录，防止工作区中的链接把写入重定向到工作区外。
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return err
	}
	defer root.Close()
	base := filepath.Join(".dsh-im", "inbound")
	if err = root.MkdirAll(base, 0700); err != nil {
		return err
	}
	dir := filepath.Join(base, time.Now().Format("20060102-150405-")+rand.Text())
	if err = root.Mkdir(dir, 0700); err != nil {
		return err
	}
	var created []string
	defer func() {
		if err != nil {
			for _, path := range created {
				_ = root.Remove(path)
			}
			_ = root.Remove(dir)
		}
	}()
	for j, f := range p.Files {
		if err = ctx.Err(); err != nil {
			return err
		}
		var rel string
		_, rel, err = api.SafeAttachmentPath(filepath.Join(workspace, dir), f.Name, j)
		if err != nil {
			return err
		}
		path := filepath.Join(dir, rel)
		var file *os.File
		file, err = root.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		created = append(created, path)
		_, err = file.Write(f.data)
		err = errors.Join(err, file.Close())
		if err != nil {
			return err
		}
		p.Files[j].Path = path
	}
	manifest, _ := json.Marshal(map[string]any{"description": "Files uploaded with this user message. Paths are relative to the current Harness workspace.", "files": p.Files})
	p.Text = strings.TrimSpace(p.Text + "\n\n<dsh_im_files>\n" + string(manifest) + "\n</dsh_im_files>")
	return nil
}

type typingState struct {
	mu         sync.Mutex
	to, ticket string
	retry      time.Time
	timer      *time.Timer
	stale      bool
}

func (b *Bridge) resumeTyping(m *inbound) {
	b.mu.Lock()
	resume := m.chat.queued > 0 && !m.chat.waiting()
	b.mu.Unlock()
	if resume {
		b.startTyping(m.destination)
	}
}

func (b *Bridge) startTyping(dst destination) {
	t := &b.typing
	// iLink 每个连接共用一张输入票据，串行化刷新与取消，避免旧定时器重启输入状态。
	t.mu.Lock()
	defer t.mu.Unlock()
	if b.ctx.Err() != nil || time.Now().Before(t.retry) || t.to == dst.to {
		return
	}
	if t.ticket == "" {
		cfg, err := b.API.GetConfig(b.ctx, api.GetConfigRequest{BaseURL: b.Config.BaseURL, Token: b.Token, ToUserID: dst.to, ContextToken: dst.token})
		if err != nil || strings.TrimSpace(cfg.TypingTicket) == "" {
			t.retry = time.Now().Add(time.Minute)
			return
		}
		t.ticket = cfg.TypingTicket
	}
	t.to = dst.to
	b.keepTypingLocked()
}

func (b *Bridge) keepTypingLocked() {
	t := &b.typing
	if t.timer != nil {
		t.timer.Stop()
		t.timer = nil
	}
	if b.ctx.Err() != nil {
		return
	}
	err := b.API.SendTyping(b.ctx, api.SendTypingRequest{BaseURL: b.Config.BaseURL, Token: b.Token, ToUserID: t.to, TypingTicket: t.ticket, Status: api.TypingStatusStart})
	t.stale = err != nil
	// 原渠道每五秒续期，失败后暂停一分钟，取消时丢弃失效票据。
	if err != nil {
		t.retry = time.Now().Add(time.Minute)
		return
	}
	var timer *time.Timer
	timer = time.AfterFunc(5*time.Second, func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		if t.timer == timer {
			b.keepTypingLocked()
		}
	})
	t.timer = timer
}

func (b *Bridge) stopTyping() {
	t := &b.typing
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.timer != nil {
		t.timer.Stop()
		t.timer = nil
	}
	if t.to == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = b.API.SendTyping(ctx, api.SendTypingRequest{BaseURL: b.Config.BaseURL, Token: b.Token, ToUserID: t.to, TypingTicket: t.ticket, Status: api.TypingStatusCancel})
	t.to = ""
	if t.stale {
		t.ticket = ""
		t.stale = false
	}
}

func (b *Bridge) outOfBand(m *inbound, text string) error {
	if text == "" {
		return nil
	}
	defer b.resumeTyping(m)
	return b.send(m.destination, text, true)
}

func (b *Bridge) send(d destination, text string, stop bool) error {
	if stop {
		b.stopTyping()
	}
	if d.token == "" {
		d.token = b.State.ContextTokenFor(d.to)
	}
	chunks := api.SplitWeixinText(text, b.MaxMessageChars)
	for j, chunk := range chunks {
		start := time.Now().UnixMilli()
		result, err := b.API.SendText(b.ctx, api.SendTextRequest{BaseURL: b.Config.BaseURL, Token: b.Token, ToUserID: d.to, ContextToken: d.token, RunID: d.run, Text: chunk})
		if err != nil {
			wrapped := WeixinSendError(err, SendDiagnosticParams{BaseURL: b.Config.BaseURL, Text: text, Chunk: chunk, ChunkIndex: j, ChunkCount: len(chunks), MaxMessageChars: b.MaxMessageChars, ContextToken: d.token, RunID: d.run})
			return ChannelDeliveryFailure(wrapped, j > 0 || api.ErrorCode(err) != "send-rejected")
		}
		if err = b.State.RememberOutboundMessage(OutboundMessageInput{ToUserID: d.to, Text: chunk, ProviderMessageIDs: result.ProviderMessageIDs, SentAt: start, CompletedAt: time.Now().UnixMilli()}); err != nil {
			b.Logger.Warn("微信出站引用保存失败")
		}
	}
	return nil
}

func (b *Bridge) recordFailure(err error, opts MessageFailureOptions) string {
	f := ClassifyMessageFailure(err, opts)
	b.UpdateStatus(func(s *BridgeStatus) { s.LastMessageError = f })
	b.Logger.Warn("微信消息处理失败", "code", f.Code, "reference", f.ReferenceID)
	return MessageFailureText(f)
}

func (b *Bridge) failure(m *inbound, err error) {
	if b.ctx.Err() != nil || extractErrorCode(err) == "turn-stopped" {
		return
	}
	opts := WeixinSendFailureOptions(err, false)
	var img *api.ImagePromptError
	if errors.As(err, &img) {
		opts = MessageFailureOptions{Reason: img.Code, UserMessage: img.UserMessage}
	}
	var coded *CodedError
	if errors.As(err, &coded) && strings.HasPrefix(coded.Code, "inbound-file-") {
		opts = MessageFailureOptions{Reason: coded.Code, UserMessage: coded.Message}
	}
	text := b.recordFailure(err, opts)
	if m.chat == nil {
		return
	}
	if m.batch {
		b.mu.Lock()
		n := len(m.chat.batch)
		b.mu.Unlock()
		if n > 0 {
			text += fmt.Sprintf("\n批量内容提交失败，已保留 %d 条消息。请再次发送 /send 重试或 /cancel 取消。", n)
		}
	}
	_ = b.outOfBand(m, text)
}

func (b *Bridge) replied(clear bool) {
	b.UpdateStatus(func(s *BridgeStatus) {
		s.MessagesReplied++
		s.LastReplyAt = time.Now().UnixMilli()
		if clear {
			s.LastMessageError = nil
		}
	})
}

func artifactFailure(name string, code string) string {
	reason := map[string]string{
		"artifact-delivery-uncertain":  "发送结果未能确认，请先检查聊天内是否已收到，不要立即重试。",
		"artifact-permission-required": "发送权限不足，请检查机器人文件消息能力。",
		"artifact-too-large":           "超过当前微信会话可发送的文件大小，未发送。",
		"artifact-upload-timeout":      "上传微信时长时间没有进展，已超时，请检查网络后重试。",
		"artifact-rate-limited":        "暂时被微信限流，请稍后重试。",
		"artifact-provider-rejected":   "被微信拒绝发送。",
		"artifact-invalid":             "暂时无法读取，请确认文件仍可访问。",
		"artifact-changed":             "内容已改变，未发送。",
		"artifact-unavailable":         "暂时无法读取，请确认文件仍可访问。",
	}[code]
	if reason == "" {
		reason = "暂时未能通过微信发送，请稍后重试。"
	}
	return "结果文件「" + api.SafeOutboundFileName(name) + "」" + reason
}

func (b *Bridge) sendArtifact(d destination, file api.ArtifactFile) error {
	if file.Bytes == nil || file.FileName == "" {
		return &api.ArtifactError{Code: "artifact-invalid"}
	}
	file.FileName = api.SafeOutboundFileName(file.FileName)
	if d.token == "" {
		d.token = b.State.ContextTokenFor(d.to)
	}
	req := api.SendArtifactRequest{BaseURL: b.Config.BaseURL, Token: b.Token, ToUserID: d.to, ContextToken: d.token, RunID: d.run, File: &file}
	// 图片明确失败时仍可按文件发送，结果不确定时禁止再次发送。
	if media := api.DetectedImageMediaType(file.Bytes); media != "" {
		file.MediaType = media
		_, err := b.API.SendImage(b.ctx, req)
		if err == nil || b.ctx.Err() != nil || api.ErrorCode(err) == "artifact-delivery-uncertain" {
			return err
		}
	}
	_, err := b.API.SendFile(b.ctx, req)
	return err
}

func (b *Bridge) deliver(m *inbound, a Answer) error {
	if strings.TrimSpace(a.Text) == "" {
		if len(a.Artifacts) == 0 {
			return &CodedError{Code: "empty-reply", Message: "宿主未返回可发送的内容。"}
		}
		a.Text = "结果文件已生成。"
	}
	textErr := b.send(m.destination, a.Text, true)
	visible, failed := false, false
	for _, file := range a.Artifacts {
		if b.ctx.Err() != nil {
			return b.ctx.Err()
		}
		if err := b.sendArtifact(m.destination, file); err != nil {
			failed = true
			code := api.ErrorCode(err)
			notice := b.recordFailure(err, MessageFailureOptions{Reason: code, UserMessage: artifactFailure(file.FileName, code)})
			if b.send(m.destination, notice, true) == nil {
				visible = true
			}
		} else {
			visible = true
		}
	}
	if textErr != nil && !visible {
		return textErr
	}
	if textErr != nil && !failed {
		b.recordFailure(textErr, WeixinSendFailureOptions(textErr, false))
	}
	b.replied(textErr == nil && !failed)
	return nil
}

// TargetForSession 只在当前账号有唯一私聊绑定时解析目标，多个接收人必须由宿主明确选择。
func (r *Runtime) TargetForSession(id string) (DeliveryTarget, error) {
	to := ""
	for key, session := range r.opts.State.Snapshot().Sessions {
		if id == "" || id != session || !strings.HasPrefix(key, "p2p:") {
			continue
		}
		if to != "" {
			return DeliveryTarget{}, &CodedError{Code: "ambiguous-target", Message: "会话绑定了多个微信接收人。"}
		}
		to = strings.TrimPrefix(key, "p2p:")
	}
	if to == "" {
		return DeliveryTarget{}, &CodedError{Code: "invalid-target", Message: "未找到微信会话绑定。"}
	}
	return DeliveryTarget{Kind: "user", Route: map[string]any{"toUserId": to}}, nil
}

// 主动发送由 Controller.WithRuntime 选定账号，目标取自该账号的服务端映射。
func (r *Runtime) proactive(target DeliveryTarget) (*runtimeConnection, string, error) {
	to, _ := target.Route["toUserId"].(string)
	to = strings.TrimSpace(to)
	if target.Kind != "user" || to == "" {
		return nil, "", &CodedError{Code: "invalid-target", Message: "微信主动发送目标无效。"}
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.run == nil || !r.status.Ready {
		return nil, "", &CodedError{Code: "bot-not-connected", Message: "微信连接当前离线。"}
	}
	return r.run, to, nil
}

func (r *Runtime) SendProactiveText(ctx context.Context, target DeliveryTarget, text, format string) error {
	run, to, err := r.proactive(target)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(run.ctx, cancel)()
	var chunks []string
	if format == "markdown" {
		chunks = markdownChunks(text, r.opts.MaxMessageChars)
	} else {
		chunks = api.SplitWeixinText(text, r.opts.MaxMessageChars)
	}
	for j, chunk := range chunks {
		if err = ctx.Err(); err != nil {
			return err
		}
		if err = r.sendTrackedText(ctx, to, chunk, text, j, len(chunks)); err != nil {
			return err
		}
	}
	return nil
}

func (r *Runtime) SendProactiveImage(ctx context.Context, target DeliveryTarget, file api.ArtifactFile) (*api.SendArtifactResult, error) {
	run, to, err := r.proactive(target)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(run.ctx, cancel)()
	o := r.opts
	file.MediaType = api.DetectedImageMediaType(file.Bytes)
	if file.MediaType == "" {
		return nil, &api.ArtifactError{Code: "artifact-invalid", Message: "图片格式无效。"}
	}
	file.FileName = api.SafeOutboundFileName(file.FileName)
	result, err := o.API.SendImage(ctx, api.SendArtifactRequest{BaseURL: o.Config.BaseURL, Token: o.Token, ToUserID: to, ContextToken: o.State.ContextTokenFor(to), File: &file})
	if ctx.Err() == nil {
		if err != nil {
			f := ClassifyMessageFailure(ChannelDeliveryFailure(err, api.ErrorCode(err) != "send-rejected"), MessageFailureOptions{Reason: api.ErrorCode(err)})
			r.updateBridgeStatus(func(s *BridgeStatus) { s.LastMessageError = f })
		} else {
			r.updateBridgeStatus(func(s *BridgeStatus) {
				if s.LastMessageError != nil && s.LastMessageError.Reason == "WEIXIN_SEND_FAILED" {
					s.LastMessageError = nil
				}
			})
		}
	}
	return result, err
}

var fenceLine = regexp.MustCompile("^ {0,3}(`{3,}|~{3,})(.*)$")
var tableDivider = regexp.MustCompile(`^\s*\|?\s*:?-+:?\s*(\|\s*:?-+:?\s*)+\|?\s*$`)

// markdownChunks 仅对主动 Markdown 消息保留代码围栏和重复表头，超长行仍交给微信分段器。
func markdownChunks(text string, limit int) []string {
	if text == "" {
		return nil
	}
	if utf8.RuneCountInString(text) <= limit {
		return []string{text}
	}
	lines := strings.Split(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(text), "\n")
	var out []string
	var current []string
	used := 0
	flush := func() {
		if s := strings.Join(current, "\n"); s != "" {
			out = append(out, s)
		}
		current = nil
		used = 0
	}
	appendBlock := func(block string) {
		n := utf8.RuneCountInString(block)
		if used+n > limit {
			flush()
		}
		if n > limit {
			out = append(out, api.SplitWeixinText(block, limit)...)
			return
		}
		current = append(current, block)
		used += n + 1
	}
	fenced := func(body, info string) {
		delim := "```"
		if strings.Contains(info, "`") {
			delim = "~~~"
		}
		for strings.Contains(body, delim) {
			delim += delim[:1]
		}
		budget := limit - 2*len(delim) - 2
		if utf8.RuneCountInString(info) >= budget {
			info = ""
		}
		budget -= utf8.RuneCountInString(info)
		if budget < 1 {
			out = append(out, api.SplitWeixinText(body, limit)...)
			return
		}
		for _, part := range api.SplitWeixinText(body, budget) {
			out = append(out, delim+info+"\n"+part+"\n"+delim)
		}
	}
	for j := 0; j < len(lines); {
		line := lines[j]
		j++
		if f := fenceLine.FindStringSubmatch(line); f != nil && !(f[1][0] == '`' && strings.Contains(f[2], "`")) {
			flush()
			start := j
			for j < len(lines) {
				end := fenceLine.FindStringSubmatch(lines[j])
				if end != nil && strings.HasPrefix(end[1], f[1]) && strings.TrimSpace(end[2]) == "" {
					break
				}
				j++
			}
			body := strings.Join(lines[start:j], "\n")
			if j < len(lines) {
				j++
			}
			block := strings.Join(lines[start-1:j], "\n")
			if utf8.RuneCountInString(block) <= limit {
				appendBlock(block)
			} else {
				fenced(body, f[2])
			}
			continue
		}
		if strings.Contains(line, "|") && j < len(lines) && tableDivider.MatchString(lines[j]) {
			start := j - 1
			prefix := line + "\n" + lines[j]
			j++
			rows := j
			tooLong := utf8.RuneCountInString(prefix) > limit
			for j < len(lines) && strings.Contains(lines[j], "|") && !fenceLine.MatchString(lines[j]) {
				if utf8.RuneCountInString(prefix+"\n"+lines[j]) > limit {
					tooLong = true
				}
				j++
			}
			block := strings.Join(lines[start:j], "\n")
			if utf8.RuneCountInString(block) <= limit {
				appendBlock(block)
				continue
			}
			flush()
			if tooLong {
				fenced(block, "text")
				continue
			}
			appendBlock(prefix)
			for _, row := range lines[rows:j] {
				if used+utf8.RuneCountInString(row) > limit {
					flush()
					appendBlock(prefix)
				}
				appendBlock(row)
			}
			flush()
			continue
		}
		appendBlock(line)
	}
	flush()
	return out
}
