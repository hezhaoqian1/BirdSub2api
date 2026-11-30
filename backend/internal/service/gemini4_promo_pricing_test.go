package service

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

var (
	pacific                       = time.FixedZone("PST", -8*60*60)
	gemini4BeforePromoEnd         = time.Date(2026, time.November, 30, 23, 59, 59, 0, pacific)
	gemini4AtPromoEnd             = time.Date(2026, time.December, 1, 0, 0, 0, 0, pacific)
	gemini4OneMillionEachTokenSet = UsageTokens{InputTokens: 1_000_000, OutputTokens: 1_000_000, CacheReadTokens: 1_000_000}
)

// gemini4CostAt prices a request at a fixed instant, so promo assertions do not
// depend on the wall clock.
func gemini4CostAt(t *testing.T, svc *BillingService, model string, tokens UsageTokens, rate float64, tier string, at time.Time) *CostBreakdown {
	t.Helper()
	cost, err := svc.CalculateCostUnified(CostInput{Model: model, Tokens: tokens, RateMultiplier: rate, ServiceTier: tier, PricingAt: at})
	require.NoError(t, err)
	return cost
}

func gemini4CatalogPricingService(t *testing.T) *PricingService {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "resources", "model-pricing", "model_prices_and_context_window.json"))
	require.NoError(t, err)
	svc := &PricingService{}
	svc.pricingData, err = svc.parsePricingData(data)
	require.NoError(t, err)
	return svc
}

func TestGemini4ArgonCarbonPromoEndsAtPacificMidnight(t *testing.T) {
	require.True(t, gemini4ArgonCarbonPromoEndsAt.Equal(gemini4AtPromoEnd))
	require.Equal(t, gemini4ArgonCarbonPromoCard, gemini4ArgonCarbonCardAt(gemini4BeforePromoEnd))
	require.Equal(t, gemini4ArgonCarbonListCard, gemini4ArgonCarbonCardAt(gemini4AtPromoEnd))
	// Beijing 2026-12-01 15:59 is still November 30 in Pacific time.
	beijing := time.FixedZone("CST", 8*60*60)
	require.Equal(t, gemini4ArgonCarbonPromoCard, gemini4ArgonCarbonCardAt(time.Date(2026, time.December, 1, 15, 59, 0, 0, beijing)))
	require.Equal(t, gemini4ArgonCarbonListCard, gemini4ArgonCarbonCardAt(time.Date(2026, time.December, 1, 16, 0, 0, 0, beijing)))
}

func TestGemini4ArgonCarbonModelMatching(t *testing.T) {
	for model, want := range map[string]string{
		"gemini-4-argon":                                  "gemini-4-argon",
		"GEMINI-4-ARGON-HIGH":                             "gemini-4-argon",
		"gemini-4-argon-xhigh":                            "gemini-4-argon",
		"models/gemini-4-argon-low":                       "gemini-4-argon",
		"gemini-4-argon-unknown":                          "gemini-4-argon",
		"gemini-4-carbon":                                 "gemini-4-carbon",
		"gemini-4-carbon-medium":                          "gemini-4-carbon",
		"publishers/google/models/gemini-4-carbon-tiered": "gemini-4-carbon",
		"gemini-4-argon-cyber-permissive":                 "",
		"gemini-4-argon-cyber":                            "",
		"gemini-4-carbon-cyber":                           "",
		"gemini-4-neon":                                   "",
		"gemini-4-hydrogen":                               "",
		"gemini-3.8-flash":                                "",
	} {
		require.Equal(t, want, gemini4ArgonCarbonModel(model), model)
	}
}

func TestGemini4ArgonCarbonBillingDoublesAtPromoEnd(t *testing.T) {
	for _, source := range []struct {
		name    string
		pricing *PricingService
	}{
		{"catalog", gemini4CatalogPricingService(t)}, {"fallback", nil},
	} {
		svc := NewBillingService(&config.Config{}, source.pricing)
		for _, model := range []string{
			"gemini-4-argon", "gemini-4-argon-high", "models/gemini-4-argon",
			"gemini-4-carbon", "gemini-4-carbon-low", "publishers/google/models/gemini-4-carbon",
		} {
			t.Run(source.name+"/"+model, func(t *testing.T) {
				for _, tc := range []struct {
					at                  time.Time
					input, output, read float64
				}{
					{gemini4BeforePromoEnd, 2, 10, 0.1},
					{gemini4AtPromoEnd, 4, 20, 0.2},
				} {
					cost := gemini4CostAt(t, svc, model, gemini4OneMillionEachTokenSet, 0.5, "", tc.at)
					require.InDelta(t, tc.input, cost.InputCost, 1e-12)
					require.InDelta(t, tc.output, cost.OutputCost, 1e-12)
					require.InDelta(t, tc.read, cost.CacheReadCost, 1e-12)
					require.InDelta(t, (tc.input+tc.output+tc.read)*0.5, cost.ActualCost, 1e-12)

					priority := gemini4CostAt(t, svc, model, gemini4OneMillionEachTokenSet, 1, "priority", tc.at)
					require.InDelta(t, (tc.input+tc.output+tc.read)*1.8, priority.TotalCost, 1e-12)
				}
			})
		}
	}
}

func TestGemini4PromoScheduleLeavesOtherModelsAlone(t *testing.T) {
	svc := NewBillingService(&config.Config{}, gemini4CatalogPricingService(t))
	for _, tc := range []struct {
		model               string
		input, output, read float64
	}{
		{"gemini-4-argon-cyber-permissive", 4, 20, 0.2},
		{"gemini-4-neon", 3, 15, 0.15},
		{"gemini-4-hydrogen", 1.5, 7.5, 0.075},
		{"gemini-3.8-flash", 0.75, 3.75, 0.075},
	} {
		for _, at := range []time.Time{gemini4BeforePromoEnd, gemini4AtPromoEnd} {
			cost := gemini4CostAt(t, svc, tc.model, gemini4OneMillionEachTokenSet, 1, "", at)
			require.InDelta(t, tc.input, cost.InputCost, 1e-12, tc.model)
			require.InDelta(t, tc.output, cost.OutputCost, 1e-12, tc.model)
			require.InDelta(t, tc.read, cost.CacheReadCost, 1e-12, tc.model)
		}
	}
}

func TestGemini4PromoScheduleKeepsCustomAndOverridePrices(t *testing.T) {
	svc := NewBillingService(&config.Config{}, nil)
	custom := &ModelPricing{InputPricePerToken: 1e-6, OutputPricePerToken: 5e-6, CacheReadPricePerToken: 0.05e-6}
	// Group/channel prices are operator-set sale prices and must not be rewritten.
	require.Same(t, custom, svc.applyModelSpecificPricingPolicyEx("gemini-4-argon", custom, false, gemini4AtPromoEnd))

	overridden := &ModelPricing{InputPricePerToken: 3e-6, OutputPricePerToken: 10e-6, CacheReadPricePerToken: 0.1e-6}
	overridden.priceOverrides.input = true
	got := svc.applyModelSpecificPricingPolicyEx("gemini-4-carbon", overridden, true, gemini4AtPromoEnd)
	require.InDelta(t, 3e-6, got.InputPricePerToken, 1e-18)
	require.InDelta(t, 20e-6, got.OutputPricePerToken, 1e-18)
	require.InDelta(t, 0.2e-6, got.CacheReadPricePerToken, 1e-18)
	// The input catalog card itself is not mutated.
	require.InDelta(t, 10e-6, overridden.OutputPricePerToken, 1e-18)
}

func TestGemini4PromoScheduleRaisesCatalogCacheWriteWithInput(t *testing.T) {
	pricing := &ModelPricing{InputPricePerToken: 2e-6, OutputPricePerToken: 10e-6, CacheReadPricePerToken: 0.1e-6, CacheCreationPricePerToken: 2e-6}
	got := applyGemini4ArgonCarbonSchedule(pricing, gemini4AtPromoEnd)
	require.InDelta(t, 4e-6, got.CacheCreationPricePerToken, 1e-18)
	require.InDelta(t, 7.2e-6, got.InputPricePerTokenPriority, 1e-18)
	require.InDelta(t, 36e-6, got.OutputPricePerTokenPriority, 1e-18)
	require.InDelta(t, 0.36e-6, got.CacheReadPricePerTokenPriority, 1e-18)
	// No cache-write price in the source stays unset.
	got = applyGemini4ArgonCarbonSchedule(&ModelPricing{InputPricePerToken: 2e-6}, gemini4AtPromoEnd)
	require.Zero(t, got.CacheCreationPricePerToken)
}
