package service

import (
	"net/http"
	"strings"
)

// neutralUpstreamUserAgent replaces browser-style client User-Agents on requests
// to Anthropic-compatible API-key upstreams.
const neutralUpstreamUserAgent = "api-client/1.0"

// neutralizeBrowserUserAgent keeps a customer's browser-style User-Agent away from
// the upstream. Some relays sit behind an nginx rule that answers any User-Agent
// containing "Mozilla/" with a bare HTML 404, so every request from such a client
// failed with 502 although the same request worked from other clients. Other
// User-Agents, Claude Code's included, are forwarded unchanged.
//
// Call it before ApplyHeaderOverrides so an account-level override still wins.
func neutralizeBrowserUserAgent(header http.Header) {
	if strings.Contains(strings.ToLower(getHeaderRaw(header, "user-agent")), "mozilla/") {
		deleteHeaderAllForms(header, "user-agent")
		// Canonical key on purpose: net/http adds its own User-Agent for any other form.
		header.Set("User-Agent", neutralUpstreamUserAgent)
	}
}
