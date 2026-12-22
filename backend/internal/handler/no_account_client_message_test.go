package handler

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// 选不到账号时返回给客户端的文案是固定的，不得带调度内部诊断。
func TestNoAvailableAccountsClientMessageHidesSchedulerDiagnostics(t *testing.T) {
	for _, msg := range []string{noAvailableAccountsClientMessage, profitVetoExhaustedMessage} {
		lower := strings.ToLower(msg)
		// 运维侧按该关键字归类"无可用账号"。
		require.Contains(t, lower, opsErrNoAvailableAccounts)
		for _, leak := range []string{"total=", "eligible=", "unschedulable=", "model_rate_limited", "profit", "pricing restriction", "supporting model"} {
			require.NotContains(t, lower, leak)
		}
	}
	require.NotContains(t, strings.ToLower(upstreamRequestFailedClientMessage), "http")
}
