//go:build unit

package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const (
	signatureRectifyUpstream400 = "{\"type\":\"error\",\"error\":{\"type\":\"invalid_request_error\",\"message\":\"messages.1.content.0: Invalid `signature` in `thinking` block\"}}"
	rectifierAllOnJSON          = `{"enabled":true,"thinking_signature_enabled":true,"thinking_budget_enabled":true,"apikey_signature_enabled":true}`
	rectifierAPIKeyOffJSON      = `{"enabled":true,"thinking_signature_enabled":true,"thinking_budget_enabled":true,"apikey_signature_enabled":false}`
)

// sequencedAnthropicUpstream 按顺序返回预置响应，并记录每次发送的请求体。
type sequencedAnthropicUpstream struct {
	resps  []*http.Response
	bodies [][]byte
}

func (u *sequencedAnthropicUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	var body []byte
	if req != nil && req.Body != nil {
		body, _ = io.ReadAll(req.Body)
		_ = req.Body.Close()
	}
	u.bodies = append(u.bodies, body)
	idx := len(u.bodies) - 1
	if idx >= len(u.resps) {
		return nil, fmt.Errorf("unexpected upstream call #%d", idx+1)
	}
	return u.resps[idx], nil
}

func (u *sequencedAnthropicUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, accountConcurrency)
}

func signatureRectifyResp(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}, "x-request-id": []string{"rid-sig"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func signatureRectifySettingService(rectifierJSON string) *SettingService {
	values := map[string]string{}
	if rectifierJSON != "" {
		values[SettingKeyRectifierSettings] = rectifierJSON
	}
	return NewSettingService(&settingRepoStub{values: values}, &config.Config{})
}

const signatureRectifyMessagesBody = `{"model":"claude-opus-5-5","max_tokens":64,"thinking":{"type":"adaptive"},"messages":[` +
	`{"role":"user","content":[{"type":"text","text":"hi"}]},` +
	`{"role":"assistant","content":[{"type":"thinking","thinking":"secret plan","signature":"sig-from-other-account"},{"type":"text","text":"hello"}]},` +
	`{"role":"user","content":[{"type":"text","text":"again"}]}]}`

const signatureRectifyOKJSON = `{"id":"msg_ok","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":12,"output_tokens":3}}`

func TestAnthropicPassthrough_SignatureErrorIsRectifiedAndRetriedOnce(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)

	upstream := &sequencedAnthropicUpstream{resps: []*http.Response{
		signatureRectifyResp(http.StatusBadRequest, signatureRectifyUpstream400),
		signatureRectifyResp(http.StatusOK, signatureRectifyOKJSON),
	}}
	svc := &GatewayService{
		cfg:              &config.Config{},
		httpUpstream:     upstream,
		rateLimitService: &RateLimitService{},
		settingService:   signatureRectifySettingService(rectifierAllOnJSON),
	}

	result, err := svc.forwardAnthropicAPIKeyPassthrough(context.Background(), c, newAnthropicAPIKeyAccountForTest(),
		[]byte(signatureRectifyMessagesBody), "claude-opus-5-5", "claude-opus-5-5", false, time.Now())

	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, signatureRectifyOKJSON, rec.Body.String())
	require.Len(t, upstream.bodies, 2, "one failed attempt + exactly one rectified retry")

	// 第一次原样透传；重试把 thinking 降级成文本，签名不再出现。
	require.Contains(t, string(upstream.bodies[0]), `"signature":"sig-from-other-account"`)
	require.Equal(t, "thinking", gjson.GetBytes(upstream.bodies[0], "messages.1.content.0.type").String())
	require.NotContains(t, string(upstream.bodies[1]), "sig-from-other-account")
	require.NotContains(t, string(upstream.bodies[1]), `"type":"thinking"`)
	require.False(t, gjson.GetBytes(upstream.bodies[1], "thinking").Exists())
	require.Contains(t, string(upstream.bodies[1]), "secret plan", "thinking text is preserved as plain text")
	require.Equal(t, "again", gjson.GetBytes(upstream.bodies[1], "messages.2.content.0.text").String())
}

func TestAnthropicPassthrough_SignatureErrorNotRetriedWhenRectifierOff(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cases := map[string]*SettingService{
		"apikey switch off":  signatureRectifySettingService(rectifierAPIKeyOffJSON),
		"no setting service": nil,
	}
	for name, settingSvc := range cases {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			upstream := &sequencedAnthropicUpstream{resps: []*http.Response{
				signatureRectifyResp(http.StatusBadRequest, signatureRectifyUpstream400),
			}}
			svc := &GatewayService{
				cfg:              &config.Config{},
				httpUpstream:     upstream,
				rateLimitService: &RateLimitService{},
				settingService:   settingSvc,
			}

			_, err := svc.forwardAnthropicAPIKeyPassthrough(context.Background(), c, newAnthropicAPIKeyAccountForTest(),
				[]byte(signatureRectifyMessagesBody), "claude-opus-5-5", "claude-opus-5-5", false, time.Now())

			require.Error(t, err)
			require.Len(t, upstream.bodies, 1, "passthrough stays pure when the rectifier is off")
			require.Equal(t, http.StatusBadRequest, rec.Code)
			require.Contains(t, rec.Body.String(), "signature")
		})
	}
}

func TestAnthropicPassthrough_SecondSignatureErrorIsNotRetriedAgain(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	upstream := &sequencedAnthropicUpstream{resps: []*http.Response{
		signatureRectifyResp(http.StatusBadRequest, signatureRectifyUpstream400),
		signatureRectifyResp(http.StatusBadRequest, signatureRectifyUpstream400),
	}}
	svc := &GatewayService{
		cfg:              &config.Config{},
		httpUpstream:     upstream,
		rateLimitService: &RateLimitService{},
		settingService:   signatureRectifySettingService(rectifierAllOnJSON),
	}

	_, err := svc.forwardAnthropicAPIKeyPassthrough(context.Background(), c, newAnthropicAPIKeyAccountForTest(),
		[]byte(signatureRectifyMessagesBody), "claude-opus-5-5", "claude-opus-5-5", false, time.Now())

	require.Error(t, err)
	require.Len(t, upstream.bodies, 2)
	require.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestForwardAsResponses_SignatureErrorIsRectifiedAndRetriedOnce(t *testing.T) {
	gin.SetMode(gin.TestMode)
	block := `{"type":"thinking","thinking":"secret plan","signature":"sig-from-other-account"}`
	envelope := "anthropic-thinking-v1:" + base64.RawStdEncoding.EncodeToString([]byte(block))
	body := fmt.Sprintf(`{"model":"claude-opus-5-5","input":[`+
		`{"role":"user","content":"hi"},`+
		`{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":%q},`+
		`{"role":"assistant","content":[{"type":"output_text","text":"hello"}]},`+
		`{"role":"user","content":"again"}]}`, envelope)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
	upstream := &sequencedAnthropicUpstream{resps: []*http.Response{
		signatureRectifyResp(http.StatusBadRequest, signatureRectifyUpstream400),
		{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(namespaceToolAnthropicStream()))},
	}}
	svc := &GatewayService{
		cfg:            &config.Config{},
		httpUpstream:   upstream,
		settingService: signatureRectifySettingService(rectifierAllOnJSON),
	}
	account := &Account{ID: 1, Platform: PlatformAnthropic, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "fixture-key"}}

	result, err := svc.ForwardAsResponses(context.Background(), c, account, []byte(body), nil)

	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Len(t, upstream.bodies, 2)
	require.Contains(t, string(upstream.bodies[0]), `"signature":"sig-from-other-account"`)
	require.NotContains(t, string(upstream.bodies[1]), "sig-from-other-account")
	require.NotContains(t, string(upstream.bodies[1]), `"type":"thinking"`)
	require.Contains(t, string(upstream.bodies[1]), "secret plan")
}

func TestForwardAsResponses_SignatureErrorSurfacesWhenRectifierOff(t *testing.T) {
	gin.SetMode(gin.TestMode)
	body := `{"model":"claude-opus-5-5","input":"hello","reasoning":{"effort":"high"}}`
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
	upstream := &sequencedAnthropicUpstream{resps: []*http.Response{
		signatureRectifyResp(http.StatusBadRequest, signatureRectifyUpstream400),
	}}
	svc := &GatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	account := &Account{ID: 1, Platform: PlatformAnthropic, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "fixture-key"}}

	_, err := svc.ForwardAsResponses(context.Background(), c, account, []byte(body), nil)

	require.Error(t, err)
	require.Len(t, upstream.bodies, 1)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "signature")
}

// Chat Completions 自 v0.2.33 起会用 reasoning_details 回放签名 thinking。签名被拒时删掉这些块重试
// 一次，不看全局整流开关；账号单独设为「始终关闭」时原样返回 400（蒸馏分组依赖这个行为）。
func TestForwardAsChatCompletions_SignatureErrorFollowsAccountRectifierMode(t *testing.T) {
	for mode, wantCalls := range map[string]int{
		SignatureRectifierModeDefault:  2,
		SignatureRectifierModeEnabled:  2,
		SignatureRectifierModeDisabled: 1,
	} {
		t.Run(mode, func(t *testing.T) { testChatSignatureErrorByAccountMode(t, mode, wantCalls) })
	}
}

func testChatSignatureErrorByAccountMode(t *testing.T, mode string, wantCalls int) {
	gin.SetMode(gin.TestMode)
	body := `{"model":"claude-opus-5-5","messages":` + toolRoundWithReasoningDetails + `}`
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	upstream := &sequencedAnthropicUpstream{resps: []*http.Response{
		signatureRectifyResp(http.StatusBadRequest, signatureRectifyUpstream400),
		{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(namespaceToolAnthropicStream()))},
	}}
	svc := &GatewayService{
		cfg:            &config.Config{},
		httpUpstream:   upstream,
		settingService: signatureRectifySettingService(rectifierAllOnJSON),
	}
	account := &Account{ID: 1, Platform: PlatformAnthropic, Type: AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "fixture-key"}, Extra: map[string]any{signatureRectifierExtraKey: mode}}

	result, err := svc.ForwardAsChatCompletions(context.Background(), c, account, []byte(body), nil)

	require.Len(t, upstream.bodies, wantCalls)
	require.Contains(t, string(upstream.bodies[0]), `"signature"`)
	if wantCalls == 1 {
		require.Error(t, err)
		require.Contains(t, rec.Body.String(), "signature")
		return
	}
	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotContains(t, string(upstream.bodies[1]), `"signature"`)
}

func TestSignatureRectifyRetryBody_Guards(t *testing.T) {
	gin.SetMode(gin.TestMode)
	account := newAnthropicAPIKeyAccountForTest()
	body := []byte(signatureRectifyMessagesBody)
	newSvc := func() *GatewayService {
		return &GatewayService{cfg: &config.Config{}, settingService: signatureRectifySettingService(rectifierAllOnJSON)}
	}
	newCtx := func() *gin.Context {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		return c
	}

	t.Run("signature 400 within budget", func(t *testing.T) {
		resp := signatureRectifyResp(http.StatusBadRequest, signatureRectifyUpstream400)
		// 混池上游常在 25~50 秒后才返回 400：必须仍然整流（旧的 10s 预算会跳过）。
		filtered, ok := newSvc().signatureRectifyRetryBody(context.Background(), newCtx(), account, resp, body, "claude-opus-5-5", "", true, 45*time.Second)
		require.True(t, ok)
		require.NotContains(t, string(filtered), "sig-from-other-account")
		require.Contains(t, string(body), "sig-from-other-account", "input body must not be mutated")
	})

	t.Run("budget exhausted", func(t *testing.T) {
		resp := signatureRectifyResp(http.StatusBadRequest, signatureRectifyUpstream400)
		_, ok := newSvc().signatureRectifyRetryBody(context.Background(), newCtx(), account, resp, body, "claude-opus-5-5", "", true, signatureRectifyMaxElapsed)
		require.False(t, ok)
	})

	t.Run("client gone", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		resp := signatureRectifyResp(http.StatusBadRequest, signatureRectifyUpstream400)
		_, ok := newSvc().signatureRectifyRetryBody(ctx, newCtx(), account, resp, body, "claude-opus-5-5", "", true, time.Second)
		require.False(t, ok)
	})

	t.Run("other 400 keeps body readable", func(t *testing.T) {
		const other = `{"type":"error","error":{"type":"invalid_request_error","message":"max_tokens: must be greater than 0"}}`
		resp := signatureRectifyResp(http.StatusBadRequest, other)
		_, ok := newSvc().signatureRectifyRetryBody(context.Background(), newCtx(), account, resp, body, "claude-opus-5-5", "", true, time.Second)
		require.False(t, ok)
		got, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.Equal(t, other, string(got))
	})

	t.Run("non 400 untouched", func(t *testing.T) {
		resp := signatureRectifyResp(http.StatusTooManyRequests, signatureRectifyUpstream400)
		_, ok := newSvc().signatureRectifyRetryBody(context.Background(), newCtx(), account, resp, body, "claude-opus-5-5", "", true, time.Second)
		require.False(t, ok)
		got, _ := io.ReadAll(resp.Body)
		require.Equal(t, signatureRectifyUpstream400, string(got))
	})

	t.Run("passback-required model never rectified", func(t *testing.T) {
		resp := signatureRectifyResp(http.StatusBadRequest, signatureRectifyUpstream400)
		_, ok := newSvc().signatureRectifyRetryBody(context.Background(), newCtx(), account, resp, body, "deepseek-v4-pro", "", true, time.Second)
		require.False(t, ok)
	})

	t.Run("nothing to filter", func(t *testing.T) {
		plain := []byte(`{"model":"claude-opus-5-5","messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]}`)
		resp := signatureRectifyResp(http.StatusBadRequest, signatureRectifyUpstream400)
		_, ok := newSvc().signatureRectifyRetryBody(context.Background(), newCtx(), account, resp, plain, "claude-opus-5-5", "", true, time.Second)
		require.False(t, ok)
		require.True(t, bytes.Equal(plain, []byte(`{"model":"claude-opus-5-5","messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]}`)))
	})
}
