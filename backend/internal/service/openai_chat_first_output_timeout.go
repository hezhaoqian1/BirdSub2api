package service

import (
	"context"
	"fmt"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/gin-gonic/gin"
)

// chatFirstOutputGuard 限制原生 Chat Completions（raw CC 直转）上游「首个语义
// 输出」的等待时间。
//
// 背景：raw CC 直转（DeepSeek / Kimi / GLM 等国产 OpenAI 兼容供应商）用
// detachUpstreamContext 发上游请求，只在传输层受 response_header_timeout
// 约束；中继侧排队时既不返回响应头也不报错，客户端首字会被拖到几十秒乃至
// 几分钟，而网关侧完全无感（既没有错误、也没有失败切换）。此前只有 OpenAI
// Responses 路径有等价的首字超时保护，Chat Completions 没有任何对应机制。
//
// 语义：计时从发起上游请求开始，到首个非 usage-only 的 SSE data 行到达为止。
// 超时即取消上游请求并返回可失败切换的错误；此时尚未写出任何客户端字节，
// handler 会排除该账号重选，客户端无感。
type chatFirstOutputGuard struct {
	timeout time.Duration
	cancel  context.CancelFunc
	timer   *time.Timer
	fired   atomic.Bool
}

// newChatFirstOutputGuard 返回受保护的上下文与守卫。parent 必须是已经
// detach 过的上游上下文（context.WithoutCancel），否则请求取消会被误判为超时。
func newChatFirstOutputGuard(parent context.Context, timeout time.Duration) (context.Context, *chatFirstOutputGuard) {
	ctx, cancel := context.WithCancel(parent)
	guard := &chatFirstOutputGuard{timeout: timeout, cancel: cancel}
	guard.timer = time.AfterFunc(timeout, func() {
		guard.fired.Store(true)
		cancel()
	})
	return ctx, guard
}

// Timeout 返回配置的首字超时。
func (g *chatFirstOutputGuard) Timeout() time.Duration {
	if g == nil {
		return 0
	}
	return g.timeout
}

// Fired 报告首字超时是否已经触发。
func (g *chatFirstOutputGuard) Fired() bool {
	return g != nil && g.fired.Load()
}

// StopAfterFirstOutput 在首个语义输出到达后解除保护，避免长生成被截断。
func (g *chatFirstOutputGuard) StopAfterFirstOutput() {
	if g == nil {
		return
	}
	g.timer.Stop()
}

// Close 释放计时器并取消上游请求（幂等）。
func (g *chatFirstOutputGuard) Close() {
	if g == nil {
		return
	}
	g.timer.Stop()
	g.cancel()
}

// openAIChatFirstOutputTimeout 返回 raw CC 直转的首字超时；0 表示禁用。
func (s *OpenAIGatewayService) openAIChatFirstOutputTimeout() time.Duration {
	if s == nil || s.cfg == nil {
		return 0
	}
	seconds := s.cfg.Gateway.OpenAIChatFirstOutputTimeoutSeconds
	if seconds <= 0 {
		return 0
	}
	return time.Duration(seconds) * time.Second
}

// newOpenAIChatFirstOutputTimeoutError 记录一次首字超时并构造失败切换错误。
// phase 区分阻塞发生在等待响应头还是等待首个 SSE 数据行。
func (s *OpenAIGatewayService) newOpenAIChatFirstOutputTimeoutError(
	c *gin.Context,
	account *Account,
	startTime time.Time,
	originalModel string,
	upstreamModel string,
	timeout time.Duration,
	phase string,
	responseHeaders http.Header,
) *UpstreamFailoverError {
	elapsed := time.Since(startTime)
	headers := http.Header{}
	if responseHeaders != nil {
		headers = responseHeaders.Clone()
	}
	requestID := ""
	if responseHeaders != nil {
		requestID = firstNonEmpty(
			responseHeaders.Get("x-request-id"),
			responseHeaders.Get("x-oneapi-request-id"),
		)
	}
	if account != nil {
		logger.LegacyPrintf(
			"service.openai_gateway",
			"OpenAI chat first output timeout: account=%d model=%s upstream_model=%s phase=%s elapsed=%s limit=%s",
			account.ID, originalModel, upstreamModel, phase, elapsed, timeout,
		)
		appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
			ProxyID:   opsUpstreamProxyID(account),
			ProxyName: opsUpstreamProxyName(account),
			Platform:  account.Platform, AccountID: account.ID, AccountName: account.Name,
			UpstreamStatusCode: http.StatusGatewayTimeout, UpstreamRequestID: requestID,
			Kind:    "first_output_timeout",
			Message: "Chat Completions upstream produced no semantic output before the deadline",
			Detail:  fmt.Sprintf("phase=%s elapsed_ms=%d timeout_ms=%d", phase, elapsed.Milliseconds(), timeout.Milliseconds()),
		})
	}
	return &UpstreamFailoverError{
		StatusCode:               http.StatusGatewayTimeout,
		ResponseBody:             []byte(`{"error":{"type":"first_output_timeout","message":"Upstream produced no output before the deadline"}}`),
		ResponseHeaders:          headers,
		SafeToFailoverAfterWrite: true,
		Reason:                   OpenAIFirstOutputTimeoutReason,
	}
}

// OpenAIFirstOutputTimeoutReason 标记「上游迟迟不出首个语义输出」。handler 用它
// 限制首字类换号的次数：一次换号是止损，多轮换号只会让客户等更久
// （N 个账号 × 期限），所以与 Responses 路径一致，只允许换一次。
const OpenAIFirstOutputTimeoutReason GatewayFailureReason = "openai_first_output_timeout"

// IsOpenAIFirstOutputTimeout 报告该错误是否由首字期限触发。
func (e *UpstreamFailoverError) IsOpenAIFirstOutputTimeout() bool {
	return e != nil && e.Reason == OpenAIFirstOutputTimeoutReason
}
