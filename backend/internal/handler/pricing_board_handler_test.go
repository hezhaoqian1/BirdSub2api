//go:build unit

package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestPricingBoardGroupVisible(t *testing.T) {
	public := &service.PricingBoardGroup{ID: 1}
	exclusive := &service.PricingBoardGroup{ID: 2, IsExclusive: true}

	// 匿名：只看非专属。
	require.True(t, pricingBoardGroupVisible(public, nil, false))
	require.False(t, pricingBoardGroupVisible(exclusive, nil, false))

	// 登录：授权的专属可见，未授权的不可见（空集合 ≠ 匿名）。
	require.True(t, pricingBoardGroupVisible(exclusive, map[int64]struct{}{2: {}}, false))
	require.False(t, pricingBoardGroupVisible(exclusive, map[int64]struct{}{}, false))

	// 开启公开分组限制的用户：公开分组也必须在授权集合内。
	require.False(t, pricingBoardGroupVisible(public, map[int64]struct{}{2: {}}, true))
	require.True(t, pricingBoardGroupVisible(public, map[int64]struct{}{1: {}}, true))
}

func TestToPricingBoardGroupDTO_PerMillionAndUserRate(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	g := &service.PricingBoardGroup{
		ID: 37, Name: "GPT 福利分组", Platform: "openai", RateMultiplier: 0.14,
		ImagePrice1K: f(0.04), ImagePrice4K: f(0.12),
		ImageRateIndependent: true, ImageRateMultiplier: 1,
		MediaModels: []string{"gpt-image-2"},
		Models: []service.PricingBoardModel{{
			Name:     "gpt-6.2-sol",
			Aliases:  []string{"gpt-6.2"},
			Currency: service.PricingBoardCurrencyUSD,
			Official: &service.PricingBoardPrices{Input: f(2e-6), Output: f(10e-6), CacheRead: f(0.1e-6)},
			Price:    service.PricingBoardPrices{Input: f(2e-6), Output: f(10e-6), CacheRead: f(0.1e-6)},
			LongContext: []service.PricingBoardTier{{
				Label:              ">272K",
				PricingBoardPrices: service.PricingBoardPrices{Input: f(4e-6), Output: f(15e-6)},
			}},
			Peak: &service.TimePricingSchedule{Timezone: "Asia/Shanghai", Periods: []service.TimePricingPeriod{{StartTime: "09:00", EndTime: "12:00", Multiplier: 2}}},
		}},
	}

	raw, err := json.Marshal(toPricingBoardGroupDTO(g, map[int64]float64{37: 0.12}, "zh-CN"))
	require.NoError(t, err)
	var dto map[string]any
	require.NoError(t, json.Unmarshal(raw, &dto))

	require.InDelta(t, 0.14, dto["rate_multiplier"].(float64), 1e-12)
	require.InDelta(t, 0.12, dto["user_rate_multiplier"].(float64), 1e-12)
	require.InDelta(t, 1, dto["image_rate_multiplier"].(float64), 1e-12)
	images := dto["image_prices"].(map[string]any)
	require.InDelta(t, 0.04, images["1k"].(float64), 1e-12)
	require.Nil(t, images["2k"])
	require.Equal(t, []any{"gpt-image-2"}, dto["media_models"])

	model := dto["models"].([]any)[0].(map[string]any)
	require.Equal(t, "USD", model["currency"])
	require.Equal(t, []any{"gpt-6.2"}, model["aliases"])
	// per-token 换成每百万 token，且不带浮点噪声。
	price := model["price"].(map[string]any)
	require.Equal(t, 2.0, price["input"])
	require.Equal(t, 10.0, price["output"])
	require.Equal(t, 0.1, price["cache_read"])
	require.Nil(t, price["cache_write"])
	require.Equal(t, 2.0, model["official"].(map[string]any)["input"])
	tier := model["long_context"].([]any)[0].(map[string]any)
	require.Equal(t, ">272K", tier["label"])
	require.Equal(t, 4.0, tier["input"])
	peak := model["peak"].(map[string]any)
	require.Equal(t, "Asia/Shanghai", peak["timezone"])

	// 无专属倍率、无生图配置时相关字段省略。
	raw, err = json.Marshal(toPricingBoardGroupDTO(&service.PricingBoardGroup{ID: 1, RateMultiplier: 1}, nil, ""))
	require.NoError(t, err)
	dto = map[string]any{}
	require.NoError(t, json.Unmarshal(raw, &dto))
	for _, key := range []string{"user_rate_multiplier", "image_prices", "image_rate_multiplier", "media_models"} {
		_, present := dto[key]
		require.False(t, present, key)
	}
	require.Equal(t, []any{}, dto["models"])
}

type pricingBoardSettingRepo struct {
	service.SettingRepository
	values map[string]string
}

func (r pricingBoardSettingRepo) GetMultiple(context.Context, []string) (map[string]string, error) {
	return r.values, nil
}

type pricingBoardGroupRepo struct{ service.GroupRepository }

func (pricingBoardGroupRepo) ListActive(context.Context) ([]service.Group, error) { return nil, nil }

func newPricingBoardHandlerForTest(settings map[string]string) *PricingBoardHandler {
	return NewPricingBoardHandler(
		service.NewPricingBoardService(pricingBoardGroupRepo{}, nil, nil),
		nil,
		service.NewSettingService(pricingBoardSettingRepo{values: settings}, &config.Config{}),
		nil,
	)
}

func TestPricingBoardVisibleExamples(t *testing.T) {
	visible := map[int64]struct{}{13: {}, 30: {}, 42: {}}
	// 保持配置顺序，去掉本次请求看不到的分组。
	require.Equal(t, []int64{13, 30, 42}, pricingBoardVisibleExamples([]int64{38, 13, 30, 42}, visible))
	require.Nil(t, pricingBoardVisibleExamples([]int64{38}, visible))
	require.Nil(t, pricingBoardVisibleExamples(nil, visible))
}

func TestPricingBoardHandler_FollowsModelPlazaSwitches(t *testing.T) {
	gin.SetMode(gin.TestMode)
	serve := func(settings map[string]string) *httptest.ResponseRecorder {
		r := gin.New()
		r.GET("/api/v1/pricing-board", newPricingBoardHandlerForTest(settings).Get)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/pricing-board", nil))
		return w
	}

	// 默认关闭（fail-closed）。
	require.Equal(t, http.StatusNotFound, serve(map[string]string{}).Code)

	// 开启且要求登录：匿名 401。
	require.Equal(t, http.StatusUnauthorized, serve(map[string]string{
		service.SettingKeyModelPlazaEnabled:     "true",
		service.SettingKeyModelPlazaRequireAuth: "true",
	}).Code)

	// 开启：匿名可访问，带参考汇率与充值口径。
	t.Setenv("PRICING_BOARD_USD_CNY_RATE", "7.1")
	w := serve(map[string]string{
		service.SettingKeyModelPlazaEnabled:     "true",
		service.SettingKeyModelPlazaDescription: "说明",
	})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Contains(t, w.Header().Values("Vary"), "Accept-Language")
	var body struct {
		Data struct {
			Description  string  `json:"description"`
			USDCNYRate   float64 `json:"usd_cny_rate"`
			CreditPerCNY float64 `json:"credit_per_cny"`
			Groups       []any   `json:"groups"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	require.Equal(t, "说明", body.Data.Description)
	require.Equal(t, 7.1, body.Data.USDCNYRate)
	require.Equal(t, 1.0, body.Data.CreditPerCNY)
	require.NotNil(t, body.Data.Groups)
	require.Empty(t, body.Data.Groups)
	// 没有可见的演示分组时不下发该字段。
	require.NotContains(t, w.Body.String(), "example_group_ids")
}
