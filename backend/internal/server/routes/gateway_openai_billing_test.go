package routes

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestGatewayRoutesOpenAIBillingRequireKeyAndAnswerJSON(t *testing.T) {
	registered := map[string]bool{}
	for _, route := range newGatewayRoutesTestRouter().Routes() {
		if route.Method == http.MethodGet {
			registered[route.Path] = true
		}
	}
	for _, prefix := range []string{"/v1", ""} {
		for _, name := range []string{"usage", "subscription"} {
			path := prefix + "/dashboard/billing/" + name
			require.True(t, registered[path], path)

			router, _, _ := newKeyBillingRouteTestRouter(config.RunModeStandard, nil)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
			require.Equal(t, http.StatusUnauthorized, w.Code, path)
			require.Contains(t, w.Header().Get("Content-Type"), "application/json", path)
			require.NotContains(t, strings.ToLower(w.Body.String()), "<!doctype html>", path)
		}
	}
}
