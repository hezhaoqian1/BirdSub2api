package handler

import (
	"log/slog"
	"math"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
)

// PricingBoardHandler 处理「价格看板」查询（fork 专属的公开价目页）。
//
// 开关、登录要求与全局说明沿用「模型广场」的设置；可见性规则也与广场一致：
//   - 匿名：仅非专属分组；
//   - 登录：非专属分组 + 已授权/有效订阅的专属分组，并附带用户专属倍率。
type PricingBoardHandler struct {
	boardService         *service.PricingBoardService
	apiKeyService        *service.APIKeyService
	settingService       *service.SettingService
	paymentConfigService *service.PaymentConfigService
}

// NewPricingBoardHandler 创建价格看板 handler。
func NewPricingBoardHandler(
	boardService *service.PricingBoardService,
	apiKeyService *service.APIKeyService,
	settingService *service.SettingService,
	paymentConfigService *service.PaymentConfigService,
) *PricingBoardHandler {
	if boardService != nil {
		boardService.SetDefaultModelLister(defaultModelIDsForPlatform)
	}
	return &PricingBoardHandler{
		boardService:         boardService,
		apiKeyService:        apiKeyService,
		settingService:       settingService,
		paymentConfigService: paymentConfigService,
	}
}

// pricingBoardPrices 每百万 token 的单价（额度；¥1 充值得 credit_per_cny 额度）。
type pricingBoardPrices struct {
	Input      *float64 `json:"input"`
	Output     *float64 `json:"output"`
	CacheRead  *float64 `json:"cache_read"`
	CacheWrite *float64 `json:"cache_write"`
}

type pricingBoardTier struct {
	Label string `json:"label"`
	pricingBoardPrices
}

type pricingBoardModel struct {
	Name    string   `json:"name"`
	Aliases []string `json:"aliases,omitempty"`
	// Currency 官方标价币种："USD" | "CNY"。
	Currency string `json:"currency"`
	// Official 官方标价（按 Currency 计，每百万 token）；目录未覆盖为 null。
	Official *pricingBoardPrices `json:"official"`
	// Price 本站计费基准价（额度/百万 token，未乘分组倍率）。
	Price       pricingBoardPrices     `json:"price"`
	LongContext []pricingBoardTier     `json:"long_context,omitempty"`
	Peak        *modelPlazaTimePricing `json:"peak,omitempty"`
}

type pricingBoardImagePrices struct {
	Price1K *float64 `json:"1k"`
	Price2K *float64 `json:"2k"`
	Price4K *float64 `json:"4k"`
}

type pricingBoardGroup struct {
	ID                 int64    `json:"id"`
	Name               string   `json:"name"`
	Description        string   `json:"description"`
	Platform           string   `json:"platform"`
	SubscriptionType   string   `json:"subscription_type"`
	RateMultiplier     float64  `json:"rate_multiplier"`
	UserRateMultiplier *float64 `json:"user_rate_multiplier,omitempty"`
	IsExclusive        bool     `json:"is_exclusive"`
	PeakRateEnabled    bool     `json:"peak_rate_enabled"`
	PeakStart          string   `json:"peak_start"`
	PeakEnd            string   `json:"peak_end"`
	PeakRateMultiplier float64  `json:"peak_rate_multiplier"`
	// ImagePrices 生图按张价（额度/张，未乘倍率）；分组未配置时省略。
	ImagePrices *pricingBoardImagePrices `json:"image_prices,omitempty"`
	// ImageRateMultiplier 生图独立倍率：给出时生图按它计价，不乘分组/专属倍率。
	ImageRateMultiplier *float64            `json:"image_rate_multiplier,omitempty"`
	Models              []pricingBoardModel `json:"models"`
	MediaModels         []string            `json:"media_models,omitempty"`
}

type pricingBoardResponse struct {
	// Description 管理员配置的全局价格说明（Markdown，沿用模型广场设置）。
	Description string `json:"description"`
	// USDCNYRate 把美元官方价折成人民币做对比时使用的参考汇率。
	USDCNYRate float64 `json:"usd_cny_rate"`
	// CreditPerCNY 充值 ¥1 到账的额度（BALANCE_RECHARGE_MULTIPLIER）。
	CreditPerCNY float64 `json:"credit_per_cny"`
	// RechargeFeeRate 充值手续费百分比（0 表示无）；价目页的折扣不含手续费。
	RechargeFeeRate float64 `json:"recharge_fee_rate"`
	// ExampleGroupIDs 顶部折扣演示区指定展示的分组（按顺序），只含本次请求可见的分组；
	// 未配置或都不可见时省略，页面自行挑选。
	ExampleGroupIDs []int64             `json:"example_group_ids,omitempty"`
	Groups          []pricingBoardGroup `json:"groups"`
}

// Get 返回价格看板数据。
// GET /api/v1/pricing-board
func (h *PricingBoardHandler) Get(c *gin.Context) {
	if h.settingService == nil || h.boardService == nil {
		response.NotFound(c, "Pricing board is not enabled")
		return
	}
	rt := h.settingService.GetModelPlazaRuntime(c.Request.Context())
	if !rt.Enabled {
		response.NotFound(c, "Pricing board is not enabled")
		return
	}
	subject, authed := middleware.GetAuthSubjectFromContext(c)
	if rt.RequireAuth && !authed {
		response.Unauthorized(c, "Authentication required")
		return
	}

	groups, err := h.boardService.ListGroups(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}

	// allowedGroups == nil 表示匿名；登录用户恒为非 nil（可能为空集合）。
	var allowedGroups map[int64]struct{}
	var restrictPublicGroups bool
	var userRates map[int64]float64
	if authed {
		allowedGroups, restrictPublicGroups, err = h.apiKeyService.GetUserGroupVisibility(c.Request.Context(), subject.UserID)
		if err != nil {
			// 可见性拿不到不能降级成匿名视图（会错漏专属分组），直接报错。
			response.ErrorFrom(c, err)
			return
		}
		userRates, err = h.apiKeyService.GetUserGroupRates(c.Request.Context(), subject.UserID)
		if err != nil {
			slog.Warn("pricing_board_user_rates_failed", "error", err, "user_id", subject.UserID)
			userRates = nil
		}
	}

	creditPerCNY, feeRate := 1.0, 0.0
	if h.paymentConfigService != nil {
		if cfg, cfgErr := h.paymentConfigService.GetPaymentConfig(c.Request.Context()); cfgErr == nil && cfg != nil {
			if cfg.BalanceRechargeMultiplier > 0 {
				creditPerCNY = cfg.BalanceRechargeMultiplier
			}
			feeRate = cfg.RechargeFeeRate
		} else if cfgErr != nil {
			slog.Warn("pricing_board_payment_config_failed", "error", cfgErr)
		}
	}

	acceptLanguage := c.GetHeader("Accept-Language")
	out := make([]pricingBoardGroup, 0, len(groups))
	visible := make(map[int64]struct{}, len(groups))
	for i := range groups {
		g := &groups[i]
		if !pricingBoardGroupVisible(g, allowedGroups, restrictPublicGroups) {
			continue
		}
		out = append(out, toPricingBoardGroupDTO(g, userRates, acceptLanguage))
		visible[g.ID] = struct{}{}
	}

	// 可匿名访问且文案随语言变化：提示中间缓存按语言区分（追加，CORS 已写 Vary: Origin）。
	c.Writer.Header().Add("Vary", "Accept-Language")
	response.Success(c, pricingBoardResponse{
		Description:     rt.Description,
		USDCNYRate:      service.PricingBoardUSDCNYRate(),
		CreditPerCNY:    creditPerCNY,
		RechargeFeeRate: feeRate,
		ExampleGroupIDs: pricingBoardVisibleExamples(service.PricingBoardExampleGroupIDs(), visible),
		Groups:          out,
	})
}

// pricingBoardVisibleExamples 从配置的演示分组里去掉本次请求看不到的分组（保持配置顺序），
// 避免把不可见分组的 ID 透给客户端。
func pricingBoardVisibleExamples(ids []int64, visible map[int64]struct{}) []int64 {
	var out []int64
	for _, id := range ids {
		if _, ok := visible[id]; ok {
			out = append(out, id)
		}
	}
	return out
}

// pricingBoardGroupVisible 与模型广场的橱窗可见性一致：专属分组（以及开启了公开分组
// 限制的登录用户看到的公开分组）必须落在授权集合内；匿名只看非专属分组。
func pricingBoardGroupVisible(g *service.PricingBoardGroup, allowedGroups map[int64]struct{}, restrictPublicGroups bool) bool {
	if g.IsExclusive || (restrictPublicGroups && allowedGroups != nil) {
		if allowedGroups == nil {
			return false
		}
		if _, ok := allowedGroups[g.ID]; !ok {
			return false
		}
	}
	return true
}

func toPricingBoardGroupDTO(g *service.PricingBoardGroup, userRates map[int64]float64, acceptLanguage string) pricingBoardGroup {
	name, description := g.I18n.Localize(acceptLanguage, g.Name, g.Description)
	dto := pricingBoardGroup{
		ID:                 g.ID,
		Name:               name,
		Description:        description,
		Platform:           g.Platform,
		SubscriptionType:   g.SubscriptionType,
		RateMultiplier:     g.RateMultiplier,
		IsExclusive:        g.IsExclusive,
		PeakRateEnabled:    g.PeakRateEnabled,
		PeakStart:          g.PeakStart,
		PeakEnd:            g.PeakEnd,
		PeakRateMultiplier: g.PeakRateMultiplier,
		Models:             make([]pricingBoardModel, 0, len(g.Models)),
		MediaModels:        g.MediaModels,
	}
	if rate, ok := userRates[g.ID]; ok {
		dto.UserRateMultiplier = &rate
	}
	if g.ImagePrice1K != nil || g.ImagePrice2K != nil || g.ImagePrice4K != nil {
		dto.ImagePrices = &pricingBoardImagePrices{Price1K: g.ImagePrice1K, Price2K: g.ImagePrice2K, Price4K: g.ImagePrice4K}
	}
	if g.ImageRateIndependent {
		rate := g.ImageRateMultiplier
		dto.ImageRateMultiplier = &rate
	}
	for i := range g.Models {
		m := &g.Models[i]
		model := pricingBoardModel{
			Name:     m.Name,
			Aliases:  m.Aliases,
			Currency: m.Currency,
			Price:    toPricingBoardPrices(m.Price),
			Peak:     toModelPlazaTimePricing(m.Peak),
		}
		if m.Official != nil {
			official := toPricingBoardPrices(*m.Official)
			model.Official = &official
		}
		for _, tier := range m.LongContext {
			model.LongContext = append(model.LongContext, pricingBoardTier{Label: tier.Label, pricingBoardPrices: toPricingBoardPrices(tier.PricingBoardPrices)})
		}
		dto.Models = append(dto.Models, model)
	}
	return dto
}

func toPricingBoardPrices(p service.PricingBoardPrices) pricingBoardPrices {
	return pricingBoardPrices{
		Input:      perMillionTokens(p.Input),
		Output:     perMillionTokens(p.Output),
		CacheRead:  perMillionTokens(p.CacheRead),
		CacheWrite: perMillionTokens(p.CacheWrite),
	}
}

// perMillionTokens 把 per-token 单价换成每百万 token，并抹掉浮点噪声（保留 9 位小数）。
func perMillionTokens(perToken *float64) *float64 {
	if perToken == nil {
		return nil
	}
	v := math.Round(*perToken*1e6*1e9) / 1e9
	return &v
}
