//go:build unit

package service

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// compact-2026-01-12 单独就能授权 context_management（压缩触发器 compact_20260112），
// 不能因为缺 context-management beta 就把字段剥掉。
func TestSanitizeAnthropicBodyForBetaTokens_CompactBetaKeepsContextManagement(t *testing.T) {
	body := []byte(`{"model":"claude-opus-5-5","context_management":{"edits":[{"type":"compact_20260112"}]},"messages":[]}`)

	out, changed := sanitizeAnthropicBodyForBetaTokens(body, "oauth-2025-04-20, compact-2026-01-12")
	require.False(t, changed)
	require.Equal(t, "compact_20260112", gjson.GetBytes(out, "context_management.edits.0.type").String())

	out, changed = sanitizeAnthropicBodyForBetaTokens(body, "oauth-2025-04-20,interleaved-thinking-2025-05-14")
	require.True(t, changed)
	require.False(t, gjson.GetBytes(out, "context_management").Exists())
}
