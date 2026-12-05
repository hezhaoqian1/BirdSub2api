//go:build unit

package handler

import (
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// 首字超时换号只允许一次：第二次起直接判为耗尽，避免 N 个账号 × 期限
// 让客户等上几分钟。
func TestOpenAIChatFirstOutputFailoverExhausted(t *testing.T) {
	err := &service.UpstreamFailoverError{
		StatusCode:               http.StatusGatewayTimeout,
		SafeToFailoverAfterWrite: true,
		Reason:                   service.OpenAIFirstOutputTimeoutReason,
	}
	require.True(t, err.IsOpenAIFirstOutputTimeout())

	count := 0
	require.False(t, openAIChatFirstOutputFailoverExhausted(err, &count), "first timeout should switch once")
	require.Equal(t, 1, count)
	require.True(t, openAIChatFirstOutputFailoverExhausted(err, &count), "second timeout must not switch again")
	require.Equal(t, 1, count, "exhausted call must not consume budget")
}

// 其他类型的上游错误不受这个上界影响，仍旧走 maxAccountSwitches。
func TestOpenAIChatFirstOutputFailoverExhaustedIgnoresOtherErrors(t *testing.T) {
	for _, err := range []*service.UpstreamFailoverError{
		nil,
		{StatusCode: http.StatusBadGateway},
		{StatusCode: http.StatusTooManyRequests},
	} {
		count := 0
		require.False(t, openAIChatFirstOutputFailoverExhausted(err, &count))
		require.Zero(t, count)
	}
	require.False(t, openAIChatFirstOutputFailoverExhausted(
		&service.UpstreamFailoverError{Reason: service.OpenAIFirstOutputTimeoutReason}, nil,
	))
}
