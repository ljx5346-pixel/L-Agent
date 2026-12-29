package tools

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/unicode"
)

const textEncodingSchema = `{"type":"string","enum":["auto","utf-8","gbk","gb18030","utf-16le","utf-16be"],"description":"默认按 BOM、UTF-8、GB18030 识别，旧文件可指定编码。"}`

func validateEncoding(name string) error {
	switch strings.ToLower(name) {
	case "", "auto", "utf-8", "gbk", "gb18030", "utf-16le", "utf-16be":
		return nil
	}
	return fmt.Errorf("不支持的文本编码 %q", name)
}

// UTF-16 必须先转码再按换行切分；无 BOM 的旧文件允许 grep 逐行判断，避免整文件载入。
type encodedText struct {
	io.Reader
	encoding string
}

func textReader(src io.Reader, name string) (encodedText, error) {
	if err := validateEncoding(name); err != nil {
		return encodedText{}, err
	}
	name = strings.ToLower(name)
	r := bufio.NewReaderSize(src, binarySniffBytes)
	head, _ := r.Peek(binarySniffBytes)
	for _, bom := range []struct{ prefix, encoding string }{{"\xef\xbb\xbf", "utf-8"}, {"\xff\xfe", "utf-16le"}, {"\xfe\xff", "utf-16be"}} {
		if (name == "" || name == "auto" || name == bom.encoding) && bytes.HasPrefix(head, []byte(bom.prefix)) {
			name = bom.encoding
			_, _ = r.Discard(len(bom.prefix))
			break
		}
	}
	if name == "utf-16le" || name == "utf-16be" {
		order := unicode.LittleEndian
		if name == "utf-16be" {
			order = unicode.BigEndian
		}
		return encodedText{unicode.UTF16(order, unicode.IgnoreBOM).NewDecoder().Reader(r), "utf-8"}, nil
	}
	if bytes.IndexByte(head, 0) >= 0 {
		return encodedText{}, fmt.Errorf("拒绝读取二进制文件")
	}
	return encodedText{r, name}, nil
}

func (r encodedText) decode(data []byte) (string, error) {
	if bytes.IndexByte(data, 0) >= 0 {
		return "", fmt.Errorf("拒绝读取二进制文件")
	}
	if r.encoding != "gbk" && r.encoding != "gb18030" && utf8.Valid(data) {
		return string(data), nil
	}
	if r.encoding == "utf-8" {
		return "", fmt.Errorf("无效的 UTF-8 文本")
	}
	codec := simplifiedchinese.GB18030
	if r.encoding == "gbk" {
		codec = simplifiedchinese.GBK
	}
	decoded, err := codec.NewDecoder().Bytes(data)
	// 解码器会用替换字符代替无效序列，禁止把损坏数据当作正常文本返回。
	if err != nil || bytes.Contains(decoded, []byte("�")) {
		return "", fmt.Errorf("二进制文件或编码无法识别，请检查 encoding")
	}
	return string(decoded), nil
}
