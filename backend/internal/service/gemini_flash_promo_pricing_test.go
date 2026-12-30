//go:build unit

package service

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

var (
	geminiFlashBeforeSwitch = geminiFlashPromoEndsAt.Add(-time.Second)
	geminiFlashAfterSwitch  = geminiFlashPromoEndsAt
)

func requireGeminiFlashRates(t *testing.T, p *ModelPricing, input, output, cache float64) {
	t.Helper()
	require.InDelta(t, input, p.InputPricePerToken*1e6, 1e-9)
	require.InDelta(t, output, p.OutputPricePerToken*1e6, 1e-9)
	require.InDelta(t, cache, p.CacheReadPricePerToken*1e6, 1e-9)
}

func TestGeminiFlashSwitchTimeIsPacificMidnight(t *testing.T) {
	require.Equal(t, "2027-01-01T08:00:00Z", geminiFlashPromoEndsAt.Format(time.RFC3339))
}

// 内置快照与无目录回退两条路径，在切换前后都要给出对应的官方价。
func TestGeminiFlashDoublesAtSwitch(t *testing.T) {
	cfg := &config.Config{}
	catalog := NewPricingService(cfg, nil)
	require.NoError(t, catalog.loadPricingData(filepath.Join("..", "..", "resources", "model-pricing", "model_prices_and_context_window.json")))

	for _, source := range []*PricingService{catalog, nil} {
		billing := NewBillingService(cfg, source)
		for _, base := range []string{"gemini-3.6-flash", "gemini-3.7-flash", "gemini-3.8-flash"} {
			for _, model := range []string{base, "models/" + base, base + "-high", base + "-low", base + "-tiered"} {
				before, err := billing.getModelPricingAt(model, geminiFlashBeforeSwitch)
				require.NoError(t, err, model)
				requireGeminiFlashRates(t, before, 0.75, 3.75, 0.075)

				after, err := billing.getModelPricingAt(model, geminiFlashAfterSwitch)
				require.NoError(t, err, model)
				requireGeminiFlashRates(t, after, 1.5, 7.5, 0.15)
				require.InDelta(t, before.InputPricePerTokenPriority*2, after.InputPricePerTokenPriority, 1e-15, model)
				require.InDelta(t, before.OutputPricePerTokenPriority*2, after.OutputPricePerTokenPriority, 1e-15, model)

				// 共享价卡不能被改写：再查一次切换前的价格仍是优惠价。
				again, err := billing.getModelPricingAt(model, geminiFlashBeforeSwitch)
				require.NoError(t, err, model)
				requireGeminiFlashRates(t, again, 0.75, 3.75, 0.075)
			}
		}
	}
}

// 价卡由「当前时间」解析、计费按请求时点进行时，以请求时点为准。
func TestGeminiFlashBillsAtRequestTime(t *testing.T) {
	billing := NewBillingService(&config.Config{}, nil)
	resolver := NewModelPricingResolver(nil, billing)
	for _, resolvedAt := range []time.Time{geminiFlashBeforeSwitch, geminiFlashAfterSwitch} {
		base, err := billing.getModelPricingAt("gemini-3.8-flash", resolvedAt)
		require.NoError(t, err)
		for _, tc := range []struct {
			at   time.Time
			want float64
		}{{geminiFlashBeforeSwitch, 0.75 + 3.75 + 0.075}, {geminiFlashAfterSwitch, 1.5 + 7.5 + 0.15}} {
			cost, err := billing.CalculateCostUnified(CostInput{
				Model: "gemini-3.8-flash", RateMultiplier: 1, PricingAt: tc.at, Resolver: resolver,
				Resolved: &ResolvedPricing{Mode: BillingModeToken, Source: PricingSourceLiteLLM, BasePricing: base},
				Tokens:   UsageTokens{InputTokens: 1_000_000, OutputTokens: 1_000_000, CacheReadTokens: 1_000_000},
			})
			require.NoError(t, err)
			require.InDelta(t, tc.want, cost.TotalCost, 1e-9)
		}
	}
}

func TestApplyGeminiFlashSchedule(t *testing.T) {
	promo := func() *ModelPricing {
		return &ModelPricing{InputPricePerToken: 0.75e-6, OutputPricePerToken: 3.75e-6, CacheReadPricePerToken: 0.075e-6,
			InputPricePerTokenPriority: 1.35e-6, OutputPricePerTokenPriority: 6.75e-6, CacheReadPricePerTokenPriority: 0.135e-6}
	}
	list := func() *ModelPricing {
		return &ModelPricing{InputPricePerToken: 1.5e-6, OutputPricePerToken: 7.5e-6, CacheReadPricePerToken: 0.15e-6,
			InputPricePerTokenPriority: 2.7e-6, OutputPricePerTokenPriority: 13.5e-6, CacheReadPricePerTokenPriority: 0.27e-6}
	}

	t.Run("目录没更新时补上翻倍", func(t *testing.T) {
		got := applyGeminiFlashSchedule(promo(), geminiFlashAfterSwitch)
		requireGeminiFlashRates(t, got, 1.5, 7.5, 0.15)
		require.InDelta(t, 2.7e-6, got.InputPricePerTokenPriority, 1e-15)
		require.InDelta(t, 13.5e-6, got.OutputPricePerTokenPriority, 1e-15)
		require.InDelta(t, 0.27e-6, got.CacheReadPricePerTokenPriority, 1e-15)
	})
	t.Run("目录已更新时不重复翻倍", func(t *testing.T) {
		requireGeminiFlashRates(t, applyGeminiFlashSchedule(list(), geminiFlashAfterSwitch), 1.5, 7.5, 0.15)
		twice := applyGeminiFlashSchedule(applyGeminiFlashSchedule(promo(), geminiFlashAfterSwitch), geminiFlashAfterSwitch)
		requireGeminiFlashRates(t, twice, 1.5, 7.5, 0.15)
	})
	t.Run("目录提前更新时优惠期内仍按优惠价", func(t *testing.T) {
		requireGeminiFlashRates(t, applyGeminiFlashSchedule(list(), geminiFlashBeforeSwitch), 0.75, 3.75, 0.075)
	})
	t.Run("官方以后再调价时以目录为准", func(t *testing.T) {
		card := &ModelPricing{InputPricePerToken: 1e-6, OutputPricePerToken: 5e-6, CacheReadPricePerToken: 0.1e-6}
		require.Same(t, card, applyGeminiFlashSchedule(card, geminiFlashAfterSwitch))
	})
	t.Run("override_file 指定的字段不动", func(t *testing.T) {
		card := promo()
		card.InputPricePerToken = 0.9e-6
		card.priceOverrides.input = true
		requireGeminiFlashRates(t, applyGeminiFlashSchedule(card, geminiFlashAfterSwitch), 0.9, 7.5, 0.15)
		card.priceOverrides = tokenPriceOverrides{input: true, output: true, cacheRead: true}
		require.Same(t, card, applyGeminiFlashSchedule(card, geminiFlashAfterSwitch))
	})
	require.Nil(t, applyGeminiFlashSchedule(nil, geminiFlashAfterSwitch))
}

// 分组 / 渠道自定义价格即使恰好等于优惠价，也保持管理员配置。
func TestGeminiFlashScheduleKeepsCustomPrices(t *testing.T) {
	billing := NewBillingService(&config.Config{}, nil)
	custom := &ModelPricing{InputPricePerToken: 0.75e-6, OutputPricePerToken: 3.75e-6, CacheReadPricePerToken: 0.075e-6}
	got := billing.applyModelSpecificPricingPolicyEx("gemini-3.8-flash", custom, false, geminiFlashAfterSwitch)
	requireGeminiFlashRates(t, got, 0.75, 3.75, 0.075)
}

func TestIsGeminiFlashPromoModel(t *testing.T) {
	for _, model := range []string{"gemini-3.8-flash", "models/gemini-3.6-flash", "gemini-3.7-flash-high", " Gemini-3.8-Flash ", "gemini-3-8-flash"} {
		require.True(t, isGeminiFlashPromoModel(model), model)
	}
	for _, model := range []string{"gemini-3.5-flash", "gemini-3.5-flash-lite", "gemini-4-hydrogen", "gemini-helium", "gemini-3.8-flashy", "claude-opus-5-6", ""} {
		require.False(t, isGeminiFlashPromoModel(model), model)
	}
}

func TestGeminiFlashCacheStorageDoublesAtSwitch(t *testing.T) {
	billing := NewBillingService(&config.Config{}, nil)
	for _, model := range []string{"gemini-3.6-flash", "gemini-3.7-flash", "models/gemini-3.8-flash"} {
		require.InDelta(t, 0.5e-6, billing.cacheStoragePricePerTokenHourAt(model, geminiFlashBeforeSwitch), 1e-15, model)
		require.InDelta(t, 1e-6, billing.cacheStoragePricePerTokenHourAt(model, geminiFlashAfterSwitch), 1e-15, model)
	}
	for model, want := range map[string]float64{"gemini-3.8-flash-cyber": 1e-6, "gemini-3.1-pro-preview": 4.5e-6, "gemini-4-carbon": 0} {
		require.InDelta(t, want, billing.cacheStoragePricePerTokenHourAt(model, geminiFlashBeforeSwitch), 1e-15, model)
		require.InDelta(t, want, billing.cacheStoragePricePerTokenHourAt(model, geminiFlashAfterSwitch), 1e-15, model)
	}
}
