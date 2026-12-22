package clientprivacy

import (
	"bytes"
	"encoding/json"
	"unicode/utf8"
)

// ErrorBody 清理一份错误响应体。JSON 文档只改写字符串"值"（键名、数字、
// 结构和键顺序都不动）；非 JSON 的纯文本整体按 Text 处理。
// 第二个返回值报告是否发生了改写；未改写时返回原切片。
func ErrorBody(body []byte) ([]byte, bool) {
	return ErrorBodyWith(body, Options{})
}

// ErrorBodyWith 同 ErrorBody，可带选项。
func ErrorBodyWith(body []byte, opts Options) ([]byte, bool) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || !utf8.Valid(body) {
		return body, false
	}
	if (trimmed[0] == '{' || trimmed[0] == '[') && json.Valid(trimmed) {
		return rewriteJSONStringValues(body, opts)
	}
	if trimmed[0] == '<' {
		// HTML 错误页不解析。
		return body, false
	}
	cleaned := TextWith(string(body), opts)
	if cleaned == string(body) {
		return body, false
	}
	return []byte(cleaned), true
}

// rewriteJSONStringValues 扫描一份合法 JSON，对每个字符串值应用 Text / 类型归一，
// 只替换发生变化的字面量，其余字节原样拷贝。
func rewriteJSONStringValues(body []byte, opts Options) ([]byte, bool) {
	var out []byte
	last := 0
	changed := false
	for i := 0; i < len(body); i++ {
		if body[i] != '"' {
			continue
		}
		end := jsonStringEnd(body, i)
		if end < 0 {
			return body, false
		}
		literal := body[i : end+1]
		next := end + 1
		for next < len(body) && (body[next] == ' ' || body[next] == '\t' || body[next] == '\n' || body[next] == '\r') {
			next++
		}
		isKey := next < len(body) && body[next] == ':'
		if !isKey {
			if replacement, ok := rewriteJSONStringLiteral(literal, opts); ok {
				if !changed {
					out = make([]byte, 0, len(body))
					changed = true
				}
				out = append(out, body[last:i]...)
				out = append(out, replacement...)
				last = end + 1
			}
		}
		i = end
	}
	if !changed {
		return body, false
	}
	out = append(out, body[last:]...)
	return out, true
}

// jsonStringEnd 返回从 start（指向开引号）起的字符串字面量的闭引号下标。
func jsonStringEnd(body []byte, start int) int {
	for i := start + 1; i < len(body); i++ {
		switch body[i] {
		case '\\':
			i++
		case '"':
			return i
		}
	}
	return -1
}

func rewriteJSONStringLiteral(literal []byte, opts Options) ([]byte, bool) {
	var value string
	if err := json.Unmarshal(literal, &value); err != nil {
		return nil, false
	}
	cleaned := TextWith(value, opts)
	if IsRelayErrorType(value) {
		cleaned = "upstream_error"
	}
	if cleaned == value {
		return nil, false
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(cleaned); err != nil {
		return nil, false
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), true
}
