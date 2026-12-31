package handler

import (
	"net/http"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// RequestCaptureMiddleware 记录已开启用户发来的请求（请求头 + 请求体快照）。必须挂在
// API Key 认证之后、任何读取请求体的中间件之前。只旁听网关自己读到的请求体，不改动请求；
// GET（含 WebSocket）没有请求体，不记录。
func RequestCaptureMiddleware(capture *service.RequestCaptureService) gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.Method == http.MethodGet {
			c.Next()
			return
		}
		apiKey, ok := middleware2.GetAPIKeyFromContext(c)
		if !ok || apiKey == nil || !capture.Enabled(apiKey.UserID) {
			c.Next()
			return
		}

		// 请求头要在处理前取：解压请求体、转发时会改动它们。
		headers := service.BuildRequestCaptureHeaders(c.Request.Header)
		method, path := c.Request.Method, c.Request.URL.Path
		holder := &opsRequestBodyHolder{}
		c.Request = c.Request.WithContext(pkghttputil.AddRequestBodyObserver(c.Request.Context(), holder))
		startedAt := time.Now()

		c.Next()

		body := holder.Bytes()
		model := c.GetString(opsModelKey)
		if model == "" {
			model = gjson.GetBytes(body, "model").String()
		}
		clientRequestID, _ := c.Request.Context().Value(ctxkey.ClientRequestID).(string)
		record := &service.RequestCapture{
			CreatedAt:       startedAt,
			UserID:          apiKey.UserID,
			APIKeyID:        apiKey.ID,
			AccountID:       c.GetInt64(opsAccountIDKey),
			ClientRequestID: clientRequestID,
			Method:          method,
			Path:            path,
			Model:           model,
			StatusCode:      c.Writer.Status(),
			DurationMs:      time.Since(startedAt).Milliseconds(),
			BodyBytes:       int64(len(body)),
			Headers:         headers,
			Snapshot:        service.BuildRequestCaptureSnapshot(body),
		}
		if apiKey.GroupID != nil {
			record.GroupID = *apiKey.GroupID
		}
		capture.Submit(record)
	}
}
