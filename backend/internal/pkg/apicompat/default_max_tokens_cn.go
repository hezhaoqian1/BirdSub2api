package apicompat

import "strings"

// 国产模型走 Anthropic 协议上游时，客户端（Chat Completions / Responses）没给输出
// 上限就需要我们补 max_tokens。统一补 8192 会把长回答和带思考的回答截断，
// 这里按模型家族给出更贴近其输出能力的默认值；未识别的模型返回 0，由调用方
// 继续用 8192 兜底。
const (
	cnDefaultMaxTokens32K  = 32768
	cnDefaultMaxTokens64K  = 65536
	cnDefaultMaxTokens128K = 131072
)

// cnDefaultMaxTokens 返回 Kimi / MiniMax 文本模型缺省的 max_tokens，0 表示未识别。
//
//   - MiniMax M2 系列（约 200K 上下文）：64K；M3 及以后（1M 上下文）：128K。
//   - Kimi K3 及以后、K2.8 / K2.9（1M 上下文）：128K；其余 K2 与 256K 上下文变体：32K。
//   - MiniMax 视频/音乐模型、Kimi K1 与 moonshot-v1 等老模型：不识别。
func cnDefaultMaxTokens(model string) int {
	m := normalizeCNDefaultMaxTokensModel(model)
	switch {
	case m == "":
		return 0
	case strings.HasPrefix(m, "minimax-m"):
		major, ok := leadingMajorVersion(m[len("minimax-m"):])
		switch {
		case !ok:
			return 0
		case major == 2:
			return cnDefaultMaxTokens64K
		case major >= 3:
			return cnDefaultMaxTokens128K
		}
		return 0
	case hasModelVersionToken(m, "kimi-k3-256k"):
		return cnDefaultMaxTokens32K
	case strings.HasPrefix(m, "kimi-k"):
		major, ok := leadingMajorVersion(m[len("kimi-k"):])
		switch {
		case !ok:
			return 0
		case major >= 3:
			return cnDefaultMaxTokens128K
		case major == 2:
			if hasModelVersionToken(m, "kimi-k2.8") || hasModelVersionToken(m, "kimi-k2.9") {
				return cnDefaultMaxTokens128K
			}
			return cnDefaultMaxTokens32K
		}
		return 0
	case strings.HasPrefix(m, "kimi-for-coding"), strings.HasPrefix(m, "kimi-thinking"), m == "kimi-latest":
		return cnDefaultMaxTokens32K
	}
	return 0
}

// normalizeCNDefaultMaxTokensModel 小写并去掉展示前缀（"[量]kimi-k3.1-pro"）
// 与厂商命名空间（"moonshotai/kimi-k3"）。
func normalizeCNDefaultMaxTokensModel(model string) string {
	m := strings.ToLower(strings.TrimSpace(model))
	for strings.HasPrefix(m, "[") {
		end := strings.IndexByte(m, ']')
		if end <= 0 {
			break
		}
		m = strings.TrimSpace(m[end+1:])
	}
	if idx := strings.LastIndexByte(m, '/'); idx >= 0 {
		m = strings.TrimSpace(m[idx+1:])
	}
	return m
}

// leadingMajorVersion 解析形如 "3"、"3.1-pro"、"4-flash" 开头的主版本号。
// 数字后必须是结尾或分隔符，避免把 "music-01" 之类的后缀误读成版本。
func leadingMajorVersion(suffix string) (int, bool) {
	i, major := 0, 0
	for i < len(suffix) && suffix[i] >= '0' && suffix[i] <= '9' {
		if major > 1000 {
			return 0, false
		}
		major = major*10 + int(suffix[i]-'0')
		i++
	}
	if i == 0 {
		return 0, false
	}
	if i < len(suffix) && suffix[i] != '.' && suffix[i] != '-' && suffix[i] != '_' {
		return 0, false
	}
	return major, major > 0
}

func hasModelVersionToken(m, prefix string) bool {
	if !strings.HasPrefix(m, prefix) {
		return false
	}
	if len(m) == len(prefix) {
		return true
	}
	next := m[len(prefix)]
	return next == '-' || next == '_' || next == '.'
}
