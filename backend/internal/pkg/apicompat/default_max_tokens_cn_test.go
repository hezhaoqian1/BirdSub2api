package apicompat

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCNDefaultMaxTokens(t *testing.T) {
	tests := map[string]int{
		"kimi-k3.1-pro":      cnDefaultMaxTokens128K,
		"Kimi-K3":            cnDefaultMaxTokens128K,
		"[量]kimi-k3.1-pro":   cnDefaultMaxTokens128K,
		"moonshotai/kimi-k4": cnDefaultMaxTokens128K,
		"kimi-k3-256k":       cnDefaultMaxTokens32K,
		"kimi-k2.8-turbo":    cnDefaultMaxTokens128K,
		"kimi-k2-thinking":   cnDefaultMaxTokens32K,
		"kimi-for-coding":    cnDefaultMaxTokens32K,
		"kimi-latest":        cnDefaultMaxTokens32K,
		"kimi-k1.5":          0,
		"kimi-vl-a":          0,
		"moonshot-v1-128k":   0,
		"MiniMax-M4":         cnDefaultMaxTokens128K,
		"MiniMax-M3.1-Flash": cnDefaultMaxTokens128K,
		"minimax-m2.5":       cnDefaultMaxTokens64K,
		"minimax-m1":         0,
		"minimax-music-01":   0,
		"minimax-hailuo-02":  0,
		"claude-opus-5-5":    0,
		"deepseek-v4-pro":    0,
		"":                   0,
	}
	for model, want := range tests {
		require.Equal(t, want, cnDefaultMaxTokens(model), model)
	}
}

func TestResponsesToAnthropicRequestDefaultMaxTokens(t *testing.T) {
	convert := func(model string, limit *int) int {
		req := &ResponsesRequest{Model: model, Input: []byte(`"hi"`), MaxOutputTokens: limit}
		out, err := ResponsesToAnthropicRequest(req)
		require.NoError(t, err)
		return out.MaxTokens
	}
	explicit := 1234

	require.Equal(t, cnDefaultMaxTokens128K, convert("kimi-k3.1-pro", nil))
	require.Equal(t, cnDefaultMaxTokens128K, convert("MiniMax-M4", nil))
	require.Equal(t, 8192, convert("some-unknown-model", nil))
	// 客户端给了上限就原样用。
	require.Equal(t, explicit, convert("kimi-k3.1-pro", &explicit))
}
