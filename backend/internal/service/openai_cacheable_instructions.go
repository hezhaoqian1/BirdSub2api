package service

import (
	"fmt"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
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

// IsOpenAICacheableInstructionsEnabled 报告该 OpenAI API Key 账号是否改写长 instructions
// 请求，使其能命中缓存。默认关闭；只认布尔 true。Codex 协议账号必须带 instructions，不适用。
func (a *Account) IsOpenAICacheableInstructionsEnabled() bool {
	if a == nil || a.Platform != PlatformOpenAI || a.Type != AccountTypeAPIKey || a.Extra == nil {
		return false
	}
	enabled, ok := a.Extra[openAICacheableInstructionsExtraKey].(bool)
	return ok && enabled
}

// applyOpenAICacheableInstructions 在账号开启开关时，把 Responses 请求的长 instructions 原样
// 搬成 input 的第一条 developer 消息。返回给客户端的 instructions 回显由
// syncOpenAIResponsesInstructionsEcho 还原。
//
// 账号池类上游按 prompt_cache_key 选号，没有它时同一前缀会散到不同账号，搬了也命中不了；
// 客户端没传时按「API Key + 模型 + instructions」补一个固定值，客户端自己传的不动。
//
// 带 previous_response_id / conversation 的请求不处理：instructions 不随历史保留，而 input 会，
// 搬过去会在上游历史里越积越多。
func applyOpenAICacheableInstructions(c *gin.Context, account *Account, body []byte) []byte {
	if !account.IsOpenAICacheableInstructionsEnabled() {
		return body
	}
	fields := gjson.GetManyBytes(body, "model", "instructions", "input", "previous_response_id", "conversation", "prompt_cache_key")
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
	if strings.TrimSpace(fields[5].String()) == "" {
		seed := fmt.Sprintf("%d\x00%s\x00%s", getAPIKeyIDFromContext(c), model, instructions.Str)
		moved, err = sjson.SetBytes(moved, "prompt_cache_key", uuid.NewSHA1(uuid.NameSpaceOID, []byte(seed)).String())
		if err != nil {
			return body
		}
	}
	return moved
}
