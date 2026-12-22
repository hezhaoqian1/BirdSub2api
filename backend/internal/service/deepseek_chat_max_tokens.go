package service

import (
	"bytes"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

var jsonKeyMaxCompletionTokensBytes = []byte(`"max_completion_tokens"`)

// normalizeDeepSeekChatMaxTokens 把 DeepSeek 账号 Chat Completions 出站请求里的
// max_completion_tokens 改写成 max_tokens。
//
// DeepSeek 的 /chat/completions 只认 max_tokens，对 max_completion_tokens 静默
// 忽略：新版 OpenAI SDK 和部分客户端只发后者，结果是客户设置的输出上限完全
// 不生效。仅在 max_tokens 缺失（或为 null）时改写；两者都带时以 max_tokens 为准，
// 不动请求体。用 sjson 定点修改，其余字节不变。
func normalizeDeepSeekChatMaxTokens(account *Account, body []byte) []byte {
	if account == nil || account.Platform != PlatformDeepseek {
		return body
	}
	if len(body) == 0 || !bytes.Contains(body, jsonKeyMaxCompletionTokensBytes) {
		return body
	}
	limit := gjson.GetBytes(body, "max_completion_tokens")
	if !limit.Exists() || limit.Type == gjson.Null {
		return body
	}
	if existing := gjson.GetBytes(body, "max_tokens"); existing.Exists() && existing.Type != gjson.Null {
		return body
	}
	raw := strings.TrimSpace(limit.Raw)
	if raw == "" {
		return body
	}
	updated, err := sjson.DeleteBytes(body, "max_completion_tokens")
	if err != nil {
		return body
	}
	updated, err = sjson.SetRawBytes(updated, "max_tokens", []byte(raw))
	if err != nil {
		return body
	}
	return updated
}
