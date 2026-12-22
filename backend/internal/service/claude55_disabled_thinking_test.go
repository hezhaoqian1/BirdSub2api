//go:build unit

package service

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// A client that asks to switch thinking off on a 5.5-family model must not get
// a 400; the request is degraded to an accepted mode at the default (medium) effort.
func TestAdaptThinkingToClaude55_DisabledDegrades(t *testing.T) {
	cases := []struct {
		name       string
		model      string
		body       string
		wantType   string
		wantEffort string
		wantBudget bool
	}{
		{
			name:       "opus 5.5 disabled becomes adaptive medium",
			model:      "claude-opus-5-5",
			body:       `{"model":"claude-opus-5-5","thinking":{"type":"disabled"}}`,
			wantType:   "adaptive",
			wantEffort: "medium",
		},
		{
			name:       "opus 5.5 keeps explicit effort",
			model:      "claude-opus-5-5",
			body:       `{"model":"claude-opus-5-5","thinking":{"type":"disabled","budget_tokens":4096},"output_config":{"effort":"high"}}`,
			wantType:   "adaptive",
			wantEffort: "high",
		},
		{
			name:       "opus 5.6 disabled becomes adaptive medium",
			model:      "claude-opus-5-6",
			body:       `{"model":"claude-opus-5-6","thinking":{"type":"disabled","budget_tokens":4096}}`,
			wantType:   "adaptive",
			wantEffort: "medium",
		},
		{
			name:       "opus 5.6 keeps explicit effort",
			model:      "claude-opus-5-6",
			body:       `{"model":"claude-opus-5-6","thinking":{"type":"disabled"},"output_config":{"effort":"low"}}`,
			wantType:   "adaptive",
			wantEffort: "low",
		},
		{
			name:       "sonnet 5.6 has no between_tools and becomes adaptive medium",
			model:      "claude-sonnet-5-6",
			body:       `{"model":"claude-sonnet-5-6","thinking":{"type":"disabled"}}`,
			wantType:   "adaptive",
			wantEffort: "medium",
		},
		{
			name:       "fable 5.2 disabled becomes adaptive medium",
			model:      "claude-fable-5-2",
			body:       `{"model":"claude-fable-5-2","thinking":{"type":"disabled"}}`,
			wantType:   "adaptive",
			wantEffort: "medium",
		},
		{
			name:       "sonnet 5.5 disabled becomes between_tools medium",
			model:      "claude-sonnet-5-5",
			body:       `{"model":"claude-sonnet-5-5","thinking":{"type":"disabled","budget_tokens":4096,"display":"summarized"}}`,
			wantType:   "between_tools",
			wantEffort: "medium",
		},
		{
			name:       "sonnet 5.5 clamps xhigh to high",
			model:      "claude-sonnet-5-5",
			body:       `{"model":"claude-sonnet-5-5","thinking":{"type":"disabled"},"output_config":{"effort":"max"}}`,
			wantType:   "between_tools",
			wantEffort: "high",
		},
		{
			name:       "haiku 5.5 stays disabled and clamps max to high",
			model:      "claude-haiku-5-5",
			body:       `{"model":"claude-haiku-5-5","thinking":{"type":"disabled","budget_tokens":2048},"output_config":{"effort":"max"}}`,
			wantType:   "disabled",
			wantEffort: "high",
		},
		{
			name:       "haiku 5.5 disabled without effort stays as-is",
			model:      "claude-haiku-5-5",
			body:       `{"model":"claude-haiku-5-5","thinking":{"type":"disabled"}}`,
			wantType:   "disabled",
			wantEffort: "",
		},
		{
			name:       "dated sonnet 5.5 id uses sonnet rules",
			model:      "claude-sonnet-5-5-20260514",
			body:       `{"model":"claude-sonnet-5-5-20260514","thinking":{"type":"disabled"}}`,
			wantType:   "between_tools",
			wantEffort: "medium",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := adaptThinkingToClaude55([]byte(tc.body), tc.model)
			require.Equal(t, tc.wantType, gjson.GetBytes(got, "thinking.type").String())
			require.Equal(t, tc.wantEffort, gjson.GetBytes(got, "output_config.effort").String())
			require.False(t, gjson.GetBytes(got, "thinking.budget_tokens").Exists())
			require.False(t, gjson.GetBytes(got, "thinking.display").Exists())
		})
	}
}

func TestAdaptThinkingToClaude55_LeavesOtherModelsAlone(t *testing.T) {
	body := []byte(`{"model":"claude-opus-4-6","thinking":{"type":"disabled"}}`)
	require.Equal(t, string(body), string(adaptThinkingToClaude55(body, "claude-opus-4-6")))
}

// The direct/passthrough builder must apply the degradation before the body is
// sent upstream.
func TestSanitizeClaudeOpus55DirectRequest_DegradesDisabledThinking(t *testing.T) {
	got := sanitizeClaudeOpus55DirectRequestBody(
		[]byte(`{"model":"claude-sonnet-5-5","thinking":{"type":"disabled"},"messages":[]}`), "claude-sonnet-5-5")
	require.Equal(t, "between_tools", gjson.GetBytes(got, "thinking.type").String())
	require.Equal(t, "medium", gjson.GetBytes(got, "output_config.effort").String())

	got = sanitizeClaudeOpus55DirectRequestBody(
		[]byte(`{"model":"claude-opus-5-5","thinking":{"type":"disabled"},"messages":[]}`), "claude-opus-5-5")
	require.Equal(t, "adaptive", gjson.GetBytes(got, "thinking.type").String())
	require.Equal(t, "medium", gjson.GetBytes(got, "output_config.effort").String())
}

// Validation must accept disabled for every 5.5 / 5.6 model; the degradation
// happens on the forwarding path.
func TestValidateClaude55Request_AcceptsDisabled(t *testing.T) {
	for _, model := range []string{
		"claude-opus-5-6",
		"claude-sonnet-5-6",
		"claude-opus-5-5",
		"claude-sonnet-5-5",
		"claude-fable-5-2",
		"claude-haiku-5-5",
	} {
		body := []byte(`{"model":"` + model + `","max_tokens":1024,"thinking":{"type":"disabled"},"messages":[{"role":"user","content":"hi"}]}`)
		require.NoError(t, validateClaude55Request(body, model), model)
	}
}

// budget_tokens is only tolerated together with disabled, where the degradation
// removes it; the other 5.6 restrictions stay a local 400.
func TestValidateClaude56Request_DisabledWithBudget(t *testing.T) {
	const model = "claude-opus-5-6"
	require.NoError(t, validateClaude55Request([]byte(`{"thinking":{"type":"disabled","budget_tokens":2048}}`), model))
	require.ErrorContains(t, validateClaude55Request([]byte(`{"thinking":{"type":"adaptive","budget_tokens":2048}}`), model), "thinking.budget_tokens")
	require.ErrorContains(t, validateClaude55Request([]byte(`{"thinking":{"type":"disabled"},"temperature":0.2}`), model), "temperature")
	require.ErrorContains(t, validateClaude55Request([]byte(`{"tool_choice":{"type":"any"}}`), model), "forced tool_choice")
}

// Opus 5.6 rejects the legacy computer tool exactly like Opus 5.5.
func TestSanitizeClaudeOpus56DirectRequest_LegacyComputerTool(t *testing.T) {
	const model = "claude-opus-5-6"
	got := sanitizeClaudeOpus55DirectRequestBody(
		[]byte(`{"model":"claude-opus-5-6","tools":[{"type":"computer_20251124","name":"computer","display_width_px":1024,"display_height_px":768}]}`), model)
	require.Equal(t, "computer_toolset_20260801", gjson.GetBytes(got, "tools.0.type").String())
	require.False(t, gjson.GetBytes(got, "tools.0.display_width_px").Exists())
	require.Equal(t, "context-1m-2025-08-07",
		sanitizeClaudeOpus55DirectBetaHeader("computer-use-2025-11-24,context-1m-2025-08-07", model))
}
