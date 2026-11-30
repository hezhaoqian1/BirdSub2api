package service

import (
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
)

// Gemini 4 Argon / Carbon 官方优惠价截至 2026-11-30，2026-12-01 起翻倍：
// 标准档 $2/$10/$0.10 → $4/$20/$0.20 每百万 token，Priority 档仍为标准档 1.8 倍
// （aistudio.google.com/docs/pricing 与 Vertex 价格页同口径）。
// 官方未写时区，按 Google 计费惯用的太平洋时间切换：2026-12-01 00:00 PST = 08:00 UTC。
// Cyber Permissive 变体从不享受优惠，由各自价卡计费，这里不处理。
var gemini4ArgonCarbonPromoEndsAt = time.Date(2026, time.December, 1, 8, 0, 0, 0, time.UTC)

const gemini4PriorityPriceMultiplier = 1.8

type gemini4TokenCard struct {
	input, output, cacheRead float64
}

var (
	gemini4ArgonCarbonPromoCard = gemini4TokenCard{input: 2e-6, output: 10e-6, cacheRead: 0.1e-6}
	gemini4ArgonCarbonListCard  = gemini4TokenCard{input: 4e-6, output: 20e-6, cacheRead: 0.2e-6}
)

// gemini4ArgonCarbonModel 返回享受过优惠价的 Gemini 4 基础型号（含 -high/-low 等
// 思考档别名与 models/、publishers/ 前缀），其余型号返回空串。
func gemini4ArgonCarbonModel(model string) string {
	m := normalizeGeminiThinkingTierAlias(lastSegment(strings.ToLower(strings.TrimSpace(model))))
	if strings.Contains(m, "cyber") {
		return ""
	}
	if m == "gemini-4-carbon" {
		return m
	}
	// 与 getFallbackPricing 一致：未知的 Argon 变体按 Argon 价卡计费。
	if strings.HasPrefix(m, "gemini-4-argon") {
		return "gemini-4-argon"
	}
	return ""
}

// gemini4ArgonCarbonCardAt 按计费时点返回 Argon / Carbon 的标准档价卡；零值时点取当前时间。
func gemini4ArgonCarbonCardAt(at time.Time) gemini4TokenCard {
	if at.IsZero() {
		at = timezone.Now()
	}
	if at.Before(gemini4ArgonCarbonPromoEndsAt) {
		return gemini4ArgonCarbonPromoCard
	}
	return gemini4ArgonCarbonListCard
}

// applyGemini4ArgonCarbonSchedule 用计费时点对应的官方价覆盖 Argon / Carbon 的默认价卡。
// 目录（本地快照或远端）里的价格是静态的，不能自己在 12-01 翻倍；这里按时点给出绝对价，
// 结果与目录原值无关，重复调用也幂等。pricing.override_file 显式配置的字段保持不变。
func applyGemini4ArgonCarbonSchedule(pricing *ModelPricing, at time.Time) *ModelPricing {
	if pricing == nil {
		return nil
	}
	card := gemini4ArgonCarbonCardAt(at)
	cloned := *pricing
	if !cloned.priceOverrides.input {
		cloned.InputPricePerToken = card.input
		cloned.InputPricePerTokenPriority = card.input * gemini4PriorityPriceMultiplier
		// Gemini 只有隐式缓存，没有写入溢价；目录把写入价记为输入价时同步调整。
		if cloned.CacheCreationPricePerToken > 0 {
			cloned.CacheCreationPricePerToken = card.input
		}
		if cloned.CacheCreationPricePerTokenPriority > 0 {
			cloned.CacheCreationPricePerTokenPriority = card.input * gemini4PriorityPriceMultiplier
		}
	}
	if !cloned.priceOverrides.output {
		cloned.OutputPricePerToken = card.output
		cloned.OutputPricePerTokenPriority = card.output * gemini4PriorityPriceMultiplier
	}
	if !cloned.priceOverrides.cacheRead {
		cloned.CacheReadPricePerToken = card.cacheRead
		cloned.CacheReadPricePerTokenPriority = card.cacheRead * gemini4PriorityPriceMultiplier
	}
	return &cloned
}
