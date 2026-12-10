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
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// headerBlockingUpstream 模拟中继侧排队：既不返回响应头也不报错，直到请求
// context 被取消（即首字守卫触发）。
type headerBlockingUpstream struct {
	mu         sync.Mutex
	calls      int
	cancelSeen bool
}

func (u *headerBlockingUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	u.mu.Lock()
	u.calls++
	u.mu.Unlock()
	<-req.Context().Done()
	u.mu.Lock()
	u.cancelSeen = true
	u.mu.Unlock()
	return nil, req.Context().Err()
}

func (u *headerBlockingUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, concurrency)
}

// idleBody 先发一段 SSE 心跳之外的空行，然后阻塞到上游请求 context 取消，用来
// 模拟「上游已回 200 响应头但迟迟不发首个语义数据」。真实 transport 会在
// context 取消时关闭 body，测试里用 lastReq 的 context 复现同一语义。
type idleBody struct {
	pre   string
	ctxFn func() context.Context
	once  sync.Once
}

func (b *idleBody) Read(p []byte) (int, error) {
	if b.pre != "" {
		n := copy(p, b.pre)
		b.pre = b.pre[n:]
		return n, nil
	}
	<-b.ctxFn().Done()
	return 0, b.ctxFn().Err()
}

func (b *idleBody) Close() error { return nil }

func chatFirstOutputTestConfig(timeoutSeconds int) *config.Config {
	cfg := rawChatCompletionsTestConfig()
	cfg.Gateway.OpenAIChatFirstOutputTimeoutSeconds = timeoutSeconds
	return cfg
}

func newChatFirstOutputTestContext(t *testing.T) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	body := []byte(`{"model":"deepseek-v4.1-flash","messages":[{"role":"user","content":"hi"}],"stream":true}`)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	return c, rec
}

// 上游连响应头都不回：守卫必须在期限内取消上游请求并返回可换号的
// first_output_timeout，且客户端一个字节都没收到。
func TestForwardAsRawChatCompletions_FirstOutputTimeoutWhileWaitingHeaders(t *testing.T) {
	c, rec := newChatFirstOutputTestContext(t)
	upstream := &headerBlockingUpstream{}
	svc := &OpenAIGatewayService{cfg: chatFirstOutputTestConfig(1), httpUpstream: upstream}

	start := time.Now()
	body := []byte(`{"model":"deepseek-v4.1-flash","messages":[{"role":"user","content":"hi"}],"stream":true}`)
	result, err := svc.forwardAsRawChatCompletions(context.Background(), c, rawChatCompletionsTestAccount(), body, "")

	require.Nil(t, result)
	var failoverErr *UpstreamFailoverError
	require.True(t, errors.As(err, &failoverErr), "want UpstreamFailoverError, got %v", err)
	require.Equal(t, http.StatusGatewayTimeout, failoverErr.StatusCode)
	require.True(t, failoverErr.SafeToFailoverAfterWrite)
	require.True(t, failoverErr.ShouldRetryNextAccount())
	require.Less(t, time.Since(start), 5*time.Second)
	require.Equal(t, 0, rec.Body.Len(), "client must not receive bytes before the deadline fires")
	require.True(t, upstream.cancelSeen, "upstream request must be cancelled on timeout")
}

// 上游回了 200 响应头却一直不发首个语义数据：同样要在期限内换号。
func TestForwardAsRawChatCompletions_FirstOutputTimeoutWhileWaitingFirstDataLine(t *testing.T) {
	c, rec := newChatFirstOutputTestContext(t)
	upstream := &httpUpstreamRecorder{}
	body := &idleBody{ctxFn: func() context.Context { return upstream.lastReq.Context() }}
	upstream.resp = &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}, "x-request-id": []string{"rid_idle"}},
		Body:       body,
	}
	svc := &OpenAIGatewayService{cfg: chatFirstOutputTestConfig(1), httpUpstream: upstream}

	start := time.Now()
	res, err := svc.forwardAsRawChatCompletions(context.Background(), c, rawChatCompletionsTestAccount(),
		[]byte(`{"model":"deepseek-v4.1-flash","messages":[{"role":"user","content":"hi"}],"stream":true}`), "")

	require.Nil(t, res)
	var failoverErr *UpstreamFailoverError
	require.True(t, errors.As(err, &failoverErr), "want UpstreamFailoverError, got %v", err)
	require.Equal(t, http.StatusGatewayTimeout, failoverErr.StatusCode)
	require.True(t, failoverErr.SafeToFailoverAfterWrite)
	require.NotContains(t, strings.TrimSpace(rec.Body.String()), "data:", "keep-alive comments must not leak semantic output")
	require.Less(t, time.Since(start), 5*time.Second)
}

// 首个语义 chunk 到达后必须解除期限：长时间生成不能被首字超时截断。
func TestForwardAsRawChatCompletions_FirstOutputTimeoutReleasedAfterFirstChunk(t *testing.T) {
	c, rec := newChatFirstOutputTestContext(t)
	pr, pw := io.Pipe()
	go func() {
		_, _ = pw.Write([]byte("data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"}}]}\n\n"))
		time.Sleep(1500 * time.Millisecond)
		_, _ = pw.Write([]byte("data: {\"id\":\"c1\",\"choices\":[],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":2,\"total_tokens\":5}}\n\n"))
		_, _ = pw.Write([]byte("data: [DONE]\n\n"))
		_ = pw.Close()
	}()
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       pr,
	}}
	svc := &OpenAIGatewayService{cfg: chatFirstOutputTestConfig(1), httpUpstream: upstream}

	res, err := svc.forwardAsRawChatCompletions(context.Background(), c, rawChatCompletionsTestAccount(),
		[]byte(`{"model":"deepseek-v4.1-flash","messages":[{"role":"user","content":"hi"}],"stream":true}`), "")

	require.NoError(t, err)
	require.NotNil(t, res)
	require.NotNil(t, res.FirstTokenMs)
	require.Less(t, *res.FirstTokenMs, 1000, "first token must be measured at upstream arrival")
	require.Contains(t, rec.Body.String(), `"content":"ok"`)
	require.Contains(t, rec.Body.String(), "[DONE]")
}

// 非流式请求不受首字期限约束：非流式的响应头要等整段生成结束，
// 用首字期限拦它会误杀长回答。
func TestForwardAsRawChatCompletions_FirstOutputTimeoutSkipsNonStream(t *testing.T) {
	c, rec := newChatFirstOutputTestContext(t)
	recorder := &httpUpstreamRecorder{}
	slow := &delayedResponseUpstream{inner: recorder, delay: 1500 * time.Millisecond, resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body: io.NopCloser(strings.NewReader(
			`{"id":"c1","object":"chat.completion","model":"deepseek-v4.1-flash","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`,
		)),
	}}
	recorder.resp = slow.resp
	svc := &OpenAIGatewayService{cfg: chatFirstOutputTestConfig(1), httpUpstream: slow}

	res, err := svc.forwardAsRawChatCompletions(context.Background(), c, rawChatCompletionsTestAccount(),
		[]byte(`{"model":"deepseek-v4.1-flash","messages":[{"role":"user","content":"hi"}],"stream":false}`), "")
	require.NoError(t, err)
	require.NotNil(t, res)
	require.Contains(t, rec.Body.String(), `"content":"ok"`)
}

type delayedResponseUpstream struct {
	inner *httpUpstreamRecorder
	delay time.Duration
	resp  *http.Response
}

func (u *delayedResponseUpstream) Do(req *http.Request, proxyURL string, accountID int64, concurrency int) (*http.Response, error) {
	time.Sleep(u.delay)
	return u.inner.Do(req, proxyURL, accountID, concurrency)
}

func (u *delayedResponseUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, concurrency)
}

// 未配置（0）时行为完全回到原状：不加任何期限。
func TestForwardAsRawChatCompletions_FirstOutputTimeoutDisabledByDefault(t *testing.T) {
	c, _ := newChatFirstOutputTestContext(t)
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body: io.NopCloser(strings.NewReader(
			"data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n",
		)),
	}}
	svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}

	res, err := svc.forwardAsRawChatCompletions(context.Background(), c, rawChatCompletionsTestAccount(),
		[]byte(`{"model":"deepseek-v4.1-flash","messages":[{"role":"user","content":"hi"}],"stream":true}`), "")
	require.NoError(t, err)
	require.NotNil(t, res)
	require.Zero(t, svc.openAIChatFirstOutputTimeout())
}
