package session

import (
	"archive/zip"
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	// MaxAttachmentBytes 是单个会话附件允许的最大字节数（20 MiB）。
	MaxAttachmentBytes = 20 << 20

	maxZipUncompressedBytes uint64 = 100 << 20 // 100 MiB
	maxZipExpansionRatio    uint64 = 100
	maxZipEntries                  = 10000
	sniffPrefixLimit               = 8192
)

var (
	// ErrInvalidAttachmentID 表示附件 ID 或会话 ID 非法（仅允许字母、数字、横线与下划线）。
	ErrInvalidAttachmentID = errors.New("session: 非法附件或会话 ID")
	// ErrInvalidAttachmentName 表示附件文件名非法或包含双扩展名/伪装扩展名。
	ErrInvalidAttachmentName = errors.New("session: 非法附件文件名")
	// ErrEmptyAttachment 表示附件内容为空。
	ErrEmptyAttachment = errors.New("session: 附件内容不能为空")
	// ErrAttachmentTooLarge 表示附件体积超过 20 MiB 上限。
	ErrAttachmentTooLarge = errors.New("session: 附件大小超过 20 MiB 上限")
	// ErrUnsupportedAttachment 表示附件格式不受支持或被安全策略拒绝（如 SVG/HTML/XXE/Zip 炸弹）。
	ErrUnsupportedAttachment = errors.New("session: 不受支持的附件格式")
	// ErrPathTraversal 表示检测到路径穿越行为。
	ErrPathTraversal = errors.New("session: 检测到非法路径穿越")
)

var safeIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// Attachment 描述一条已落盘的会话附件元数据。
type Attachment struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	MediaType string `json:"media_type"`
	Size      int64  `json:"size"`
	IsImage   bool   `json:"is_image"`
	RelPath   string `json:"rel_path"`
}

// ValidateID 严格校验会话 ID 或附件 ID，仅允许字母、数字、横线与下划线。
func ValidateID(id string) error {
	if !safeIDPattern.MatchString(id) {
		return fmt.Errorf("%w: %q", ErrInvalidAttachmentID, id)
	}
	return nil
}

// AttachmentsDir 返回指定会话在默认会话目录下的 attachments 子目录。
func AttachmentsDir(sessionID string) string {
	return AttachmentsDirInDir(SessionsDir(), sessionID)
}

// AttachmentsDirInDir 返回指定会话在给定会话根目录下的 attachments 子目录。
func AttachmentsDirInDir(sessionsDir, sessionID string) string {
	return filepath.Join(sessionsDir, sessionID, "attachments")
}

// ResolveAttachmentPath 返回附件在默认会话目录下的安全绝对路径；路径非法时返回空串。
func ResolveAttachmentPath(sessionID string, att Attachment) string {
	return ResolveAttachmentPathInDir(SessionsDir(), sessionID, att)
}

// ResolveAttachmentPathInDir 返回附件在指定会话根目录下的安全绝对路径；路径非法时返回空串。
func ResolveAttachmentPathInDir(sessionsDir, sessionID string, att Attachment) string {
	if strings.TrimSpace(att.RelPath) != "" {
		target, err := resolveSafeRelPath(sessionsDir, att.RelPath)
		if err == nil {
			return target
		}
	}
	if ValidateID(sessionID) == nil && ValidateID(att.ID) == nil {
		target, err := resolveSafeIDPath(sessionsDir, sessionID, att.ID)
		if err == nil {
			return target
		}
	}
	return ""
}

// SaveAttachmentFromBytes 校验原始字节并在默认会话目录中落盘附件。
func SaveAttachmentFromBytes(sessionID, name, claimedMediaType string, data []byte) (Attachment, error) {
	return SaveAttachmentFromBytesInDir(SessionsDir(), sessionID, name, claimedMediaType, data)
}

// SaveAttachmentFromBytesInDir 校验原始字节并在指定会话根目录中落盘附件。
func SaveAttachmentFromBytesInDir(sessionsDir, sessionID, name, claimedMediaType string, data []byte) (Attachment, error) {
	if err := ValidateID(sessionID); err != nil {
		return Attachment{}, err
	}
	inspected, cleanName, err := inspectAttachment(name, claimedMediaType, data)
	if err != nil {
		return Attachment{}, err
	}

	attID, err := newAttachmentID()
	if err != nil {
		return Attachment{}, err
	}

	attDir := AttachmentsDirInDir(sessionsDir, sessionID)
	if err := os.MkdirAll(attDir, 0o700); err != nil {
		return Attachment{}, fmt.Errorf("session: 创建附件目录失败: %w", err)
	}

	targetPath, err := resolveSafeIDPath(sessionsDir, sessionID, attID)
	if err != nil {
		return Attachment{}, err
	}

	f, err := os.OpenFile(targetPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return Attachment{}, fmt.Errorf("session: 创建附件文件失败: %w", err)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(targetPath)
		return Attachment{}, fmt.Errorf("session: 写入附件文件失败: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(targetPath)
		return Attachment{}, fmt.Errorf("session: 刷新附件文件失败: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(targetPath)
		return Attachment{}, fmt.Errorf("session: 关闭附件文件失败: %w", err)
	}

	relPath := filepath.ToSlash(filepath.Join(sessionID, "attachments", attID))
	return Attachment{
		ID:        attID,
		Name:      cleanName,
		MediaType: inspected.mediaType,
		Size:      int64(len(data)),
		IsImage:   inspected.isImage,
		RelPath:   relPath,
	}, nil
}

// SaveAttachmentFromBase64 解码 base64（支持纯 base64 与 data:*;base64,*）并校验落盘。
func SaveAttachmentFromBase64(sessionID, name, claimedMediaType, dataBase64 string) (Attachment, error) {
	return SaveAttachmentFromBase64InDir(SessionsDir(), sessionID, name, claimedMediaType, dataBase64)
}

// SaveAttachmentFromBase64InDir 解码 base64 并在指定会话根目录中校验落盘。
func SaveAttachmentFromBase64InDir(sessionsDir, sessionID, name, claimedMediaType, dataBase64 string) (Attachment, error) {
	raw := strings.TrimSpace(dataBase64)
	if raw == "" {
		return Attachment{}, ErrEmptyAttachment
	}
	if strings.HasPrefix(strings.ToLower(raw), "data:") {
		dataMIME, payload, ok := parseBase64DataURL(raw)
		if !ok {
			return Attachment{}, fmt.Errorf("%w: 非法 data URL", ErrUnsupportedAttachment)
		}
		if isForbiddenMIME(dataMIME) {
			return Attachment{}, fmt.Errorf("%w: 拒绝 %s", ErrUnsupportedAttachment, dataMIME)
		}
		if strings.TrimSpace(claimedMediaType) == "" {
			claimedMediaType = dataMIME
		}
		raw = payload
	}

	raw = stripBase64Whitespace(raw)
	if raw == "" {
		return Attachment{}, ErrEmptyAttachment
	}
	if base64.StdEncoding.DecodedLen(len(raw)) > MaxAttachmentBytes+4 {
		return Attachment{}, ErrAttachmentTooLarge
	}

	decoded, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		return Attachment{}, fmt.Errorf("%w: base64 解码失败: %v", ErrUnsupportedAttachment, err)
	}
	return SaveAttachmentFromBytesInDir(sessionsDir, sessionID, name, claimedMediaType, decoded)
}

// SaveAttachmentFromPath 从本地文件路径读取字节并校验落盘。
func SaveAttachmentFromPath(sessionID, name, claimedMediaType, srcPath string) (Attachment, error) {
	return SaveAttachmentFromPathInDir(SessionsDir(), sessionID, name, claimedMediaType, srcPath)
}

// SaveAttachmentFromPathInDir 从本地文件路径读取字节并在指定会话根目录中校验落盘。
func SaveAttachmentFromPathInDir(sessionsDir, sessionID, name, claimedMediaType, srcPath string) (Attachment, error) {
	cleanSrc := strings.TrimSpace(srcPath)
	if cleanSrc == "" {
		return Attachment{}, fmt.Errorf("%w: 文件路径不能为空", ErrInvalidAttachmentName)
	}
	if strings.ContainsRune(cleanSrc, 0) {
		return Attachment{}, fmt.Errorf("%w: 文件路径包含非法空字符", ErrPathTraversal)
	}
	cleanSrc = filepath.Clean(cleanSrc)

	f, err := os.Open(cleanSrc)
	if err != nil {
		return Attachment{}, fmt.Errorf("session: 打开附件源文件失败: %w", err)
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return Attachment{}, fmt.Errorf("session: 读取附件源文件状态失败: %w", err)
	}
	if !info.Mode().IsRegular() {
		return Attachment{}, fmt.Errorf("%w: 只支持普通文件", ErrUnsupportedAttachment)
	}
	if info.Size() == 0 {
		return Attachment{}, ErrEmptyAttachment
	}
	if info.Size() > MaxAttachmentBytes {
		return Attachment{}, ErrAttachmentTooLarge
	}

	data, err := io.ReadAll(io.LimitReader(f, MaxAttachmentBytes+1))
	if err != nil {
		return Attachment{}, fmt.Errorf("session: 读取附件源文件失败: %w", err)
	}
	if len(data) > MaxAttachmentBytes {
		return Attachment{}, ErrAttachmentTooLarge
	}

	if name == "" {
		name = filepath.Base(cleanSrc)
	}
	return SaveAttachmentFromBytesInDir(sessionsDir, sessionID, name, claimedMediaType, data)
}

// ReadAttachment 从默认会话目录读取附件字节及其真实 MediaType。
func ReadAttachment(sessionID, attachmentID string) ([]byte, string, error) {
	return ReadAttachmentInDir(SessionsDir(), sessionID, attachmentID)
}

// ReadAttachmentInDir 从指定会话根目录读取附件字节及其真实 MediaType。
func ReadAttachmentInDir(sessionsDir, sessionID, attachmentID string) ([]byte, string, error) {
	target, err := resolveSafeIDPath(sessionsDir, sessionID, attachmentID)
	if err != nil {
		return nil, "", err
	}
	return readAndSniffAttachmentFile(target)
}

// ReadAttachmentByRelPath 按相对路径从默认会话目录读取附件字节及其真实 MediaType。
func ReadAttachmentByRelPath(relPath string) ([]byte, string, error) {
	return ReadAttachmentByRelPathInDir(SessionsDir(), relPath)
}

// ReadAttachmentByRelPathInDir 按相对路径从指定会话根目录读取附件字节及其真实 MediaType。
func ReadAttachmentByRelPathInDir(sessionsDir, relPath string) ([]byte, string, error) {
	target, err := resolveSafeRelPath(sessionsDir, relPath)
	if err != nil {
		return nil, "", err
	}
	return readAndSniffAttachmentFile(target)
}

func readAndSniffAttachmentFile(target string) ([]byte, string, error) {
	info, err := os.Lstat(target)
	if err != nil {
		return nil, "", err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, "", fmt.Errorf("%w: 非法附件文件类型", ErrPathTraversal)
	}
	if info.Size() == 0 {
		return nil, "", ErrEmptyAttachment
	}
	if info.Size() > MaxAttachmentBytes {
		return nil, "", ErrAttachmentTooLarge
	}

	f, err := os.Open(target)
	if err != nil {
		return nil, "", err
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, MaxAttachmentBytes+1))
	if err != nil {
		return nil, "", err
	}
	if len(data) == 0 {
		return nil, "", ErrEmptyAttachment
	}
	if len(data) > MaxAttachmentBytes {
		return nil, "", ErrAttachmentTooLarge
	}

	inspected, err := inspectPayloadBytes(data, "")
	if err != nil {
		return nil, "", err
	}
	return data, inspected.mediaType, nil
}

type inspectedAttachment struct {
	mediaType string
	isImage   bool
}

func inspectAttachment(rawName, claimedMediaType string, data []byte) (inspectedAttachment, string, error) {
	if len(data) == 0 {
		return inspectedAttachment{}, "", ErrEmptyAttachment
	}
	if len(data) > MaxAttachmentBytes {
		return inspectedAttachment{}, "", ErrAttachmentTooLarge
	}

	if claimed := normalizeMIME(claimedMediaType); claimed != "" {
		if isForbiddenMIME(claimed) {
			return inspectedAttachment{}, "", fmt.Errorf("%w: 拒绝 %s", ErrUnsupportedAttachment, claimed)
		}
	}

	hasExplicitName := rawName != ""
	var cleanName, ext string
	if hasExplicitName {
		var err error
		cleanName, ext, err = validateAttachmentName(rawName)
		if err != nil {
			return inspectedAttachment{}, "", err
		}
	}

	inspected, err := inspectPayloadBytes(data, ext)
	if err != nil {
		return inspectedAttachment{}, "", err
	}

	if claimed := normalizeMIME(claimedMediaType); claimed != "" && strings.HasPrefix(claimed, "image/") {
		if !inspected.isImage {
			return inspectedAttachment{}, "", fmt.Errorf("%w: 声明为图片 %s 但文件内容不是受支持的图片格式", ErrUnsupportedAttachment, claimed)
		}
		if normalizeImageMIME(claimed) != inspected.mediaType {
			return inspectedAttachment{}, "", fmt.Errorf("%w: 声明类型 %s 与真实格式 %s 不符", ErrUnsupportedAttachment, claimed, inspected.mediaType)
		}
	}

	if !hasExplicitName {
		cleanName = defaultNameForType(inspected)
	}
	return inspected, cleanName, nil
}

func inspectPayloadBytes(data []byte, ext string) (inspectedAttachment, error) {
	if len(data) == 0 {
		return inspectedAttachment{}, ErrEmptyAttachment
	}
	if len(data) > MaxAttachmentBytes {
		return inspectedAttachment{}, ErrAttachmentTooLarge
	}

	if hasSVGOrHTMLOrXXE(data) {
		return inspectedAttachment{}, fmt.Errorf("%w: 拒绝 SVG/HTML 或不安全的 XML 载荷", ErrUnsupportedAttachment)
	}
	if isExecutableMagic(data) {
		return inspectedAttachment{}, fmt.Errorf("%w: 拒绝可执行二进制载荷", ErrUnsupportedAttachment)
	}

	sniffed := normalizeMIME(http.DetectContentType(data))
	if isForbiddenMIME(sniffed) {
		return inspectedAttachment{}, fmt.Errorf("%w: 拒绝 %s", ErrUnsupportedAttachment, sniffed)
	}

	imageMIME, isImage := detectAllowedImageMIME(data)
	if isImage {
		// 禁止将非图片扩展名或其它图片扩展名伪装为目标图片。
		if ext != "" {
			expectedExtMIME, knownImgExt := allowedImageExtToMIME[ext]
			if !knownImgExt || expectedExtMIME != imageMIME {
				return inspectedAttachment{}, fmt.Errorf("%w: 扩展名 %s 与真实图片格式 %s 不匹配", ErrInvalidAttachmentName, ext, imageMIME)
			}
		}
		return inspectedAttachment{mediaType: imageMIME, isImage: true}, nil
	}

	// 非图片内容禁止伪装为任何图片扩展名。
	if isAnyImageExt(ext) {
		return inspectedAttachment{}, fmt.Errorf("%w: 扩展名 %s 与真实内容类型 %s 不符（伪装扩展名）", ErrInvalidAttachmentName, ext, sniffed)
	}

	// PDF 必须具备 %PDF- 魔数头。
	if ext == ".pdf" && !bytes.HasPrefix(data, []byte("%PDF-")) {
		return inspectedAttachment{}, fmt.Errorf("%w: .pdf 文件缺少有效 PDF 文件头", ErrInvalidAttachmentName)
	}

	// ZIP 载荷（含 .zip 扩展名及 OOXML 压缩包）检查格式与解压膨胀比，防范 zip 炸弹。
	isZipHeader := len(data) >= 4 && (bytes.HasPrefix(data, []byte("PK\x03\x04")) || bytes.HasPrefix(data, []byte("PK\x05\x06")))
	if ext == ".zip" || isZipHeader {
		if err := validateZipSafety(data); err != nil {
			return inspectedAttachment{}, err
		}
		if ext == ".zip" {
			return inspectedAttachment{mediaType: "application/zip", isImage: false}, nil
		}
	}

	mediaType := refineNonImageMIME(sniffed, ext, data)
	return inspectedAttachment{mediaType: mediaType, isImage: false}, nil
}

var allowedImageExtToMIME = map[string]string{
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".webp": "image/webp",
	".gif":  "image/gif",
}

var forbiddenFinalExts = map[string]struct{}{
	".svg": {}, ".svgz": {},
	".html": {}, ".htm": {}, ".xhtml": {}, ".shtml": {}, ".mht": {}, ".mhtml": {}, ".hta": {},
	".exe": {}, ".dll": {}, ".bat": {}, ".cmd": {}, ".com": {}, ".scr": {}, ".pif": {},
	".msi": {}, ".msp": {}, ".vbs": {}, ".vbe": {}, ".jse": {}, ".wsf": {}, ".wsh": {},
	".cpl": {}, ".reg": {}, ".lnk": {}, ".inf": {}, ".url": {},
}

var doubleExtSegments = map[string]struct{}{
	".svg": {}, ".svgz": {},
	".html": {}, ".htm": {}, ".xhtml": {}, ".shtml": {}, ".mht": {}, ".mhtml": {}, ".hta": {},
	".exe": {}, ".dll": {}, ".bat": {}, ".cmd": {}, ".com": {}, ".scr": {}, ".pif": {},
	".msi": {}, ".msp": {}, ".vbs": {}, ".vbe": {}, ".js": {}, ".jse": {}, ".wsf": {}, ".wsh": {},
	".ps1": {}, ".psm1": {}, ".psd1": {}, ".sh": {}, ".bash": {}, ".zsh": {},
	".php": {}, ".phtml": {}, ".asp": {}, ".aspx": {}, ".jsp": {}, ".jspx": {}, ".cgi": {},
	".py": {}, ".rb": {}, ".pl": {}, ".jar": {}, ".cpl": {}, ".reg": {}, ".lnk": {},
	".png": {}, ".jpg": {}, ".jpeg": {}, ".gif": {}, ".webp": {}, ".bmp": {}, ".ico": {}, ".tif": {}, ".tiff": {}, ".avif": {},
	".pdf": {}, ".txt": {}, ".csv": {}, ".xml": {}, ".xsl": {}, ".xslt": {},
	".zip": {}, ".rar": {}, ".7z": {}, ".gz": {}, ".bz2": {}, ".xz": {},
}

func validateAttachmentName(rawName string) (string, string, error) {
	if strings.ContainsRune(rawName, 0) {
		return "", "", fmt.Errorf("%w: 文件名包含空字符", ErrPathTraversal)
	}
	if strings.ContainsAny(rawName, `/\`) {
		return "", "", fmt.Errorf("%w: 文件名不得包含路径分隔符", ErrPathTraversal)
	}
	clean := strings.TrimSpace(rawName)
	if clean == "" || clean == "." || clean == ".." || strings.Contains(clean, "..") {
		return "", "", fmt.Errorf("%w: %q", ErrInvalidAttachmentName, rawName)
	}

	ext := strings.ToLower(filepath.Ext(clean))
	if _, forbidden := forbiddenFinalExts[ext]; forbidden {
		return "", "", fmt.Errorf("%w: 禁止扩展名 %s", ErrUnsupportedAttachment, ext)
	}

	if ext != "" {
		stem := strings.TrimSuffix(clean, filepath.Ext(clean))
		if prevExt := strings.ToLower(filepath.Ext(stem)); prevExt != "" {
			if _, isDouble := doubleExtSegments[prevExt]; isDouble {
				return "", "", fmt.Errorf("%w: 禁止双扩展名 %s%s", ErrInvalidAttachmentName, prevExt, ext)
			}
		}
	}
	return clean, ext, nil
}

func detectAllowedImageMIME(data []byte) (string, bool) {
	var magicMIME string
	switch {
	case len(data) >= 8 && bytes.HasPrefix(data, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}):
		magicMIME = "image/png"
	case len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF:
		magicMIME = "image/jpeg"
	case len(data) >= 6 && (bytes.HasPrefix(data, []byte("GIF87a")) || bytes.HasPrefix(data, []byte("GIF89a"))):
		magicMIME = "image/gif"
	case len(data) >= 12 && bytes.Equal(data[0:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WEBP")):
		magicMIME = "image/webp"
	default:
		return "", false
	}

	sniffed := normalizeMIME(http.DetectContentType(data))
	if sniffed != magicMIME {
		return "", false
	}
	return magicMIME, true
}

func isAnyImageExt(ext string) bool {
	if _, ok := allowedImageExtToMIME[ext]; ok {
		return true
	}
	switch ext {
	case ".bmp", ".ico", ".tif", ".tiff", ".avif", ".heic", ".heif", ".svg", ".svgz":
		return true
	default:
		return false
	}
}

func hasSVGOrHTMLOrXXE(data []byte) bool {
	head := data
	if len(head) > sniffPrefixLimit {
		head = head[:sniffPrefixLimit]
	}
	head = bytes.TrimPrefix(head, []byte{0xEF, 0xBB, 0xBF})
	lower := strings.ToLower(strings.TrimSpace(string(head)))
	if lower == "" {
		return false
	}

	// 检测 SVG 标签或命名空间。
	if strings.Contains(lower, "http://www.w3.org/2000/svg") || hasTagPrefix(lower, "<svg") {
		return true
	}

	// 检测 HTML 载荷标签。
	for _, marker := range []string{
		"<!doctype html",
		"<html",
		"<head",
		"<body",
		"<script",
		"<iframe",
		"<object",
		"<embed",
		"<frameset",
		"<applet",
	} {
		if hasTagPrefix(lower, marker) {
			return true
		}
	}

	// 检测 XML 外部实体注入（XXE）。
	if strings.Contains(lower, "<!entity") {
		return true
	}
	if strings.Contains(lower, "<!doctype") &&
		(strings.Contains(lower, " system ") || strings.Contains(lower, " public ") ||
			strings.Contains(lower, "system\"") || strings.Contains(lower, "system'") ||
			strings.Contains(lower, "public\"") || strings.Contains(lower, "public'")) {
		return true
	}
	return false
}

func hasTagPrefix(lower, tag string) bool {
	idx := strings.Index(lower, tag)
	if idx < 0 {
		return false
	}
	end := idx + len(tag)
	if end >= len(lower) {
		return true
	}
	switch lower[end] {
	case ' ', '\t', '\r', '\n', '>', '/':
		return true
	default:
		return false
	}
}

func isExecutableMagic(data []byte) bool {
	// PE (MZ) / ELF / Mach-O
	if len(data) >= 2 && data[0] == 'M' && data[1] == 'Z' {
		return true
	}
	if len(data) >= 4 && bytes.HasPrefix(data, []byte{0x7F, 'E', 'L', 'F'}) {
		return true
	}
	if len(data) >= 4 {
		switch {
		case bytes.Equal(data[:4], []byte{0xFE, 0xED, 0xFA, 0xCE}),
			bytes.Equal(data[:4], []byte{0xFE, 0xED, 0xFA, 0xCF}),
			bytes.Equal(data[:4], []byte{0xCE, 0xFA, 0xED, 0xFE}),
			bytes.Equal(data[:4], []byte{0xCF, 0xFA, 0xED, 0xFE}):
			return true
		}
	}
	return false
}

func validateZipSafety(data []byte) error {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return fmt.Errorf("%w: 非法压缩包格式: %v", ErrUnsupportedAttachment, err)
	}
	if len(zr.File) > maxZipEntries {
		return fmt.Errorf("%w: 压缩包条目数超出上限", ErrUnsupportedAttachment)
	}

	var totalUncompressed uint64
	var totalCompressed uint64
	for _, f := range zr.File {
		if f.UncompressedSize64 > maxZipUncompressedBytes || totalUncompressed > maxZipUncompressedBytes-f.UncompressedSize64 {
			return fmt.Errorf("%w: 压缩包解压体积超过上限（防范 zip 炸弹）", ErrUnsupportedAttachment)
		}
		totalUncompressed += f.UncompressedSize64
		if f.CompressedSize64 <= ^uint64(0)-totalCompressed {
			totalCompressed += f.CompressedSize64
		}
	}

	compressedBase := totalCompressed
	if compressedBase == 0 {
		compressedBase = uint64(len(data))
	}
	if compressedBase > 0 && totalUncompressed/compressedBase > maxZipExpansionRatio {
		return fmt.Errorf("%w: 压缩包膨胀比超过 %d:1 上限（防范 zip 炸弹）", ErrUnsupportedAttachment, maxZipExpansionRatio)
	}
	return nil
}

func refineNonImageMIME(sniffed, ext string, data []byte) string {
	if sniffed == "text/plain" {
		switch ext {
		case ".json":
			if json.Valid(data) {
				return "application/json"
			}
		case ".md", ".markdown":
			return "text/markdown"
		case ".csv":
			return "text/csv"
		}
	}
	if sniffed == "" {
		return "application/octet-stream"
	}
	return sniffed
}

func isForbiddenMIME(mime string) bool {
	switch normalizeMIME(mime) {
	case "image/svg+xml", "text/html", "application/xhtml+xml":
		return true
	default:
		return false
	}
}

func normalizeMIME(mime string) string {
	s := strings.ToLower(strings.TrimSpace(mime))
	if idx := strings.IndexByte(s, ';'); idx >= 0 {
		s = strings.TrimSpace(s[:idx])
	}
	return s
}

func normalizeImageMIME(mime string) string {
	m := normalizeMIME(mime)
	if m == "image/jpg" {
		return "image/jpeg"
	}
	return m
}

func defaultNameForType(inspected inspectedAttachment) string {
	switch inspected.mediaType {
	case "image/png":
		return "attachment.png"
	case "image/jpeg":
		return "attachment.jpg"
	case "image/webp":
		return "attachment.webp"
	case "image/gif":
		return "attachment.gif"
	case "application/pdf":
		return "attachment.pdf"
	case "application/json":
		return "attachment.json"
	default:
		if strings.HasPrefix(inspected.mediaType, "text/") {
			return "attachment.txt"
		}
		return "attachment.bin"
	}
}

func parseBase64DataURL(raw string) (string, string, bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(raw), "data:")
	if !ok {
		return "", "", false
	}
	header, payload, found := strings.Cut(rest, ",")
	if !found {
		return "", "", false
	}
	if !strings.Contains(strings.ToLower(header), ";base64") {
		return "", "", false
	}
	mime := header
	if idx := strings.IndexByte(header, ';'); idx >= 0 {
		mime = header[:idx]
	}
	mime = normalizeMIME(mime)
	if mime == "" {
		mime = "application/octet-stream"
	}
	return mime, payload, true
}

func stripBase64Whitespace(s string) string {
	if !strings.ContainsAny(s, " \t\r\n") {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case ' ', '\t', '\r', '\n':
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

func resolveSafeIDPath(sessionsDir, sessionID, attachmentID string) (string, error) {
	if err := ValidateID(sessionID); err != nil {
		return "", err
	}
	if err := ValidateID(attachmentID); err != nil {
		return "", err
	}
	attDir := AttachmentsDirInDir(sessionsDir, sessionID)
	target := filepath.Join(attDir, attachmentID)
	if err := ensureWithinDir(attDir, target); err != nil {
		return "", err
	}
	return target, nil
}

func resolveSafeRelPath(sessionsDir, relPath string) (string, error) {
	clean := strings.TrimSpace(relPath)
	if clean == "" || strings.ContainsRune(clean, 0) || strings.Contains(clean, `\`) {
		return "", fmt.Errorf("%w: 非法相对路径", ErrPathTraversal)
	}
	if strings.HasPrefix(clean, "/") {
		return "", fmt.Errorf("%w: 不允许绝对路径", ErrPathTraversal)
	}
	parts := strings.Split(clean, "/")
	if len(parts) != 3 || parts[1] != "attachments" {
		return "", fmt.Errorf("%w: 非法附件相对路径结构", ErrPathTraversal)
	}
	return resolveSafeIDPath(sessionsDir, parts[0], parts[2])
}

func ensureWithinDir(baseDir, targetPath string) error {
	absBase, err := filepath.Abs(baseDir)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrPathTraversal, err)
	}
	absTarget, err := filepath.Abs(targetPath)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrPathTraversal, err)
	}
	rel, err := filepath.Rel(absBase, absTarget)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrPathTraversal, err)
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("%w: 目标路径越界", ErrPathTraversal)
	}
	return nil
}

func newAttachmentID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("session: 生成附件 ID 失败: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}
