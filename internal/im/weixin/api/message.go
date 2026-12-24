// 微信 iLink 入站文本、一级引用、消息标识、时间戳提取与出站文本分段。
//
// 翻译自 @xmanrui/dsh-im（MIT License, Copyright (c) 2026 xmanrui）的
// src/channels/weixin/weixin-api.mjs。
package api

import (
	"context"
	"math"
	"math/big"
	"regexp"
	"strings"
	"time"
)

const (
	weixinMessageIDTimestampShift = 22
	weixinMessageIDMaxFutureMs    = 24 * 60 * 60 * 1000
	jsMaxSafeInteger              = (1 << 53) - 1
)

var (
	weixinMessageIDMinTimestampMs = time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	messageIDDigitsPattern        = regexp.MustCompile(`^\d{16,20}$`)
)

// ReplyAttachment 描述被引用消息中的附件摘要。
type ReplyAttachment struct {
	Kind string `json:"kind"`
	Name string `json:"name,omitempty"`
}

// ReplyReferenceDetails 是传递给上层内容解析回调的引用元信息。
type ReplyReferenceDetails struct {
	MessageID    string
	CreateTimeMs Scalar
	UpdateTimeMs Scalar
}

// LoadedReplyContent 表示延迟加载的被引用消息内容。
type LoadedReplyContent struct {
	MessageID         string
	AuthorID          string
	AuthorName        string
	Content           string
	Attachments       []ReplyAttachment
	Files             []FileSource
	UnavailableReason string
}

// ReplyReferenceOptions 配置引用内容缺失时的同步索引查找与异步历史恢复回调。
type ReplyReferenceOptions struct {
	ResolveContent func(details ReplyReferenceDetails) string
	LoadContent    func(ctx context.Context, details ReplyReferenceDetails) (*LoadedReplyContent, error)
}

// ReplyReference 表示提取出的一级引用快照。
type ReplyReference struct {
	MessageID         string
	Content           string
	Attachments       []ReplyAttachment
	Load              func(ctx context.Context) (*LoadedReplyContent, error)
	UnavailableReason string
}

// ExtractWeixinText 提取入站消息中的首段有效文本或语音转写文字。
func ExtractWeixinText(msg *InboundMessage) string {
	if msg == nil {
		return ""
	}
	for _, item := range msg.ItemList {
		if item.Type == ItemTypeText && item.TextItem != nil {
			if text := strings.TrimSpace(item.TextItem.Text); text != "" {
				return text
			}
		}
		if item.Type == ItemTypeVoice && item.VoiceItem != nil {
			if text := strings.TrimSpace(item.VoiceItem.Text); text != "" {
				return text
			}
		}
	}
	return ""
}

func weixinReplyAttachment(item *RefMessageItem) *ReplyAttachment {
	if item == nil {
		return nil
	}
	if item.Type == ItemTypeImage || item.ImageItem != nil {
		return &ReplyAttachment{Kind: "image"}
	}
	if item.Type == ItemTypeVoice || item.VoiceItem != nil {
		return &ReplyAttachment{Kind: "audio"}
	}
	if item.Type == ItemTypeFile || item.FileItem != nil {
		att := &ReplyAttachment{Kind: "file"}
		if item.FileItem != nil {
			att.Name = DisplayFileName(item.FileItem.FileName, "")
		}
		return att
	}
	if item.Type == ItemTypeVideo || item.VideoItem != nil {
		return &ReplyAttachment{Kind: "video"}
	}
	return nil
}

func weixinQuotedText(item *RefMessageItem) string {
	if item == nil {
		return ""
	}
	if item.TextItem != nil {
		if text := nonEmptyString(item.TextItem.Text); text != "" {
			return text
		}
	}
	if item.VoiceItem != nil {
		return nonEmptyString(item.VoiceItem.Text)
	}
	return ""
}

func isKnownQuoteType(t int) bool {
	switch t {
	case ItemTypeText, ItemTypeImage, ItemTypeVoice, ItemTypeFile, ItemTypeVideo, ItemTypeQuote:
		return true
	default:
		return false
	}
}

func pickScalar(primary, fallback Scalar) Scalar {
	if primary.Set && !primary.IsNull {
		return primary
	}
	return fallback
}

// ExtractWeixinReplyReference 提取入站 iLink 消息中的一级引用快照，不递归展开二级引用。
func ExtractWeixinReplyReference(msg *InboundMessage, opts *ReplyReferenceOptions) *ReplyReference {
	if msg == nil {
		return nil
	}
	var ref *RefMsg
	for _, item := range msg.ItemList {
		if item.RefMsg != nil {
			ref = item.RefMsg
			break
		}
	}
	if ref == nil {
		return nil
	}

	quotedItem := ref.MessageItem
	content := weixinQuotedText(quotedItem)
	if content == "" {
		content = nonEmptyString(ref.Title)
	}
	attachment := weixinReplyAttachment(quotedItem)

	var messageID string
	if quotedItem != nil && quotedItem.MsgID.Set && !quotedItem.MsgID.IsNull {
		messageID = nonEmptyString(quotedItem.MsgID.String())
	}

	details := ReplyReferenceDetails{
		MessageID:    messageID,
		CreateTimeMs: ref.CreateTimeMs,
		UpdateTimeMs: ref.UpdateTimeMs,
	}
	if quotedItem != nil {
		details.CreateTimeMs = pickScalar(quotedItem.CreateTimeMs, ref.CreateTimeMs)
		details.UpdateTimeMs = pickScalar(quotedItem.UpdateTimeMs, ref.UpdateTimeMs)
	}

	if content == "" && attachment == nil && opts != nil && opts.ResolveContent != nil {
		content = nonEmptyString(opts.ResolveContent(details))
	}

	var load func(ctx context.Context) (*LoadedReplyContent, error)
	if content == "" && attachment == nil && opts != nil && opts.LoadContent != nil {
		loadFn := opts.LoadContent
		capturedDetails := details
		load = func(ctx context.Context) (*LoadedReplyContent, error) {
			return loadFn(ctx, capturedDetails)
		}
	}

	result := &ReplyReference{
		MessageID: messageID,
		Content:   content,
		Load:      load,
	}
	if attachment != nil {
		result.Attachments = []ReplyAttachment{*attachment}
	}
	if content == "" && attachment == nil && load == nil {
		if quotedItem != nil && !isKnownQuoteType(quotedItem.Type) {
			result.UnavailableReason = "unsupported"
		} else {
			result.UnavailableReason = "not-delivered"
		}
	}
	return result
}

// WeixinMessageTimestampMs 从 64 位 iLink 消息 ID 中解码毫秒时间戳。
// nowMs 为 0 时默认使用当前系统时间。
func WeixinMessageTimestampMs(messageID string, nowMs int64) (int64, bool) {
	value := strings.TrimSpace(messageID)
	if !messageIDDigitsPattern.MatchString(value) {
		return 0, false
	}
	if nowMs == 0 {
		nowMs = time.Now().UnixMilli()
	}
	n, ok := new(big.Int).SetString(value, 10)
	if !ok {
		return 0, false
	}
	shifted := new(big.Int).Rsh(n, weixinMessageIDTimestampShift)
	if !shifted.IsInt64() {
		return 0, false
	}
	ts := shifted.Int64()
	if ts > jsMaxSafeInteger || ts < weixinMessageIDMinTimestampMs || ts > nowMs+weixinMessageIDMaxFutureMs {
		return 0, false
	}
	return ts, true
}

// WeixinMessageID 提取入站消息唯一标识（优先 message_id，其次 client_id）。
func WeixinMessageID(msg *InboundMessage) string {
	if msg == nil {
		return ""
	}
	if msg.MessageID.Set && !msg.MessageID.IsNull {
		return msg.MessageID.String()
	}
	return nonEmptyString(msg.ClientID)
}

// SplitWeixinText 按字符数（rune）分段长文本，优先在 60% 至上限之间的换行符处切分。
// maxChars <= 0 时默认使用 DefaultWeixinMaxMessageChars（1,800）。
func SplitWeixinText(text string, maxChars int) []string {
	if maxChars <= 0 {
		maxChars = DefaultWeixinMaxMessageChars
	}
	runes := []rune(text)
	if len(runes) <= maxChars {
		return []string{text}
	}

	minBreak := int(math.Floor(float64(maxChars) * 0.6))
	var chunks []string
	remaining := runes
	for len(remaining) > maxChars {
		splitAt := -1
		for i := maxChars; i >= 0; i-- {
			if remaining[i] == '\n' {
				splitAt = i
				break
			}
		}
		if splitAt < minBreak {
			splitAt = maxChars
		}
		chunks = append(chunks, string(remaining[:splitAt]))
		remaining = remaining[splitAt:]
		for len(remaining) > 0 && remaining[0] == '\n' {
			remaining = remaining[1:]
		}
	}
	if len(remaining) > 0 {
		chunks = append(chunks, string(remaining))
	}
	return chunks
}
