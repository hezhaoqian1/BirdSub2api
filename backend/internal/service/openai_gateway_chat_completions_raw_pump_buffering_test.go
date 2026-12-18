//go:build unit

package service

import (
	"bytes"
	"context"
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

// Fork：逐事件 SSE 暂存（openEventLines）在启用读间隔上限后改由行泵驱动
// （gateway.stream_data_interval_timeout > 0，线上默认 180s）。下面的用例固定
// 行泵路径上的暂存语义，与未启用间隔上限时的同名用例一一对应。

func newRawPumpBufferingTestContext(body []byte) (*gin.Context, *httptest.ResponseRecorder) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	return c, rec
}

// 行泵路径：上游在 JSON 字符串未闭合时断开，半截事件不得写给客户端。
func TestForwardAsRawChatCompletions_LinePumpDropsTruncatedEvent(t *testing.T) {
	gin.SetMode(gin.TestMode)

	body := []byte(`{"model":"deepseek-v4-pro","messages":[{"role":"user","content":"hello"}],"stream":true}`)
	c, rec := newRawPumpBufferingTestContext(body)

	complete := `data: {"id":"chatcmpl_trunc","object":"chat.completion.chunk","model":"deepseek-v4-pro","choices":[{"index":0,"delta":{"content":"hello "}}]}` + "\n\n"
	partial := `data: {"id":"chatcmpl_trunc","object":"chat.completion.chunk","model":"deepseek-v4-pro","choices":[{"index":0,"delta":{"content":"wor`
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}, "x-request-id": []string{"rid_pump_trunc"}},
		Body: &openAIChatStreamReadErrorCloser{
			payload: []byte(complete + partial),
			err:     errors.New("read: connection reset by peer"),
		},
	}}
	svc := &OpenAIGatewayService{cfg: ccIdleTimeoutTestConfig(30), httpUpstream: upstream}

	result, err := svc.forwardAsRawChatCompletions(context.Background(), c, rawChatCompletionsTestAccount(), body, "")
	require.Error(t, err)
	require.NotNil(t, result)
	code, _, ok := OpenAIUpstreamStreamReadErrorDetails(err)
	require.True(t, ok)
	require.Equal(t, OpenAIUpstreamStreamReadErrorCode, code)
	require.Equal(t, complete, rec.Body.String())
}

// 行泵路径：缺结尾空行但 data 完整的事件仍要送达，并补上事件边界。
func TestForwardAsRawChatCompletions_LinePumpDeliversCompleteEventMissingBlankLine(t *testing.T) {
	gin.SetMode(gin.TestMode)

	body := []byte(`{"model":"deepseek-v4-pro","messages":[{"role":"user","content":"hello"}],"stream":true}`)
	c, rec := newRawPumpBufferingTestContext(body)

	upstreamBody := `data: {"id":"chatcmpl_tail","object":"chat.completion.chunk","model":"deepseek-v4-pro","choices":[{"index":0,"delta":{"content":"ok"}}]}` + "\n\n" +
		`data: {"id":"chatcmpl_tail","object":"chat.completion.chunk","model":"deepseek-v4-pro","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}}` + "\n"
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}, "x-request-id": []string{"rid_pump_tail"}},
		Body:       io.NopCloser(strings.NewReader(upstreamBody)),
	}}
	svc := &OpenAIGatewayService{cfg: ccIdleTimeoutTestConfig(30), httpUpstream: upstream}

	result, err := svc.forwardAsRawChatCompletions(context.Background(), c, rawChatCompletionsTestAccount(), body, "")
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, 4, result.Usage.InputTokens+result.Usage.OutputTokens)
	require.Equal(t, upstreamBody+"\n", rec.Body.String())
}

// 行泵路径：只用单个换行分隔事件的不规范上游，字节与上游一致。
func TestForwardAsRawChatCompletions_LinePumpSingleNewlineSeparatedEvents(t *testing.T) {
	gin.SetMode(gin.TestMode)

	body := []byte(`{"model":"deepseek-v4-pro","messages":[{"role":"user","content":"hello"}],"stream":true}`)
	c, rec := newRawPumpBufferingTestContext(body)

	upstreamBody := `data: {"id":"chatcmpl_nl","object":"chat.completion.chunk","model":"deepseek-v4-pro","choices":[{"index":0,"delta":{"content":"a"}}]}` + "\n" +
		`data: {"id":"chatcmpl_nl","object":"chat.completion.chunk","model":"deepseek-v4-pro","choices":[{"index":0,"delta":{"content":"b"},"finish_reason":"stop"}]}` + "\n" +
		"data: [DONE]\n"
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}, "x-request-id": []string{"rid_pump_nl"}},
		Body:       io.NopCloser(strings.NewReader(upstreamBody)),
	}}
	svc := &OpenAIGatewayService{cfg: ccIdleTimeoutTestConfig(30), httpUpstream: upstream}

	_, err := svc.forwardAsRawChatCompletions(context.Background(), c, rawChatCompletionsTestAccount(), body, "")
	require.NoError(t, err)
	require.Equal(t, upstreamBody+"\n", rec.Body.String())
}

// 行泵路径：上游发出半截事件后挂住（不发数据也不断连），间隔超时后半截事件不得
// 写给客户端，已送达的完整事件保留，按上游读错误结束。
func TestForwardAsRawChatCompletions_LinePumpIdleDropsTruncatedEvent(t *testing.T) {
	gin.SetMode(gin.TestMode)

	body := []byte(`{"model":"deepseek-v4-pro","messages":[{"role":"user","content":"hello"}],"stream":true}`)
	c, rec := newRawPumpBufferingTestContext(body)

	complete := `data: {"id":"chatcmpl_idle_trunc","object":"chat.completion.chunk","model":"deepseek-v4-pro","choices":[{"index":0,"delta":{"content":"hello "}}]}` + "\n\n"
	// 行已结束（有换行）但 JSON 未闭合，且没有事件边界。
	partial := `data: {"id":"chatcmpl_idle_trunc","object":"chat.completion.chunk","model":"deepseek-v4-pro","choices":[{"index":0,"delta":{"content":"wor` + "\n"
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}, "x-request-id": []string{"rid_pump_idle_trunc"}},
		Body:       newHangingUpstreamBody(t, complete+partial),
	}}
	svc := &OpenAIGatewayService{cfg: ccIdleTimeoutTestConfig(1), httpUpstream: upstream}

	var result *OpenAIForwardResult
	var err error
	requireReturnsWithin(t, 10*time.Second, func() {
		result, err = svc.forwardAsRawChatCompletions(context.Background(), c, rawChatCompletionsTestAccount(), body, "")
	})

	require.Error(t, err)
	require.ErrorIs(t, err, errAnthropicNativeStreamIdle)
	require.NotNil(t, result)
	require.Equal(t, complete, rec.Body.String())
}
