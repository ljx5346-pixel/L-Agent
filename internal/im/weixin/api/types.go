// 微信 iLink 协议常量、请求响应与消息结构定义。
//
// 翻译自 @xmanrui/dsh-im（MIT License, Copyright (c) 2026 xmanrui）的
// src/channels/weixin/weixin-api.mjs。
package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

const (
	WeixinQRBaseURL              = "https://ilinkai.weixin.qq.com/"
	WeixinProtocolVersion        = "2.4.6"
	DefaultBotType               = "3"
	WeixinCDNBaseURL             = "https://novac2c.cdn.weixin.qq.com/c2c"
	DefaultWeixinMaxMessageChars = 1800

	DefaultMaxImageBytes      = 5 * 1024 * 1024
	DefaultMaxImages          = 20
	DefaultMaxTotalImageBytes = 20 * 1024 * 1024

	TypingStatusStart  = 1
	TypingStatusCancel = 2

	MediaTypeImage = 1
	MediaTypeFile  = 3

	ItemTypeText  = 1
	ItemTypeImage = 2
	ItemTypeVoice = 3
	ItemTypeFile  = 4
	ItemTypeVideo = 5
	ItemTypeQuote = 8

	LoginStatusWait              = "wait"
	LoginStatusScaned            = "scaned"
	LoginStatusConfirmed         = "confirmed"
	LoginStatusExpired           = "expired"
	LoginStatusScanedButRedirect = "scaned_but_redirect"
	LoginStatusNeedVerifyCode    = "need_verifycode"
	LoginStatusVerifyCodeBlocked = "verify_code_blocked"
	LoginStatusBindedRedirect    = "binded_redirect"

	weixinCDNHost             = "novac2c.cdn.weixin.qq.com"
	iLinkAppID                = "bot"
	iLinkClientVersion        = (2 << 16) | (4 << 8) | 6
	defaultTimeout            = 15 * time.Second
	defaultLongPollTimeout    = 35 * time.Second
	defaultLoginBeginTimeout  = 10 * time.Second
	defaultControlTimeout     = 10 * time.Second
	defaultImageFetchTimeout  = 15 * time.Second
	weixinCDNUploadRetries    = 3
	weixinCDNUploadIdle       = 60 * time.Second
	weixinCDNUploadChunkBytes = 64 * 1024
)

var (
	weixinTextSendRetryDelays = []time.Duration{
		400 * time.Millisecond,
		1200 * time.Millisecond,
	}

	validLoginStatuses = map[string]struct{}{
		LoginStatusWait:              {},
		LoginStatusScaned:            {},
		LoginStatusConfirmed:         {},
		LoginStatusExpired:           {},
		LoginStatusScanedButRedirect: {},
		LoginStatusNeedVerifyCode:    {},
		LoginStatusVerifyCodeBlocked: {},
		LoginStatusBindedRedirect:    {},
	}
)

// Scalar 兼容 iLink 响应中既可能是数字也可能是字符串的标量字段（如 ret、errcode、message_id、seq、create_time_ms、len）。
type Scalar struct {
	Set       bool
	IsNull    bool
	IsNumber  bool
	StringVal string
	NumVal    string
	RawVal    string
}

// ScalarInt 构造一个数字型 Scalar。
func ScalarInt(v int64) Scalar {
	return Scalar{
		Set:      true,
		IsNumber: true,
		NumVal:   strconv.FormatInt(v, 10),
	}
}

// ScalarString 构造一个字符串型 Scalar。
func ScalarString(v string) Scalar {
	return Scalar{
		Set:       true,
		StringVal: v,
	}
}

func (s *Scalar) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	s.Set = true
	s.IsNull = false
	s.IsNumber = false
	s.StringVal = ""
	s.NumVal = ""
	s.RawVal = ""

	if bytes.Equal(trimmed, []byte("null")) {
		s.IsNull = true
		return nil
	}
	if len(trimmed) > 0 && trimmed[0] == '"' {
		var str string
		if err := json.Unmarshal(trimmed, &str); err != nil {
			return err
		}
		s.StringVal = str
		return nil
	}
	if len(trimmed) > 0 && (trimmed[0] == '-' || (trimmed[0] >= '0' && trimmed[0] <= '9')) {
		s.IsNumber = true
		s.NumVal = string(trimmed)
		return nil
	}
	s.RawVal = string(trimmed)
	return nil
}

func (s Scalar) MarshalJSON() ([]byte, error) {
	if !s.Set || s.IsNull {
		return []byte("null"), nil
	}
	if s.IsNumber {
		return []byte(s.NumVal), nil
	}
	if s.RawVal != "" {
		return []byte(s.RawVal), nil
	}
	return json.Marshal(s.StringVal)
}

// IsZero 按原版规则判断是否为数字 0 或精确字符串 "0"。
func (s Scalar) IsZero() bool {
	if !s.Set || s.IsNull {
		return false
	}
	if s.IsNumber {
		f, err := strconv.ParseFloat(s.NumVal, 64)
		return err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) && f == 0
	}
	if s.RawVal != "" {
		return false
	}
	return s.StringVal == "0"
}

// String 返回该标量的字符串表现；未设置或为 null 时返回空字符串。
func (s Scalar) String() string {
	if !s.Set || s.IsNull {
		return ""
	}
	if s.IsNumber {
		return s.NumVal
	}
	if s.RawVal != "" {
		return s.RawVal
	}
	return s.StringVal
}

// Float64 尝试解析为有限浮点数（兼容数字和纯数字字符串）。
func (s Scalar) Float64() (float64, bool) {
	if !s.Set || s.IsNull {
		return 0, false
	}
	raw := strings.TrimSpace(s.String())
	if raw == "" {
		return 0, false
	}
	f, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

// Int64 尝试解析为 int64（兼容整数和纯数字字符串）。
func (s Scalar) Int64() (int64, bool) {
	if !s.Set || s.IsNull {
		return 0, false
	}
	raw := strings.TrimSpace(s.String())
	if raw == "" {
		return 0, false
	}
	if v, err := strconv.ParseInt(raw, 10, 64); err == nil {
		return v, true
	}
	f, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || math.Trunc(f) != f {
		return 0, false
	}
	if f < math.MinInt64 || f > math.MaxInt64 {
		return 0, false
	}
	return int64(f), true
}

// BaseInfo 是 iLink 请求的通用客户端信息体。
type BaseInfo struct {
	ChannelVersion string `json:"channel_version"`
	BotAgent       string `json:"bot_agent"`
}

func baseInfo() BaseInfo {
	return BaseInfo{
		ChannelVersion: WeixinProtocolVersion,
		BotAgent:       "DeepSeekHarness/1.1.0",
	}
}

// BeginLoginRequest 是申请扫码登录二维码的请求参数。
type BeginLoginRequest struct {
	LocalTokens []string
	BotType     string
}

// BeginLoginResult 是二维码申请结果。
type BeginLoginResult struct {
	QRCode    string `json:"qrcode"`
	QRCodeURL string `json:"qrcodeUrl"`
}

// PollLoginRequest 是轮询二维码状态的请求参数。
type PollLoginRequest struct {
	QRCode     string
	BaseURL    string
	VerifyCode string
}

// PollLoginResponse 是二维码轮询响应。
type PollLoginResponse struct {
	Status       string `json:"status"`
	RedirectHost string `json:"redirect_host,omitempty"`
	BotToken     string `json:"bot_token,omitempty"`
	ILinkBotID   string `json:"ilink_bot_id,omitempty"`
	ILinkUserID  string `json:"ilink_user_id,omitempty"`
	BaseURL      string `json:"baseurl,omitempty"`
}

// GetUpdatesRequest 是长轮询拉取更新的请求参数。
type GetUpdatesRequest struct {
	BaseURL       string
	Token         string
	GetUpdatesBuf string
	Timeout       time.Duration
}

// GetUpdatesResponse 是长轮询拉取更新的响应。
type GetUpdatesResponse struct {
	Ret           Scalar           `json:"ret"`
	Errcode       Scalar           `json:"errcode"`
	Errmsg        string           `json:"errmsg,omitempty"`
	Msgs          []InboundMessage `json:"msgs"`
	GetUpdatesBuf string           `json:"get_updates_buf"`
}

// GetConfigRequest 是获取机器人会话配置（含 typing_ticket）的请求参数。
type GetConfigRequest struct {
	BaseURL      string
	Token        string
	ToUserID     string
	ContextToken string
}

// GetConfigResult 是获取配置的结果。
type GetConfigResult struct {
	TypingTicket string `json:"typingTicket"`
}

// SendTypingRequest 是发送正在输入状态（1=开始，2=取消）的请求参数。
type SendTypingRequest struct {
	BaseURL      string
	Token        string
	ToUserID     string
	TypingTicket string
	Status       int
}

// SendTextRequest 是发送文本消息的请求参数。
type SendTextRequest struct {
	BaseURL      string
	Token        string
	ToUserID     string
	Text         string
	ContextToken string
	RunID        string
}

// SendTextResult 是发送文本消息的结果。
type SendTextResult struct {
	Ret                Scalar         `json:"ret"`
	Errcode            Scalar         `json:"errcode"`
	ProviderMessageIDs []string       `json:"providerMessageIds"`
	Raw                map[string]any `json:"-"`
}

// ArtifactFile 描述待通过微信发送的文件或图片负载。
type ArtifactFile struct {
	ArtifactID  string
	DeliveryKey string
	FileName    string
	MediaType   string
	Bytes       []byte
}

// SendArtifactRequest 是发送文件或图片消息的请求参数。
type SendArtifactRequest struct {
	BaseURL      string
	Token        string
	ToUserID     string
	File         *ArtifactFile
	ContextToken string
	RunID        string
}

// SendArtifactResult 是发送文件或图片消息的结果。
type SendArtifactResult struct {
	MessageID string `json:"messageId"`
}

// NotifyRequest 是启动/停止通知的请求参数。
type NotifyRequest struct {
	BaseURL string
	Token   string
}

// NotifyResponse 是启动/停止通知的响应。
type NotifyResponse struct {
	Ret     Scalar         `json:"ret"`
	Errcode Scalar         `json:"errcode"`
	Errmsg  string         `json:"errmsg,omitempty"`
	Raw     map[string]any `json:"-"`
}

// InboundMessage 描述 iLink 下行消息。
type InboundMessage struct {
	MessageID    Scalar        `json:"message_id"`
	ClientID     string        `json:"client_id,omitempty"`
	FromUserID   string        `json:"from_user_id,omitempty"`
	ToUserID     string        `json:"to_user_id,omitempty"`
	MessageType  int           `json:"message_type,omitempty"`
	MessageState int           `json:"message_state,omitempty"`
	ContextToken string        `json:"context_token,omitempty"`
	RunID        string        `json:"run_id,omitempty"`
	Seq          Scalar        `json:"seq"`
	CreateTimeMs Scalar        `json:"create_time_ms"`
	UpdateTimeMs Scalar        `json:"update_time_ms"`
	ItemList     []MessageItem `json:"item_list,omitempty"`
}

// MessageItem 描述下行消息中的单个内容项。
type MessageItem struct {
	Type      int        `json:"type,omitempty"`
	TextItem  *TextItem  `json:"text_item,omitempty"`
	VoiceItem *VoiceItem `json:"voice_item,omitempty"`
	ImageItem *ImageItem `json:"image_item,omitempty"`
	FileItem  *FileItem  `json:"file_item,omitempty"`
	VideoItem *VideoItem `json:"video_item,omitempty"`
	RefMsg    *RefMsg    `json:"ref_msg,omitempty"`
}

// TextItem 表示文本项。
type TextItem struct {
	Text string `json:"text,omitempty"`
}

// VoiceItem 表示语音项（包含语音转写文字）。
type VoiceItem struct {
	Text string `json:"text,omitempty"`
}

// MediaRef 表示 iLink 加密媒体定位与密钥信息。
type MediaRef struct {
	EncryptQueryParam string `json:"encrypt_query_param,omitempty"`
	FullURL           string `json:"full_url,omitempty"`
	AESKey            string `json:"aes_key,omitempty"`
	EncryptType       int    `json:"encrypt_type,omitempty"`
}

// ImageItem 表示图片项。
type ImageItem struct {
	AESKey  string    `json:"aeskey,omitempty"`
	Media   *MediaRef `json:"media,omitempty"`
	MidSize int       `json:"mid_size,omitempty"`
}

// FileItem 表示原生文件项。
type FileItem struct {
	AESKey   string    `json:"aeskey,omitempty"`
	Media    *MediaRef `json:"media,omitempty"`
	FileName string    `json:"file_name,omitempty"`
	Len      Scalar    `json:"len"`
}

// VideoItem 表示视频项。
type VideoItem struct {
	Media *MediaRef `json:"media,omitempty"`
}

// RefMsg 表示一级引用快照。
type RefMsg struct {
	Title        string          `json:"title,omitempty"`
	CreateTimeMs Scalar          `json:"create_time_ms"`
	UpdateTimeMs Scalar          `json:"update_time_ms"`
	MessageItem  *RefMessageItem `json:"message_item,omitempty"`
}

// RefMessageItem 表示被引用消息的内容快照。
type RefMessageItem struct {
	Type         int        `json:"type,omitempty"`
	MsgID        Scalar     `json:"msg_id"`
	CreateTimeMs Scalar     `json:"create_time_ms"`
	UpdateTimeMs Scalar     `json:"update_time_ms"`
	TextItem     *TextItem  `json:"text_item,omitempty"`
	VoiceItem    *VoiceItem `json:"voice_item,omitempty"`
	ImageItem    *ImageItem `json:"image_item,omitempty"`
	FileItem     *FileItem  `json:"file_item,omitempty"`
	VideoItem    *VideoItem `json:"video_item,omitempty"`
}

func nonEmptyString(value string) string {
	return strings.TrimSpace(value)
}

func invalidArgError(msg string) error {
	return &WeixinApiError{
		Code:    "invalid-argument",
		Message: msg,
	}
}

func formatHTTPMessage(prefix string, status int) string {
	if status > 0 {
		return fmt.Sprintf("%s（HTTP %d）。", prefix, status)
	}
	return fmt.Sprintf("%s（HTTP unknown）。", prefix)
}
