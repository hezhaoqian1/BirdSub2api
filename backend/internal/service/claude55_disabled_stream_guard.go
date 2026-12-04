package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/tidwall/gjson"
)

// Claude 5.5 无法真正关闭 thinking：thinking.type=disabled 会被
// adaptThinkingToClaude55 降级为 adaptive+low（sonnet 为 between_tools+low）。
// 部分透传上游并不认 output_config.effort，会把 max_tokens 预算全部花在思考上，
// 最终 200 + stop_reason=max_tokens + 0 正文。客户付了钱却拿不到内容。
//
// disabledThinkingStreamGuard 在降级请求上缓冲流的开头：直到出现第一段
// text/tool_use 内容才把缓冲回放给客户端。若整条流没有任何正文（或等待首个
// 正文超时），客户端一个字节都还没收到，Forward 层可以安全地换号重试，
// 而不是把空响应计费给客户。
const (
	// 缓冲上限：超出后放弃保护、回放缓冲并照常转发，避免异常上游撑爆内存。
	disabledThinkingGuardBufferLimit = 4 << 20
	// 默认等待首个正文输出的时间；一旦超出就没有必要继续等这条上游。
	defaultDisabledThinkingFirstTextTimeout = 60 * time.Second
)

type disabledThinkingStreamGuard struct {
	active    bool
	committed bool
	overflow  bool
	buffered  [][]byte
	bufBytes  int
	timer     *time.Timer
}

// newDisabledThinkingStreamGuard returns an inert guard unless the client
// explicitly asked thinking.type=disabled and the guard has not been disabled
// by configuration.
func newDisabledThinkingStreamGuard(ctx context.Context, cfg *config.Config) *disabledThinkingStreamGuard {
	g := &disabledThinkingStreamGuard{}
	if !RequestThinkingDisabled(ctx) || cfg == nil {
		return g
	}
	if cfg.Gateway.ClaudeDisabledThinkingStreamGuardDisabled {
		return g
	}
	g.active = true
	timeout := time.Duration(cfg.Gateway.ClaudeDisabledThinkingFirstTextTimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = defaultDisabledThinkingFirstTextTimeout
	}
	g.timer = time.NewTimer(timeout)
	return g
}

func (g *disabledThinkingStreamGuard) Active() bool {
	return g != nil && g.active
}

func (g *disabledThinkingStreamGuard) Committed() bool {
	return g != nil && g.committed
}

// TimeoutCh fires when the guard waited too long for the first visible output.
// It is nil (never fires) when the guard is inactive.
func (g *disabledThinkingStreamGuard) TimeoutCh() <-chan time.Time {
	if g == nil || g.timer == nil || g.committed {
		return nil
	}
	return g.timer.C
}

func (g *disabledThinkingStreamGuard) Stop() {
	if g != nil && g.timer != nil {
		g.timer.Stop()
	}
}

// BufferedBytes reports how many bytes are currently withheld from the client.
func (g *disabledThinkingStreamGuard) BufferedBytes() int {
	if g == nil {
		return 0
	}
	return g.bufBytes
}

// Commit stops guarding; subsequent blocks are written straight through.
func (g *disabledThinkingStreamGuard) Commit() {
	if g == nil || !g.active || g.committed {
		return
	}
	g.committed = true
	if g.timer != nil {
		g.timer.Stop()
	}
}

// ObserveSSEData inspects one SSE data payload (the JSON after "data: ").
// The first non-thinking content commits the guard.
func (g *disabledThinkingStreamGuard) ObserveSSEData(data string) {
	if g == nil || !g.active || g.committed || data == "" {
		return
	}
	if anthropicSSEHasVisibleOutput(data) {
		g.committed = true
		if g.timer != nil {
			g.timer.Stop()
		}
	}
}

// BufferLine stores one client-visible line until the guard commits.
func (g *disabledThinkingStreamGuard) BufferLine(line []byte) {
	if g == nil || !g.active || g.committed {
		return
	}
	if g.bufBytes+len(line) > disabledThinkingGuardBufferLimit {
		g.overflow = true
		return
	}
	next := make([]byte, len(line))
	copy(next, line)
	g.buffered = append(g.buffered, next)
	g.bufBytes += len(next)
}

// TakeBuffered returns and clears the buffered output. Callers flush it to the
// client once the guard has committed (or overflowed).
func (g *disabledThinkingStreamGuard) TakeBuffered() [][]byte {
	if g == nil || len(g.buffered) == 0 {
		return nil
	}
	out := g.buffered
	g.buffered = nil
	g.bufBytes = 0
	return out
}

// Overflowed reports that the buffer limit was hit; the caller should flush
// what it has and stop guarding (the response is no longer safely retryable).
func (g *disabledThinkingStreamGuard) Overflowed() bool {
	return g != nil && g.overflow
}

// WriteBlock writes one complete SSE block to the client. While the guard is
// active and has not seen visible output yet, the block is buffered instead so
// that nothing is committed to the client and a failover stays possible.
func (g *disabledThinkingStreamGuard) WriteBlock(w io.Writer, block []byte) error {
	if g == nil || !g.active {
		_, err := w.Write(block)
		return err
	}
	if !g.committed {
		g.BufferLine(block)
		if !g.overflow {
			return nil
		}
		// 缓冲超限：放弃保护，先回放已缓冲内容，再照常写出当前块。
		if err := g.flushBuffered(w); err != nil {
			g.Commit()
			return err
		}
		g.Commit()
		_, err := w.Write(block)
		return err
	}
	if err := g.flushBuffered(w); err != nil {
		return err
	}
	_, err := w.Write(block)
	return err
}

func (g *disabledThinkingStreamGuard) flushBuffered(w io.Writer) error {
	blocks := g.TakeBuffered()
	if len(blocks) == 0 {
		return nil
	}
	return flushBufferedBlocks(blocks, func(block []byte) error {
		_, err := w.Write(block)
		return err
	})
}

// stream ended (or timed out) without any visible output. Nothing has been
// written to the client, so Forward can fail over to the next account.
func (g *disabledThinkingStreamGuard) EmptyOutputFailoverError(accountID int64, model string) *UpstreamFailoverError {
	logger.LegacyPrintf("service.gateway",
		"[disabled-thinking] no visible output before stream end, failing over: account=%d model=%s buffered_bytes=%d",
		accountID, model, g.bufBytes)
	body, _ := json.Marshal(map[string]any{
		"type": "error",
		"error": map[string]string{
			"type":    "upstream_empty_output",
			"message": "upstream produced no visible output for a degraded thinking request",
		},
	})
	return &UpstreamFailoverError{
		StatusCode:   http.StatusBadGateway,
		ResponseBody: body,
	}
}

// anthropicSSEHasVisibleOutput reports whether an Anthropic SSE payload carries
// user-visible content (text or tool input). Thinking deltas alone do not
// count: the whole point is to detect responses that spent everything on
// thinking.
func anthropicSSEHasVisibleOutput(data string) bool {
	switch gjson.Get(data, "type").String() {
	case "content_block_start":
		switch gjson.Get(data, "content_block.type").String() {
		case "tool_use", "server_tool_use", "web_search_tool_result":
			// 工具块本身就是可见输出，参数稍后通过 input_json_delta 到达。
			return true
		case "text":
			// 上游经常先发一个 text 为空的 content_block_start 再输出正文；
			// 空块提交守卫会让"只思考不产出"的流把空响应透传给客户。
			return gjson.Get(data, "content_block.text").String() != ""
		}
		return false
	case "content_block_delta":
		switch gjson.Get(data, "delta.type").String() {
		case "text_delta":
			// 空 delta 同样不应提交：正文以第一个非空文本为准。
			return gjson.Get(data, "delta.text").String() != ""
		case "input_json_delta":
			return true
		}
	}
	return false
}

// flushBuffered emits buffered blocks through emit, preserving order. It
// returns the first write error so callers can mark the client disconnected.
func flushBufferedBlocks(blocks [][]byte, emit func([]byte) error) error {
	for _, block := range blocks {
		if err := emit(block); err != nil {
			return err
		}
	}
	return nil
}
