package service

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func decodeRequestCaptureSnapshot(t *testing.T, raw string) RequestCaptureSnapshot {
	t.Helper()
	var snapshot RequestCaptureSnapshot
	require.NoError(t, json.Unmarshal([]byte(raw), &snapshot))
	return snapshot
}

func TestBuildRequestCaptureSnapshotShowsRequestShape(t *testing.T) {
	long := strings.Repeat("长提示词 ", 1000)
	body, err := json.Marshal(map[string]any{
		"model": "gpt-x", "instructions": long, "prompt_cache_key": "conv-1", "api_key": "sk-secret",
		"metadata": map[string]any{"session_id": "s-1", "access_token": "tok-secret"},
		"input": []any{
			map[string]any{"role": "developer", "content": "rules"},
			map[string]any{"type": "reasoning", "encrypted_content": "abc"},
		},
	})
	require.NoError(t, err)

	raw := BuildRequestCaptureSnapshot(body)
	require.NotContains(t, raw, "sk-secret")
	require.NotContains(t, raw, "tok-secret")

	snapshot := decodeRequestCaptureSnapshot(t, raw)
	require.False(t, snapshot.Truncated)
	require.Contains(t, snapshot.Body, `"prompt_cache_key":"conv-1"`)
	require.Contains(t, snapshot.Body, `"session_id":"s-1"`)

	fields := map[string]RequestCaptureField{}
	for _, field := range snapshot.Fields {
		fields[field.Name] = field
	}
	require.JSONEq(t, `"conv-1"`, string(fields["prompt_cache_key"].Value))
	require.JSONEq(t, `"[REDACTED]"`, string(fields["api_key"].Value))
	require.JSONEq(t, `{"session_id":"s-1","access_token":"[REDACTED]"}`, string(fields["metadata"].Value))
	require.Equal(t, "string", fields["instructions"].Type)
	require.Greater(t, fields["instructions"].Bytes, 5000)
	require.Empty(t, fields["instructions"].Value, "长字段只记大小")
	require.Equal(t, 2, fields["input"].Count)
	require.Equal(t, "developer", fields["input"].Items[0].Role)
	require.Equal(t, "reasoning", fields["input"].Items[1].Type)
}

func TestBuildRequestCaptureSnapshotKeepsFieldOrderAndTruncatedFields(t *testing.T) {
	// prompt_cache_key 落在被省略的中间段时，字段概要里仍要能看到。
	pad := strings.Repeat("a", 100*1024)
	raw := BuildRequestCaptureSnapshot([]byte(`{"input":"` + pad + `","prompt_cache_key":"k1","instructions":"` + pad + `"}`))
	snapshot := decodeRequestCaptureSnapshot(t, raw)
	require.True(t, snapshot.Truncated)
	require.Empty(t, snapshot.Body)
	require.NotContains(t, snapshot.Head+snapshot.Tail, "prompt_cache_key")
	require.Len(t, snapshot.Fields, 3)
	require.Equal(t, []string{"input", "prompt_cache_key", "instructions"},
		[]string{snapshot.Fields[0].Name, snapshot.Fields[1].Name, snapshot.Fields[2].Name})
	require.JSONEq(t, `"k1"`, string(snapshot.Fields[1].Value))
	require.Less(t, len(raw), 80*1024)
}

func TestBuildRequestCaptureSnapshotNonJSON(t *testing.T) {
	require.Empty(t, BuildRequestCaptureSnapshot(nil))
	text := decodeRequestCaptureSnapshot(t, BuildRequestCaptureSnapshot([]byte("not json")))
	require.Equal(t, OpsRequestBodyFormatText, text.Summary.Format)
	require.Equal(t, "not json", text.Body)
	require.Empty(t, text.Fields)
	binary := decodeRequestCaptureSnapshot(t, BuildRequestCaptureSnapshot([]byte{0, 1, 2}))
	require.Equal(t, OpsRequestBodyFormatBinary, binary.Summary.Format)
	require.Empty(t, binary.Body)
}

func TestOpsErrorSnapshotStillRedactsCacheKey(t *testing.T) {
	// 放行只对请求记录生效，报错快照的脱敏规则不变。
	require.Contains(t, BuildOpsRequestBodySnapshot([]byte(`{"prompt_cache_key":"k1"}`)), "[REDACTED]")
}

func TestBuildRequestCaptureHeadersRedactsCredentials(t *testing.T) {
	raw := BuildRequestCaptureHeaders(http.Header{
		"Authorization":       {"Bearer sk-1"},
		"X-Api-Key":           {"sk-2"},
		"X-Goog-Api-Key":      {"sk-3"},
		"Cookie":              {"sid=4"},
		"Proxy-Authorization": {"Basic 5"},
		"X-Auth-Token":        {"tok-6"},
		"User-Agent":          {"client/1.0"},
		"Session_id":          {"s-1"},
		"X-Long":              {strings.Repeat("x", 2000)},
	})
	for _, secret := range []string{"sk-1", "sk-2", "sk-3", "sid=4", "Basic 5", "tok-6"} {
		require.NotContains(t, raw, secret)
	}
	require.Contains(t, raw, `{"name":"User-Agent","value":"client/1.0"}`)
	require.Contains(t, raw, `{"name":"Session_id","value":"s-1"}`)
	require.Less(t, len(raw), 1500)
}
