package service

import (
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/claude"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// adaptThinkingToClaude55 replaces a thinking mode that a Claude 5.5 / 5.6 model
// rejects with the nearest mode it accepts: enabled becomes adaptive without
// budget_tokens, and on Sonnet 5.5 disabled becomes between_tools.
//
// The 5.5 and 5.6 families (except Haiku 5.5) cannot switch thinking off. When a client
// explicitly asks for disabled we keep the request alive by degrading it to an
// accepted mode, instead of returning a 400:
//   - opus-5-6 / sonnet-5-6 / opus-5-5 / fable-5-2 / mythos-5-2: adaptive + medium
//     effort (5.6 has no between_tools, so Sonnet 5.6 follows the Opus rule)
//   - sonnet-5-5: between_tools + medium effort
//   - haiku-5-5: disabled is legal at low/medium/high, so it is kept; effort
//     above high is clamped to high.
//
// medium is the effort the official API applies when no output_config.effort
// is supplied, so a degraded "disable thinking" request behaves like a plain
// request on other channels instead of being silently cheaper and shallower.
// An explicitly requested effort is always preserved; the default only fills a
// missing output_config.effort. Other modes are left for
// validateClaude55Request to judge.
func adaptThinkingToClaude55(body []byte, model string) []byte {
	if !isClaude55SignedThinkingModel(model) {
		return body
	}
	switch gjson.GetBytes(body, "thinking.type").String() {
	case "enabled":
		body, _ = sjson.SetBytes(body, "thinking.type", "adaptive")
		body, _ = sjson.DeleteBytes(body, "thinking.budget_tokens")
	case "disabled":
		switch {
		case claude.IsHaiku55(model):
			body, _ = sjson.DeleteBytes(body, "thinking.budget_tokens")
			if isHighOrAboveEffort(gjson.GetBytes(body, "output_config.effort").String()) {
				body, _ = sjson.SetBytes(body, "output_config.effort", "high")
			}
		case claude.IsSonnet55(model):
			body, _ = sjson.SetBytes(body, "thinking.type", "between_tools")
			body, _ = sjson.DeleteBytes(body, "thinking.budget_tokens")
			body, _ = sjson.DeleteBytes(body, "thinking.display")
			body = ensureClaude55DefaultEffort(body)
			if isHighOrAboveEffort(gjson.GetBytes(body, "output_config.effort").String()) {
				body, _ = sjson.SetBytes(body, "output_config.effort", "high")
			}
		default:
			body, _ = sjson.SetBytes(body, "thinking.type", "adaptive")
			body, _ = sjson.DeleteBytes(body, "thinking.budget_tokens")
			body = ensureClaude55DefaultEffort(body)
		}
	}
	return body
}

// ensureClaude55DefaultEffort fills output_config.effort with "medium" when the
// client did not ask for a specific effort. medium is the API default, so a
// "disable thinking" request degrades to the same depth a normal request gets
// on channels that answer it without an explicit effort.
func ensureClaude55DefaultEffort(body []byte) []byte {
	if strings.TrimSpace(gjson.GetBytes(body, "output_config.effort").String()) == "" {
		next, err := sjson.SetBytes(body, "output_config.effort", "medium")
		if err == nil {
			return next
		}
	}
	return body
}

// isHighOrAboveEffort reports whether the effort value needs clamping for the
// modes that only accept low/medium/high.
func isHighOrAboveEffort(effort string) bool {
	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "xhigh", "max":
		return true
	default:
		return false
	}
}
