package session

import (
	"encoding/base64"
	"fmt"
	"slices"
	"strings"

	"github.com/ljx5346-pixel/L-Agent/internal/llm"
)

const contextSummaryPrefix = "[历史会话摘要]\n"

// DeriveMessages 从事件流推导发送给模型的消息序列。
// 若事件流中存在 context.summary，取最后一条并在系统提示后插入摘要，跳过 seq <= upto_seq 的历史对话，
// 再按序拼装后续的 message.user、message.assistant 与 tool.result。
func DeriveMessages(systemPrompt string, events []Event) []llm.Message {
	return DeriveMessagesInDir(SessionsDir(), systemPrompt, events)
}

// DeriveMessagesInDir 从事件流推导发送给模型的消息序列，并从指定会话根目录读取图片附件字节。
func DeriveMessagesInDir(sessionsDir, systemPrompt string, events []Event) []llm.Message {
	msgs := make([]llm.Message, 0, len(events)+2)

	if strings.TrimSpace(systemPrompt) != "" {
		msgs = append(msgs, llm.Message{
			Role:    llm.RoleSystem,
			Content: systemPrompt,
		})
	}

	var sessionID string
	for _, ev := range events {
		if ev.Type != EventSessionMeta {
			continue
		}
		var meta SessionMeta
		if err := ev.DecodeData(&meta); err == nil && strings.TrimSpace(meta.SessionID) != "" {
			sessionID = strings.TrimSpace(meta.SessionID)
			break
		}
	}

	var (
		hasSummary bool
		summary    ContextSummary
	)
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Type != EventContextSummary {
			continue
		}
		var cs ContextSummary
		if err := events[i].DecodeData(&cs); err == nil {
			summary = cs
			hasSummary = true
			break
		}
	}

	var uptoSeq int64
	if hasSummary {
		uptoSeq = summary.UptoSeq
		if text := strings.TrimSpace(summary.Summary); text != "" {
			// 使用 user 角色承载历史摘要，确保后续首个事件为 assistant 时仍满足 Anthropic 等协议的角色交替约束。
			msgs = append(msgs, llm.Message{
				Role:    llm.RoleUser,
				Content: contextSummaryPrefix + text,
			})
		}
	}

	for _, ev := range events {
		if uptoSeq > 0 && ev.Seq <= uptoSeq {
			continue
		}
		switch ev.Type {
		case EventUserMessage:
			var u UserMessage
			if err := ev.DecodeData(&u); err != nil {
				continue
			}
			msgs = append(msgs, deriveUserMessage(sessionsDir, sessionID, u))

		case EventAssistantMessage:
			var a AssistantMessage
			if err := ev.DecodeData(&a); err != nil {
				continue
			}
			msgs = append(msgs, llm.Message{
				Role:      llm.RoleAssistant,
				Content:   a.Content,
				Reasoning: a.Reasoning,
				ToolCalls: slices.Clone(a.ToolCalls),
			})

		case EventToolResult:
			var tr ToolResult
			if err := ev.DecodeData(&tr); err != nil {
				continue
			}
			msgs = append(msgs, llm.Message{
				Role:       llm.RoleTool,
				ToolCallID: tr.ToolCallID,
				Name:       tr.Name,
				Content:    tr.Content,
			})
		}
	}

	return msgs
}

func deriveUserMessage(sessionsDir, sessionID string, u UserMessage) llm.Message {
	msg := llm.Message{
		Role:    llm.RoleUser,
		Content: u.Content,
	}
	if len(u.Attachments) == 0 {
		return msg
	}

	var images []llm.ImagePart
	var hints []string
	for _, att := range u.Attachments {
		if att.IsImage {
			raw, mediaType, err := readUserAttachmentImage(sessionsDir, sessionID, att)
			if err != nil {
				hints = append(hints, fmt.Sprintf("[图片附件 %s 读取失败: %v]", att.Name, err))
				continue
			}
			if mediaType == "" {
				mediaType = att.MediaType
			}
			images = append(images, llm.ImagePart{
				MediaType: mediaType,
				Data:      base64.StdEncoding.EncodeToString(raw),
			})
			continue
		}
		diskPath := ResolveAttachmentPathInDir(sessionsDir, sessionID, att)
		hints = append(hints, formatAttachmentHint(att, diskPath))
	}

	if len(images) > 0 {
		msg.Images = images
	}
	if len(hints) > 0 {
		hintBlock := strings.Join(hints, "\n")
		if strings.TrimSpace(msg.Content) == "" {
			msg.Content = hintBlock
		} else {
			msg.Content = strings.TrimRight(msg.Content, "\n") + "\n\n" + hintBlock
		}
	}
	return msg
}

func readUserAttachmentImage(sessionsDir, sessionID string, att Attachment) ([]byte, string, error) {
	if strings.TrimSpace(att.RelPath) != "" {
		raw, mediaType, err := ReadAttachmentByRelPathInDir(sessionsDir, att.RelPath)
		if err == nil {
			return raw, mediaType, nil
		}
		if att.ID == "" || sessionID == "" {
			return nil, "", err
		}
	}
	return ReadAttachmentInDir(sessionsDir, sessionID, att.ID)
}

func formatAttachmentHint(att Attachment, diskPath string) string {
	media := att.MediaType
	if media == "" {
		media = "application/octet-stream"
	}
	if diskPath != "" && att.RelPath != "" && diskPath != att.RelPath {
		return fmt.Sprintf("[附件: %s | 类型: %s | 大小: %d 字节 | 相对路径: %s | 落盘路径: %s]",
			att.Name, media, att.Size, att.RelPath, diskPath)
	}
	pathInfo := diskPath
	if pathInfo == "" {
		pathInfo = att.RelPath
	}
	return fmt.Sprintf("[附件: %s | 类型: %s | 大小: %d 字节 | 路径: %s]",
		att.Name, media, att.Size, pathInfo)
}
