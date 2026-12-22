package handler

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestRequestMaxOutputTokens(t *testing.T) {
	require.Equal(t, 1024, requestMaxOutputTokens([]byte(`{"max_tokens":1024}`)))
	require.Equal(t, 2048, requestMaxOutputTokens([]byte(`{"max_completion_tokens":2048}`)))
	require.Equal(t, 4096, requestMaxOutputTokens([]byte(`{"max_output_tokens":4096}`)))
	require.Equal(t, 512, requestMaxOutputTokens([]byte(`{"generationConfig":{"maxOutputTokens":512}}`)))
	require.Equal(t, 0, requestMaxOutputTokens([]byte(`{"max_tokens":"x"}`)))
	require.Equal(t, 0, requestMaxOutputTokens([]byte(`{}`)))
}

type countingEstimator struct {
	calls  int
	cost   float64
	priced bool
}

func (e *countingEstimator) EstimateInflightReservation(context.Context, *service.APIKey, service.InflightEstimateRequest) (float64, bool) {
	e.calls++
	return e.cost, e.priced
}

func newInflightTestGinContext() *gin.Context {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
	return c
}

func TestReserveInflightBalance_SkipsWhenDisabledOrSubscription(t *testing.T) {
	cfg := &config.Config{}
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	est := &countingEstimator{cost: 1, priced: true}
	apiKey := &service.APIKey{User: &service.User{ID: 1}}

	done, err := reserveInflightBalance(newInflightTestGinContext(), billing, est, apiKey, nil, tokenInflightEstimate("m", []byte(`{}`)))
	require.NoError(t, err)
	done()
	require.Equal(t, 0, est.calls, "disabled switch must not even estimate")

	cfg.Billing.InflightReservation.Enabled = true
	apiKey.Group = &service.Group{SubscriptionType: service.SubscriptionTypeSubscription}
	done, err = reserveInflightBalance(newInflightTestGinContext(), billing, est, apiKey, &service.UserSubscription{}, tokenInflightEstimate("m", []byte(`{}`)))
	require.NoError(t, err)
	done()
	require.Equal(t, 0, est.calls, "subscription mode must be unaffected")
}

func TestReserveInflightBalance_UnpricedFailOpenByDefaultFailClosedOptIn(t *testing.T) {
	cache := newHandlerInflightCache(10)
	cfg := &config.Config{}
	cfg.Billing.InflightReservation = config.InflightReservationConfig{Enabled: true, TTLSeconds: 60}
	billing := service.NewBillingCacheService(cache, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	apiKey := &service.APIKey{User: &service.User{ID: 1}}
	est := &countingEstimator{priced: false}

	done, err := reserveInflightBalance(newInflightTestGinContext(), billing, est, apiKey, nil, tokenInflightEstimate("unknown", nil))
	require.NoError(t, err)
	done()

	cfg.Billing.InflightReservation.FailClosedOnUnpriced = true
	_, err = reserveInflightBalance(newInflightTestGinContext(), billing, est, apiKey, nil, tokenInflightEstimate("unknown", nil))
	require.ErrorIs(t, err, service.ErrUnpricedModelRejected)
	require.NotErrorIs(t, err, service.ErrInsufficientBalance, "缺价不能报成余额不足")

	status, code, message, _ := billingErrorDetails(err)
	require.Equal(t, http.StatusServiceUnavailable, status)
	require.Equal(t, "api_error", code)
	require.Contains(t, message, "该模型暂未开放")
	require.NotContains(t, message, "pric")
}

// diagnosingEstimator 估算不出价格，并按配置回答「分组里有没有账号能服务这个模型」。
type diagnosingEstimator struct {
	countingEstimator
	diag      service.ModelAvailabilityDiagnosis
	platforms []string
}

func (e *diagnosingEstimator) DiagnoseModelAvailabilityForPlatform(_ context.Context, _ *int64, _ string, platform string) service.ModelAvailabilityDiagnosis {
	e.platforms = append(e.platforms, platform)
	return e.diag
}

type recordingUnpricedNotifier struct {
	mu     sync.Mutex
	events []service.UnpricedModelEvent
}

func (r *recordingUnpricedNotifier) NotifyUnpricedModel(ev service.UnpricedModelEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, ev)
}

func TestReserveInflightBalance_UnpricedOnlyRejectsServableModels(t *testing.T) {
	cache := newHandlerInflightCache(10)
	cfg := &config.Config{}
	cfg.Billing.InflightReservation = config.InflightReservationConfig{Enabled: true, TTLSeconds: 60, FailClosedOnUnpriced: true}
	billing := service.NewBillingCacheService(cache, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	rec := &recordingUnpricedNotifier{}
	billing.SetUnpricedModelNotifier(rec)
	t.Cleanup(func() { billing.SetUnpricedModelNotifier(nil) })

	groupID := int64(42)
	apiKey := &service.APIKey{
		User:    &service.User{ID: 7},
		GroupID: &groupID,
		Group:   &service.Group{ID: groupID, Name: "国产模型", Platform: service.PlatformOpenAI},
	}

	// 分组里没有账号支持该模型（客户写错模型名）：不在这里拦，交给选号流程返回原有的 404，也不告警。
	typo := &diagnosingEstimator{diag: service.ModelAvailabilityDiagnosis{HasAccountsInPool: true, HasModelSupport: false}}
	done, err := reserveInflightBalance(newInflightTestGinContext(), billing, typo, apiKey, nil, tokenInflightEstimate("chat-latest", nil))
	require.NoError(t, err)
	done()
	require.Equal(t, []string{service.PlatformOpenAI}, typo.platforms)
	require.Empty(t, rec.events)

	// 分组里一个可用账号都没有：同样放给选号流程。
	empty := &diagnosingEstimator{}
	done, err = reserveInflightBalance(newInflightTestGinContext(), billing, empty, apiKey, nil, tokenInflightEstimate("new-model", nil))
	require.NoError(t, err)
	done()
	require.Empty(t, rec.events)

	// 有账号能服务但没有价格：拒绝并告警。
	servable := &diagnosingEstimator{diag: service.ModelAvailabilityDiagnosis{HasAccountsInPool: true, HasModelSupport: true}}
	_, err = reserveInflightBalance(newInflightTestGinContext(), billing, servable, apiKey, nil, tokenInflightEstimate("new-model", nil))
	require.ErrorIs(t, err, service.ErrUnpricedModelRejected)
	require.Len(t, rec.events, 1)
	require.Equal(t, service.UnpricedModelEvent{Model: "new-model", GroupID: 42, GroupName: "国产模型", UserID: 7, Rejected: true, At: rec.events[0].At}, rec.events[0])

	// 关闭拦截：放行，但仍然告警（正在按 $0 计费）。
	cfg.Billing.InflightReservation.FailClosedOnUnpriced = false
	done, err = reserveInflightBalance(newInflightTestGinContext(), billing, servable, apiKey, nil, tokenInflightEstimate("new-model", nil))
	require.NoError(t, err)
	done()
	require.Len(t, rec.events, 2)
	require.False(t, rec.events[1].Rejected)

	// 有价格的请求不触发诊断。
	priced := &diagnosingEstimator{countingEstimator: countingEstimator{priced: true, cost: 0.01}}
	done, err = reserveInflightBalance(newInflightTestGinContext(), billing, priced, apiKey, nil, tokenInflightEstimate("priced-model", nil))
	require.NoError(t, err)
	done()
	require.Empty(t, priced.platforms)
	require.Len(t, rec.events, 2)
}

// handlerInflightCache 内存版余额缓存 + 在途预留（语义同 Redis Lua）。
type handlerInflightCache struct {
	service.BillingCache
	mu      sync.Mutex
	balance float64
	res     map[string]float64
}

func newHandlerInflightCache(balance float64) *handlerInflightCache {
	return &handlerInflightCache{balance: balance, res: map[string]float64{}}
}

func (m *handlerInflightCache) GetUserBalance(context.Context, int64) (float64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.balance, nil
}

func (m *handlerInflightCache) GetUserPlatformQuotaCache(context.Context, int64, string) (*service.UserPlatformQuotaCacheEntry, bool, error) {
	return nil, false, nil
}

func (m *handlerInflightCache) ReserveInflightBalance(_ context.Context, _ int64, id string, amount, balance float64, _ time.Duration) (bool, float64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	sum := 0.0
	for _, v := range m.res {
		sum += v
	}
	if len(m.res) > 0 && balance-sum < amount {
		return false, sum, nil
	}
	m.res[id] = amount
	return true, sum, nil
}

func (m *handlerInflightCache) ReleaseInflightBalance(_ context.Context, _ int64, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.res, id)
	return nil
}

func (m *handlerInflightCache) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.res)
}

func TestWrapUsageRecordTaskContext_HandsReservationToBillingTask(t *testing.T) {
	cache := newHandlerInflightCache(1)
	cfg := &config.Config{}
	cfg.Billing.InflightReservation = config.InflightReservationConfig{Enabled: true, TTLSeconds: 60}
	billing := service.NewBillingCacheService(cache, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	apiKey := &service.APIKey{User: &service.User{ID: 5}}

	c := newInflightTestGinContext()
	done, err := reserveInflightBalance(c, billing, &countingEstimator{cost: 0.9, priced: true}, apiKey, nil, tokenInflightEstimate("m", nil))
	require.NoError(t, err)
	require.Equal(t, 1, cache.count())

	ran := false
	task, abandon := wrapUsageRecordTaskContext(c.Request.Context(), func(context.Context) { ran = true })
	done() // handler returns; billing still pending
	require.Equal(t, 1, cache.count(), "reservation held until the billing task finishes")
	task(context.Background())
	require.True(t, ran)
	require.Equal(t, 0, cache.count())
	abandon() // idempotent with the task's own done

	// Dropped task: the submitter abandons it and the reservation is released.
	c2 := newInflightTestGinContext()
	done2, err := reserveInflightBalance(c2, billing, &countingEstimator{cost: 0.9, priced: true}, apiKey, nil, tokenInflightEstimate("m", nil))
	require.NoError(t, err)
	_, abandon2 := wrapUsageRecordTaskContext(c2.Request.Context(), func(context.Context) {})
	done2()
	require.Equal(t, 1, cache.count())
	abandon2()
	require.Equal(t, 0, cache.count())
}

// 新接入的端点（独立 web_search）：在途预留超过余额时拒绝，且不残留预留。
func TestWebSearch_RejectsWhenInflightExceedsBalance(t *testing.T) {
	cache := newHandlerInflightCache(1.5)
	cfg := &config.Config{}
	cfg.Billing.InflightReservation = config.InflightReservationConfig{Enabled: true, TTLSeconds: 60}
	billingCache := service.NewBillingCacheService(cache, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingCache.Stop)
	billing := service.NewBillingService(cfg, nil)
	gw := service.NewGatewayService(
		nil, nil, nil, nil, nil, nil, nil, nil, cfg, nil, nil, billing, nil, nil,
		nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, service.NewModelPricingResolver(nil, billing), nil, nil, nil,
	)
	h := &GatewayHandler{gatewayService: gw, billingCacheService: billingCache}

	groupID := int64(3)
	perK := 1000.0 // $1 per search
	apiKey := &service.APIKey{
		ID: 9, User: &service.User{ID: 42, Balance: 1.5}, GroupID: &groupID,
		Group: &service.Group{ID: groupID, Platform: service.PlatformGrok, RateMultiplier: 1, SearchPricePer1k: &perK},
	}

	// Another in-flight request of this user already holds $1.
	held, err := billingCache.ReserveInflight(context.Background(), apiKey.User, apiKey.Group, nil, 1.0)
	require.NoError(t, err)
	defer held.HandlerDone()

	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/web_search", bytes.NewBufferString(`{"query":"sub2api"}`))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set(string(middleware2.ContextKeyAPIKey), apiKey)

	h.WebSearch(c)

	require.NotEqual(t, http.StatusOK, w.Code)
	require.Contains(t, w.Body.String(), "balance")
	require.Equal(t, 1, cache.count(), "rejected request must not leave a reservation behind")
}

// 错误脱敏中间件靠这个键拿请求体引用，用来保留客户自己发来的网址；两边必须一致。
func TestClientErrorPrivacyRequestBodyKeyMatchesOpsHolderKey(t *testing.T) {
	require.Equal(t, opsRequestBodyHolderKey, middleware2.ClientErrorPrivacyRequestBodyKey)
	var holder any = &opsRequestBodyHolder{}
	_, ok := holder.(interface{ Bytes() []byte })
	require.True(t, ok)
}
