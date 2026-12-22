package clientprivacy

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// 官方厂商的标准报错客户端会解析，必须一个字节都不动。
func TestTextKeepsStandardVendorErrors(t *testing.T) {
	for _, msg := range []string{
		"prompt is too long: 250000 tokens > 200000 maximum",
		"messages.1.content.0: Invalid `signature` in `thinking` block",
		"messages.0.content.1.image.source.base64.data: Image format image/webp not supported",
		"tools.0.custom.name: String should match pattern '^[a-zA-Z0-9_-]{1,128}$'",
		"messages.3.content.0.tool_use.id: Field required",
		"max_tokens: 200000 > 128000, which is the maximum allowed number of output tokens for claude-opus-5-5",
		"`temperature` is deprecated for this model.",
		"top_p: range: 0..1",
		"This model's maximum context length is 1048576 tokens. However, your messages resulted in 1200000 tokens.",
		"You exceeded your current quota, please check your plan and billing details. For more information on this error, read the docs: https://platform.openai.com/docs/guides/error-codes/api-errors.",
		"Invalid prompt: your prompt was flagged as potentially violating our usage policy. Please try again with a different prompt: https://platform.openai.com/docs/guides/reasoning#advice-on-prompting",
		"This request triggered cyber-related safeguards. To learn about the Cyber Verification Program and apply for access, visit our help center: https://support.claude.com/en/articles/123",
		"The encrypted content WkhGQQ== could not be verified. Reason: Encrypted content could not be decrypted or parsed.",
		"An assistant message with 'tool_calls' must be followed by tool messages responding to each 'tool_call_id'.",
		"Claude Code 2.1.210 does not support this model; version 2.1.280 or newer is required",
		"API key 额度已用完",
		"请求参数错误：The upstream rejected the request.",
		"No available accounts for this model right now, please retry later / 当前该模型暂无可用线路，请稍后重试",
		"Unsupported value: 'messages[3].role' does not support 'developer' with this model.",
		"",
	} {
		require.Equal(t, msg, Text(msg), msg)
	}
}

func TestTextRemovesUpstreamTraces(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"relay request id suffix", "top_p: range: 0..1 (request id: 20261217003501123456abcDEF)", "top_p: range: 0..1"},
		{"relay request id fullwidth", "您的部分请求仍在结算中，请稍后重试（request id: 2026121700350112）", "您的部分请求仍在结算中，请稍后重试"},
		{"official request id hint", "The server had an error. (Please include the request ID req_abc123XYZ in your message.)", "The server had an error."},
		{"relay url", `Post "https://api.some-relay.xyz/v1/chat/completions": EOF`, `Post "[redacted]": EOF`},
		{"relay url with ip", `Post "http://51.222.42.218:17777/v1/messages": dial tcp 51.222.42.218:17777: i/o timeout`, `Post "[redacted]": dial tcp [redacted]: i/o timeout`},
		{"tcp addresses", "read tcp 10.198.62.119:37274->148.113.222.231:443: read: connection timed out", "read tcp [redacted]->[redacted]: read: connection timed out"},
		{"dns lookup", "dial tcp: lookup api.some-relay.cc on 10.0.0.2:53: no such host", "dial tcp: lookup [redacted] on [redacted]: no such host"},
		{"relay key", "Incorrect API key provided: sk-abcd****************wxyz.", "Incorrect API key provided: [redacted]."},
		{"qq group", "当前分组负载已饱和，请加入QQ群：123456789 获取最新线路", "当前分组负载已饱和，请加入[redacted] 获取最新线路"},
		{"wechat", "服务到期，续费请联系微信: relay_admin01", "服务到期，续费请联系[redacted]"},
		{"telegram", "Contact us on Telegram: @relay_support for help", "Contact us on [redacted] for help"},
		{"vendor email", "contact admin@some-relay.xyz to raise your limit", "contact [redacted] to raise your limit"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, Text(tt.in))
		})
	}
}

// 欠费、额度用尽是上游账号的问题，原文整条替换，避免客户误以为是自己的账号。
func TestTextMasksAccountSideMessages(t *testing.T) {
	for _, msg := range []string{
		"Access denied, please make sure your account is in good standing. For details, see: https://help.aliyun.com/zh/model-studio/error-code#overdue-payment",
		"You have no credits remaining. Add credits to continue using the API at https://platform.openai.com/settings/organization/billing",
		"Your credit balance is too low to access the Anthropic API. Please go to Plans & Billing to upgrade or purchase credits.",
		"Arrearage",
	} {
		require.Equal(t, AccountSideMessage, Text(msg), msg)
	}
}

func TestErrorBodyRewritesOnlyStringValues(t *testing.T) {
	in := `{"error":{"message":"top_p: range: 0..1 (request id: 2026121700350112)","type":"new_api_error","param":null,"code":400},"request id: x":1}`
	out, changed := ErrorBody([]byte(in))
	require.True(t, changed)
	// 键顺序、数字、null 以及键名（即使像痕迹）都保持原样。
	require.Equal(t, `{"error":{"message":"top_p: range: 0..1","type":"upstream_error","param":null,"code":400},"request id: x":1}`, string(out))
}

func TestErrorBodyUnchangedDocumentsReturnSameSlice(t *testing.T) {
	in := []byte(`{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long: 250000 tokens > 200000 maximum"}}`)
	out, changed := ErrorBody(in)
	require.False(t, changed)
	require.Equal(t, &in[0], &out[0])
}

func TestErrorBodyHandlesEscapesAndNonJSON(t *testing.T) {
	out, changed := ErrorBody([]byte(`{"error":{"message":"Post \"https://api.some-relay.xyz/v1\": EOF <b>&"}}`))
	require.True(t, changed)
	require.Equal(t, `{"error":{"message":"Post \"[redacted]\": EOF <b>&"}}`, string(out))

	out, changed = ErrorBody([]byte("upstream said: see https://api.some-relay.xyz/help"))
	require.True(t, changed)
	require.Equal(t, "upstream said: see [redacted]", string(out))

	for _, raw := range []string{"", "   ", "<html><body>502 https://x.y</body></html>", "\xff\xfe"} {
		out, changed = ErrorBody([]byte(raw))
		require.False(t, changed, raw)
		require.Equal(t, raw, string(out))
	}
}

// 客户自己在请求里发来的网址/主机/IP 不是秘密，报错里保留；上游的照样去掉。
func TestTextWithKeepsWhatTheClientSent(t *testing.T) {
	sent := map[string]bool{
		"https://cdn.customer.example/a.png": true,
		"mcp.customer.example:8443":          true,
		"203.0.113.9":                        true,
	}
	opts := Options{Keep: func(literal string) bool { return sent[literal] }}

	msg := "Error while downloading https://cdn.customer.example/a.png."
	require.Equal(t, msg, TextWith(msg, opts))
	require.Equal(t, "Error while downloading [redacted].", Text(msg))

	msg = "dial tcp: lookup mcp.customer.example:8443: no such host"
	require.Equal(t, msg, TextWith(msg, opts))

	require.Equal(t,
		"callback 203.0.113.9 refused; relayed via [redacted] and [redacted]",
		TextWith("callback 203.0.113.9 refused; relayed via 198.51.100.7 and https://api.some-relay.xyz/v1", opts))

	// 账号侧原文、请求号后缀不受 Keep 影响。
	require.Equal(t, AccountSideMessage, TextWith("Arrearage https://cdn.customer.example/a.png", opts))
	require.Equal(t, "bad image", TextWith("bad image (request id: 2026121700350112)", opts))

	out, changed := ErrorBodyWith([]byte(`{"error":{"message":"Error while downloading https://cdn.customer.example/a.png. (request id: 2026121700350112)"}}`), opts)
	require.True(t, changed)
	require.Equal(t, `{"error":{"message":"Error while downloading https://cdn.customer.example/a.png."}}`, string(out))
}
