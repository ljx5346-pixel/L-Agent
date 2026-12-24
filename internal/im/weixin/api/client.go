// 微信 iLink 协议 HTTP 客户端：覆盖二维码登录与配对轮询、长轮询拉取、
// 输入状态、文本消息、加密 CDN 文件/图片上传发送与启停通知。
//
// 翻译自 @xmanrui/dsh-im（MIT License, Copyright (c) 2026 xmanrui）的
// src/channels/weixin/weixin-api.mjs。
package api

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

var errRequestTimeout = errors.New("weixin request timeout")

// HTTPDoer 抽象 HTTP 请求执行器，便于注入自定义传输层或上传客户端。
type HTTPDoer interface {
	Do(req *http.Request) (*http.Response, error)
}

// ClientOptions 配置微信 iLink 协议客户端。
type ClientOptions struct {
	HTTPClient        HTTPDoer
	UploadHTTPClient  HTTPDoer
	UploadIdleTimeout time.Duration
}

// Client 封装微信 iLink 2.4.6 协议调用。
type Client struct {
	httpClient        HTTPDoer
	uploadHTTPClient  HTTPDoer
	uploadIdleTimeout time.Duration
}

// NewClient 创建微信 iLink 协议客户端。
func NewClient(opts ClientOptions) *Client {
	httpClient := opts.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{}
	}
	uploadClient := opts.UploadHTTPClient
	if uploadClient == nil {
		uploadClient = httpClient
	}
	idleTimeout := opts.UploadIdleTimeout
	if idleTimeout <= 0 {
		idleTimeout = weixinCDNUploadIdle
	}
	return &Client{
		httpClient:        httpClient,
		uploadHTTPClient:  noRedirectDoer(uploadClient),
		uploadIdleTimeout: idleTimeout,
	}
}

func noRedirectDoer(doer HTTPDoer) HTTPDoer {
	if doer == nil {
		return &http.Client{
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	if hc, ok := doer.(*http.Client); ok {
		cloned := *hc
		cloned.CheckRedirect = func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}
		return &cloned
	}
	return doer
}

// InboundImages 将入站消息中的图片项转换为延迟下载与解密引用。
func (c *Client) InboundImages(msg *InboundMessage) []ImageSource {
	return ExtractWeixinImages(msg, c.httpClient)
}

// InboundFiles 将入站消息中的文件项转换为延迟下载与解密引用。
func (c *Client) InboundFiles(msg *InboundMessage) []FileSource {
	return ExtractWeixinFiles(msg, c.httpClient)
}

// BeginLogin 申请扫码绑定二维码，仅携带去重后的最近 10 个本地 token。
func (c *Client) BeginLogin(ctx context.Context, req BeginLoginRequest) (*BeginLoginResult, error) {
	botType := nonEmptyString(req.BotType)
	if botType == "" {
		botType = DefaultBotType
	}
	seen := make(map[string]struct{}, len(req.LocalTokens))
	tokens := make([]string, 0, len(req.LocalTokens))
	for _, raw := range req.LocalTokens {
		token := nonEmptyString(raw)
		if token == "" {
			continue
		}
		if _, dup := seen[token]; dup {
			continue
		}
		seen[token] = struct{}{}
		tokens = append(tokens, token)
	}
	if len(tokens) > 10 {
		tokens = tokens[len(tokens)-10:]
	}

	var resp struct {
		Ret              Scalar `json:"ret"`
		Errcode          Scalar `json:"errcode"`
		QRCode           string `json:"qrcode"`
		QRCodeImgContent string `json:"qrcode_img_content"`
	}
	err := c.requestJSON(ctx, jsonRequest{
		method:        http.MethodPost,
		baseURL:       WeixinQRBaseURL,
		endpoint:      "ilink/bot/get_bot_qrcode?bot_type=" + encodeURIComponent(botType),
		body:          map[string]any{"local_token_list": tokens},
		timeout:       defaultLoginBeginTimeout,
		authenticated: true,
	}, &resp)
	if err != nil {
		return nil, err
	}
	if providerCode := RejectedProviderResponse(&resp.Errcode, &resp.Ret); providerCode != "" {
		return nil, &WeixinApiError{
			Code:         "qr-request-rejected",
			Message:      "微信服务拒绝了二维码申请。",
			ProviderCode: providerCode,
		}
	}
	qr := nonEmptyString(resp.QRCode)
	if qr == "" {
		return nil, &WeixinApiError{
			Code:    "invalid-qr",
			Message: "微信服务没有返回二维码令牌。",
		}
	}
	qrURL, err := NormalizeWeixinQRURL(resp.QRCodeImgContent)
	if err != nil {
		return nil, err
	}
	return &BeginLoginResult{
		QRCode:    qr,
		QRCodeURL: qrURL,
	}, nil
}

// PollLogin 轮询二维码扫码与配对确认状态。
func (c *Client) PollLogin(ctx context.Context, req PollLoginRequest) (*PollLoginResponse, error) {
	qr := nonEmptyString(req.QRCode)
	if qr == "" {
		return nil, invalidArgError("qrcode is required")
	}
	baseURL := nonEmptyString(req.BaseURL)
	if baseURL == "" {
		baseURL = WeixinQRBaseURL
	}
	endpoint := "ilink/bot/get_qrcode_status?qrcode=" + encodeURIComponent(qr)
	if verifyCode := nonEmptyString(req.VerifyCode); verifyCode != "" {
		endpoint += "&verify_code=" + encodeURIComponent(verifyCode)
	}
	var resp PollLoginResponse
	err := c.requestJSON(ctx, jsonRequest{
		method:        http.MethodGet,
		baseURL:       baseURL,
		endpoint:      endpoint,
		timeout:       defaultLongPollTimeout,
		authenticated: false,
	}, &resp)
	if err != nil {
		return nil, err
	}
	if _, ok := validLoginStatuses[resp.Status]; !ok {
		return nil, &WeixinApiError{
			Code:    "invalid-login-status",
			Message: "微信服务返回了无法识别的扫码状态。",
		}
	}
	return &resp, nil
}

// GetUpdates 长轮询拉取微信消息更新；自身超时时按原版语义返回空消息成功响应。
func (c *Client) GetUpdates(ctx context.Context, req GetUpdatesRequest) (*GetUpdatesResponse, error) {
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = defaultLongPollTimeout
	}
	var resp GetUpdatesResponse
	err := c.requestJSON(ctx, jsonRequest{
		method:   http.MethodPost,
		baseURL:  req.BaseURL,
		endpoint: "ilink/bot/getupdates",
		body: map[string]any{
			"get_updates_buf": req.GetUpdatesBuf,
			"base_info":       baseInfo(),
		},
		token:         req.Token,
		timeout:       timeout,
		authenticated: true,
	}, &resp)
	if err != nil {
		var apiErr *WeixinApiError
		if errors.As(err, &apiErr) && apiErr.Code == "timeout" {
			return &GetUpdatesResponse{
				Ret:           ScalarInt(0),
				Msgs:          []InboundMessage{},
				GetUpdatesBuf: req.GetUpdatesBuf,
			}, nil
		}
		return nil, err
	}
	return &resp, nil
}

// GetConfig 获取目标会话配置（含 typing_ticket）。
func (c *Client) GetConfig(ctx context.Context, req GetConfigRequest) (*GetConfigResult, error) {
	recipient := nonEmptyString(req.ToUserID)
	if recipient == "" {
		return nil, invalidArgError("toUserId is required")
	}
	body := map[string]any{
		"ilink_user_id": recipient,
		"base_info":     baseInfo(),
	}
	if ct := nonEmptyString(req.ContextToken); ct != "" {
		body["context_token"] = ct
	}
	var resp struct {
		Ret          Scalar `json:"ret"`
		TypingTicket string `json:"typing_ticket"`
	}
	err := c.requestJSON(ctx, jsonRequest{
		method:        http.MethodPost,
		baseURL:       req.BaseURL,
		endpoint:      "ilink/bot/getconfig",
		body:          body,
		token:         req.Token,
		timeout:       defaultControlTimeout,
		authenticated: true,
	}, &resp)
	if err != nil {
		return nil, err
	}
	if resp.Ret.Set && !resp.Ret.IsZero() {
		return nil, &WeixinApiError{
			Code:    "config-rejected",
			Message: "微信服务拒绝了机器人配置请求。",
		}
	}
	return &GetConfigResult{
		TypingTicket: nonEmptyString(resp.TypingTicket),
	}, nil
}

// SendTyping 发送正在输入状态（1=开始输入，2=取消输入）。
func (c *Client) SendTyping(ctx context.Context, req SendTypingRequest) error {
	recipient := nonEmptyString(req.ToUserID)
	ticket := nonEmptyString(req.TypingTicket)
	if recipient == "" || ticket == "" {
		return invalidArgError("toUserId and typingTicket are required")
	}
	if req.Status != TypingStatusStart && req.Status != TypingStatusCancel {
		return invalidArgError("typing status must be 1 or 2")
	}
	var resp struct {
		Ret Scalar `json:"ret"`
	}
	err := c.requestJSON(ctx, jsonRequest{
		method:   http.MethodPost,
		baseURL:  req.BaseURL,
		endpoint: "ilink/bot/sendtyping",
		body: map[string]any{
			"ilink_user_id": recipient,
			"typing_ticket": ticket,
			"status":        req.Status,
			"base_info":     baseInfo(),
		},
		token:         req.Token,
		timeout:       defaultControlTimeout,
		authenticated: true,
	}, &resp)
	if err != nil {
		return err
	}
	if resp.Ret.Set && !resp.Ret.IsZero() {
		return &WeixinApiError{
			Code:    "typing-rejected",
			Message: "微信服务拒绝了输入状态请求。",
		}
	}
	return nil
}

// SendText 发送文本消息；仅对未收到任何 HTTP 响应的 network-error 使用同一 client_id 重试。
func (c *Client) SendText(ctx context.Context, req SendTextRequest) (*SendTextResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	recipient := nonEmptyString(req.ToUserID)
	content := nonEmptyString(req.Text)
	if recipient == "" || content == "" {
		return nil, invalidArgError("toUserId and text are required")
	}
	clientID := "dsh-weixin-" + newUUIDv4()
	msg := map[string]any{
		"from_user_id":  "",
		"to_user_id":    recipient,
		"client_id":     clientID,
		"message_type":  2,
		"message_state": 2,
		"item_list": []map[string]any{
			{
				"type":      ItemTypeText,
				"text_item": map[string]any{"text": content},
			},
		},
	}
	if ct := nonEmptyString(req.ContextToken); ct != "" {
		msg["context_token"] = ct
	}
	if runID := nonEmptyString(req.RunID); runID != "" {
		msg["run_id"] = runID
	}

	rawResp, err := c.requestTextSend(ctx, jsonRequest{
		method:   http.MethodPost,
		baseURL:  req.BaseURL,
		endpoint: "ilink/bot/sendmessage",
		body: map[string]any{
			"msg":       msg,
			"base_info": baseInfo(),
		},
		token:         req.Token,
		timeout:       defaultTimeout,
		authenticated: true,
	})
	if err != nil {
		return nil, err
	}

	var parsed struct {
		Ret     Scalar `json:"ret"`
		Errcode Scalar `json:"errcode"`
	}
	_ = json.Unmarshal(rawResp, &parsed)
	if rejection := RejectedProviderResponse(&parsed.Ret, &parsed.Errcode); rejection != "" {
		return nil, &WeixinApiError{
			Code:         "send-rejected",
			Message:      "微信服务拒绝了回复消息。",
			ProviderCode: rejection,
		}
	}

	var rawMap map[string]any
	_ = json.Unmarshal(rawResp, &rawMap)
	return &SendTextResult{
		Ret:                parsed.Ret,
		Errcode:            parsed.Errcode,
		ProviderMessageIDs: []string{clientID},
		Raw:                rawMap,
	}, nil
}

// SendFile 按 iLink 2.4.6 加密 CDN 流程上传并发送原生文件消息。
func (c *Client) SendFile(ctx context.Context, req SendArtifactRequest) (*SendArtifactResult, error) {
	return c.sendArtifact(ctx, req, MediaTypeFile, func(fileName string, rawSize int, media map[string]any, _ int) map[string]any {
		return map[string]any{
			"type": ItemTypeFile,
			"file_item": map[string]any{
				"media":     media,
				"file_name": fileName,
				"len":       strconv.Itoa(rawSize),
			},
		}
	})
}

// SendImage 按 iLink 2.4.6 加密 CDN 流程上传并发送原生图片消息。
func (c *Client) SendImage(ctx context.Context, req SendArtifactRequest) (*SendArtifactResult, error) {
	return c.sendArtifact(ctx, req, MediaTypeImage, func(_ string, _ int, media map[string]any, ciphertextSize int) map[string]any {
		return map[string]any{
			"type": ItemTypeImage,
			"image_item": map[string]any{
				"media":    media,
				"mid_size": ciphertextSize,
			},
		}
	})
}

// NotifyStart 通知 iLink 服务端当前账号连接已启动。
func (c *Client) NotifyStart(ctx context.Context, req NotifyRequest) (*NotifyResponse, error) {
	rawResp, err := c.requestJSONRaw(ctx, jsonRequest{
		method:        http.MethodPost,
		baseURL:       req.BaseURL,
		endpoint:      "ilink/bot/msg/notifystart",
		body:          map[string]any{"base_info": baseInfo()},
		token:         req.Token,
		timeout:       defaultControlTimeout,
		authenticated: true,
	})
	if err != nil {
		return nil, err
	}
	var resp NotifyResponse
	_ = json.Unmarshal(rawResp, &resp)
	_ = json.Unmarshal(rawResp, &resp.Raw)
	if providerCode := RejectedProviderResponse(&resp.Errcode, &resp.Ret); providerCode != "" {
		code := "start-rejected"
		if providerCode == "-14" {
			code = "stale-token"
		}
		return nil, &WeixinApiError{
			Code:         code,
			Message:      "微信账号连接启动失败。",
			ProviderCode: providerCode,
		}
	}
	return &resp, nil
}

// NotifyStop 通知 iLink 服务端当前账号连接已停止。
func (c *Client) NotifyStop(ctx context.Context, req NotifyRequest) (*NotifyResponse, error) {
	rawResp, err := c.requestJSONRaw(ctx, jsonRequest{
		method:        http.MethodPost,
		baseURL:       req.BaseURL,
		endpoint:      "ilink/bot/msg/notifystop",
		body:          map[string]any{"base_info": baseInfo()},
		token:         req.Token,
		timeout:       defaultControlTimeout,
		authenticated: true,
	})
	if err != nil {
		return nil, err
	}
	var resp NotifyResponse
	_ = json.Unmarshal(rawResp, &resp)
	_ = json.Unmarshal(rawResp, &resp.Raw)
	if providerCode := RejectedProviderResponse(&resp.Errcode, &resp.Ret); providerCode != "" {
		return nil, &WeixinApiError{
			Code:         "stop-rejected",
			Message:      "微信服务未确认停止通知。",
			ProviderCode: providerCode,
		}
	}
	return &resp, nil
}

func (c *Client) sendArtifact(
	ctx context.Context,
	req SendArtifactRequest,
	mediaType int,
	createItem func(fileName string, rawSize int, media map[string]any, ciphertextSize int) map[string]any,
) (*SendArtifactResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	recipient := nonEmptyString(req.ToUserID)
	if recipient == "" || req.File == nil || req.File.FileName == "" || req.File.Bytes == nil {
		return nil, invalidArgError("toUserId and a file are required")
	}
	safeName := SafeOutboundFileName(req.File.FileName)
	if err := ctx.Err(); err != nil {
		return nil, context.Cause(ctx)
	}

	var fileKeyBytes [16]byte
	var aesKey [16]byte
	if _, err := rand.Read(fileKeyBytes[:]); err != nil {
		return nil, weixinArtifactError(err, "artifact-provider-failed")
	}
	if _, err := rand.Read(aesKey[:]); err != nil {
		return nil, weixinArtifactError(err, "artifact-provider-failed")
	}
	fileKey := hex.EncodeToString(fileKeyBytes[:])
	aesKeyHex := hex.EncodeToString(aesKey[:])
	rawMD5Sum := md5.Sum(req.File.Bytes)
	rawMD5 := hex.EncodeToString(rawMD5Sum[:])
	ciphertextSize := aesECBPaddedSize(len(req.File.Bytes))

	var uploadResp struct {
		Ret           Scalar `json:"ret"`
		Errcode       Scalar `json:"errcode"`
		UploadFullURL string `json:"upload_full_url"`
		UploadParam   string `json:"upload_param"`
	}
	err := c.requestJSON(ctx, jsonRequest{
		method:   http.MethodPost,
		baseURL:  req.BaseURL,
		endpoint: "ilink/bot/getuploadurl",
		body: map[string]any{
			"filekey":       fileKey,
			"media_type":    mediaType,
			"to_user_id":    recipient,
			"rawsize":       len(req.File.Bytes),
			"rawfilemd5":    rawMD5,
			"filesize":      ciphertextSize,
			"no_need_thumb": true,
			"aeskey":        aesKeyHex,
			"base_info":     baseInfo(),
		},
		token:         req.Token,
		timeout:       defaultTimeout,
		authenticated: true,
	}, &uploadResp)
	if err != nil {
		if ctx.Err() != nil {
			return nil, context.Cause(ctx)
		}
		fallback := "artifact-provider-failed"
		status := ErrorStatus(err)
		if ErrorCode(err) == "http-error" && status >= 400 && status < 500 {
			fallback = "artifact-provider-rejected"
		}
		return nil, weixinArtifactError(err, fallback)
	}
	if uploadRejection := RejectedProviderResponse(&uploadResp.Ret, &uploadResp.Errcode); uploadRejection != "" {
		return nil, weixinArtifactError(&WeixinApiError{
			Code:         "upload-url-rejected",
			Message:      "微信服务拒绝了文件上传请求。",
			ProviderCode: uploadRejection,
		}, "artifact-provider-rejected")
	}

	uploadURL, err := weixinCDNUploadURL(uploadResp.UploadFullURL, uploadResp.UploadParam, fileKey)
	if err != nil {
		return nil, err
	}

	downloadParam, err := c.uploadWeixinCDN(ctx, uploadURL, req.File.Bytes, aesKey[:])
	if err != nil {
		if ctx.Err() != nil {
			return nil, context.Cause(ctx)
		}
		fallback := "artifact-provider-failed"
		status := ErrorStatus(err)
		if ErrorCode(err) == "upload-rejected" || (status >= 400 && status < 500) {
			fallback = "artifact-provider-rejected"
		}
		return nil, weixinArtifactError(err, fallback)
	}
	if err := ctx.Err(); err != nil {
		return nil, context.Cause(ctx)
	}

	deliverySeed := nonEmptyString(req.File.DeliveryKey)
	if deliverySeed == "" {
		deliverySeed = nonEmptyString(req.File.ArtifactID)
	}
	if deliverySeed == "" {
		deliverySeed = newUUIDv4()
	}
	clientIDSeed := deliverySeed
	if mediaType != MediaTypeFile {
		clientIDSeed = deliverySeed + "\x00" + strconv.Itoa(mediaType)
	}
	hash := sha256.Sum256([]byte(clientIDSeed))
	clientID := "dsh-weixin-" + hex.EncodeToString(hash[:])[:32]

	media := map[string]any{
		"encrypt_query_param": downloadParam,
		"aes_key":             base64.StdEncoding.EncodeToString([]byte(aesKeyHex)),
		"encrypt_type":        1,
	}
	msg := map[string]any{
		"from_user_id":  "",
		"to_user_id":    recipient,
		"client_id":     clientID,
		"message_type":  2,
		"message_state": 2,
		"item_list":     []map[string]any{createItem(safeName, len(req.File.Bytes), media, ciphertextSize)},
	}
	if ct := nonEmptyString(req.ContextToken); ct != "" {
		msg["context_token"] = ct
	}
	if runID := nonEmptyString(req.RunID); runID != "" {
		msg["run_id"] = runID
	}

	var sendResp struct {
		Ret     Scalar `json:"ret"`
		Errcode Scalar `json:"errcode"`
	}
	err = c.requestJSON(ctx, jsonRequest{
		method:   http.MethodPost,
		baseURL:  req.BaseURL,
		endpoint: "ilink/bot/sendmessage",
		body: map[string]any{
			"msg":       msg,
			"base_info": baseInfo(),
		},
		token:         req.Token,
		timeout:       defaultTimeout,
		authenticated: true,
	}, &sendResp)
	if err != nil {
		return nil, classifyWeixinFinalDeliveryError(err, ctx.Err(), context.Cause(ctx))
	}
	if sendRejection := RejectedProviderResponse(&sendResp.Ret, &sendResp.Errcode); sendRejection != "" {
		return nil, weixinArtifactError(&WeixinApiError{
			Code:         "send-rejected",
			Message:      "微信服务拒绝了文件消息。",
			ProviderCode: sendRejection,
		}, "artifact-provider-rejected")
	}
	return &SendArtifactResult{MessageID: clientID}, nil
}

func (c *Client) uploadWeixinCDN(ctx context.Context, uploadURL *url.URL, plaintext, aesKey []byte) (string, error) {
	var lastErr error
	ciphertextSize := int64(aesECBPaddedSize(len(plaintext)))

	for attempt := 1; attempt <= weixinCDNUploadRetries; attempt++ {
		if err := ctx.Err(); err != nil {
			return "", context.Cause(ctx)
		}
		downloadParam, err := c.uploadWeixinCDNAttempt(ctx, uploadURL, plaintext, aesKey, ciphertextSize)
		if err == nil {
			return downloadParam, nil
		}
		if ctx.Err() != nil {
			return "", context.Cause(ctx)
		}
		var apiErr *WeixinApiError
		if errors.As(err, &apiErr) && (apiErr.Code == "upload-rejected" || (apiErr.Status > 0 && apiErr.Status < 500)) {
			return "", err
		}
		lastErr = err
	}

	var apiErr *WeixinApiError
	if errors.As(lastErr, &apiErr) {
		return "", apiErr
	}
	return "", &WeixinApiError{
		Code:    "upload-failed",
		Message: "微信文件上传失败。",
		Cause:   lastErr,
	}
}

func (c *Client) uploadWeixinCDNAttempt(
	ctx context.Context,
	uploadURL *url.URL,
	plaintext, aesKey []byte,
	ciphertextSize int64,
) (string, error) {
	attemptCtx, cancelAttempt := context.WithCancelCause(ctx)
	defer cancelAttempt(nil)

	idleTimer := time.AfterFunc(c.uploadIdleTimeout, func() {
		cancelAttempt(&WeixinApiError{
			Code:    "upload-timeout",
			Message: "微信文件上传长时间没有进展，已超时。",
		})
	})
	defer idleTimer.Stop()

	onProgress := func() {
		idleTimer.Reset(c.uploadIdleTimeout)
	}

	bodyReader, err := newAESECBEncryptReader(attemptCtx, plaintext, aesKey, onProgress)
	if err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(attemptCtx, http.MethodPost, uploadURL.String(), bodyReader)
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.ContentLength = ciphertextSize

	resp, err := c.uploadHTTPClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return "", context.Cause(ctx)
		}
		if attemptErr := context.Cause(attemptCtx); attemptErr != nil {
			return "", attemptErr
		}
		return "", err
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}()

	if ctx.Err() != nil {
		return "", context.Cause(ctx)
	}
	if attemptErr := context.Cause(attemptCtx); attemptErr != nil {
		return "", attemptErr
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return "", &WeixinApiError{
			Code:    "upload-failed",
			Message: formatHTTPMessage("微信文件上传失败", resp.StatusCode),
			Status:  resp.StatusCode,
		}
	}
	if resp.StatusCode >= 400 && resp.StatusCode < 500 {
		return "", &WeixinApiError{
			Code:    "upload-rejected",
			Message: formatHTTPMessage("微信文件上传被拒绝", resp.StatusCode),
			Status:  resp.StatusCode,
		}
	}
	if resp.StatusCode != http.StatusOK {
		return "", &WeixinApiError{
			Code:    "upload-failed",
			Message: formatHTTPMessage("微信文件上传失败", resp.StatusCode),
			Status:  resp.StatusCode,
		}
	}
	downloadParam := nonEmptyString(resp.Header.Get("x-encrypted-param"))
	if downloadParam == "" {
		return "", &WeixinApiError{
			Code:    "invalid-upload-response",
			Message: "微信文件上传响应缺少下载参数。",
		}
	}
	return downloadParam, nil
}

type jsonRequest struct {
	method        string
	baseURL       string
	endpoint      string
	body          any
	token         string
	timeout       time.Duration
	authenticated bool
}

func (c *Client) requestTextSend(ctx context.Context, req jsonRequest) ([]byte, error) {
	for attempt := 0; ; attempt++ {
		raw, err := c.requestJSONRaw(ctx, req)
		if err == nil {
			return raw, nil
		}
		if attempt >= len(weixinTextSendRetryDelays) || ErrorCode(err) != "network-error" || ctx.Err() != nil {
			return nil, err
		}
		timer := time.NewTimer(weixinTextSendRetryDelays[attempt])
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, context.Cause(ctx)
		case <-timer.C:
		}
		if err := ctx.Err(); err != nil {
			return nil, context.Cause(ctx)
		}
	}
}

func (c *Client) requestJSON(ctx context.Context, req jsonRequest, out any) error {
	raw, err := c.requestJSONRaw(ctx, req)
	if err != nil {
		return err
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return &WeixinApiError{
			Code:    "invalid-response",
			Message: "微信服务返回了无法解析的响应。",
			Cause:   err,
		}
	}
	return nil
}

func (c *Client) requestJSONRaw(ctx context.Context, req jsonRequest) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	trustedBase, err := NormalizeWeixinApiBaseURL(req.baseURL)
	if err != nil {
		return nil, err
	}
	baseParsed, err := url.Parse(trustedBase)
	if err != nil {
		return nil, &WeixinApiError{
			Code:    "invalid-base-url",
			Message: "微信服务返回了无效的连接地址。",
			Cause:   err,
		}
	}
	endpointURL, err := baseParsed.Parse(req.endpoint)
	if err != nil || !IsWeixinHost(endpointURL.Hostname()) {
		return nil, &WeixinApiError{
			Code:    "untrusted-endpoint",
			Message: "拒绝访问不受信任的微信服务地址。",
			Cause:   err,
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, context.Cause(ctx)
	}

	timeout := req.timeout
	if timeout == 0 {
		timeout = defaultTimeout
	}

	startedAt := time.Now()
	reqCtx := ctx
	var cancel context.CancelFunc
	if timeout > 0 {
		reqCtx, cancel = context.WithTimeoutCause(ctx, timeout, errRequestTimeout)
		defer cancel()
	}

	var bodyReader io.Reader
	if req.body != nil {
		encoded, err := json.Marshal(req.body)
		if err != nil {
			return nil, err
		}
		bodyReader = bytes.NewReader(encoded)
	}

	httpReq, err := http.NewRequestWithContext(reqCtx, req.method, endpointURL.String(), bodyReader)
	if err != nil {
		return nil, c.wrapRequestError(ctx, reqCtx, err, startedAt, timeout)
	}
	applyCommonHeaders(httpReq.Header)
	if req.authenticated {
		applyAuthenticatedHeaders(httpReq.Header, req.token)
	}

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, c.wrapRequestError(ctx, reqCtx, err, startedAt, timeout)
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, c.wrapRequestError(ctx, reqCtx, &WeixinApiError{
			Code:    "http-error",
			Message: formatHTTPMessage("微信服务请求失败", resp.StatusCode),
			Status:  resp.StatusCode,
		}, startedAt, timeout)
	}

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, c.wrapRequestError(ctx, reqCtx, err, startedAt, timeout)
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || !json.Valid(trimmed) {
		return nil, c.wrapRequestError(ctx, reqCtx, &WeixinApiError{
			Code:    "invalid-response",
			Message: "微信服务返回了无法解析的响应。",
		}, startedAt, timeout)
	}
	return trimmed, nil
}

func (c *Client) wrapRequestError(
	callerCtx context.Context,
	reqCtx context.Context,
	err error,
	startedAt time.Time,
	timeout time.Duration,
) error {
	if callerCtx.Err() != nil {
		return context.Cause(callerCtx)
	}
	var failure *WeixinApiError
	switch {
	case errors.Is(context.Cause(reqCtx), errRequestTimeout):
		failure = &WeixinApiError{
			Code:    "timeout",
			Message: "微信服务请求超时。",
			Cause:   err,
		}
	case errors.As(err, &failure):
		// 保留原 WeixinApiError
	default:
		failure = &WeixinApiError{
			Code:    "network-error",
			Message: "暂时无法访问微信服务。",
			Cause:   err,
		}
	}
	failure.Duration = time.Since(startedAt)
	failure.Timeout = timeout
	return failure
}

func applyCommonHeaders(h http.Header) {
	h["iLink-App-Id"] = []string{iLinkAppID}
	h["iLink-App-ClientVersion"] = []string{strconv.Itoa(iLinkClientVersion)}
}

func applyAuthenticatedHeaders(h http.Header, token string) {
	h.Set("Content-Type", "application/json")
	h["AuthorizationType"] = []string{"ilink_bot_token"}
	var uinBytes [4]byte
	_, _ = rand.Read(uinBytes[:])
	uin := binary.BigEndian.Uint32(uinBytes[:])
	h["X-WECHAT-UIN"] = []string{base64.StdEncoding.EncodeToString([]byte(strconv.FormatUint(uint64(uin), 10)))}
	if trimmed := nonEmptyString(token); trimmed != "" {
		h.Set("Authorization", "Bearer "+trimmed)
	}
}

func newUUIDv4() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
