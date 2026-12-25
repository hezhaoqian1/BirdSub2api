package handler

import (
	"log/slog"
	"math"
	"net/http"

	"github.com/Wei-Shaw/sub2api/internal/config"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// openAIBillingUnlimitedUSD is what one-api / new-api report when a key has no
// spending limit; clients already treat it as "unlimited".
const openAIBillingUnlimitedUSD = 100000000

type openAIBillingUsageResponse struct {
	Object string `json:"object"`
	// TotalUsage is in cents, following the OpenAI dashboard API.
	TotalUsage float64 `json:"total_usage"`
}

type openAIBillingSubscriptionResponse struct {
	Object             string  `json:"object"`
	HasPaymentMethod   bool    `json:"has_payment_method"`
	SoftLimitUSD       float64 `json:"soft_limit_usd"`
	HardLimitUSD       float64 `json:"hard_limit_usd"`
	SystemHardLimitUSD float64 `json:"system_hard_limit_usd"`
	AccessUntil        int64   `json:"access_until"`
}

// OpenAIBillingUsage reports what this API key has been charged so far.
// GET /v1/dashboard/billing/usage (alias /dashboard/billing/usage)
//
// The amount is the actual deduction (rate multiplier included), so it always
// matches the wallet. Like new-api it covers the key's whole lifetime and
// ignores start_date / end_date.
func (h *GatewayHandler) OpenAIBillingUsage(c *gin.Context) {
	apiKey, ok := middleware2.GetAPIKeyFromContext(c)
	if !ok {
		h.errorResponse(c, http.StatusUnauthorized, "authentication_error", "Invalid API key")
		return
	}
	used, ok := h.openAIBillingUsedUSD(c, apiKey)
	if !ok {
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, openAIBillingUsageResponse{Object: "list", TotalUsage: used * 100})
}

// OpenAIBillingSubscription reports the key's spending limit.
// GET /v1/dashboard/billing/subscription (alias /dashboard/billing/subscription)
//
// Clients compute the remaining balance as hard_limit_usd - total_usage/100, so
// the limit is "already charged + still available".
func (h *GatewayHandler) OpenAIBillingSubscription(c *gin.Context) {
	apiKey, ok := middleware2.GetAPIKeyFromContext(c)
	if !ok {
		h.errorResponse(c, http.StatusUnauthorized, "authentication_error", "Invalid API key")
		return
	}
	remaining, ok := h.openAIBillingRemainingUSD(c, apiKey)
	if !ok {
		return
	}

	limit := float64(openAIBillingUnlimitedUSD)
	if !math.IsInf(remaining, 1) {
		used, ok := h.openAIBillingUsedUSD(c, apiKey)
		if !ok {
			return
		}
		limit = used + math.Max(0, remaining)
	}

	var accessUntil int64
	if apiKey.ExpiresAt != nil {
		accessUntil = apiKey.ExpiresAt.Unix()
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, openAIBillingSubscriptionResponse{
		Object:             "billing_subscription",
		HasPaymentMethod:   true,
		SoftLimitUSD:       limit,
		HardLimitUSD:       limit,
		SystemHardLimitUSD: limit,
		AccessUntil:        accessUntil,
	})
}

// openAIBillingUsedUSD writes an error response and returns false when the total
// is unavailable: a made-up 0 would look like free usage to a billing check.
func (h *GatewayHandler) openAIBillingUsedUSD(c *gin.Context, apiKey *service.APIKey) (float64, bool) {
	if h.usageService != nil {
		stats, err := h.usageService.GetAPIKeyDashboardStats(c.Request.Context(), apiKey.ID)
		if err == nil && stats != nil {
			return stats.TotalActualCost, true
		}
		slog.WarnContext(c.Request.Context(), "openai billing usage unavailable", "api_key_id", apiKey.ID, "error", err)
	}
	h.errorResponse(c, http.StatusInternalServerError, "api_error", "Usage information is unavailable")
	return 0, false
}

// openAIBillingRemainingUSD returns +Inf when nothing limits the key.
func (h *GatewayHandler) openAIBillingRemainingUSD(c *gin.Context, apiKey *service.APIKey) (float64, bool) {
	remaining := math.Inf(1)
	switch {
	case h.cfg != nil && h.cfg.RunMode == config.RunModeSimple:
		// Simple mode has no wallet.
	case apiKey.Group != nil && apiKey.Group.IsSubscriptionType():
		remaining = 0
		if subscription, ok := middleware2.GetSubscriptionFromContext(c); ok {
			if left := h.calculateSubscriptionRemaining(apiKey.Group, subscription); left < 0 {
				remaining = math.Inf(1)
			} else {
				remaining = left
			}
		}
	default:
		user, err := h.userService.GetByID(c.Request.Context(), apiKey.UserID)
		if err != nil {
			h.errorResponse(c, http.StatusInternalServerError, "api_error", "Failed to get user info")
			return 0, false
		}
		remaining = user.Balance
	}
	if apiKey.Quota > 0 {
		remaining = math.Min(remaining, apiKey.GetQuotaRemaining())
	}
	return remaining, true
}
