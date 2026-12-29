package service

import (
	"math"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
)

// Gemini 3.6 / 3.7 / 3.8 Flash 官方优惠价截至 2026-12-31，2027-01-01 起翻倍：
// $0.75/$3.75/$0.075 → $1.50/$7.50/$0.15 每百万 token，Priority 档同步翻倍；
// 显式缓存存储费 $0.50 → $1.00 每百万 token·小时。
// 来源：https://aistudio.google.com/docs/pricing（3.7 Flash 以价格目录 scheduled_pricing 为准）。
// 官方未写时区，按太平洋时间切换：2027-01-01 00:00 PST = 08:00 UTC = 北京时间 16:00。
var geminiFlashPromoEndsAt = time.Date(2027, time.January, 1, 8, 0, 0, 0, time.UTC)

type geminiFlashCard struct {
	input, output, cacheRead float64
}

var (
	geminiFlashPromoCard = geminiFlashCard{input: 0.75e-6, output: 3.75e-6, cacheRead: 0.075e-6}
	geminiFlashListCard  = geminiFlashCard{input: 1.5e-6, output: 7.5e-6, cacheRead: 0.15e-6}
)

// geminiFlashListToPromoRatio 是原价与优惠价之比，所有 token 价字段一致。
const geminiFlashListToPromoRatio = 2.0

func geminiFlashPromoActive(at time.Time) bool {
	if at.IsZero() {
		at = timezone.Now()
	}
	return at.Before(geminiFlashPromoEndsAt)
}

// isGeminiFlashPromoModel 判断型号是否享受过这轮优惠。带后缀的变体（思考档、中转自定义名）
// 也算，是否真的改价还要看价卡是否与官方价完全一致，见 applyGeminiFlashSchedule。
func isGeminiFlashPromoModel(model string) bool {
	name := lastSegment(strings.ToLower(strings.TrimSpace(model)))
	for _, base := range []string{"gemini-3.6-flash", "gemini-3.7-flash", "gemini-3.8-flash", "gemini-3-6-flash", "gemini-3-7-flash", "gemini-3-8-flash"} {
		if name == base || strings.HasPrefix(name, base+"-") {
			return true
		}
	}
	return false
}

// matches 判断价卡是否就是 card。override_file 显式配置的字段由运营者决定，不参与比较。
func (card geminiFlashCard) matches(p *ModelPricing) bool {
	same := func(got, want float64) bool { return math.Abs(got-want) <= want*1e-6 }
	o := p.priceOverrides
	if o.input && o.output && o.cacheRead {
		return false
	}
	return (o.input || same(p.InputPricePerToken, card.input)) &&
		(o.output || same(p.OutputPricePerToken, card.output)) &&
		(o.cacheRead || same(p.CacheReadPricePerToken, card.cacheRead))
}

// applyGeminiFlashSchedule 让默认价卡按计费时点落在正确的官方价上。
//
// 价格目录（远端或内置快照）和内置回退价都是静态的，不会自己在 01-01 翻倍，远端目录也可能
// 提前或推迟更新。这里只处理这两种情况：优惠已结束但价卡仍是优惠价 → 翻倍；优惠未结束但
// 价卡已是原价 → 减半。价卡是其他数值时（官方以后再调价、Cyber 等独立定价的变体）一律
// 不动，继续以目录为准。重复调用、以不同时点先后调用，结果都只取决于最后一次的时点。
func applyGeminiFlashSchedule(pricing *ModelPricing, at time.Time) *ModelPricing {
	stale, ratio := geminiFlashPromoCard, geminiFlashListToPromoRatio
	if geminiFlashPromoActive(at) {
		stale, ratio = geminiFlashListCard, 1/geminiFlashListToPromoRatio
	}
	if pricing == nil || !stale.matches(pricing) {
		return pricing
	}
	cloned := *pricing
	if !cloned.priceOverrides.input {
		cloned.InputPricePerToken *= ratio
		cloned.InputPricePerTokenPriority *= ratio
		cloned.CacheCreationPricePerToken *= ratio
		cloned.CacheCreationPricePerTokenPriority *= ratio
	}
	if !cloned.priceOverrides.output {
		cloned.OutputPricePerToken *= ratio
		cloned.OutputPricePerTokenPriority *= ratio
	}
	if !cloned.priceOverrides.cacheRead {
		cloned.CacheReadPricePerToken *= ratio
		cloned.CacheReadPricePerTokenPriority *= ratio
	}
	return &cloned
}

// geminiCacheStoragePriceAt 返回计费时点对应的内置缓存存储单价：优惠结束后恢复标准价。
func geminiCacheStoragePriceAt(model string, at time.Time) float64 {
	price := builtinGeminiCacheStoragePrice(model)
	if price == geminiFlashPromoCacheStoragePrice && !geminiFlashPromoActive(at) {
		return geminiFlashCacheStoragePrice
	}
	return price
}
