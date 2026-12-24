// 微信 iLink 媒体加解密、CDN 上传下载、图片与附件格式/大小/路径校验。
//
// 翻译自 @xmanrui/dsh-im（MIT License, Copyright (c) 2026 xmanrui）的
// src/channels/weixin/weixin-api.mjs、src/channels/shared/image-prompt.mjs、
// src/channels/shared/inbound-file.mjs 与 src/channels/shared/semantic/artifact.mjs。
package api

import (
	"bytes"
	"context"
	"crypto/aes"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
)

var (
	strictBase64Pattern = regexp.MustCompile(`^[A-Za-z0-9+/]+={0,2}$`)
	hex32Pattern        = regexp.MustCompile(`^[0-9a-fA-F]{32}$`)
	imageExtPattern     = regexp.MustCompile(`(?i)\.(?:png|jpe?g|gif|webp)$`)

	imageFileExtensions = map[string]string{
		"image/png":  ".png",
		"image/jpeg": ".jpg",
		"image/gif":  ".gif",
		"image/webp": ".webp",
	}

	mimeByExtension = map[string]string{
		".csv":  "text/csv",
		".doc":  "application/msword",
		".docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
		".gif":  "image/gif",
		".html": "text/html",
		".jpeg": "image/jpeg",
		".jpg":  "image/jpeg",
		".json": "application/json",
		".md":   "text/markdown",
		".pdf":  "application/pdf",
		".png":  "image/png",
		".rar":  "application/vnd.rar",
		".txt":  "text/plain",
		".webp": "image/webp",
		".xls":  "application/vnd.ms-excel",
		".xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
		".xml":  "application/xml",
		".zip":  "application/zip",
	}
)

// ImageSource 表示待按需下载并解密的入站图片引用。
type ImageSource struct {
	Name    string
	Size    int64
	HasSize bool
	Load    func(ctx context.Context, maxBytes int64) ([]byte, error)
}

// FileSource 表示待按需下载并解密的入站原生文件引用。
type FileSource struct {
	Name    string
	Size    int64
	HasSize bool
	Load    func(ctx context.Context) ([]byte, error)
}

// FetchImageOptions 控制入站图片缓冲下载的大小上限、超时与允许主机。
type FetchImageOptions struct {
	HTTPClient   HTTPDoer
	Headers      http.Header
	MaxBytes     int64
	Timeout      time.Duration
	AllowedHosts []string
}

func strictBase64Decode(value string) ([]byte, bool) {
	text := nonEmptyString(value)
	if text == "" || len(text)%4 != 0 || !strictBase64Pattern.MatchString(text) {
		return nil, false
	}
	decoded, err := base64.StdEncoding.DecodeString(text)
	if err != nil {
		return nil, false
	}
	return decoded, true
}

// ParseWeixinAesKey 解析 iLink 图片与文件消息使用的两种 AES-128 密钥编码：
// 1) 直接 32 位十六进制字符串（aeskey）；
// 2) media.aes_key 的标准 Base64（解码后为 16 字节原始密钥或 32 字节 ASCII 十六进制密钥）。
func ParseWeixinAesKey(directHex string, media *MediaRef) ([]byte, error) {
	if hexStr := nonEmptyString(directHex); hexStr != "" {
		if !hex32Pattern.MatchString(hexStr) {
			return nil, &WeixinApiError{
				Code:    "invalid-image-key",
				Message: "微信图片的加密密钥无效。",
			}
		}
		key, err := hex.DecodeString(hexStr)
		if err != nil || len(key) != aes.BlockSize {
			return nil, &WeixinApiError{
				Code:    "invalid-image-key",
				Message: "微信图片的加密密钥无效。",
				Cause:   err,
			}
		}
		return key, nil
	}

	if media != nil {
		if encoded, ok := strictBase64Decode(media.AESKey); ok {
			if len(encoded) == aes.BlockSize {
				return encoded, nil
			}
			if len(encoded) == 32 && hex32Pattern.Match(encoded) {
				key, err := hex.DecodeString(string(encoded))
				if err == nil && len(key) == aes.BlockSize {
					return key, nil
				}
			}
		}
	}

	return nil, &WeixinApiError{
		Code:    "invalid-image-key",
		Message: "微信图片的加密密钥无效。",
	}
}

// ParseWeixinImageAesKey 解析图片项的 AES-128 密钥。
func ParseWeixinImageAesKey(item *ImageItem) ([]byte, error) {
	if item == nil {
		return ParseWeixinAesKey("", nil)
	}
	return ParseWeixinAesKey(item.AESKey, item.Media)
}

// ParseWeixinFileAesKey 解析文件项的 AES-128 密钥。
func ParseWeixinFileAesKey(item *FileItem) ([]byte, error) {
	if item == nil {
		return ParseWeixinAesKey("", nil)
	}
	return ParseWeixinAesKey(item.AESKey, item.Media)
}

// DecryptWeixinImage 使用 AES-128-ECB + PKCS#7 解密微信 CDN 媒体密文。
func DecryptWeixinImage(ciphertext, key []byte) ([]byte, error) {
	if len(key) != aes.BlockSize || len(ciphertext) == 0 || len(ciphertext)%aes.BlockSize != 0 {
		return nil, &WeixinApiError{
			Code:    "invalid-image-ciphertext",
			Message: "微信图片的加密数据无效。",
		}
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, &WeixinApiError{
			Code:    "image-decryption-failed",
			Message: "微信图片解密失败。",
			Cause:   err,
		}
	}
	decrypted := make([]byte, len(ciphertext))
	for offset := 0; offset < len(ciphertext); offset += aes.BlockSize {
		block.Decrypt(decrypted[offset:offset+aes.BlockSize], ciphertext[offset:offset+aes.BlockSize])
	}
	padLen := int(decrypted[len(decrypted)-1])
	if padLen < 1 || padLen > aes.BlockSize || padLen > len(decrypted) {
		return nil, &WeixinApiError{
			Code:    "image-decryption-failed",
			Message: "微信图片解密失败。",
		}
	}
	for i := len(decrypted) - padLen; i < len(decrypted); i++ {
		if decrypted[i] != byte(padLen) {
			return nil, &WeixinApiError{
				Code:    "image-decryption-failed",
				Message: "微信图片解密失败。",
			}
		}
	}
	return decrypted[:len(decrypted)-padLen], nil
}

func aesECBPaddedSize(size int) int {
	return ((size / aes.BlockSize) + 1) * aes.BlockSize
}

// aesECBEncryptReader 按 64 KiB 分块流式加密为 AES-128-ECB + PKCS#7，
// 避免在上传大文件时额外常驻整份密文副本。
type aesECBEncryptReader struct {
	ctx        context.Context
	block      interface{ Encrypt(dst, src []byte) }
	plaintext  []byte
	offset     int
	tail       []byte
	buf        []byte
	done       bool
	onProgress func()
}

func newAESECBEncryptReader(ctx context.Context, plaintext, key []byte, onProgress func()) (*aesECBEncryptReader, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return &aesECBEncryptReader{
		ctx:        ctx,
		block:      block,
		plaintext:  plaintext,
		onProgress: onProgress,
	}, nil
}

func (r *aesECBEncryptReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for len(r.buf) == 0 {
		if err := r.ctx.Err(); err != nil {
			return 0, context.Cause(r.ctx)
		}
		if r.done {
			return 0, io.EOF
		}
		if r.offset < len(r.plaintext) {
			end := r.offset + weixinCDNUploadChunkBytes
			if end > len(r.plaintext) {
				end = len(r.plaintext)
			}
			chunk := r.plaintext[r.offset:end]
			r.offset = end

			fullLen := (len(chunk) / aes.BlockSize) * aes.BlockSize
			if fullLen > 0 {
				out := make([]byte, fullLen)
				for off := 0; off < fullLen; off += aes.BlockSize {
					r.block.Encrypt(out[off:off+aes.BlockSize], chunk[off:off+aes.BlockSize])
				}
				r.buf = out
			}
			if fullLen < len(chunk) {
				r.tail = chunk[fullLen:]
			} else {
				r.tail = nil
			}
			if r.onProgress != nil {
				r.onProgress()
			}
			if len(r.buf) == 0 && r.offset == len(r.plaintext) {
				r.emitFinalBlock()
			}
			continue
		}
		r.emitFinalBlock()
	}

	n := copy(p, r.buf)
	r.buf = r.buf[n:]
	return n, nil
}

func (r *aesECBEncryptReader) emitFinalBlock() {
	var padded [aes.BlockSize]byte
	copy(padded[:], r.tail)
	padByte := byte(aes.BlockSize - len(r.tail))
	for i := len(r.tail); i < aes.BlockSize; i++ {
		padded[i] = padByte
	}
	out := make([]byte, aes.BlockSize)
	r.block.Encrypt(out, padded[:])
	r.buf = out
	r.tail = nil
	r.done = true
	if r.onProgress != nil {
		r.onProgress()
	}
}

// FetchImageBuffer 从受信任的 HTTPS 主机下载图片（密文或明文）并严格强制体积上限与禁止重定向。
func FetchImageBuffer(ctx context.Context, rawURL string, opts FetchImageOptions) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	target, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || target.Scheme == "" || target.Host == "" {
		return nil, fmt.Errorf("invalid image download URL: %w", err)
	}
	if strings.ToLower(target.Scheme) != "https" {
		return nil, errors.New("image download URL must use HTTPS")
	}
	if len(opts.AllowedHosts) > 0 && !hostAllowed(target.Hostname(), opts.AllowedHosts) {
		return nil, errors.New("image download URL is not hosted by the messaging platform")
	}

	maxBytes := opts.MaxBytes
	if maxBytes <= 0 {
		maxBytes = DefaultMaxImageBytes
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = defaultImageFetchTimeout
	}
	client := noRedirectDoer(opts.HTTPClient)

	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, err
	}
	for k, vals := range opts.Headers {
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return nil, &ImagePromptError{
			Code:        "image-redirect-blocked",
			Message:     fmt.Sprintf("Image download redirect was blocked (HTTP %d)", resp.StatusCode),
			UserMessage: "图片下载地址发生了重定向，暂时无法读取。",
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &ImagePromptError{
			Code:        "image-http-error",
			Message:     fmt.Sprintf("Image download failed with HTTP %d", resp.StatusCode),
			UserMessage: fmt.Sprintf("图片下载失败（HTTP %d），请重新发送后再试。", resp.StatusCode),
		}
	}
	if resp.ContentLength > maxBytes {
		return nil, &ImagePromptError{
			Code:        "image-too-large",
			Message:     fmt.Sprintf("Image response declares %d bytes; the limit is %d", resp.ContentLength, maxBytes),
			UserMessage: ImageDownloadLimitMessage(maxBytes),
		}
	}

	limited := io.LimitReader(resp.Body, maxBytes+1)
	data, err := io.ReadAll(limited)
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, &ImagePromptError{
			Code:        "image-too-large",
			Message:     fmt.Sprintf("Image response exceeded %d bytes", maxBytes),
			UserMessage: ImageDownloadLimitMessage(maxBytes),
		}
	}
	return data, nil
}

func hostAllowed(hostname string, rules []string) bool {
	host := strings.ToLower(strings.TrimSuffix(hostname, "."))
	for _, rule := range rules {
		r := strings.ToLower(strings.TrimSpace(rule))
		if r == "" {
			continue
		}
		if host == r {
			return true
		}
		if strings.HasPrefix(r, ".") {
			bare := r[1:]
			if host == bare || strings.HasSuffix(host, r) {
				return true
			}
		}
	}
	return false
}

func fetchWeixinFileCiphertext(ctx context.Context, rawURL string, client HTTPDoer) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, context.Cause(ctx)
	}
	target, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := noRedirectDoer(client).Do(req)
	if err != nil {
		return nil, err
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &WeixinApiError{
			Code:    "file-download-failed",
			Message: formatHTTPMessage("微信文件下载失败", resp.StatusCode),
			Status:  resp.StatusCode,
		}
	}
	return io.ReadAll(resp.Body)
}

// ExtractWeixinImages 将下行消息中的图片项转换为按需下载并解密的图片引用列表。
func ExtractWeixinImages(msg *InboundMessage, client HTTPDoer) []ImageSource {
	if msg == nil || len(msg.ItemList) == 0 {
		return nil
	}
	doer := noRedirectDoer(client)
	var images []ImageSource
	for _, item := range msg.ItemList {
		imageItem := item.ImageItem
		if imageItem == nil {
			continue
		}
		captured := imageItem
		name := "image"
		if len(images) > 0 {
			name = fmt.Sprintf("image-%d", len(images)+1)
		}
		images = append(images, ImageSource{
			Name: name,
			Load: func(ctx context.Context, maxBytes int64) ([]byte, error) {
				if maxBytes <= 0 {
					maxBytes = DefaultMaxImageBytes
				}
				key, err := ParseWeixinImageAesKey(captured)
				if err != nil {
					return nil, err
				}
				downloadURL, err := WeixinImageDownloadURL(captured.Media)
				if err != nil {
					return nil, err
				}
				ciphertext, err := FetchImageBuffer(ctx, downloadURL, FetchImageOptions{
					HTTPClient:   doer,
					MaxBytes:     maxBytes + aes.BlockSize,
					AllowedHosts: []string{weixinCDNHost},
				})
				if err != nil {
					return nil, err
				}
				return DecryptWeixinImage(ciphertext, key)
			},
		})
	}
	return images
}

// ExtractWeixinFiles 将下行消息中的原生文件项转换为按需下载并解密的文件引用列表。
func ExtractWeixinFiles(msg *InboundMessage, client HTTPDoer) []FileSource {
	if msg == nil || len(msg.ItemList) == 0 {
		return nil
	}
	doer := noRedirectDoer(client)
	var files []FileSource
	for _, item := range msg.ItemList {
		fileItem := item.FileItem
		if fileItem == nil {
			continue
		}
		captured := fileItem
		fallback := "file"
		if len(files) > 0 {
			fallback = fmt.Sprintf("file-%d", len(files)+1)
		}
		name := DisplayFileName(captured.FileName, fallback)
		var size int64
		var hasSize bool
		if declared, ok := captured.Len.Float64(); ok && declared >= 0 {
			size = int64(declared)
			hasSize = true
		}
		files = append(files, FileSource{
			Name:    name,
			Size:    size,
			HasSize: hasSize,
			Load: func(ctx context.Context) ([]byte, error) {
				if ctx == nil {
					ctx = context.Background()
				}
				if err := ctx.Err(); err != nil {
					return nil, context.Cause(ctx)
				}
				key, err := ParseWeixinFileAesKey(captured)
				if err != nil {
					return nil, err
				}
				downloadURL, err := WeixinImageDownloadURL(captured.Media)
				if err != nil {
					return nil, err
				}
				ciphertext, err := fetchWeixinFileCiphertext(ctx, downloadURL, doer)
				if err != nil {
					return nil, err
				}
				if err := ctx.Err(); err != nil {
					return nil, context.Cause(ctx)
				}
				return DecryptWeixinImage(ciphertext, key)
			},
		})
	}
	return files
}

// DetectedImageMediaType 通过文件魔数识别图片实际格式（PNG、JPEG、GIF、WebP）。
func DetectedImageMediaType(data []byte) string {
	if len(data) >= 8 &&
		data[0] == 0x89 && data[1] == 0x50 && data[2] == 0x4e && data[3] == 0x47 &&
		data[4] == 0x0d && data[5] == 0x0a && data[6] == 0x1a && data[7] == 0x0a {
		return "image/png"
	}
	if len(data) >= 3 && data[0] == 0xff && data[1] == 0xd8 && data[2] == 0xff {
		return "image/jpeg"
	}
	if len(data) >= 6 {
		sig := string(data[:6])
		if sig == "GIF87a" || sig == "GIF89a" {
			return "image/gif"
		}
	}
	if len(data) >= 12 &&
		bytes.Equal(data[0:4], []byte("RIFF")) &&
		bytes.Equal(data[8:12], []byte("WEBP")) {
		return "image/webp"
	}
	return ""
}

// ValidateImagePayload 校验解密后的图片字节非空、未超限且属于受支持的图片魔数格式。
func ValidateImagePayload(data []byte, maxBytes int64) (string, error) {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxImageBytes
	}
	if len(data) == 0 {
		return "", &ImagePromptError{
			Code:        "invalid-image-data",
			Message:     "Image returned no data",
			UserMessage: "未能读取图片内容，请重新发送。",
		}
	}
	if int64(len(data)) > maxBytes {
		return "", &ImagePromptError{
			Code:        "image-too-large",
			Message:     fmt.Sprintf("Image contains %d bytes; the limit is %d", len(data), maxBytes),
			UserMessage: ImageDownloadLimitMessage(maxBytes),
		}
	}
	mediaType := DetectedImageMediaType(data)
	if mediaType == "" {
		return "", &ImagePromptError{
			Code:        "unsupported-image-type",
			Message:     "Image is not JPEG, PNG, GIF, or WebP",
			UserMessage: "暂不支持该图片格式，请发送 JPEG、PNG、WebP 或 GIF 图片。",
		}
	}
	return mediaType, nil
}

// DisplayFileName 清洗外部传入的展示文件名，剥离路径分隔符与控制字符。
func DisplayFileName(raw, fallback string) string {
	normalized := strings.ReplaceAll(raw, "\\", "/")
	parts := strings.Split(normalized, "/")
	base := parts[len(parts)-1]
	var b strings.Builder
	b.Grow(len(base))
	for _, r := range base {
		if r <= 0x1f || r == 0x7f {
			continue
		}
		b.WriteRune(r)
	}
	cleaned := strings.TrimSpace(b.String())
	if cleaned == "" || cleaned == "." || cleaned == ".." {
		return fallback
	}
	return cleaned
}

// StorageFileName 生成可安全落盘的附件文件名（加序号前缀、去除危险字符与前导点、限制长度）。
func StorageFileName(raw string, index int) string {
	display := DisplayFileName(raw, "file")
	var b strings.Builder
	for _, r := range display {
		if unicode.IsLetter(r) || unicode.IsNumber(r) || r == '.' || r == '_' || r == ' ' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	cleaned := strings.TrimLeft(b.String(), ".")
	cleaned = truncateRunes(cleaned, 160)
	if cleaned == "" {
		cleaned = "file"
	}
	return fmt.Sprintf("%02d-%s", index+1, cleaned)
}

// SafeImageName 清洗图片名称（剥离路径与控制字符并限制 255 字符）。
func SafeImageName(raw string) string {
	cleaned := DisplayFileName(raw, "")
	return truncateRunes(cleaned, 255)
}

// ImageStorageName 为落盘图片生成带正确扩展名的安全文件名。
func ImageStorageName(name, mediaType string, index int) string {
	ext, ok := imageFileExtensions[mediaType]
	if !ok {
		ext = ".img"
	}
	cleaned := SafeImageName(name)
	if cleaned != "" && imageExtPattern.MatchString(cleaned) {
		return cleaned
	}
	if cleaned == "" {
		cleaned = fmt.Sprintf("image-%d", index+1)
	}
	return cleaned + ext
}

// SafeOutboundFileName 清洗出站附件文件名，禁止携带路径分隔符或不可见格式字符。
func SafeOutboundFileName(raw string) string {
	normalized := strings.ReplaceAll(raw, "\\", "/")
	parts := strings.Split(normalized, "/")
	base := parts[len(parts)-1]
	var b strings.Builder
	b.Grow(len(base))
	for _, r := range base {
		if r <= 0x1f || r == 0x7f {
			b.WriteByte(' ')
			continue
		}
		if unicode.Is(unicode.Cf, r) {
			continue
		}
		b.WriteRune(r)
	}
	collapsed := strings.Join(strings.Fields(b.String()), " ")
	if collapsed == "" || collapsed == "." || collapsed == ".." {
		return "result.bin"
	}
	return truncateRunes(collapsed, 255)
}

// MediaTypeForFileName 根据文件扩展名返回标准 MIME 类型。
func MediaTypeForFileName(name string) string {
	ext := strings.ToLower(filepath.Ext(name))
	if mt, ok := mimeByExtension[ext]; ok {
		return mt
	}
	return "application/octet-stream"
}

// SafeAttachmentPath 在指定目录内为外部附件生成防越界的目标路径，禁止直接拼接外部文件名。
func SafeAttachmentPath(baseDir, externalName string, index int) (fullPath string, relPath string, err error) {
	if strings.TrimSpace(baseDir) == "" {
		return "", "", errors.New("attachment base directory is required")
	}
	absBase, err := filepath.Abs(baseDir)
	if err != nil {
		return "", "", err
	}
	safeName := StorageFileName(externalName, index)
	candidate := filepath.Join(absBase, safeName)
	absCandidate, err := filepath.Abs(candidate)
	if err != nil {
		return "", "", err
	}
	rel, err := filepath.Rel(absBase, absCandidate)
	if err != nil || rel == "" || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", "", errors.New("attachment path escaped base directory")
	}
	return absCandidate, rel, nil
}

func truncateRunes(s string, limit int) string {
	if limit <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= limit {
		return s
	}
	return string(runes[:limit])
}
