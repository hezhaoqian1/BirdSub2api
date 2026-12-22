//go:build unit

package service

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestNormalizeDeepSeekChatMaxTokens(t *testing.T) {
	deepseek := &Account{Platform: PlatformDeepseek}

	t.Run("renames max_completion_tokens", func(t *testing.T) {
		out := normalizeDeepSeekChatMaxTokens(deepseek, []byte(`{"model":"deepseek-v4-flash","max_completion_tokens":1000000,"messages":[]}`))
		require.False(t, gjson.GetBytes(out, "max_completion_tokens").Exists())
		// 原样保留整数文本，不能变成科学计数法。
		require.Equal(t, "1000000", gjson.GetBytes(out, "max_tokens").Raw)
		require.Equal(t, "deepseek-v4-flash", gjson.GetBytes(out, "model").String())
	})

	t.Run("max_tokens wins when both are present", func(t *testing.T) {
		body := []byte(`{"max_tokens":100,"max_completion_tokens":200}`)
		require.Equal(t, string(body), string(normalizeDeepSeekChatMaxTokens(deepseek, body)))
	})

	t.Run("null max_tokens is replaced", func(t *testing.T) {
		out := normalizeDeepSeekChatMaxTokens(deepseek, []byte(`{"max_tokens":null,"max_completion_tokens":200}`))
		require.Equal(t, int64(200), gjson.GetBytes(out, "max_tokens").Int())
		require.False(t, gjson.GetBytes(out, "max_completion_tokens").Exists())
	})

	t.Run("untouched without the field", func(t *testing.T) {
		body := []byte(`{"max_tokens":100,"messages":[{"role":"user","content":"max_completion_tokens"}]}`)
		require.Equal(t, string(body), string(normalizeDeepSeekChatMaxTokens(deepseek, body)))
	})

	t.Run("other platforms keep their own contract", func(t *testing.T) {
		body := []byte(`{"model":"gpt-6-sol","max_completion_tokens":200}`)
		require.Equal(t, string(body), string(normalizeDeepSeekChatMaxTokens(&Account{Platform: PlatformOpenAI}, body)))
		require.Equal(t, string(body), string(normalizeDeepSeekChatMaxTokens(&Account{Platform: PlatformKimi}, body)))
		require.Equal(t, string(body), string(normalizeDeepSeekChatMaxTokens(nil, body)))
	})
}
