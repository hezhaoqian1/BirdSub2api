package service

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Fork: the disabled-thinking empty-output guard (PR #104/#105) must keep working
// when upstream's tool-name stream restorer (v0.2.28) rewrites, splits or holds
// SSE events: nothing reaches the client before visible output, and the
// buffered prefix is replayed in order.

func runGuardedToolNameStream(t *testing.T, events []string) (string, error) {
	t.Helper()
	svc := newToolNameSplitGatewayService()
	svc.cfg.Gateway.ClaudeDisabledThinkingFirstTextTimeoutSeconds = 5
	c, rec, _ := newToolNameSplitContext(t)

	pr, pw := io.Pipe()
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: pr}
	go func() {
		defer func() { _ = pw.Close() }()
		for _, ev := range events {
			_, _ = io.WriteString(pw, ev)
		}
	}()

	_, err := svc.handleStreamingResponse(disabledThinkingTestContext(true), resp, c, &Account{ID: 1}, time.Now(), "model", "model", false)
	_ = pr.Close()
	return rec.Body.String(), err
}

func guardedStreamPrefix() []string {
	return []string{
		tnSSEEvent(`{"type":"message_start","message":{"id":"msg_g","type":"message","role":"assistant","content":[],"model":"claude-sonnet-5-5","usage":{"input_tokens":1}}}`),
		tnSSEEvent(`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`),
		tnSSEEvent(`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"hmm"}}`),
		tnSSEEvent(`{"type":"content_block_stop","index":0}`),
		tnSSEEvent(`{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`),
	}
}

func TestDisabledThinkingGuardWithToolNameRestorer_ReplaysBufferInOrder(t *testing.T) {
	t.Parallel()
	events := append(guardedStreamPrefix(),
		tnSSEEvent(tnSSEDelta(t, 1, "text_delta", "text", "use analyze_r")),
		tnSSEEvent(tnSSEDelta(t, 1, "text_delta", "text", "ea01 now")),
		tnSSEEvent(`{"type":"content_block_stop","index":1}`),
		tnSSEEvent(`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}`),
		tnSSEEvent(`{"type":"message_stop"}`),
	)

	body, err := runGuardedToolNameStream(t, events)
	require.NoError(t, err)
	require.Equal(t, "use read now", tnClientJoined(body, "delta.text"))
	require.NotContains(t, body, "analyze_")

	start := strings.Index(body, `"message_start"`)
	thinking := strings.Index(body, `"thinking_delta"`)
	text := strings.Index(body, `"text_delta"`)
	require.True(t, start >= 0 && thinking > start && text > thinking, "buffered prefix must be replayed before the first text: %s", body)
}

func TestDisabledThinkingGuardWithToolNameRestorer_ThinkingOnlyFailsOver(t *testing.T) {
	t.Parallel()
	events := append(guardedStreamPrefix(),
		tnSSEEvent(`{"type":"content_block_stop","index":1}`),
		tnSSEEvent(`{"type":"message_delta","delta":{"stop_reason":"max_tokens"},"usage":{"output_tokens":5}}`),
		tnSSEEvent(`{"type":"message_stop"}`),
	)

	body, err := runGuardedToolNameStream(t, events)
	var failoverErr *UpstreamFailoverError
	require.True(t, errors.As(err, &failoverErr), "thinking-only stream must fail over, got %v", err)
	require.Empty(t, body, "nothing may reach the client before visible output")
}

// The committing text delta is held whole by the restorer (it may be a fake
// tool-name prefix) and the stream then ends without a terminal event: the
// guard's buffered prefix must still be written before the restorer's carry.
func TestDisabledThinkingGuardWithToolNameRestorer_HeldCommitFlushesBufferBeforeCarry(t *testing.T) {
	t.Parallel()
	events := append(guardedStreamPrefix(),
		tnSSEEvent(tnSSEDelta(t, 1, "text_delta", "text", "analyze_r")),
	)

	body, err := runGuardedToolNameStream(t, events)
	require.Error(t, err)
	require.Equal(t, "analyze_r", tnClientJoined(body, "delta.text"))

	start := strings.Index(body, `"message_start"`)
	carry := strings.Index(body, `"analyze_r"`)
	require.True(t, start >= 0 && carry > start, "buffer must precede the carry: %s", body)
}
