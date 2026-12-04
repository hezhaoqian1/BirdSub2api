package service

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
)

func disabledThinkingTestContext(disabled bool) context.Context {
	return WithThinkingDisabledRequested(context.Background(), disabled, false)
}

func disabledThinkingTestConfig() *config.Config {
	return &config.Config{Gateway: config.GatewayConfig{
		ClaudeDisabledThinkingFirstTextTimeoutSeconds: 1,
	}}
}

func TestAnthropicSSEHasVisibleOutput(t *testing.T) {
	cases := []struct {
		name string
		data string
		want bool
	}{
		{"thinking block start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`, false},
		{"thinking delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"hmm"}}`, false},
		{"signature delta", `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"abc"}}`, false},
		{"message start", `{"type":"message_start","message":{"model":"claude-opus-5-5"}}`, false},
		{"message stop", `{"type":"message_stop"}`, false},
		{"empty text block start", `{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`, false},
		{"text block start with text", `{"type":"content_block_start","index":1,"content_block":{"type":"text","text":"hi"}}`, true},
		{"text delta", `{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"hi"}}`, true},
		{"empty text delta", `{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":""}}`, false},
		{"tool use block", `{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","name":"x","input":{}}}`, true},
		{"input json delta", `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{"}}`, true},
		{"server tool use", `{"type":"content_block_start","index":1,"content_block":{"type":"server_tool_use","name":"web_search"}}`, true},
		{"empty", "", false},
		{"invalid json", "not-json", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := anthropicSSEHasVisibleOutput(tc.data); got != tc.want {
				t.Fatalf("anthropicSSEHasVisibleOutput(%q) = %v, want %v", tc.data, got, tc.want)
			}
		})
	}
}

func TestDisabledThinkingGuardInactiveWithoutFlag(t *testing.T) {
	guard := newDisabledThinkingStreamGuard(context.Background(), disabledThinkingTestConfig())
	defer guard.Stop()
	if guard.Active() {
		t.Fatal("guard should be inactive when thinking.type was not disabled")
	}
	var buf bytes.Buffer
	if err := guard.WriteBlock(&buf, []byte("block")); err != nil {
		t.Fatalf("WriteBlock: %v", err)
	}
	if buf.String() != "block" {
		t.Fatalf("inactive guard must write through, got %q", buf.String())
	}
}

func TestDisabledThinkingGuardInactiveWhenExplicitlyDisabledByConfig(t *testing.T) {
	cfg := disabledThinkingTestConfig()
	cfg.Gateway.ClaudeDisabledThinkingStreamGuardDisabled = true
	guard := newDisabledThinkingStreamGuard(disabledThinkingTestContext(true), cfg)
	defer guard.Stop()
	if guard.Active() {
		t.Fatal("guard should honor ClaudeDisabledThinkingStreamGuardDisabled")
	}
}

func TestDisabledThinkingGuardBuffersUntilVisibleOutput(t *testing.T) {
	guard := newDisabledThinkingStreamGuard(disabledThinkingTestContext(true), disabledThinkingTestConfig())
	defer guard.Stop()
	if !guard.Active() {
		t.Fatal("guard should be active for an explicit disabled request")
	}

	var buf bytes.Buffer
	messageStart := []byte("event: message_start\ndata: {\"type\":\"message_start\"}\n\n")
	if err := guard.WriteBlock(&buf, messageStart); err != nil {
		t.Fatalf("WriteBlock: %v", err)
	}
	if buf.Len() != 0 {
		t.Fatalf("guard must buffer before visible output, wrote %q", buf.String())
	}
	if guard.Committed() {
		t.Fatal("guard must not commit on message_start")
	}

	thinking := []byte("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"x\"}}\n\n")
	guard.ObserveSSEData(`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"x"}}`)
	if err := guard.WriteBlock(&buf, thinking); err != nil {
		t.Fatalf("WriteBlock: %v", err)
	}
	if buf.Len() != 0 {
		t.Fatalf("thinking-only blocks must stay buffered, wrote %q", buf.String())
	}

	textData := `{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"hi"}}`
	guard.ObserveSSEData(textData)
	if !guard.Committed() {
		t.Fatal("guard must commit on the first text delta")
	}
	text := []byte("event: content_block_delta\ndata: " + textData + "\n\n")
	if err := guard.WriteBlock(&buf, text); err != nil {
		t.Fatalf("WriteBlock: %v", err)
	}
	got := buf.String()
	wantPrefix := string(messageStart) + string(thinking)
	if !strings.HasPrefix(got, wantPrefix) {
		t.Fatalf("buffered blocks must be replayed in order before the committing block; got %q", got)
	}
	if !strings.HasSuffix(got, string(text)) {
		t.Fatalf("committing block must follow the replay; got %q", got)
	}

	// 已提交后直接透传，不重复回放。
	buf.Reset()
	if err := guard.WriteBlock(&buf, []byte("tail")); err != nil {
		t.Fatalf("WriteBlock: %v", err)
	}
	if buf.String() != "tail" {
		t.Fatalf("committed guard must write through, got %q", buf.String())
	}
}

func TestDisabledThinkingGuardOverflowCommitsAndFlushes(t *testing.T) {
	guard := newDisabledThinkingStreamGuard(disabledThinkingTestContext(true), disabledThinkingTestConfig())
	defer guard.Stop()

	big := bytes.Repeat([]byte("a"), disabledThinkingGuardBufferLimit+1)
	var buf bytes.Buffer
	if err := guard.WriteBlock(&buf, big); err != nil {
		t.Fatalf("WriteBlock: %v", err)
	}
	if !guard.Overflowed() {
		t.Fatal("expected overflow flag")
	}
	if !guard.Committed() {
		t.Fatal("overflow must abandon guarding")
	}
	if buf.Len() == 0 {
		t.Fatal("overflow must flush buffered content to the client")
	}
	if guard.BufferedBytes() != 0 {
		t.Fatalf("buffer should be empty after flush, got %d", guard.BufferedBytes())
	}
}

func TestDisabledThinkingGuardTimeout(t *testing.T) {
	guard := newDisabledThinkingStreamGuard(disabledThinkingTestContext(true), disabledThinkingTestConfig())
	defer guard.Stop()

	if guard.TimeoutCh() == nil {
		t.Fatal("active uncommitted guard must expose a timeout channel")
	}
	select {
	case <-guard.TimeoutCh():
	case <-time.After(3 * time.Second):
		t.Fatal("guard timeout did not fire")
	}

	// 已提交后不再触发。
	committed := newDisabledThinkingStreamGuard(disabledThinkingTestContext(true), disabledThinkingTestConfig())
	defer committed.Stop()
	committed.Commit()
	if committed.TimeoutCh() != nil {
		t.Fatal("committed guard must not fire its timeout")
	}
}

func TestDisabledThinkingGuardEmptyOutputFailoverError(t *testing.T) {
	guard := newDisabledThinkingStreamGuard(disabledThinkingTestContext(true), disabledThinkingTestConfig())
	defer guard.Stop()
	guard.BufferLine([]byte("buffered"))

	err := guard.EmptyOutputFailoverError(111, "claude-opus-5-5")
	if err.StatusCode != 502 {
		t.Fatalf("StatusCode = %d, want 502", err.StatusCode)
	}
	if err.ShouldRetryNextAccount() != true {
		t.Fatal("empty-output error must trigger next-account failover")
	}
	if got := gjsonString(err.ResponseBody, "error.type"); got != "upstream_empty_output" {
		t.Fatalf("error.type = %q, want upstream_empty_output", got)
	}
}

func gjsonString(body []byte, path string) string {
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		return ""
	}
	errObj, _ := payload["error"].(map[string]any)
	value, _ := errObj["type"].(string)
	return value
}

func TestRequestThinkingDisabled(t *testing.T) {
	if RequestThinkingDisabled(context.Background()) {
		t.Fatal("missing flag must not count as disabled")
	}
	if !RequestThinkingDisabled(disabledThinkingTestContext(true)) {
		t.Fatal("explicit disabled flag must be reported")
	}
	if RequestThinkingDisabled(disabledThinkingTestContext(false)) {
		t.Fatal("explicit false must not count as disabled")
	}
}

func TestDisabledThinkingExcludedIDs(t *testing.T) {
	svc := &GatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{
		ClaudeDisabledThinkingExcludeAccountIDs: "111, 187,abc,0,-5",
	}}}
	if got := svc.disabledThinkingExcludedIDs(context.Background()); got != nil {
		t.Fatalf("without the disabled flag exclusions must be nil, got %v", got)
	}
	got := svc.disabledThinkingExcludedIDs(disabledThinkingTestContext(true))
	if len(got) != 2 {
		t.Fatalf("expected 2 parsed ids, got %v", got)
	}
	for _, id := range []int64{111, 187} {
		if _, ok := got[id]; !ok {
			t.Fatalf("expected id %d in %v", id, got)
		}
	}

	empty := &GatewayService{cfg: &config.Config{}}
	if got := empty.disabledThinkingExcludedIDs(disabledThinkingTestContext(true)); got != nil {
		t.Fatalf("empty config must yield nil, got %v", got)
	}

	noCfg := &GatewayService{}
	if got := noCfg.disabledThinkingExcludedIDs(disabledThinkingTestContext(true)); got != nil {
		t.Fatalf("nil config must yield nil, got %v", got)
	}
}

func TestWithDisabledThinkingExclusionsAndWithoutIDs(t *testing.T) {
	svc := &GatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{
		ClaudeDisabledThinkingExcludeAccountIDs: "111",
	}}}
	ctx := disabledThinkingTestContext(true)
	caller := map[int64]struct{}{190: {}}

	merged := svc.withDisabledThinkingExclusions(ctx, caller)
	if len(merged) != 2 {
		t.Fatalf("merged exclusions = %v, want caller id + policy id", merged)
	}
	if _, ok := merged[190]; !ok {
		t.Fatalf("caller exclusions must be preserved: %v", merged)
	}
	if _, ok := merged[111]; !ok {
		t.Fatalf("policy exclusions must be added: %v", merged)
	}
	if _, ok := caller[111]; ok {
		t.Fatal("caller map must not be mutated")
	}

	// 未开启 disabled 标识时不追加策略 ID。
	plain := svc.withDisabledThinkingExclusions(context.Background(), caller)
	if len(plain) != 1 {
		t.Fatalf("plain merge = %v, want only caller ids", plain)
	}

	restored := withoutIDs(merged, svc.disabledThinkingExcludedIDs(ctx))
	if len(restored) != 1 {
		t.Fatalf("withoutIDs = %v, want only caller ids", restored)
	}
	if _, ok := restored[190]; !ok {
		t.Fatalf("caller exclusion must survive fallback: %v", restored)
	}
	if _, ok := merged[111]; !ok {
		t.Fatal("withoutIDs must not mutate the source map")
	}
}
