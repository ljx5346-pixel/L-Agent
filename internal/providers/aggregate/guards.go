// 推理可靠性防护守卫：思考死循环检测与零输出检测。
//
// 翻译/借鉴自 JetHub（MIT License, Copyright (c) 2026 Jet）的 zero-output-guard.ts
// 与 sse.ts 的 REASONING_LOOP 检测逻辑。
package aggregate

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/llm"
)

// ErrReasoningLoop 表示模型思考陷入病态重复，当前流已被中止。
var ErrReasoningLoop = errors.New("模型思考陷入重复循环（REASONING_LOOP），已中止当前响应")

// ErrZeroOutput 表示上游正常结束或因输出上限截断但既无可见文本也无工具调用。
var ErrZeroOutput = errors.New("上游未产出任何可见内容（零输出）")

// JetHub 用 10 分钟覆盖连续空响应的重试期，仅 auto 选路避开该目标。
const zeroOutputCooldown = 10 * time.Minute

// ReasoningLoopCode 是思考死循环的错误标识，与 JetHub REASONING_LOOP 对齐。
const ReasoningLoopCode = "REASONING_LOOP"

// 思考死循环检测器参数，缺省值与 JetHub 一致。
const (
	reasoningLoopWindowChars      = 3000
	reasoningLoopMaxDistinctRatio = 0.35
	reasoningLoopMinLines         = 40
	reasoningLoopMinLoopChars     = 2000
	reasoningLoopSliceChars       = 64
)

// reasoningLoopDetector 检测流式思考增量中的连续重复模式。
// 判据：尾部窗口内非空行去重率低于阈值且循环状态持续足够字符数。
type reasoningLoopDetector struct {
	// window 只保留尾部 windowChars 个字符，避免长思考流下反复拷贝全量文本。
	window   []rune
	observed int
	detected bool
	runStart int
	runChars int
}

// newReasoningLoopDetector 创建思考死循环检测器。
func newReasoningLoopDetector() *reasoningLoopDetector {
	return &reasoningLoopDetector{}
}

// observe 喂入一个思考增量；首次确认死循环时返回 true，之后恒返回 false。
func (d *reasoningLoopDetector) observe(delta string) bool {
	if d.detected || delta == "" {
		return false
	}
	runes := []rune(delta)
	for offset := 0; offset < len(runes); offset += reasoningLoopSliceChars {
		end := offset + reasoningLoopSliceChars
		if end > len(runes) {
			end = len(runes)
		}
		if d.feedPiece(runes[offset:end]) {
			return true
		}
	}
	return false
}

// feedPiece 喂入固定大小的字符片并推进状态机。
func (d *reasoningLoopDetector) feedPiece(piece []rune) bool {
	if len(piece) == 0 {
		return false
	}
	startPos := d.observed
	d.observed += len(piece)
	d.window = append(d.window, piece...)
	if len(d.window) > reasoningLoopWindowChars {
		d.window = append([]rune(nil), d.window[len(d.window)-reasoningLoopWindowChars:]...)
	}
	totalLines := 0
	distinct := make(map[string]struct{})
	for _, line := range strings.Split(string(d.window), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		totalLines++
		distinct[trimmed] = struct{}{}
	}
	looping := totalLines >= reasoningLoopMinLines &&
		float64(len(distinct))/float64(totalLines) < reasoningLoopMaxDistinctRatio
	if !looping {
		d.runStart = 0
		d.runChars = 0
		return false
	}
	if d.runChars == 0 {
		d.runStart = startPos
	}
	d.runChars += len(piece)
	if d.runChars < reasoningLoopMinLoopChars {
		return false
	}
	d.detected = true
	return true
}

// cutAt 返回命中时干净前缀的截断偏移。
func (d *reasoningLoopDetector) cutAt() int {
	if !d.detected {
		return 0
	}
	return d.runStart
}

// guardStream 包装一个上游流：检测思考死循环、统计可见输出并在零输出结束时记录路由追踪。
type guardStream struct {
	inner        llm.Stream
	detector     *reasoningLoopDetector
	sawOutput    bool
	onZeroOutput func()
	zeroRecorded bool
	closed       bool
}

// newGuardStream 创建带防护守卫的流包装器。
func newGuardStream(inner llm.Stream, onZeroOutput func()) *guardStream {
	return &guardStream{
		inner:        inner,
		detector:     newReasoningLoopDetector(),
		onZeroOutput: onZeroOutput,
	}
}

// trackOutput 记录事件是否为可见文本或工具调用；思考增量不算可见产出。
func (s *guardStream) trackOutput(ev llm.StreamEvent) {
	switch ev.Type {
	case llm.EventTextDelta:
		if ev.Text != "" {
			s.sawOutput = true
		}
	case llm.EventToolCallStart, llm.EventToolCallDelta:
		s.sawOutput = true
	}
}

// isZeroOutputFinish 判断结束原因是否属于「正常结束或输出上限截断」。
func isZeroOutputFinish(reason string) bool {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case "", "stop", "length", "max_tokens", "max-tokens":
		return true
	default:
		return false
	}
}

// zeroOutputError 记录一次零输出并构造带结束原因的识别错误。
func (s *guardStream) zeroOutputError(finishReason string) error {
	if !s.zeroRecorded {
		s.zeroRecorded = true
		if s.onZeroOutput != nil {
			s.onZeroOutput()
		}
	}
	reason := strings.TrimSpace(finishReason)
	if reason == "" {
		return ErrZeroOutput
	}
	return fmt.Errorf("%w（finish_reason=%s）", ErrZeroOutput, reason)
}

// Next 读取下一个事件；思考死循环命中或零输出结束时返回可识别错误。
func (s *guardStream) Next() (llm.StreamEvent, error) {
	for {
		ev, err := s.inner.Next()
		if err != nil {
			if errors.Is(err, io.EOF) && !s.sawOutput {
				return llm.StreamEvent{}, s.zeroOutputError("")
			}
			return ev, err
		}
		switch ev.Type {
		case llm.EventReasoningDelta:
			if s.detector.observe(ev.Text) {
				_ = s.inner.Close()
				return llm.StreamEvent{}, fmt.Errorf("%w: code=%s", ErrReasoningLoop, ReasoningLoopCode)
			}
		case llm.EventTextDelta, llm.EventToolCallStart, llm.EventToolCallDelta:
			s.trackOutput(ev)
		case llm.EventDone:
			if !s.sawOutput && isZeroOutputFinish(ev.FinishReason) {
				return llm.StreamEvent{}, s.zeroOutputError(ev.FinishReason)
			}
			return ev, nil
		default:
			s.trackOutput(ev)
		}
		return ev, nil
	}
}

// Close 关闭底层流。
func (s *guardStream) Close() error {
	if s.closed {
		return nil
	}
	s.closed = true
	return s.inner.Close()
}
