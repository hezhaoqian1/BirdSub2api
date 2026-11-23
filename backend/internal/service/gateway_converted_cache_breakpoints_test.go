//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func countCacheControl(body []byte) int {
	return strings.Count(string(body), `"cache_control":{"type":"ephemeral"}`)
}

func TestApplyConvertedCacheBreakpoints_InjectsFourStableBreakpoints(t *testing.T) {
	body := []byte(`{"model":"claude-fable-5-2","system":[{"type":"text","text":"You are Codex."}],` +
		`"tools":[{"name":"exec_command","input_schema":{"type":"object"}},{"name":"write_stdin","input_schema":{"type":"object"}}],` +
		`"messages":[` +
		`{"role":"user","content":[{"type":"text","text":"first"}]},` +
		`{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"exec_command","input":{}}]},` +
		`{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"ok"}]},` +
		`{"role":"assistant","content":[{"type":"tool_use","id":"toolu_2","name":"exec_command","input":{}}]},` +
		`{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_2","content":"done"}]}]}`)

	out := applyConvertedCacheBreakpoints(body)

	require.True(t, gjson.ValidBytes(out))
	require.Equal(t, 4, countCacheControl(out), "tools + system + last message + second-to-last user message")
	require.False(t, gjson.GetBytes(out, "tools.0.cache_control").Exists())
	require.Equal(t, "ephemeral", gjson.GetBytes(out, "tools.1.cache_control.type").String())
	require.Equal(t, "ephemeral", gjson.GetBytes(out, "system.0.cache_control.type").String())
	require.Equal(t, "ephemeral", gjson.GetBytes(out, "messages.4.content.0.cache_control.type").String())
	require.Equal(t, "ephemeral", gjson.GetBytes(out, "messages.2.content.0.cache_control.type").String())
	require.False(t, gjson.GetBytes(out, "messages.0.content.0.cache_control").Exists())
	// 裸断点：不写 ttl，兼容不支持显式 ttl 的中转上游。
	require.False(t, gjson.GetBytes(out, "tools.1.cache_control.ttl").Exists())
	require.NotContains(t, string(out), `"ttl"`)

	// 幂等：已经有断点的请求体不会再被改写。
	require.Equal(t, string(out), string(applyConvertedCacheBreakpoints(out)))
}

func TestApplyConvertedCacheBreakpoints_ShortConversationOnlyMarksLastMessage(t *testing.T) {
	body := []byte(`{"model":"claude-opus-5-5","messages":[{"role":"user","content":"hello there"}]}`)

	out := applyConvertedCacheBreakpoints(body)

	require.Equal(t, 1, countCacheControl(out))
	require.Equal(t, "text", gjson.GetBytes(out, "messages.0.content.0.type").String())
	require.Equal(t, "hello there", gjson.GetBytes(out, "messages.0.content.0.text").String())
	require.Equal(t, "ephemeral", gjson.GetBytes(out, "messages.0.content.0.cache_control.type").String())
}

func TestApplyConvertedCacheBreakpoints_StringSystemIsUpgradedToBlock(t *testing.T) {
	body := []byte(`{"model":"claude-opus-5-5","system":"line \"one\"\nline two","messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]}`)

	out := applyConvertedCacheBreakpoints(body)

	require.True(t, gjson.ValidBytes(out))
	require.Equal(t, "line \"one\"\nline two", gjson.GetBytes(out, "system.0.text").String())
	require.Equal(t, "ephemeral", gjson.GetBytes(out, "system.0.cache_control.type").String())
}

func TestApplyConvertedCacheBreakpoints_SkipsUncacheableBlocks(t *testing.T) {
	// 最后一条消息以 thinking / 空 text 结尾：断点必须落在前面的可缓存 block 上。
	body := []byte(`{"model":"claude-opus-5-5","system":[{"type":"text","text":""}],"messages":[` +
		`{"role":"user","content":[{"type":"text","text":"q"}]},` +
		`{"role":"assistant","content":[{"type":"text","text":"answer"},{"type":"thinking","thinking":"","signature":"sig"},{"type":"text","text":""}]}]}`)

	out := applyConvertedCacheBreakpoints(body)

	require.Equal(t, 1, countCacheControl(out))
	require.Equal(t, "ephemeral", gjson.GetBytes(out, "messages.1.content.0.cache_control.type").String())
	require.False(t, gjson.GetBytes(out, "messages.1.content.1.cache_control").Exists())
	require.False(t, gjson.GetBytes(out, "messages.1.content.2.cache_control").Exists())
	require.False(t, gjson.GetBytes(out, "system.0.cache_control").Exists(), "empty system text cannot carry cache_control")
}

func TestApplyConvertedCacheBreakpoints_SkipsDeferredLoadingTools(t *testing.T) {
	body := []byte(`{"model":"claude-opus-5-5","tools":[{"name":"a","input_schema":{}},{"name":"b","input_schema":{},"defer_loading":true}],` +
		`"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]}`)

	out := applyConvertedCacheBreakpoints(body)

	require.Equal(t, "ephemeral", gjson.GetBytes(out, "tools.0.cache_control.type").String())
	require.False(t, gjson.GetBytes(out, "tools.1.cache_control").Exists())
}

func TestApplyConvertedCacheBreakpoints_RespectsClientBreakpoints(t *testing.T) {
	cases := map[string]string{
		"message block": `{"model":"claude-opus-5-5","system":[{"type":"text","text":"sys"}],"messages":[{"role":"user","content":[{"type":"text","text":"hi","cache_control":{"type":"ephemeral","ttl":"1h"}}]}]}`,
		"system block":  `{"model":"claude-opus-5-5","system":[{"type":"text","text":"sys","cache_control":{"type":"ephemeral"}}],"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]}`,
		"tool":          `{"model":"claude-opus-5-5","tools":[{"name":"a","input_schema":{},"cache_control":{"type":"ephemeral"}}],"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]}`,
		"top level":     `{"model":"claude-opus-5-5","cache_control":{"type":"ephemeral"},"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, body, string(applyConvertedCacheBreakpoints([]byte(body))))
		})
	}
}

func TestApplyConvertedCacheBreakpoints_ConversationTextMentioningCacheControlIsNotABreakpoint(t *testing.T) {
	// 正文和工具入参里出现 cache_control 字样，不代表客户端打了断点。
	body := []byte(`{"model":"claude-opus-5-5","messages":[` +
		`{"role":"user","content":[{"type":"text","text":"what does \"cache_control\" do?"}]},` +
		`{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"grep","input":{"cache_control":"needle"}}]},` +
		`{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"found"}]}]}`)

	out := applyConvertedCacheBreakpoints(body)

	require.Equal(t, "ephemeral", gjson.GetBytes(out, "messages.2.content.0.cache_control.type").String())
	require.Equal(t, "needle", gjson.GetBytes(out, "messages.1.content.0.input.cache_control").String())
}

func TestApplyConvertedCacheBreakpoints_InvalidBodyUnchanged(t *testing.T) {
	require.Nil(t, applyConvertedCacheBreakpoints(nil))
	require.Equal(t, `{"messages":`, string(applyConvertedCacheBreakpoints([]byte(`{"messages":`))))
	require.Equal(t, `{"model":"claude-opus-5-5"}`, string(applyConvertedCacheBreakpoints([]byte(`{"model":"claude-opus-5-5"}`))))
}

func TestShouldApplyConvertedCacheBreakpoints(t *testing.T) {
	apiKey := &Account{Platform: PlatformAnthropic, Type: AccountTypeAPIKey}
	require.True(t, shouldApplyConvertedCacheBreakpoints(apiKey, "claude-fable-5-2"))
	require.True(t, shouldApplyConvertedCacheBreakpoints(apiKey, "claude-opus-5-5"))

	// 第三方模型走 Anthropic 兼容端点：不介入。
	require.False(t, shouldApplyConvertedCacheBreakpoints(apiKey, "deepseek-v4-pro"))
	require.False(t, shouldApplyConvertedCacheBreakpoints(apiKey, "glm-5.3"))
	require.False(t, shouldApplyConvertedCacheBreakpoints(apiKey, ""))
	// OAuth 由 Claude Code 伪装链路负责断点。
	require.False(t, shouldApplyConvertedCacheBreakpoints(&Account{Platform: PlatformAnthropic, Type: AccountTypeOAuth}, "claude-opus-5-5"))
	require.False(t, shouldApplyConvertedCacheBreakpoints(&Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}, "claude-opus-5-5"))
	require.False(t, shouldApplyConvertedCacheBreakpoints(nil, "claude-opus-5-5"))

	// 应急开关。
	prev := convertedCacheBreakpointsDisabled
	convertedCacheBreakpointsDisabled = true
	t.Cleanup(func() { convertedCacheBreakpointsDisabled = prev })
	require.False(t, shouldApplyConvertedCacheBreakpoints(apiKey, "claude-fable-5-2"))
	body := []byte(`{"model":"claude-fable-5-2","messages":[{"role":"user","content":"hi"}]}`)
	require.Equal(t, string(body), string(applyConvertedCacheBreakpointsForAccount(apiKey, body, "claude-fable-5-2")))
}

// 端到端：OpenAI 协议进来、API Key 账号出去的请求，发给上游的 body 必须带缓存断点。
func TestConvertedPaths_APIKeyAccountUpstreamBodyCarriesCacheBreakpoints(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, chat := range []bool{false, true} {
		name := "responses"
		body := `{"model":"claude-fable-5-2","instructions":"You are a coding agent.","input":[{"role":"user","content":"hello"}],` +
			`"tools":[{"type":"function","name":"exec_command","description":"run","parameters":{"type":"object","properties":{}}}]}`
		if chat {
			name = "chat_completions"
			body = `{"model":"claude-fable-5-2","messages":[{"role":"system","content":"You are a coding agent."},{"role":"user","content":"hello"}],` +
				`"tools":[{"type":"function","function":{"name":"exec_command","description":"run","parameters":{"type":"object","properties":{}}}}]}`
		}
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/"+name, strings.NewReader(body))
			upstream := &anthropicHTTPUpstreamRecorder{resp: &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(namespaceToolAnthropicStream()))}}
			svc := &GatewayService{cfg: &config.Config{}, httpUpstream: upstream}
			account := &Account{ID: 1, Platform: PlatformAnthropic, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "fixture-key"}}

			var err error
			if chat {
				_, err = svc.ForwardAsChatCompletions(context.Background(), c, account, []byte(body), nil)
			} else {
				_, err = svc.ForwardAsResponses(context.Background(), c, account, []byte(body), nil)
			}
			require.NoError(t, err)
			require.NotNil(t, upstream.lastReq)

			sent := upstream.lastBody
			require.Equal(t, "ephemeral", gjson.GetBytes(sent, "system.0.cache_control.type").String(), string(sent))
			lastTool := len(gjson.GetBytes(sent, "tools").Array()) - 1
			require.GreaterOrEqual(t, lastTool, 0)
			require.Equal(t, "ephemeral", gjson.GetBytes(sent, "tools."+strconv.Itoa(lastTool)+".cache_control.type").String(), string(sent))
			lastMsg := len(gjson.GetBytes(sent, "messages").Array()) - 1
			lastBlock := len(gjson.GetBytes(sent, "messages."+strconv.Itoa(lastMsg)+".content").Array()) - 1
			require.Equal(t, "ephemeral", gjson.GetBytes(sent, "messages."+strconv.Itoa(lastMsg)+".content."+strconv.Itoa(lastBlock)+".cache_control.type").String(), string(sent))
			require.LessOrEqual(t, countCacheControl(sent), 4)
		})
	}
}
