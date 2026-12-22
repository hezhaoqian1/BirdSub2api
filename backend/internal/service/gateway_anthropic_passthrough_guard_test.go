//go:build unit

package service

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// The disabled-thinking guard holds output back until the first visible text, and
// the in-band error handling fails over while nothing reached the client. These
// cases cover the two working together in one passthrough stream.
func TestAnthropicPassthroughGuardWithInBandErrors(t *testing.T) {
	const (
		start    = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"usage\":{\"input_tokens\":10,\"output_tokens\":1}}}\n\n"
		thinking = "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"hmm\"}}\n\n"
		text     = "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"text_delta\",\"text\":\"hello\"}}\n\n"
		stop     = "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
		overload = "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"Overloaded\"}}\n\n"
		invalid  = "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"invalid_request_error\",\"message\":\"bad field\"}}\n\n"
	)
	tests := []struct {
		name         string
		disabled     bool
		stream       string
		wantFailover bool
		wantBody     string
	}{
		{name: "thinking only fails over", disabled: true, stream: start + thinking + stop, wantFailover: true},
		{name: "text releases buffered events in order", disabled: true, stream: start + thinking + text + stop, wantBody: start + thinking + text + stop},
		{name: "overload while held fails over", disabled: true, stream: start + thinking + overload, wantFailover: true},
		{name: "overload as unterminated last event fails over", disabled: true, stream: start + thinking + strings.TrimSuffix(overload, "\n\n"), wantFailover: true},
		{name: "deterministic error while held reaches the client", disabled: true, stream: start + thinking + invalid, wantBody: start + thinking + invalid},
		{name: "truncated before any text fails over", disabled: true, stream: start + thinking, wantFailover: true},
		{name: "without the guard thinking only is delivered", stream: start + thinking + stop, wantBody: start + thinking + stop},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			svc := newAnthropicPassthroughStreamTestService(nil, 0)
			resp := &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader(tt.stream)),
			}

			_, err := svc.handleStreamingResponseAnthropicAPIKeyPassthrough(
				disabledThinkingTestContext(tt.disabled), resp, c, &Account{ID: 1, Platform: PlatformAnthropic, Type: AccountTypeAPIKey}, time.Now(), "claude-opus-5-6")

			var failover *UpstreamFailoverError
			require.Equal(t, tt.wantFailover, errors.As(err, &failover), "err=%v", err)
			require.Equal(t, tt.wantBody, rec.Body.String())
			require.Equal(t, !tt.wantFailover, c.Writer.Written(), "a failover must leave the response uncommitted")
			if tt.wantFailover {
				require.Empty(t, rec.Header().Get("Content-Type"), "headers must not be committed before failover")
			}
		})
	}
}
