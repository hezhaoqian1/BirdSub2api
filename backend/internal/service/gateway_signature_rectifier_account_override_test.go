//go:build unit

package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const rectifierMasterOffJSON = `{"enabled":false,"thinking_signature_enabled":true,"thinking_budget_enabled":true,"apikey_signature_enabled":true}`

func accountWithSignatureRectifier(base *Account, mode any) *Account {
	extra := map[string]any{}
	for k, v := range base.Extra {
		extra[k] = v
	}
	if mode != nil {
		extra[signatureRectifierExtraKey] = mode
	}
	cp := *base
	cp.Extra = extra
	return &cp
}

func TestAccountGetSignatureRectifierMode(t *testing.T) {
	cases := []struct {
		name  string
		extra map[string]any
		want  string
	}{
		{"nil extra", nil, SignatureRectifierModeDefault},
		{"missing", map[string]any{}, SignatureRectifierModeDefault},
		{"enabled", map[string]any{"signature_rectifier": "enabled"}, SignatureRectifierModeEnabled},
		{"disabled", map[string]any{"signature_rectifier": "disabled"}, SignatureRectifierModeDisabled},
		{"explicit default", map[string]any{"signature_rectifier": "default"}, SignatureRectifierModeDefault},
		{"unknown string", map[string]any{"signature_rectifier": "off"}, SignatureRectifierModeDefault},
		{"bool is ignored", map[string]any{"signature_rectifier": false}, SignatureRectifierModeDefault},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, (&Account{Extra: tc.extra}).GetSignatureRectifierMode())
		})
	}
	var nilAccount *Account
	require.Equal(t, SignatureRectifierModeDefault, nilAccount.GetSignatureRectifierMode())
}

func TestShouldRectifySignatureError_AccountOverride(t *testing.T) {
	sigErr := []byte(signatureRectifyUpstream400)
	otherErr := []byte(`{"type":"error","error":{"type":"invalid_request_error","message":"max_tokens: too large"}}`)
	apiKey := &Account{ID: 1, Platform: PlatformAnthropic, Type: AccountTypeAPIKey}
	oauth := &Account{ID: 2, Platform: PlatformAnthropic, Type: AccountTypeOAuth}

	cases := []struct {
		name     string
		settings string
		account  *Account
		mode     any
		body     []byte
		want     bool
	}{
		{"apikey default follows global on", rectifierAllOnJSON, apiKey, nil, sigErr, true},
		{"apikey default follows global off", rectifierAPIKeyOffJSON, apiKey, nil, sigErr, false},
		{"apikey disabled beats global on", rectifierAllOnJSON, apiKey, SignatureRectifierModeDisabled, sigErr, false},
		{"apikey enabled beats apikey switch off", rectifierAPIKeyOffJSON, apiKey, SignatureRectifierModeEnabled, sigErr, true},
		{"apikey enabled beats master switch off", rectifierMasterOffJSON, apiKey, SignatureRectifierModeEnabled, sigErr, true},
		{"apikey enabled still needs a signature error", rectifierAllOnJSON, apiKey, SignatureRectifierModeEnabled, otherErr, false},
		{"oauth default follows global on", rectifierAllOnJSON, oauth, nil, sigErr, true},
		{"oauth default follows master off", rectifierMasterOffJSON, oauth, nil, sigErr, false},
		{"oauth disabled beats global on", rectifierAllOnJSON, oauth, SignatureRectifierModeDisabled, sigErr, false},
		{"oauth enabled beats master off", rectifierMasterOffJSON, oauth, SignatureRectifierModeEnabled, sigErr, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := &GatewayService{cfg: &config.Config{}, settingService: signatureRectifySettingService(tc.settings)}
			acct := accountWithSignatureRectifier(tc.account, tc.mode)
			require.Equal(t, tc.want, svc.shouldRectifySignatureError(context.Background(), acct, tc.body, "claude-opus-5-5"))
		})
	}
}

func TestAnthropicPassthrough_AccountDisabledSurfacesSignatureError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	upstream := &sequencedAnthropicUpstream{resps: []*http.Response{
		signatureRectifyResp(http.StatusBadRequest, signatureRectifyUpstream400),
	}}
	svc := &GatewayService{
		cfg:              &config.Config{},
		httpUpstream:     upstream,
		rateLimitService: &RateLimitService{},
		settingService:   signatureRectifySettingService(rectifierAllOnJSON),
	}
	account := accountWithSignatureRectifier(newAnthropicAPIKeyAccountForTest(), SignatureRectifierModeDisabled)

	_, err := svc.forwardAnthropicAPIKeyPassthrough(context.Background(), c, account,
		[]byte(signatureRectifyMessagesBody), "claude-opus-5-5", "claude-opus-5-5", false, time.Now())

	require.Error(t, err)
	require.Len(t, upstream.bodies, 1, "a disabled account never gets the rectified retry")
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "signature")
}

func TestAnthropicPassthrough_AccountEnabledRectifiesWhenGlobalOff(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	upstream := &sequencedAnthropicUpstream{resps: []*http.Response{
		signatureRectifyResp(http.StatusBadRequest, signatureRectifyUpstream400),
		signatureRectifyResp(http.StatusOK, signatureRectifyOKJSON),
	}}
	svc := &GatewayService{
		cfg:              &config.Config{},
		httpUpstream:     upstream,
		rateLimitService: &RateLimitService{},
		settingService:   signatureRectifySettingService(rectifierAPIKeyOffJSON),
	}
	account := accountWithSignatureRectifier(newAnthropicAPIKeyAccountForTest(), SignatureRectifierModeEnabled)

	result, err := svc.forwardAnthropicAPIKeyPassthrough(context.Background(), c, account,
		[]byte(signatureRectifyMessagesBody), "claude-opus-5-5", "claude-opus-5-5", false, time.Now())

	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Len(t, upstream.bodies, 2)
	require.NotContains(t, string(upstream.bodies[1]), "sig-from-other-account")
}
