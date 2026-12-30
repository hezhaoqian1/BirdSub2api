package service

import (
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
)

const (
	// openAICacheableInstructionsExtraKey 是按账号开关：accounts.extra.openai_cacheable_instructions。
	//
	// GPT-6.2 起，OpenAI 把顶层 instructions 排在 input 之后、可缓存断点之外，每次都按未缓存
	// 计费；同样的内容放在 input 开头的 developer 消息里才能命中缓存。
	// https://developers.openai.com/api/docs/guides/prompt-caching
	openAICacheableInstructionsExtraKey = "openai_cacheable_instructions"

	// 上游低于 1024 token 的前缀不缓存，短 instructions 搬了没有收益，保持原样。
	openAICacheableInstructionsMinBytes = 2048
)

// IsOpenAICacheableInstructionsEnabled 报告该 OpenAI API Key 账号是否把长 instructions
// 搬到 input 开头。默认关闭；只认布尔 true。Codex 协议账号必须带 instructions，不适用。
func (a *Account) IsOpenAICacheableInstructionsEnabled() bool {
	if a == nil || a.Platform != PlatformOpenAI || a.Type != AccountTypeAPIKey || a.Extra == nil {
		return false
	}
	enabled, ok := a.Extra[openAICacheableInstructionsExtraKey].(bool)
	return ok && enabled
}

// moveOpenAIInstructionsToDeveloperInput 在账号开启开关时，把 Responses 请求的长 instructions
// 原样搬成 input 的第一条 developer 消息，其余字节不变。返回给客户端的 instructions 回显由
// syncOpenAIResponsesInstructionsEcho 还原。
//
// 带 previous_response_id / conversation 的请求不处理：instructions 不随历史保留，而 input 会，
// 搬过去会在上游历史里越积越多。
func moveOpenAIInstructionsToDeveloperInput(account *Account, body []byte) []byte {
	if !account.IsOpenAICacheableInstructionsEnabled() {
		return body
	}
	fields := gjson.GetManyBytes(body, "model", "instructions", "input", "previous_response_id", "conversation")
	model, instructions, input := account.GetMappedModel(fields[0].String()), fields[1], fields[2]
	if openai.GPT62ModelID(model) == "" && openai.GPT63ModelID(model) == "" {
		return body
	}
	if instructions.Type != gjson.String || len(instructions.Str) < openAICacheableInstructionsMinBytes {
		return body
	}
	if fields[3].String() != "" || (fields[4].Exists() && fields[4].Type != gjson.Null) {
		return body
	}

	var rest string
	switch {
	case input.Type == gjson.String:
		rest = `{"role":"user","content":` + input.Raw + `}]`
	case input.IsArray() && input.Get("0").Exists():
		rest = strings.TrimSpace(input.Raw)[1:]
	default:
		return body
	}
	moved, err := sjson.SetRawBytes(body, "input", []byte(`[{"role":"developer","content":`+instructions.Raw+`},`+rest))
	if err != nil {
		return body
	}
	moved, err = sjson.DeleteBytes(moved, "instructions")
	if err != nil {
		return body
	}
	return moved
}
