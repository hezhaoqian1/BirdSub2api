//go:build unit

package service

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

func deepSeekFillContentTestAccount(platform string, value any) *Account {
	account := rawChatCompletionsTestAccount()
	account.Platform = platform
	account.Extra = map[string]any{}
	if value != nil {
		account.Extra[deepSeekFillAssistantContentExtraKey] = value
	}
	return account
}

func TestFillDeepSeekChatAssistantContent(t *testing.T) {
	on := deepSeekFillContentTestAccount(PlatformDeepseek, true)

	// 期望值按字节比较：除了补上的字段，其余内容一个字节都不能变。
	filled := []struct{ name, body, want string }{
		{
			"reasoning only",
			`{"model":"m","messages":[{"role":"user","content":"hi"},{"role":"assistant","reasoning_content":" "},{"role":"user","content":"again"}]}`,
			`{"model":"m","messages":[{"role":"user","content":"hi"},{"role":"assistant","reasoning_content":" ","content":""},{"role":"user","content":"again"}]}`,
		},
		{
			"content null",
			`{"messages":[{"role":"assistant","content":null,"reasoning_content":"r"}],"stream":true}`,
			`{"messages":[{"role":"assistant","content":"","reasoning_content":"r"}],"stream":true}`,
		},
		{
			"bare assistant message",
			`{"messages":[{"role":"assistant"}]}`,
			`{"messages":[{"role":"assistant","content":""}]}`,
		},
		{
			"empty tool_calls list",
			`{"messages":[{"role":"assistant","tool_calls":[]}]}`,
			`{"messages":[{"role":"assistant","tool_calls":[],"content":""}]}`,
		},
		{
			"several messages, others untouched",
			`{"messages":[{"role":"assistant","reasoning_content":"a"}, {"role":"assistant","content":"kept"},{"role":"assistant","tool_calls":[{"id":"c1"}]},{ "role" : "assistant" , "content" : null }]}`,
			`{"messages":[{"role":"assistant","reasoning_content":"a","content":""}, {"role":"assistant","content":"kept"},{"role":"assistant","tool_calls":[{"id":"c1"}]},{ "role" : "assistant" , "content" : "" }]}`,
		},
	}
	for _, tc := range filled {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, string(fillDeepSeekChatAssistantContent(on, []byte(tc.body))))
		})
	}

	untouched := []string{
		``,
		`{"model":"m"}`,
		`{"messages":"not a list"}`,
		`{"messages":[]}`,
		`{"messages":[{"role":"assistant","content":""}]}`,
		`{"messages":[{"role":"assistant","content":"text","reasoning_content":"r"}]}`,
		`{"messages":[{"role":"assistant","content":[]}]}`,
		`{"messages":[{"role":"assistant","reasoning_content":"r","tool_calls":[{"id":"c1","type":"function"}]}]}`,
		`{"messages":[{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function"}]}]}`,
		`{"messages":[{"role":"user"},{"role":"tool","tool_call_id":"c1"},{"role":"system","content":null}]}`,
		`{"messages":[{"role":"user","content":"{\"role\":\"assistant\"}"},"assistant",null]}`,
		// 请求体不是合法 JSON 时不改写。
		`{"messages":[{"role":"assistant"}`,
	}
	for _, body := range untouched {
		require.Equal(t, body, string(fillDeepSeekChatAssistantContent(on, []byte(body))))
	}
}

func TestFillDeepSeekChatAssistantContentMatchesSequentialSet(t *testing.T) {
	on := deepSeekFillContentTestAccount(PlatformDeepseek, true)

	var b strings.Builder
	b.WriteString(`{"model":"deepseek-v4.1-flash","messages":[{"role":"system","content":"s"}`)
	var missing []int
	for i := 1; i <= 60; i++ {
		switch i % 4 {
		case 0:
			b.WriteString(`,{"role":"assistant","reasoning_content":"思考 ` + strconv.Itoa(i) + `"}`)
			missing = append(missing, i)
		case 1:
			b.WriteString(`,{"role":"user","content":"q` + strconv.Itoa(i) + `"}`)
		case 2:
			b.WriteString(`,{"role":"assistant","reasoning_content":"r","tool_calls":[{"id":"c` + strconv.Itoa(i) + `"}]}`)
		default:
			b.WriteString(`,{"role":"tool","tool_call_id":"c","content":"ok"}`)
		}
	}
	b.WriteString(`],"stream":true}`)
	body := b.String()

	want := []byte(body)
	for _, i := range missing {
		var err error
		want, err = sjson.SetBytes(want, "messages."+strconv.Itoa(i)+".content", "")
		require.NoError(t, err)
	}
	got := fillDeepSeekChatAssistantContent(on, []byte(body))
	require.Equal(t, string(want), string(got))
	require.Len(t, missing, 15)
	// 再过一遍不再有改动：同一条历史每次都补成同样的字节。
	require.Equal(t, string(got), string(fillDeepSeekChatAssistantContent(on, got)))
}

func TestFillDeepSeekChatAssistantContentRequiresAccountSwitch(t *testing.T) {
	body := `{"messages":[{"role":"assistant","reasoning_content":" "}]}`
	for name, account := range map[string]*Account{
		"nil account":    nil,
		"nil extra":      {Platform: PlatformDeepseek},
		"missing":        deepSeekFillContentTestAccount(PlatformDeepseek, nil),
		"false":          deepSeekFillContentTestAccount(PlatformDeepseek, false),
		"string ignored": deepSeekFillContentTestAccount(PlatformDeepseek, "true"),
		"other platform": deepSeekFillContentTestAccount(PlatformKimi, true),
	} {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, body, string(fillDeepSeekChatAssistantContent(account, []byte(body))))
		})
	}
}

func TestForwardAsRawChatCompletions_DeepSeekFillAssistantContent(t *testing.T) {
	body := `{"model":"deepseek-v4.1-flash","messages":[{"role":"user","content":"hi"},{"role":"assistant","reasoning_content":" "},{"role":"user","content":"again"}]}`

	upstream, _ := forwardRawChatWithDefaultEffort(t, context.Background(), deepSeekFillContentTestAccount(PlatformDeepseek, true), body)
	content := gjson.GetBytes(upstream.lastBody, "messages.1.content")
	require.True(t, content.Exists())
	require.Equal(t, gjson.String, content.Type)
	require.Equal(t, "", content.String())
	require.Equal(t, " ", gjson.GetBytes(upstream.lastBody, "messages.1.reasoning_content").String())
	require.Equal(t, "again", gjson.GetBytes(upstream.lastBody, "messages.2.content").String())

	upstream, _ = forwardRawChatWithDefaultEffort(t, context.Background(), deepSeekFillContentTestAccount(PlatformDeepseek, nil), body)
	require.False(t, gjson.GetBytes(upstream.lastBody, "messages.1.content").Exists())
}
