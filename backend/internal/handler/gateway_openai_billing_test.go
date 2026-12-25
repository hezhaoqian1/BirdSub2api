package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type openAIBillingUsageRepo struct {
	service.UsageLogRepository
	stats *usagestats.UserDashboardStats
	err   error
}

func (r *openAIBillingUsageRepo) GetAPIKeyDashboardStats(_ context.Context, apiKeyID int64) (*usagestats.UserDashboardStats, error) {
	if apiKeyID != 11 {
		return nil, errors.New("queried another key")
	}
	return r.stats, r.err
}

type openAIBillingUserRepo struct {
	service.UserRepository
	balance float64
}

func (r *openAIBillingUserRepo) GetByID(_ context.Context, id int64) (*service.User, error) {
	return &service.User{ID: id, Balance: r.balance}, nil
}

func (r *openAIBillingUserRepo) GetUserAvatar(context.Context, int64) (*service.UserAvatar, error) {
	return nil, nil
}

func callOpenAIBilling(t *testing.T, apiKey *service.APIKey, sub *service.UserSubscription, balance float64, repo *openAIBillingUsageRepo, runMode string, subscription bool) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/dashboard/billing/usage", nil)
	if apiKey != nil {
		c.Set(string(middleware.ContextKeyAPIKey), apiKey)
	}
	if sub != nil {
		c.Set(string(middleware.ContextKeySubscription), sub)
	}
	h := &GatewayHandler{
		cfg:          &config.Config{RunMode: runMode},
		usageService: service.NewUsageService(repo, nil, nil, nil),
		userService:  service.NewUserService(&openAIBillingUserRepo{balance: balance}, nil, nil, nil),
	}
	if subscription {
		h.OpenAIBillingSubscription(c)
	} else {
		h.OpenAIBillingUsage(c)
	}
	return recorder
}

func TestOpenAIBillingUsageReportsActualChargeInCents(t *testing.T) {
	// The rate multiplier is part of the charge, so the deduction is reported, not the list price.
	repo := &openAIBillingUsageRepo{stats: &usagestats.UserDashboardStats{TotalCost: 2.12, TotalActualCost: 14.2463}}
	w := callOpenAIBilling(t, &service.APIKey{ID: 11, UserID: 7}, nil, 0, repo, config.RunModeStandard, false)

	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	var body map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	require.Equal(t, "list", body["object"])
	require.InDelta(t, 1424.63, body["total_usage"], 1e-9)
	require.Len(t, body, 2, "no upstream cost or other internal field")
}

func TestOpenAIBillingUsageFailsInsteadOfReportingZero(t *testing.T) {
	repo := &openAIBillingUsageRepo{err: errors.New("database timeout")}
	for _, subscription := range []bool{false, true} {
		w := callOpenAIBilling(t, &service.APIKey{ID: 11, UserID: 7}, nil, 5, repo, config.RunModeStandard, subscription)
		require.Equal(t, http.StatusInternalServerError, w.Code)
		require.NotContains(t, w.Body.String(), "database timeout")
		require.NotContains(t, w.Body.String(), "total_usage")
	}
	require.Equal(t, http.StatusUnauthorized, callOpenAIBilling(t, nil, nil, 0, repo, config.RunModeStandard, false).Code)
	require.Equal(t, http.StatusUnauthorized, callOpenAIBilling(t, nil, nil, 0, repo, config.RunModeStandard, true).Code)
}

func TestOpenAIBillingSubscriptionLimitIsUsedPlusRemaining(t *testing.T) {
	weekly := 20.0
	limited := &service.Group{SubscriptionType: service.SubscriptionTypeSubscription, WeeklyLimitUSD: &weekly}
	unlimited := &service.Group{SubscriptionType: service.SubscriptionTypeSubscription}
	expires := time.Unix(1800000000, 0)

	cases := []struct {
		name    string
		apiKey  *service.APIKey
		sub     *service.UserSubscription
		balance float64
		runMode string
		want    float64
		until   int64
	}{
		{"wallet", &service.APIKey{}, nil, 84.5, config.RunModeStandard, 100, 0},
		{"overdrawn wallet", &service.APIKey{}, nil, -3, config.RunModeStandard, 15.5, 0},
		{"key quota below wallet", &service.APIKey{Quota: 30, QuotaUsed: 15.5, ExpiresAt: &expires}, nil, 84.5, config.RunModeStandard, 30, 1800000000},
		{"wallet below key quota", &service.APIKey{Quota: 1000, QuotaUsed: 15.5}, nil, 4.5, config.RunModeStandard, 20, 0},
		{"subscription limit", &service.APIKey{Group: limited}, &service.UserSubscription{WeeklyUsageUSD: 5}, 0, config.RunModeStandard, 30.5, 0},
		{"subscription without limits", &service.APIKey{Group: unlimited}, &service.UserSubscription{}, 0, config.RunModeStandard, openAIBillingUnlimitedUSD, 0},
		{"no active subscription", &service.APIKey{Group: limited}, nil, 50, config.RunModeStandard, 15.5, 0},
		{"simple mode", &service.APIKey{}, nil, 0, config.RunModeSimple, openAIBillingUnlimitedUSD, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.apiKey.ID, tc.apiKey.UserID = 11, 7
			repo := &openAIBillingUsageRepo{stats: &usagestats.UserDashboardStats{TotalActualCost: 15.5}}
			w := callOpenAIBilling(t, tc.apiKey, tc.sub, tc.balance, repo, tc.runMode, true)

			require.Equal(t, http.StatusOK, w.Code)
			var body openAIBillingSubscriptionResponse
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
			require.Equal(t, "billing_subscription", body.Object)
			require.True(t, body.HasPaymentMethod)
			require.InDelta(t, tc.want, body.HardLimitUSD, 1e-9)
			require.Equal(t, body.HardLimitUSD, body.SoftLimitUSD)
			require.Equal(t, body.HardLimitUSD, body.SystemHardLimitUSD)
			require.Equal(t, tc.until, body.AccessUntil)
		})
	}
}
