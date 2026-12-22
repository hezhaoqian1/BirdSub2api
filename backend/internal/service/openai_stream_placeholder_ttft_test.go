//go:build unit

package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// 排队中的中转上游会先推一帧全零字节的音频增量当占位，再长时间静默。
// 这帧不能算首 token，也不能解除首字超时。
func TestOpenAIStreamSilentAudioPlaceholder(t *testing.T) {
	tests := []struct {
		name      string
		data      string
		eventType string
		want      bool
	}{
		{name: "all-zero base64", data: `{"type":"response.audio.delta","delta":"AAAAAAAAAAAAAAAA"}`, want: true},
		{name: "all-zero with padding", data: `{"type":"response.audio.delta","delta":"AAAAAA=="}`, want: true},
		{name: "empty delta", data: `{"type":"response.audio.delta","delta":""}`, want: true},
		{name: "missing delta", data: `{"type":"response.audio.delta"}`, want: true},
		{name: "event type from SSE line", data: `{"delta":"AAAA"}`, eventType: "response.audio.delta", want: true},
		{name: "output_audio alias", data: `{"type":"response.output_audio.delta","delta":"AAAA"}`, want: true},
		{name: "real audio", data: `{"type":"response.audio.delta","delta":"UklGRiQAAABXQVZF"}`, want: false},
		{name: "audio transcript is text", data: `{"type":"response.audio_transcript.delta","delta":"AAAA"}`, want: false},
		{name: "text delta of capital A", data: `{"type":"response.output_text.delta","delta":"AAAA"}`, want: false},
		{name: "created", data: `{"type":"response.created"}`, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, openAIStreamEventIsSilentAudioPlaceholder(tt.data, tt.eventType))
		})
	}
}

func TestOpenAIStreamPlaceholderDoesNotStartOutputOrTTFT(t *testing.T) {
	placeholder := `{"type":"response.audio.delta","delta":"AAAAAAAAAAAAAAAA"}`
	const eventType = "response.audio.delta"

	require.False(t, openAIStreamDataStartsClientOutput(placeholder, eventType), "占位帧不能解除首字超时")
	require.False(t, openAIStreamDataStartsTTFT(placeholder, eventType, false, OpenAITTFTModeSemantic))
	require.False(t, openAIStreamDataStartsTTFT(placeholder, eventType, false, OpenAITTFTModeVisible))
	// 桥接路径不带 event 行，事件类型取自 payload。
	require.False(t, openAIStreamDataStartsTTFT(placeholder, "", false, OpenAITTFTModeSemantic))
	require.False(t, openAIStreamDataStartsTTFT(`{"type":"response.created","response":{"id":""}}`, "", false, OpenAITTFTModeSemantic))
	require.False(t, openAIStreamDataStartsTTFT(`{"type":"response.queued"}`, "", false, OpenAITTFTModeSemantic))

	real := `{"type":"response.audio.delta","delta":"UklGRiQAAABXQVZF"}`
	require.True(t, openAIStreamDataStartsClientOutput(real, eventType))
	require.True(t, openAIStreamDataStartsTTFT(real, eventType, false, OpenAITTFTModeSemantic))
	require.True(t, openAIStreamDataStartsTTFT(real, eventType, false, OpenAITTFTModeVisible))
	require.True(t, openAIStreamDataStartsTTFT(`{"type":"response.output_text.delta","delta":"hi"}`, "", false, OpenAITTFTModeSemantic))
}

func TestIsOpenAIChatPlaceholderStreamChunk(t *testing.T) {
	tests := []struct {
		name    string
		payload string
		want    bool
	}{
		{name: "azure prompt filter preamble", payload: `{"choices":[],"prompt_filter_results":[{"prompt_index":0}]}`, want: true},
		{name: "responses queued leaked into chat stream", payload: `{"type":"response.queued"}`, want: true},
		{name: "silent audio leaked into chat stream", payload: `{"type":"response.audio.delta","delta":"AAAAAAAA"}`, want: true},
		// usage-only 块由 isOpenAIChatUsageOnlyStreamChunk 单独处理。
		{name: "usage only", payload: `{"choices":[],"usage":{"prompt_tokens":1}}`, want: false},
		// role 块保持原口径：仍算首 token，仍解除首字超时。
		{name: "role only", payload: `{"choices":[{"index":0,"delta":{"role":"assistant","content":""}}]}`, want: false},
		{name: "content", payload: `{"choices":[{"index":0,"delta":{"content":"hi"}}]}`, want: false},
		{name: "reasoning", payload: `{"choices":[{"index":0,"delta":{"reasoning_content":"think"}}]}`, want: false},
		{name: "error frame", payload: `{"error":{"message":"overloaded"}}`, want: false},
		{name: "not json", payload: `oops`, want: false},
		{name: "done", payload: `[DONE]`, want: false},
		{name: "empty", payload: ``, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, isOpenAIChatPlaceholderStreamChunk(tt.payload))
		})
	}
}
