//go:build unit

package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAPIKeyAuthOpenAIBillingReadsWorkWithoutFunds(t *testing.T) {
	gin.SetMode(gin.TestMode)

	user := &service.User{ID: 7, Role: service.RoleUser, Status: service.StatusActive, Balance: -1}
	apiKey := &service.APIKey{ID: 100, UserID: user.ID, Key: "no-funds", Status: service.StatusAPIKeyQuotaExhausted, User: user}
	repo := &stubApiKeyRepo{getByKey: func(context.Context, string) (*service.APIKey, error) {
		clone := *apiKey
		return &clone, nil
	}}
	cfg := &config.Config{RunMode: config.RunModeStandard}
	router := newAuthTestRouter(service.NewAPIKeyService(repo, nil, nil, nil, nil, nil, cfg), nil, cfg)
	ok := func(c *gin.Context) { c.Status(http.StatusOK) }
	paths := []string{
		"/v1/dashboard/billing/usage", "/v1/dashboard/billing/subscription",
		"/dashboard/billing/usage", "/dashboard/billing/subscription",
	}
	for _, path := range paths {
		router.GET(path, ok)
		router.POST(path, ok)
	}
	router.GET("/v1/dashboard/billing/usage/extra", ok)

	call := func(method, path string) int {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("Authorization", "Bearer "+apiKey.Key)
		router.ServeHTTP(w, req)
		return w.Code
	}
	for _, path := range paths {
		require.Equal(t, http.StatusOK, call(http.MethodGet, path), path)
		require.Equal(t, http.StatusTooManyRequests, call(http.MethodPost, path), "only reads are exempt: "+path)
	}
	require.Equal(t, http.StatusTooManyRequests, call(http.MethodGet, "/v1/dashboard/billing/usage/extra"))
}
