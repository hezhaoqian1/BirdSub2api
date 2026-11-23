package service

import (
	"bytes"
	"fmt"
	"os"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// 「OpenAI 协议 → Anthropic」转换路径（/v1/responses、/v1/chat/completions）的自动缓存断点。
//
// 背景：OpenAI 协议没有 cache_control 概念，转换出来的 Anthropic 请求体不带任何缓存断点。
// Anthropic 的 prompt cache 是「显式断点」模型——不带断点就不缓存，整段上下文每次都按
// 全价输入计费。OAuth 账号有 Claude Code 伪装链路补断点；API Key 账号（中转上游）此前
// 完全依赖上游自己做自动缓存，遇到不做自动缓存的上游时，Codex 这类每轮重发全部历史的
// 客户端会 100% 全价（2026-11-23 线上实测：同一 key 一天多花约 4 倍）。
//
// 策略（与 addMessageCacheBreakpoints / applyToolsLastCacheBreakpoint 的断点位置一致，
// 最多 4 个，正好是 Anthropic 上限）：
//  1. tools 最后一个非延迟加载工具
//  2. system 最后一个非空 text block
//  3. 最后一条 message 的最后一个可缓存 block
//  4. messages ≥ 4 条时，倒数第二条 user message 的最后一个可缓存 block
//
// 与 OAuth 路径不同，这里写入不带 ttl 的 {"type":"ephemeral"}（即默认 5 分钟）：
// 中转上游背后可能是 Bedrock / Vertex 等，对显式 ttl 字段的支持不一，裸断点兼容性最好。
//
// 客户端自己带了任何 cache_control（部分 Chat Completions 客户端会透传）时完全不介入。

// convertedCacheBreakpointsDisableEnv 设为 1/true/yes/on 时关闭自动缓存断点（应急开关，重启生效）。
const convertedCacheBreakpointsDisableEnv = "SUB2API_CONVERTED_CACHE_BREAKPOINTS_DISABLED"

var convertedCacheBreakpointsDisabled = parseDebugEnvBool(os.Getenv(convertedCacheBreakpointsDisableEnv))

var bareEphemeralCacheJSON = []byte(`{"type":"ephemeral"}`)

// shouldApplyConvertedCacheBreakpoints 仅对「Anthropic 平台 + API Key 账号 + Claude 模型」生效。
//   - OAuth 账号：由 applyClaudeCodeOAuthMimicryToBody 负责断点，不重复处理。
//   - Bedrock / Vertex 等账号类型：未验证，保持原行为。
//   - DeepSeek / Kimi / GLM 等走 Anthropic 兼容端点的第三方模型：对 cache_control 的支持
//     各不相同，保持原行为。
func shouldApplyConvertedCacheBreakpoints(account *Account, mappedModel string) bool {
	if convertedCacheBreakpointsDisabled || account == nil {
		return false
	}
	if account.Platform != PlatformAnthropic || account.Type != AccountTypeAPIKey {
		return false
	}
	return ResolveThinkingProtocol(mappedModel) == ThinkingProtocolAnthropicStrict
}

// applyConvertedCacheBreakpointsForAccount 是转换路径的入口：满足条件才注入，否则原样返回。
func applyConvertedCacheBreakpointsForAccount(account *Account, body []byte, mappedModel string) []byte {
	if !shouldApplyConvertedCacheBreakpoints(account, mappedModel) {
		return body
	}
	return applyConvertedCacheBreakpoints(body)
}

// applyConvertedCacheBreakpoints 给不带任何 cache_control 的 Anthropic 请求体补断点。纯函数。
func applyConvertedCacheBreakpoints(body []byte) []byte {
	if len(body) == 0 || !gjson.ValidBytes(body) {
		return body
	}
	if anthropicBodyHasCacheControl(body) {
		return body
	}
	body = injectBareCacheControlOnLastTool(body)
	body = injectBareCacheControlOnSystem(body)
	body = injectBareCacheControlOnMessages(body)
	return body
}

// anthropicBodyHasCacheControl 判断请求体的 tools / system / messages 上是否已有客户端断点。
// 先做字节级快速排除，再做结构化确认，避免把正文里出现的 "cache_control" 字样误判成断点。
func anthropicBodyHasCacheControl(body []byte) bool {
	if !bytes.Contains(body, cacheControlKeyBytes) {
		return false
	}
	if gjson.GetBytes(body, "cache_control").Exists() {
		return true
	}
	found := false
	hasCC := func(_, item gjson.Result) bool {
		if item.Get("cache_control").Exists() {
			found = true
			return false
		}
		return true
	}
	if tools := gjson.GetBytes(body, "tools"); tools.IsArray() {
		tools.ForEach(hasCC)
	}
	if found {
		return true
	}
	if system := gjson.GetBytes(body, "system"); system.IsArray() {
		system.ForEach(hasCC)
	}
	if found {
		return true
	}
	if messages := gjson.GetBytes(body, "messages"); messages.IsArray() {
		messages.ForEach(func(_, msg gjson.Result) bool {
			if content := msg.Get("content"); content.IsArray() {
				content.ForEach(hasCC)
			}
			return !found
		})
	}
	return found
}

func injectBareCacheControlOnLastTool(body []byte) []byte {
	tools := gjson.GetBytes(body, "tools")
	if !tools.IsArray() {
		return body
	}
	idx := 0
	lastIdx := -1
	tools.ForEach(func(_, tool gjson.Result) bool {
		// Anthropic 不允许 defer_loading 的工具携带 cache_control。
		if tool.IsObject() && !isDeferredLoadingTool(tool) {
			lastIdx = idx
		}
		idx++
		return true
	})
	if lastIdx == -1 {
		return body
	}
	return setBareCacheControl(body, fmt.Sprintf("tools.%d.cache_control", lastIdx))
}

func injectBareCacheControlOnSystem(body []byte) []byte {
	system := gjson.GetBytes(body, "system")
	switch {
	case system.Type == gjson.String:
		text := system.String()
		if text == "" {
			return body
		}
		blockRaw := fmt.Sprintf(`[{"type":"text","text":%s,"cache_control":{"type":"ephemeral"}}]`, mustJSONString(text))
		if next, err := sjson.SetRawBytes(body, "system", []byte(blockRaw)); err == nil {
			return next
		}
		return body
	case system.IsArray():
		idx := 0
		lastIdx := -1
		system.ForEach(func(_, block gjson.Result) bool {
			if block.Get("type").String() == "text" && block.Get("text").String() != "" {
				lastIdx = idx
			}
			idx++
			return true
		})
		if lastIdx == -1 {
			return body
		}
		return setBareCacheControl(body, fmt.Sprintf("system.%d.cache_control", lastIdx))
	default:
		return body
	}
}

func injectBareCacheControlOnMessages(body []byte) []byte {
	messages := gjson.GetBytes(body, "messages")
	if !messages.IsArray() {
		return body
	}
	arr := messages.Array()
	if len(arr) == 0 {
		return body
	}

	body = injectBareCacheControlOnMessage(body, len(arr)-1, arr[len(arr)-1])

	if len(arr) >= 4 {
		userCount := 0
		for i := len(arr) - 1; i >= 0; i-- {
			if arr[i].Get("role").String() != "user" {
				continue
			}
			userCount++
			if userCount == 2 {
				body = injectBareCacheControlOnMessage(body, i, arr[i])
				break
			}
		}
	}
	return body
}

// injectBareCacheControlOnMessage 把断点打在 messages[idx] 最后一个「可缓存」的 content block 上。
// thinking / redacted_thinking 与空 text block 不能带 cache_control，遇到就向前找。
func injectBareCacheControlOnMessage(body []byte, idx int, msg gjson.Result) []byte {
	content := msg.Get("content")
	if content.Type == gjson.String {
		text := content.String()
		if text == "" {
			return body
		}
		blockRaw := fmt.Sprintf(`[{"type":"text","text":%s,"cache_control":{"type":"ephemeral"}}]`, mustJSONString(text))
		if next, err := sjson.SetRawBytes(body, fmt.Sprintf("messages.%d.content", idx), []byte(blockRaw)); err == nil {
			return next
		}
		return body
	}
	if !content.IsArray() {
		return body
	}
	blocks := content.Array()
	for i := len(blocks) - 1; i >= 0; i-- {
		if isCacheableContentBlock(blocks[i]) {
			return setBareCacheControl(body, fmt.Sprintf("messages.%d.content.%d.cache_control", idx, i))
		}
	}
	return body
}

func isCacheableContentBlock(block gjson.Result) bool {
	switch block.Get("type").String() {
	case "text":
		return block.Get("text").String() != ""
	case "image", "document", "tool_use", "tool_result":
		return true
	default:
		return false
	}
}

func setBareCacheControl(body []byte, path string) []byte {
	if next, err := sjson.SetRawBytes(body, path, bareEphemeralCacheJSON); err == nil {
		return next
	}
	return body
}
