package service

import (
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// deepSeekThinkingOffViaEffortExtraKey 是按账号开关：accounts.extra.deepseek_thinking_off_via_effort。
//
// DeepSeek 关思考有两种写法：thinking.type=disabled 和 reasoning_effort=none。
// 部分中转上游的个别线路会忽略前者（两者同时带也一样照常思考），只有单独传
// reasoning_effort=none 才可靠；客户端普遍用前者，于是「关了思考」仍被计思考 token。
const deepSeekThinkingOffViaEffortExtraKey = "deepseek_thinking_off_via_effort"

// IsDeepSeekThinkingOffViaEffortEnabled 报告该 DeepSeek 账号是否把 thinking.type=disabled
// 改写成 reasoning_effort=none 再发给上游。默认关闭；只认布尔 true。
func (a *Account) IsDeepSeekThinkingOffViaEffortEnabled() bool {
	if a == nil || a.Platform != PlatformDeepseek || a.Extra == nil {
		return false
	}
	enabled, ok := a.Extra[deepSeekThinkingOffViaEffortExtraKey].(bool)
	return ok && enabled
}

// rewriteDeepSeekChatDisabledThinking 在账号开启开关时，把 Chat Completions 出站请求的
// thinking.type=disabled 换成单独的 reasoning_effort=none。
//
// thinking.type 是 DeepSeek 的思考总开关，所以客户端同时带了 low/high 等强度时也以
// disabled 为准。没有要求关思考的请求（含 thinking.type=enabled）原样返回；用 sjson
// 定点修改，其余字节不变，不影响上游的前缀缓存。
func rewriteDeepSeekChatDisabledThinking(account *Account, body []byte) []byte {
	if !account.IsDeepSeekThinkingOffViaEffortEnabled() || len(body) == 0 {
		return body
	}
	if !strings.EqualFold(strings.TrimSpace(gjson.GetBytes(body, "thinking.type").String()), "disabled") {
		return body
	}
	updated, err := sjson.DeleteBytes(body, "thinking")
	if err != nil {
		return body
	}
	updated, err = sjson.SetBytes(updated, "reasoning_effort", "none")
	if err != nil {
		return body
	}
	return updated
}
