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

// Validation must accept disabled for every 5.5-family model; the degradation
// happens on the forwarding path.
func TestValidateClaude55Request_AcceptsDisabled(t *testing.T) {
	for _, model := range []string{
		"claude-opus-5-5",
		"claude-sonnet-5-5",
		"claude-fable-5-2",
		"claude-haiku-5-5",
	} {
		body := []byte(`{"model":"` + model + `","max_tokens":1024,"thinking":{"type":"disabled"},"messages":[{"role":"user","content":"hi"}]}`)
		require.NoError(t, validateClaude55Request(body, model), model)
	}
}
