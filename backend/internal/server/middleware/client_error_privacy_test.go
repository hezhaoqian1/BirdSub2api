package middleware

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// captureInner 模拟运维错误记录中间件：包住 writer、记录处理器写出的原文。
func captureInner(captured *bytes.Buffer) gin.HandlerFunc {
	return func(c *gin.Context) {
		original := c.Writer
		c.Writer = &teeWriter{ResponseWriter: original, sink: captured}
		c.Next()
		c.Writer = original
	}
}

type teeWriter struct {
	gin.ResponseWriter
	sink *bytes.Buffer
}

func (w *teeWriter) Write(b []byte) (int, error) {
	_, _ = w.sink.Write(b)
	return w.ResponseWriter.Write(b)
}

func runClientErrorPrivacy(t *testing.T, enabled bool, handler gin.HandlerFunc) (*httptest.ResponseRecorder, string) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	var captured bytes.Buffer
	r := gin.New()
	r.Use(ClientErrorPrivacy(enabled, captureInner(&captured)))
	r.POST("/v1/messages", handler)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader("{}")))
	return rec, captured.String()
}

const leakyErrorBody = `{"error":{"message":"top_p: range: 0..1 (request id: 2026121700350112)","type":"new_api_error"}}`
const cleanErrorBody = `{"error":{"message":"top_p: range: 0..1","type":"upstream_error"}}`

func TestClientErrorPrivacySanitizesErrorJSON(t *testing.T) {
	rec, raw := runClientErrorPrivacy(t, true, func(c *gin.Context) {
		// 模拟透传上游错误时连 Content-Length 一起抄过来。
		c.Header("Content-Length", strconv.Itoa(len(leakyErrorBody)))
		c.Data(http.StatusBadRequest, "application/json", []byte(leakyErrorBody))
		require.True(t, c.Writer.Written())
		require.Equal(t, http.StatusBadRequest, c.Writer.Status())
	})
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Equal(t, cleanErrorBody, rec.Body.String())
	require.Equal(t, "application/json", rec.Header().Get("Content-Type"))
	require.NotEqual(t, strconv.Itoa(len(leakyErrorBody)), rec.Header().Get("Content-Length"))
	// 内层（运维记录）看到的是原文。
	require.Equal(t, leakyErrorBody, raw)
}

func TestClientErrorPrivacyLeavesCleanErrorsByteIdentical(t *testing.T) {
	body := `{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long: 250000 tokens > 200000 maximum"}}`
	rec, _ := runClientErrorPrivacy(t, true, func(c *gin.Context) {
		c.Data(http.StatusBadRequest, "application/json", []byte(body))
	})
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Equal(t, body, rec.Body.String())
}

func TestClientErrorPrivacyIgnoresSuccessAndStreams(t *testing.T) {
	// 成功响应：即使正文里有网址也不动（那是模型输出）。
	success := `{"content":"see https://api.some-relay.xyz/docs (request id: 123456)"}`
	rec, _ := runClientErrorPrivacy(t, true, func(c *gin.Context) {
		c.Data(http.StatusOK, "application/json", []byte(success))
	})
	require.Equal(t, success, rec.Body.String())

	// SSE：逐块直通并且 Flush 立即生效。
	rec, _ = runClientErrorPrivacy(t, true, func(c *gin.Context) {
		c.Header("Content-Type", "text/event-stream")
		c.Status(http.StatusOK)
		_, _ = c.Writer.WriteString("data: {\"a\":1}\n\n")
		c.Writer.Flush()
		require.True(t, c.Writer.Written())
		_, _ = c.Writer.WriteString("event: error\ndata: {\"error\":{\"message\":\"x (request id: 123456)\"}}\n\n")
	})
	require.True(t, rec.Flushed)
	require.Contains(t, rec.Body.String(), "(request id: 123456)")

	// 错误状态但以 SSE 返回：同样不缓冲。
	rec, _ = runClientErrorPrivacy(t, true, func(c *gin.Context) {
		c.Header("Content-Type", "text/event-stream")
		c.Status(http.StatusBadGateway)
		_, _ = c.Writer.WriteString("data: x (request id: 123456)\n\n")
		c.Writer.Flush()
	})
	require.Equal(t, http.StatusBadGateway, rec.Code)
	require.Contains(t, rec.Body.String(), "(request id: 123456)")
}

func TestClientErrorPrivacyMultiWriteAndStatusOnly(t *testing.T) {
	half := len(leakyErrorBody) / 2
	rec, _ := runClientErrorPrivacy(t, true, func(c *gin.Context) {
		c.Header("Content-Type", "application/json")
		c.Status(http.StatusBadGateway)
		_, _ = c.Writer.WriteString(leakyErrorBody[:half])
		c.Writer.Flush()
		_, _ = c.Writer.Write([]byte(leakyErrorBody[half:]))
	})
	require.Equal(t, http.StatusBadGateway, rec.Code)
	require.Equal(t, cleanErrorBody, rec.Body.String())

	rec, _ = runClientErrorPrivacy(t, true, func(c *gin.Context) {
		c.Header("Content-Type", "application/json")
		c.Status(http.StatusServiceUnavailable)
		c.Writer.WriteHeaderNow()
	})
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	require.Empty(t, rec.Body.String())
}

func TestClientErrorPrivacyOversizedAndEncodedBodiesPassThrough(t *testing.T) {
	big := `{"error":{"message":"(request id: 123456) ` + strings.Repeat("x", clientErrorPrivacyMaxBody) + `"}}`
	rec, _ := runClientErrorPrivacy(t, true, func(c *gin.Context) {
		c.Header("Content-Type", "application/json")
		c.Status(http.StatusBadRequest)
		_, _ = c.Writer.WriteString(big[:100])
		_, _ = c.Writer.WriteString(big[100:])
	})
	require.Equal(t, big, rec.Body.String())

	rec, _ = runClientErrorPrivacy(t, true, func(c *gin.Context) {
		c.Header("Content-Encoding", "gzip")
		c.Data(http.StatusBadRequest, "application/json", []byte(leakyErrorBody))
	})
	require.Equal(t, leakyErrorBody, rec.Body.String())
}

func TestClientErrorPrivacyDisabled(t *testing.T) {
	rec, _ := runClientErrorPrivacy(t, false, func(c *gin.Context) {
		c.Data(http.StatusBadRequest, "application/json", []byte(leakyErrorBody))
	})
	require.Equal(t, leakyErrorBody, rec.Body.String())
}

type fakeRequestBodyHolder []byte

func (h fakeRequestBodyHolder) Bytes() []byte { return h }

func TestClientErrorPrivacyKeepsURLsTheClientSent(t *testing.T) {
	requestBody := `{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https:\/\/cdn.customer.example\/a.png"}}]}]}`
	errorBody := `{"error":{"message":"Error while downloading https://cdn.customer.example/a.png. Upstream https://api.some-relay.xyz/v1 said no."}}`
	rec, _ := runClientErrorPrivacy(t, true, func(c *gin.Context) {
		c.Set(ClientErrorPrivacyRequestBodyKey, fakeRequestBodyHolder(requestBody))
		c.Data(http.StatusBadRequest, "application/json", []byte(errorBody))
	})
	require.Equal(t,
		`{"error":{"message":"Error while downloading https://cdn.customer.example/a.png. Upstream [redacted] said no."}}`,
		rec.Body.String())
}
