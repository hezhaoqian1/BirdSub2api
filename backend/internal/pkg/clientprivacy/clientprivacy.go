// Package clientprivacy 在"返回给客户端的错误"这一出口去掉上游痕迹：
// 中转上游的网址、IP、请求号后缀、联系方式、密钥片段，以及账号侧（欠费、
// 额度用尽）的原文。它只用于错误响应，绝不能用于成功响应的模型输出。
//
// 设计上宁可少改：官方厂商的标准报错（参数校验、上下文超长、签名无效等）
// 客户端会解析，必须原样保留；只有命中明确的上游痕迹时才改写。
package clientprivacy

import (
	"net"
	"regexp"
	"strings"
)

const redacted = "[redacted]"

// AccountSideMessage 替换"问题出在上游账号而非客户请求"的报错原文。
// 这类原文（欠费、额度用尽）会让客户误以为是自己的账号出了问题。
const AccountSideMessage = "Upstream service temporarily unavailable, please retry later / 上游服务暂时不可用，请稍后重试"

// 中转站自有的错误类型，会暴露上游用的是哪套中转程序。
var relayErrorTypes = map[string]struct{}{
	"new_api_error":   {},
	"one_api_error":   {},
	"shell_api_error": {},
	"veloera_error":   {},
}

var (
	// 中转程序在报错末尾追加的 "(request id: 2026...)"。
	relayRequestIDPattern = regexp.MustCompile(`(?i)\s*[(（]\s*request[ _-]?id\s*[:：]\s*[A-Za-z0-9_\-]+\s*[)）]`)
	// 官方报错里附带的上游请求号："(Please include the request ID req_xxx in your message.)"。
	includeRequestIDPattern = regexp.MustCompile(`(?i)\s*[(（]\s*please include the request id [A-Za-z0-9_\-]+ in your message\.?\s*[)）]`)
	urlPattern              = regexp.MustCompile(`(?i)\bhttps?://[^\s<>"'\\)\]}，。；、]+`)
	// Go 网络错误里的主机名：lookup x.com / dial tcp x.com:443 / certificate is valid for x.com。
	hostDiagnosticPattern = regexp.MustCompile(`(?i)(\b(?:lookup|dial\s+(?:tcp|udp)[46]?|proxyconnect\s+tcp|connect(?:ing)?\s+to|certificate\s+is\s+valid\s+for)\s+)((?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,24}(?::[0-9]{1,5})?)\b`)
	ipv4Pattern           = regexp.MustCompile(`\b(?:25[0-5]|2[0-4][0-9]|1?[0-9]{1,2})(?:\.(?:25[0-5]|2[0-4][0-9]|1?[0-9]{1,2})){3}(?::[0-9]{1,5})?\b`)
	emailPattern          = regexp.MustCompile(`(?i)\b[a-z0-9._%+-]+@((?:[a-z0-9-]+\.)+[a-z]{2,24})\b`)
	secretPattern         = regexp.MustCompile(`\b(?:sk|rk|pk)-[A-Za-z0-9_\-*]{8,}|\bAIza[A-Za-z0-9_\-]{20,}|(?i:\bbearer\s+[A-Za-z0-9_./+=\-]{8,})`)
	// 联系方式推广：QQ 群号、微信号、Telegram。
	qqPattern       = regexp.MustCompile(`(?i)(?:\bqq|ｑｑ|企鹅)\s*(?:交流|售后|客服|官方)?\s*(?:群号?|号)?\s*[:：]?\s*[0-9]{5,12}`)
	wechatPattern   = regexp.MustCompile(`(?i)(?:微信|威信|wechat|weixin|\bvx)\s*(?:公众号|客服|号|群)?\s*[:：]\s*[A-Za-z0-9_\-]{5,32}`)
	telegramPattern = regexp.MustCompile(`(?i)(?:\bt\.me/[A-Za-z0-9_+/\-]+|(?:telegram|电报|\btg)\s*(?:交流|客服|官方)?\s*(?:群|频道|号)?\s*[:：@]\s*@?[A-Za-z0-9_]{4,32})`)
	// 账号侧原文：阿里云欠费、OpenAI 额度用尽等。整条消息替换为通用文案。
	accountSidePattern = regexp.MustCompile(`(?i)arrearage|overdue-payment|account is in good standing|you have no credits remaining|add credits to continue|credit balance is too low|billing_not_active|billing hard limit|insufficient_quota_upstream`)
)

// 官方厂商的公开域名：报错里的文档/帮助链接对客户有用，保留。
var officialHostSuffixes = []string{
	"openai.com", "anthropic.com", "claude.com", "claude.ai",
	"google.com", "googleapis.com", "google.dev", "x.ai",
	"deepseek.com", "moonshot.cn", "moonshot.ai", "kimi.com",
	"minimaxi.com", "minimax.io", "bigmodel.cn", "z.ai",
	"microsoft.com", "azure.com", "amazon.com", "mozilla.org", "json-schema.org",
}

func isOfficialHost(host string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.TrimSuffix(host, ".")
	for _, suffix := range officialHostSuffixes {
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return true
		}
	}
	return false
}

func urlHost(raw string) string {
	rest := raw
	if i := strings.Index(rest, "://"); i >= 0 {
		rest = rest[i+3:]
	}
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		rest = rest[:i]
	}
	if i := strings.LastIndexByte(rest, '@'); i >= 0 {
		rest = rest[i+1:]
	}
	return rest
}

// IsRelayErrorType 报告错误类型是否是中转程序自有的类型名。
func IsRelayErrorType(value string) bool {
	_, ok := relayErrorTypes[strings.ToLower(strings.TrimSpace(value))]
	return ok
}

// Options 调整清理行为。
type Options struct {
	// Keep 报告某个网址/主机名/邮箱/IP 是否是客户端自己在请求里发来的。
	// 客户自己发的内容对客户不是秘密，报错里原样保留（例如"图片地址下载失败"）。
	Keep func(literal string) bool
}

func (o Options) keep(literal string) bool {
	return o.Keep != nil && literal != "" && o.Keep(literal)
}

// Text 清理一段返回给客户端的错误文本。没有命中任何上游痕迹时原样返回。
func Text(input string) string {
	return TextWith(input, Options{})
}

// TextWith 同 Text，可带选项。
func TextWith(input string, opts Options) string {
	if input == "" || !mayContainTrace(input) {
		return input
	}
	if accountSidePattern.MatchString(input) {
		return AccountSideMessage
	}
	out := input
	out = relayRequestIDPattern.ReplaceAllString(out, "")
	out = includeRequestIDPattern.ReplaceAllString(out, "")
	out = urlPattern.ReplaceAllStringFunc(out, func(raw string) string {
		// 句末标点不属于网址。
		core := strings.TrimRight(raw, ".,;:!?")
		if isOfficialHost(urlHost(core)) || opts.keep(core) {
			return raw
		}
		return redacted + raw[len(core):]
	})
	out = hostDiagnosticPattern.ReplaceAllStringFunc(out, func(match string) string {
		groups := hostDiagnosticPattern.FindStringSubmatch(match)
		if len(groups) != 3 || isOfficialHost(groups[2]) || opts.keep(groups[2]) {
			return match
		}
		return groups[1] + redacted
	})
	out = emailPattern.ReplaceAllStringFunc(out, func(match string) string {
		groups := emailPattern.FindStringSubmatch(match)
		if (len(groups) == 2 && isOfficialHost(groups[1])) || opts.keep(match) {
			return match
		}
		return redacted
	})
	out = ipv4Pattern.ReplaceAllStringFunc(out, func(match string) string {
		if opts.keep(match) {
			return match
		}
		return redacted
	})
	out = secretPattern.ReplaceAllString(out, redacted)
	out = qqPattern.ReplaceAllString(out, redacted)
	out = wechatPattern.ReplaceAllString(out, redacted)
	out = telegramPattern.ReplaceAllString(out, redacted)
	return out
}

// mayContainTrace 是廉价的预筛：绝大多数标准报错不含这些特征，直接跳过正则。
func mayContainTrace(s string) bool {
	if strings.Contains(s, "://") || strings.ContainsAny(s, "@") {
		return true
	}
	lower := strings.ToLower(s)
	for _, needle := range []string{
		"request id", "request_id", "request-id", "lookup ", "dial ", "connect", "certificate",
		"sk-", "rk-", "pk-", "aiza", "bearer ", "qq", "ｑｑ", "企鹅", "微信", "威信", "wechat", "weixin", "vx",
		"telegram", "电报", "tg", "t.me/", "arrearage", "good standing", "credits", "credit balance", "billing",
		"insufficient_quota_upstream",
	} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	// 点分十进制 IP：至少三个点且含数字。
	return strings.Count(s, ".") >= 3 && strings.ContainsAny(s, "0123456789")
}
