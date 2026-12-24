package term

// outputChunk 是带单调递增序号的一段原始终端输出。
type outputChunk struct {
	seq  int64
	data []byte
}

// ringBuffer 按字节容量上限保留最近的输出片段，支持按序号增量读取历史回放。
// 调用方负责并发同步。
type ringBuffer struct {
	capacity   int
	chunks     []outputChunk
	head       int
	totalBytes int
	lastSeq    int64
}

// newRingBuffer 创建指定字节容量的环形输出缓冲；capacity 非正数时回退 DefaultScrollbackBytes。
func newRingBuffer(capacity int) *ringBuffer {
	if capacity <= 0 {
		capacity = DefaultScrollbackBytes
	}
	return &ringBuffer{capacity: capacity}
}

// append 写入一段新输出并分配递增 Seq，超出容量时淘汰最旧字节。
func (b *ringBuffer) append(p []byte) int64 {
	b.lastSeq++
	seq := b.lastSeq
	if len(p) == 0 {
		return seq
	}

	if len(p) >= b.capacity {
		// 单块输出已超过或等于缓冲上限，仅保留尾部 capacity 字节。
		tail := trimLeadingUTF8Continuation(p[len(p)-b.capacity:])
		copied := make([]byte, len(tail))
		copy(copied, tail)
		clear(b.chunks)
		b.chunks = append(b.chunks[:0], outputChunk{seq: seq, data: copied})
		b.head = 0
		b.totalBytes = len(copied)
		return seq
	}

	copied := make([]byte, len(p))
	copy(copied, p)
	b.chunks = append(b.chunks, outputChunk{seq: seq, data: copied})
	b.totalBytes += len(copied)
	b.evict()
	return seq
}

// evict 按 FIFO 淘汰最旧字节直到 totalBytes 不超过容量上限。
func (b *ringBuffer) evict() {
	for b.totalBytes > b.capacity && b.head < len(b.chunks) {
		overflow := b.totalBytes - b.capacity
		first := &b.chunks[b.head]
		if len(first.data) <= overflow {
			b.totalBytes -= len(first.data)
			first.data = nil
			b.head++
			continue
		}
		trimmed := trimLeadingUTF8Continuation(first.data[overflow:])
		b.totalBytes -= len(first.data) - len(trimmed)
		// 仅保留剩余尾部副本，避免被截断的大块底层数组长期滞留内存。
		next := make([]byte, len(trimmed))
		copy(next, trimmed)
		first.data = next
	}
	if b.head > 0 && (b.head >= len(b.chunks) || b.head >= 64 || b.head*2 >= len(b.chunks)) {
		n := copy(b.chunks, b.chunks[b.head:])
		clear(b.chunks[n:])
		b.chunks = b.chunks[:n]
		b.head = 0
	}
}

// read 返回序号大于 afterSeq 的输出字节拼接结果及当前最大序号。
// afterSeq <= 0 时返回缓冲内全部保留的输出。
func (b *ringBuffer) read(afterSeq int64) ([]byte, int64) {
	if afterSeq >= b.lastSeq || b.totalBytes == 0 {
		return nil, b.lastSeq
	}
	size := 0
	start := b.head
	for i := b.head; i < len(b.chunks); i++ {
		if b.chunks[i].seq > afterSeq {
			start = i
			for j := i; j < len(b.chunks); j++ {
				size += len(b.chunks[j].data)
			}
			break
		}
	}
	if size == 0 {
		return nil, b.lastSeq
	}
	out := make([]byte, 0, size)
	for i := start; i < len(b.chunks); i++ {
		out = append(out, b.chunks[i].data...)
	}
	return out, b.lastSeq
}

// clear 清空已缓冲的历史输出，保留单调递增的 lastSeq 以避免重启后客户端序号倒退。
func (b *ringBuffer) clear() {
	clear(b.chunks)
	b.chunks = b.chunks[:0]
	b.head = 0
	b.totalBytes = 0
}

// trimLeadingUTF8Continuation 跳过被截断在首部的孤立 UTF-8 续字节（10xxxxxx），
// 防止回放开头出现半个多字节字符。
func trimLeadingUTF8Continuation(p []byte) []byte {
	skipped := 0
	for len(p) > 0 && skipped < 3 && (p[0]&0xC0) == 0x80 {
		p = p[1:]
		skipped++
	}
	return p
}
