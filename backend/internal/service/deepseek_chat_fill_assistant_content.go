package service

import (
	"strconv"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// deepSeekFillAssistantContentExtraKey 是按账号开关：accounts.extra.deepseek_fill_assistant_content。
//
// DeepSeek 官方接口接受没有 content 的 assistant 历史消息，比如只有 reasoning_content
// 的一轮：思考写满了输出上限，或者流被上游提前结束，正文一个字没出。部分中转上游的
// 线路要求每条 assistant 消息都带 content，缺了就返回 400
// "The content field is a required field."。这条消息会留在会话历史里，之后每次请求
// 都带着它、每次都失败，客户只能新开会话。
const deepSeekFillAssistantContentExtraKey = "deepseek_fill_assistant_content"

// IsDeepSeekFillAssistantContentEnabled 报告该 DeepSeek 账号是否给缺 content 的
// assistant 历史消息补空字符串再发给上游。默认关闭；只认布尔 true。
func (a *Account) IsDeepSeekFillAssistantContentEnabled() bool {
	if a == nil || a.Platform != PlatformDeepseek || a.Extra == nil {
		return false
	}
	enabled, ok := a.Extra[deepSeekFillAssistantContentExtraKey].(bool)
	return ok && enabled
}

// fillDeepSeekChatAssistantContent 在账号开启开关时，给 Chat Completions 出站请求里
// 缺 content（没有这个字段，或值为 null）且没有工具调用的 assistant 消息补上
// "content":""。
//
// 带 tool_calls 的 assistant 消息不带 content 是标准写法，上游本来就接受，不动。
// 只定点插入这一个字段，其余字节不变；同一条消息每次都补成同样的内容，不影响上游
// 的前缀缓存。
func fillDeepSeekChatAssistantContent(account *Account, body []byte) []byte {
	if !account.IsDeepSeekFillAssistantContentEnabled() || len(body) == 0 {
		return body
	}
	messages := parseRawJSONView(body).Get("messages")
	if !messages.IsArray() {
		return body
	}
	var edits []jsonObjectStringFieldEdit
	var indexes []int
	idx := 0
	messages.ForEach(func(_, msg gjson.Result) bool {
		i := idx
		idx++
		if !deepSeekAssistantMessageLacksContent(msg) {
			return true
		}
		edits = append(edits, jsonObjectStringFieldEdit{object: msg, value: ""})
		indexes = append(indexes, i)
		return true
	})
	// 绝大多数请求没有要补的消息，到这里就原样返回；要改写时才校验整段 JSON。
	if len(edits) == 0 || !gjson.ValidBytes(body) {
		return body
	}
	if updated, ok := setStringFieldInJSONObjects(body, "content", edits); ok {
		return updated
	}
	// 无法可靠定位时逐条改写（输出相同，只是每条都复制一次请求体）。
	updated := body
	for _, i := range indexes {
		next, err := sjson.SetBytes(updated, "messages."+strconv.Itoa(i)+".content", "")
		if err != nil {
			return body
		}
		updated = next
	}
	return updated
}

// deepSeekAssistantMessageLacksContent 判断一条消息是否是缺 content 且没有工具调用的
// assistant 消息。content 为空字符串或数组都算已有，不动。
func deepSeekAssistantMessageLacksContent(msg gjson.Result) bool {
	if !msg.IsObject() || strings.TrimSpace(msg.Get("role").String()) != "assistant" {
		return false
	}
	if content := msg.Get("content"); content.Exists() && content.Type != gjson.Null {
		return false
	}
	if calls := msg.Get("tool_calls"); calls.IsArray() && calls.Get("0").Exists() {
		return false
	}
	return true
}
