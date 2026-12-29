package service

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/gin-gonic/gin"
)

// thinking 签名整流在「自动透传」与「OpenAI 协议转换」路径上的复用入口。
//
// /v1/messages 主路径（gateway_forward.go）原本就有签名整流：上游 400
// "Invalid `signature` in `thinking` block" 时，把历史 thinking block 降级成文本后在同账号
// 重试一次。但另外三条路径此前没有：
//   - API Key 自动透传（gateway_anthropic_passthrough.go）
//   - /v1/responses 转换（gateway_forward_as_responses.go）
//   - /v1/chat/completions 转换（gateway_forward_as_chat_completions.go）
//
// 混池型上游在池内切换账号时会偶发拒绝另一账号签发的签名（2026-11-23 线上约 0.15%），
// 这三条路径上的客户会直接看到 400。这里把同一套判定（shouldRectifySignatureError，
// 受「请求整流器」设置控制）和同一个降级函数（FilterThinkingBlocksForRetry）接过去。

// signatureRectifyMaxElapsed 是签名整流重试的时间预算：首个请求发出后超过这个时长才收到
// 400 就不再重试。普通重试预算 maxRetryElapsed（10s）对签名错误太短——混池上游往往在
// 池内自己重试 20~50 秒后才把 400 返回来，按 10s 算整流永远不会触发。4 分钟留在
// 公网入口「5 分钟内必须有首字节」的限制之内。
const signatureRectifyMaxElapsed = 4 * time.Minute

// signatureRectifyRetryBody 判断 resp 是否是应当整流的 thinking 签名 400。
//
// 返回 (filteredBody, true) 时，调用方应关闭 resp 并用 filteredBody 在同账号重发一次；
// 调用方必须自行保证只整流一次。返回 (nil, false) 时不需要重试，resp.Body 已被恢复为
// 可重新读取的状态，调用方按原有错误流程继续处理即可。
func (s *GatewayService) signatureRectifyRetryBody(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	resp *http.Response,
	body []byte,
	mappedModel string,
	upstreamURL string,
	passthrough bool,
	elapsed time.Duration,
) ([]byte, bool) {
	if s == nil || s.settingService == nil || account == nil {
		return nil, false
	}
	if resp == nil || resp.Body == nil || resp.StatusCode != http.StatusBadRequest {
		return nil, false
	}
	if elapsed >= signatureRectifyMaxElapsed {
		return nil, false
	}
	// 客户端已断开时不再为它多发一次上游请求。
	if ctx != nil && ctx.Err() != nil {
		return nil, false
	}

	respBody, readErr := s.readUpstreamErrorBody(resp)
	_ = resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(respBody))
	if readErr != nil {
		return nil, false
	}
	if !s.shouldRectifySignatureError(ctx, account, respBody, mappedModel) {
		return nil, false
	}

	filtered := FilterThinkingBlocksForRetry(body, mappedModel)
	if bytes.Equal(filtered, body) {
		// 没有可降级的 thinking 内容，重发同样的请求体没有意义。
		return nil, false
	}

	s.recordSignatureRectifyRetry(c, account, resp, respBody, upstreamURL, passthrough)
	logger.LegacyPrintf("service.gateway",
		"[warn] Account %d: thinking blocks have invalid signature, retrying with filtered blocks (passthrough=%v elapsed=%v)",
		account.ID, passthrough, elapsed.Round(time.Millisecond))
	return filtered, true
}

// recordSignatureRectifyRetry 把被整流掉的签名 400 记进运维错误日志，方便统计整流触发次数。
func (s *GatewayService) recordSignatureRectifyRetry(c *gin.Context, account *Account, resp *http.Response, respBody []byte, upstreamURL string, passthrough bool) {
	appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
		ProxyID:            opsUpstreamProxyID(account),
		ProxyName:          opsUpstreamProxyName(account),
		Platform:           account.Platform,
		AccountID:          account.ID,
		AccountName:        account.Name,
		UpstreamStatusCode: resp.StatusCode,
		UpstreamRequestID:  resp.Header.Get("x-request-id"),
		UpstreamURL:        upstreamURL,
		Passthrough:        passthrough,
		Kind:               "signature_error",
		Message:            extractUpstreamErrorMessage(respBody),
		Detail: func() string {
			if s.cfg != nil && s.cfg.Gateway.LogUpstreamErrorBody {
				return truncateString(string(respBody), s.cfg.Gateway.LogUpstreamErrorBodyMaxBytes)
			}
			return ""
		}(),
	})
}
