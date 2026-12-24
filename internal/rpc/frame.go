package rpc

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
)

// MaxFrameSize 是单条 NDJSON 帧的最大字节数（16 MiB，按 M0 技术方案表 5-1）。
const MaxFrameSize = 16 << 20

// ErrFrameTooLarge 表示接收或发送的单条消息超出 MaxFrameSize，调用方应断开连接。
var ErrFrameTooLarge = errors.New("rpc: frame exceeds 16 MiB limit")

type frameReader struct {
	br *bufio.Reader
}

func newFrameReader(r io.Reader) *frameReader {
	return &frameReader{br: bufio.NewReaderSize(r, 64*1024)}
}

// ReadFrame 读取一条以 '\n' 结尾的 NDJSON 帧（不含换行符），返回的切片归调用方独占。
func (r *frameReader) ReadFrame() ([]byte, error) {
	var buf []byte
	for {
		frag, err := r.br.ReadSlice('\n')
		if err == bufio.ErrBufferFull {
			// 允许末尾尚未读到的 \r\n 占最多 2 字节，超过则立即拒绝，避免无上限分配内存。
			if len(buf)+len(frag) > MaxFrameSize+2 {
				return nil, ErrFrameTooLarge
			}
			buf = append(buf, frag...)
			continue
		}
		if err != nil {
			if err == io.EOF && (len(buf) > 0 || len(frag) > 0) {
				return nil, io.ErrUnexpectedEOF
			}
			return nil, err
		}

		line := trimLineEnding(frag)
		if len(buf) == 0 {
			if len(line) > MaxFrameSize {
				return nil, ErrFrameTooLarge
			}
			out := make([]byte, len(line))
			copy(out, line)
			return out, nil
		}

		buf = append(buf, frag...)
		buf = trimLineEnding(buf)
		if len(buf) > MaxFrameSize {
			return nil, ErrFrameTooLarge
		}
		return buf, nil
	}
}

func trimLineEnding(b []byte) []byte {
	if n := len(b); n > 0 && b[n-1] == '\n' {
		b = b[:n-1]
	}
	if n := len(b); n > 0 && b[n-1] == '\r' {
		b = b[:n-1]
	}
	return b
}

// writeFrame 把 v 编码为单行 JSON 并追加 '\n' 写入 w；调用方须自行保证并发写互斥。
func writeFrame(w io.Writer, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(data) > MaxFrameSize {
		return ErrFrameTooLarge
	}
	data = append(data, '\n')
	_, err = w.Write(data)
	return err
}
