//go:build unit

package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// DeepSeek 原生 Responses 的 none 是"关闭思考"开关，不能当成可省略的占位值删掉。
func TestDeepSeekNativeResponsesKeepsNoneReasoningEffort(t *testing.T) {
	body := []byte(`{"reasoning":{"effort":"none"},"reasoning_effort":"none","tool_choice":{"type":"function","name":"lookup"}}`)

	native := &Account{Platform: PlatformDeepseek, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_protocol": APIProtocolResponses}}
	require.True(t, isDeepSeekNativeResponsesAccount(native))
	out, err := filterOpenAIResponsesNoneReasoningEffortForAccount(native, body)
	require.NoError(t, err)
	require.Equal(t, string(body), string(out))

	// 只走 Chat Completions 的 DeepSeek 账号、以及其它平台，维持原规则。
	chatOnly := &Account{Platform: PlatformDeepseek, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_protocol": APIProtocolChatCompletions}}
	require.False(t, isDeepSeekNativeResponsesAccount(chatOnly))
	require.False(t, isDeepSeekNativeResponsesAccount(&Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}))
	require.False(t, isDeepSeekNativeResponsesAccount(nil))
}
