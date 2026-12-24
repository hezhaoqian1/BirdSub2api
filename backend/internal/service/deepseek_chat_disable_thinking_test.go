//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func deepSeekThinkingOffTestAccount(platform string, value any) *Account {
	account := rawChatCompletionsTestAccount()
	account.Platform = platform
	account.Extra = map[string]any{}
	if value != nil {
		account.Extra[deepSeekThinkingOffViaEffortExtraKey] = value
	}
	return account
}

func TestRewriteDeepSeekChatDisabledThinking(t *testing.T) {
	on := deepSeekThinkingOffTestAccount(PlatformDeepseek, true)

	rewritten := []struct{ name, body, want string }{
		{"disabled only", `{"model":"m","thinking":{"type":"disabled"},"messages":[]}`, `{"model":"m","messages":[],"reasoning_effort":"none"}`},
		{"disabled with none", `{"model":"m","thinking":{"type":"disabled"},"reasoning_effort":"none"}`, `{"model":"m","reasoning_effort":"none"}`},
		{"disabled wins over an effort level", `{"reasoning_effort":"high","thinking":{"type":"disabled"}}`, `{"reasoning_effort":"none"}`},
		{"case and spaces", `{"thinking":{"type":" Disabled "},"model":"m"}`, `{"model":"m","reasoning_effort":"none"}`},
	}
	for _, tc := range rewritten {
		t.Run(tc.name, func(t *testing.T) {
			require.JSONEq(t, tc.want, string(rewriteDeepSeekChatDisabledThinking(on, []byte(tc.body))))
		})
	}

	untouched := []string{
		``,
		`{"model":"m","messages":[]}`,
		`{"model":"m","reasoning_effort":"none"}`,
		`{"model":"m","thinking":{"type":"enabled"},"reasoning_effort":"max"}`,
		`{"model":"m","thinking":null}`,
		`{"messages":[{"role":"user","content":"\"thinking\":{\"type\":\"disabled\"}"}]}`,
	}
	for _, body := range untouched {
		require.Equal(t, body, string(rewriteDeepSeekChatDisabledThinking(on, []byte(body))))
	}
}

func TestRewriteDeepSeekChatDisabledThinkingRequiresAccountSwitch(t *testing.T) {
	body := `{"model":"m","thinking":{"type":"disabled"}}`
	for name, account := range map[string]*Account{
		"nil account":    nil,
		"nil extra":      {Platform: PlatformDeepseek},
		"missing":        deepSeekThinkingOffTestAccount(PlatformDeepseek, nil),
		"false":          deepSeekThinkingOffTestAccount(PlatformDeepseek, false),
		"string ignored": deepSeekThinkingOffTestAccount(PlatformDeepseek, "true"),
		"other platform": deepSeekThinkingOffTestAccount(PlatformKimi, true),
	} {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, body, string(rewriteDeepSeekChatDisabledThinking(account, []byte(body))))
		})
	}
}

func TestForwardAsRawChatCompletions_DeepSeekThinkingOffViaEffort(t *testing.T) {
	body := `{"model":"deepseek-v4.1-flash","thinking":{"type":"disabled"},"messages":[{"role":"user","content":"hi"}]}`

	upstream, result := forwardRawChatWithDefaultEffort(t, context.Background(), deepSeekThinkingOffTestAccount(PlatformDeepseek, true), body)
	require.False(t, gjson.GetBytes(upstream.lastBody, "thinking").Exists())
	require.Equal(t, "none", gjson.GetBytes(upstream.lastBody, "reasoning_effort").String())
	require.Equal(t, "hi", gjson.GetBytes(upstream.lastBody, "messages.0.content").String())
	require.NotNil(t, result.ReasoningEffort)
	require.Equal(t, "none", *result.ReasoningEffort)

	upstream, _ = forwardRawChatWithDefaultEffort(t, context.Background(), deepSeekThinkingOffTestAccount(PlatformDeepseek, nil), body)
	require.Equal(t, "disabled", gjson.GetBytes(upstream.lastBody, "thinking.type").String())
	require.False(t, gjson.GetBytes(upstream.lastBody, "reasoning_effort").Exists())
}
