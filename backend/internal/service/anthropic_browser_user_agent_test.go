package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestBrowserUserAgentIsNotForwardedToAnthropicAPIKeyUpstreams(t *testing.T) {
	gin.SetMode(gin.TestMode)

	var seen []string
	upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		seen = append([]string(nil), r.Header.Values("User-Agent")...)
	}))
	defer upstream.Close()

	const claudeCode = "claude-cli/2.1.80 (external, cli)"
	cases := []struct {
		name     string
		inbound  string
		override string
		want     string
	}{
		{"audit tool with a browser token", "Partner-Audit/1.0 (Mozilla/5.0)", "", neutralUpstreamUserAgent},
		{"real browser", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36", "", neutralUpstreamUserAgent},
		{"case-insensitive", "tool (mozilla/5.0)", "", neutralUpstreamUserAgent},
		{"claude code unchanged", claudeCode, "", claudeCode},
		{"other tool unchanged", "partner-tool/1.0", "", "partner-tool/1.0"},
		{"account override wins", "Mozilla/5.0", "configured/2.0", "configured/2.0"},
	}
	cfg := &config.Config{}
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true // local test upstream
	svc := &GatewayService{cfg: cfg}
	body := []byte(`{"model":"claude-sonnet-5-5","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`)

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			credentials := map[string]any{"api_key": "upstream-key", "base_url": upstream.URL}
			if tc.override != "" {
				credentials["header_override_enabled"] = true
				credentials["header_overrides"] = map[string]any{"user-agent": tc.override}
			}
			account := &Account{ID: 1, Platform: PlatformAnthropic, Type: AccountTypeAPIKey, Status: StatusActive, Credentials: credentials}
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			c.Request.Header.Set("User-Agent", tc.inbound)

			builders := map[string]func() (*http.Request, error){
				"passthrough": func() (*http.Request, error) {
					req, _, err := svc.buildUpstreamRequestAnthropicAPIKeyPassthrough(context.Background(), c, account, body, "upstream-key")
					return req, err
				},
				"passthrough count_tokens": func() (*http.Request, error) {
					return svc.buildCountTokensRequestAnthropicAPIKeyPassthrough(context.Background(), c, account, body, "upstream-key")
				},
				"normal": func() (*http.Request, error) {
					req, _, err := svc.buildUpstreamRequest(context.Background(), c, account, body, "upstream-key", "apikey", "claude-sonnet-5-5", false, false)
					return req, err
				},
				"normal count_tokens": func() (*http.Request, error) {
					req, _, err := svc.buildCountTokensRequest(context.Background(), c, account, body, "upstream-key", "apikey", "claude-sonnet-5-5", false)
					return req, err
				},
			}
			for name, build := range builders {
				req, err := build()
				require.NoError(t, err, name)
				seen = nil
				resp, err := http.DefaultClient.Do(req)
				require.NoError(t, err, name)
				require.NoError(t, resp.Body.Close())
				require.Equal(t, []string{tc.want}, seen, name)
			}
		})
	}
}
