package middleware

import (
	"bufio"
	"bytes"
	"net"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/Wei-Shaw/sub2api/internal/pkg/clientprivacy"
)

// clientErrorPrivacyMaxBody 是会被缓冲清理的错误响应体上限。更大的响应体
// 不是普通的错误 JSON，原样放行。
const clientErrorPrivacyMaxBody = 256 << 10

// ClientErrorPrivacy 包住 next（通常是运维错误记录中间件）及其后的整条链路，
// 在非流式错误响应（HTTP >= 400、JSON 或纯文本）写回客户端前去掉上游痕迹。
//
// 之所以包在 next 外层：next 内部记录到运维日志的是清理前的原文，排障信息不丢；
// 客户端拿到的是清理后的版本。成功响应和 SSE 流不经过缓冲，行为不变。
func ClientErrorPrivacy(enabled bool, next gin.HandlerFunc) gin.HandlerFunc {
	if !enabled {
		return next
	}
	return func(c *gin.Context) {
		original := c.Writer
		w := &clientErrorPrivacyWriter{ResponseWriter: original, c: c}
		c.Writer = w
		defer func() {
			w.finish()
			if c.Writer == w {
				c.Writer = original
			}
		}()
		next(c)
	}
}

type clientErrorPrivacyMode int

const (
	clientErrorPrivacyUndecided clientErrorPrivacyMode = iota
	clientErrorPrivacyPassthrough
	clientErrorPrivacyBuffering
)

// ClientErrorPrivacyRequestBodyKey 是运维错误记录在 gin 上下文里保存请求体引用的键
// （handler.opsRequestBodyHolderKey，开启「报错时记录请求体」时才有）。
const ClientErrorPrivacyRequestBodyKey = "ops_request_body_holder"

type clientErrorPrivacyWriter struct {
	gin.ResponseWriter
	c    *gin.Context
	mode clientErrorPrivacyMode
	buf  []byte
	// headerDeferred 记录缓冲期间是否有人要求立即写出响应头。
	headerDeferred bool
}

func (w *clientErrorPrivacyWriter) decide() {
	if w.mode != clientErrorPrivacyUndecided {
		return
	}
	w.mode = clientErrorPrivacyPassthrough
	if w.ResponseWriter.Written() || w.Status() < http.StatusBadRequest {
		return
	}
	header := w.Header()
	if header.Get("Content-Encoding") != "" {
		return
	}
	contentType := strings.ToLower(header.Get("Content-Type"))
	if strings.Contains(contentType, "json") || strings.HasPrefix(contentType, "text/plain") {
		w.mode = clientErrorPrivacyBuffering
	}
}

func (w *clientErrorPrivacyWriter) Write(data []byte) (int, error) {
	w.decide()
	if w.mode != clientErrorPrivacyBuffering {
		return w.ResponseWriter.Write(data)
	}
	if len(w.buf)+len(data) > clientErrorPrivacyMaxBody {
		// 超出上限：放弃清理，把已缓冲的内容原样写出后转为直通。
		if err := w.flushBuffered(false); err != nil {
			return 0, err
		}
		return w.ResponseWriter.Write(data)
	}
	w.buf = append(w.buf, data...)
	return len(data), nil
}

func (w *clientErrorPrivacyWriter) WriteString(s string) (int, error) {
	return w.Write([]byte(s))
}

func (w *clientErrorPrivacyWriter) WriteHeaderNow() {
	w.decide()
	if w.mode == clientErrorPrivacyBuffering {
		w.headerDeferred = true
		return
	}
	w.ResponseWriter.WriteHeaderNow()
}

func (w *clientErrorPrivacyWriter) Flush() {
	w.decide()
	if w.mode == clientErrorPrivacyBuffering {
		w.headerDeferred = true
		return
	}
	w.ResponseWriter.Flush()
}

func (w *clientErrorPrivacyWriter) Written() bool {
	return w.ResponseWriter.Written() || len(w.buf) > 0 || w.headerDeferred
}

func (w *clientErrorPrivacyWriter) Size() int {
	if w.mode == clientErrorPrivacyBuffering && !w.ResponseWriter.Written() {
		return len(w.buf)
	}
	return w.ResponseWriter.Size()
}

func (w *clientErrorPrivacyWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	// 协议升级（WebSocket）后不再有 HTTP 响应体可清理。
	if w.mode == clientErrorPrivacyUndecided {
		w.mode = clientErrorPrivacyPassthrough
	}
	return w.ResponseWriter.Hijack()
}

// Unwrap 让 http.ResponseController 能找到底层 writer。
func (w *clientErrorPrivacyWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *clientErrorPrivacyWriter) finish() {
	if w.mode != clientErrorPrivacyBuffering {
		return
	}
	_ = w.flushBuffered(true)
}

// flushBuffered 把缓冲的错误体写到真实 writer，并把本 writer 转为直通。
func (w *clientErrorPrivacyWriter) flushBuffered(sanitize bool) error {
	body := w.buf
	w.buf = nil
	w.mode = clientErrorPrivacyPassthrough
	if sanitize && len(body) > 0 {
		if cleaned, changed := clientprivacy.ErrorBodyWith(body, w.privacyOptions()); changed {
			body = cleaned
			// 长度变了，沿用上游/处理器写下的 Content-Length 会截断或挂起响应。
			w.Header().Del("Content-Length")
		}
	}
	if len(body) == 0 {
		if w.headerDeferred {
			w.ResponseWriter.WriteHeaderNow()
		}
		return nil
	}
	_, err := w.ResponseWriter.Write(body)
	return err
}

// privacyOptions 让清理保留客户端自己在请求体里发来的网址/主机/IP：
// 对客户不是秘密，去掉反而妨碍排查（如"图片地址下载失败"）。拿不到请求体时不保留。
func (w *clientErrorPrivacyWriter) privacyOptions() clientprivacy.Options {
	if w.c == nil {
		return clientprivacy.Options{}
	}
	value, ok := w.c.Get(ClientErrorPrivacyRequestBodyKey)
	if !ok {
		return clientprivacy.Options{}
	}
	holder, ok := value.(interface{ Bytes() []byte })
	if !ok {
		return clientprivacy.Options{}
	}
	requestBody := holder.Bytes()
	if len(requestBody) == 0 {
		return clientprivacy.Options{}
	}
	return clientprivacy.Options{Keep: func(literal string) bool {
		if bytes.Contains(requestBody, []byte(literal)) {
			return true
		}
		// 部分客户端的 JSON 编码器会把 "/" 写成 "\/"。
		if strings.Contains(literal, "/") {
			return bytes.Contains(requestBody, []byte(strings.ReplaceAll(literal, "/", `\/`)))
		}
		return false
	}}
}
