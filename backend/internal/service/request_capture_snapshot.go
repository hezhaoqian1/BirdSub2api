package service

import (
	"encoding/json"
	"net/http"
	"sort"
	"strings"

	"github.com/tidwall/gjson"
)

const (
	requestCaptureMaxFields      = 60
	requestCaptureMaxFieldValue  = 512
	requestCaptureMaxItems       = 40
	requestCaptureMaxHeaderValue = 512
)

// RequestCaptureField 描述请求体的一个顶层字段。大字段只留类型和大小，小字段带原值；
// 这样请求体被截断时，也能看到客户传了哪些参数、按什么顺序排。
type RequestCaptureField struct {
	Name  string               `json:"name"`
	Type  string               `json:"type"`
	Bytes int                  `json:"bytes"`
	Value json.RawMessage      `json:"value,omitempty"`
	Items []RequestCaptureItem `json:"items,omitempty"`
	Count int                  `json:"count,omitempty"`
}

// RequestCaptureItem 是 input / messages / contents / system 数组里一条消息的概要。
type RequestCaptureItem struct {
	Role  string `json:"role,omitempty"`
	Type  string `json:"type,omitempty"`
	Bytes int    `json:"bytes"`
}

// RequestCaptureSnapshot 是落库的 JSON：字段概要 + 与报错快照同格式的请求体片段。
type RequestCaptureSnapshot struct {
	Fields []RequestCaptureField `json:"fields"`
	OpsRequestBodySnapshot
}

// BuildRequestCaptureSnapshot 把请求体编码为快照 JSON；空请求体返回 ""。
func BuildRequestCaptureSnapshot(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	snapshot := RequestCaptureSnapshot{
		Fields:                 []RequestCaptureField{},
		OpsRequestBodySnapshot: buildOpsRequestBodySnapshot(body, isRequestCaptureSensitiveKey),
	}
	if snapshot.Summary.Format == OpsRequestBodyFormatJSON {
		snapshot.Fields = requestCaptureFields(body)
	}
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		return ""
	}
	return strings.ToValidUTF8(string(encoded), "")
}

// isRequestCaptureSensitiveKey 与报错快照用同一套凭据规则，但放行名字里带 key / session /
// signature、实际不是凭据的协议字段：排查缓存和多轮对话时要看的正是它们。
func isRequestCaptureSensitiveKey(key string) bool {
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "prompt_cache_key", "session_id", "session-id", "x-session-id", "x-claude-code-session-id",
		"signature", "thought_signature", "thoughtsignature":
		return false
	}
	return isSensitiveKey(key)
}

func requestCaptureFields(body []byte) []RequestCaptureField {
	fields := make([]RequestCaptureField, 0, 16)
	gjson.ParseBytes(body).ForEach(func(key, value gjson.Result) bool {
		if len(fields) >= requestCaptureMaxFields {
			return false
		}
		field := RequestCaptureField{Name: truncateString(key.String(), 100), Type: requestCaptureValueType(value), Bytes: len(value.Raw)}
		switch {
		case isRequestCaptureSensitiveKey(field.Name):
			field.Value = json.RawMessage(`"[REDACTED]"`)
		case len(value.Raw) <= requestCaptureMaxFieldValue:
			if raw := redactOpsRequestSnapshotTextWith(value.Raw, isRequestCaptureSensitiveKey); json.Valid([]byte(raw)) {
				field.Value = json.RawMessage(raw)
			}
		}
		if value.IsArray() {
			items := value.Array()
			field.Count = len(items)
			switch field.Name {
			case "input", "messages", "contents", "system":
				field.Items = requestCaptureItems(items)
			}
		}
		fields = append(fields, field)
		return true
	})
	return fields
}

func requestCaptureItems(items []gjson.Result) []RequestCaptureItem {
	if len(items) > requestCaptureMaxItems {
		items = items[:requestCaptureMaxItems]
	}
	out := make([]RequestCaptureItem, 0, len(items))
	for _, item := range items {
		out = append(out, RequestCaptureItem{
			Role:  truncateString(item.Get("role").String(), 40),
			Type:  truncateString(item.Get("type").String(), 60),
			Bytes: len(item.Raw),
		})
	}
	return out
}

func requestCaptureValueType(value gjson.Result) string {
	switch {
	case value.IsArray():
		return "array"
	case value.IsObject():
		return "object"
	case value.IsBool():
		return "boolean"
	case value.Type == gjson.String:
		return "string"
	case value.Type == gjson.Number:
		return "number"
	}
	return "null"
}

// BuildRequestCaptureHeaders 把请求头编码为 JSON（按名称排序，凭据类的值擦除）。
func BuildRequestCaptureHeaders(header http.Header) string {
	names := make([]string, 0, len(header))
	for name := range header {
		names = append(names, name)
	}
	sort.Strings(names)
	type entry struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	}
	entries := make([]entry, 0, len(names))
	for _, name := range names {
		value := truncateString(strings.Join(header[name], ", "), requestCaptureMaxHeaderValue)
		if isRequestCaptureSensitiveHeader(name) {
			value = "[REDACTED]"
		}
		entries = append(entries, entry{Name: name, Value: value})
	}
	encoded, err := json.Marshal(entries)
	if err != nil {
		return ""
	}
	return strings.ToValidUTF8(string(encoded), "")
}

func isRequestCaptureSensitiveHeader(name string) bool {
	normalized := strings.ReplaceAll(strings.ToLower(name), "-", "_")
	return isRequestCaptureSensitiveKey(name) || isRequestCaptureSensitiveKey(normalized)
}
