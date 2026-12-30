package service

import (
	"testing"
	"time"
)

// keepGeminiFlashPromo 让本测试期间一直处于优惠期。给按「当前时间」计费、又断言优惠价的测试用，
// 否则 2027-01-01 之后它们会自己变红。调用它的测试不能 t.Parallel()。
func keepGeminiFlashPromo(t *testing.T) {
	t.Helper()
	old := geminiFlashPromoEndsAt
	geminiFlashPromoEndsAt = time.Now().AddDate(1, 0, 0)
	t.Cleanup(func() { geminiFlashPromoEndsAt = old })
}
