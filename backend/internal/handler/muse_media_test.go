//go:build unit

package handler

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/testutil"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type museTestCache struct {
	testutil.StubGatewayCache
	mu       sync.Mutex
	accounts map[string]int64
	pending  map[string][]byte
	billed   map[string]bool
}

func (s *museTestCache) GetSessionAccountID(_ context.Context, groupID int64, key string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id, ok := s.accounts[key]; ok && groupID == 24 {
		return id, nil
	}
	return 0, service.ErrStickySessionNotFound
}
func (s *museTestCache) SetSessionAccountID(_ context.Context, _ int64, key string, id int64, _ time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.accounts[key] = id
	return nil
}
func (s *museTestCache) SetGrokVideoPendingBilling(_ context.Context, key string, body []byte, _ time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pending[key] = append([]byte(nil), body...)
	return nil
}
func (s *museTestCache) GetGrokVideoPendingBilling(_ context.Context, key string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pending[key], nil
}
func (s *museTestCache) ClaimGrokVideoBilled(_ context.Context, key string, _ time.Duration) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.billed[key] {
		return false, nil
	}
	s.billed[key] = true
	return true, nil
}

// museTestBalance 在途预留沿用 handlerInflightCache，另外真的扣余额。
type museTestBalance struct{ *handlerInflightCache }

func (b museTestBalance) DeductUserBalance(_ context.Context, _ int64, amount float64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.balance -= amount
	return nil
}

func (b museTestBalance) left() float64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.balance
}

type museTestUpstream struct {
	service.HTTPUpstream
	mu     sync.Mutex
	status string
	posts  int
	gets   int
}

func (u *museTestUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	body := u.status
	switch {
	case req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/v1/videos"):
		u.posts++
		body = `{"task_id":"task_1","status":"queued","progress":0}`
	case req.Method == http.MethodPost:
		u.posts++
		body = `{"data":[{"url":"https://cdn.vendor.example/a.png"},{"url":"https://cdn.vendor.example/b.png"}]}`
	case req.URL.Host == "cdn.vendor.example":
		body = "video-bytes"
	default:
		u.gets++
	}
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
}

func (u *museTestUpstream) set(status string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.status = status
}

func (u *museTestUpstream) counts() (int, int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.posts, u.gets
}

type museTestEnv struct {
	h        *OpenAIGatewayHandler
	upstream *museTestUpstream
	logs     *cachedBillingUsageRepo
	balance  museTestBalance
	accounts []service.Account
	cfg      *config.Config
}

const (
	museDone    = `{"task_id":"task_1","status":"completed","progress":100,"video_url":"https://cdn.vendor.example/v.mp4","vendor":"secret"}`
	musePending = `{"task_id":"task_1","status":"in_progress","progress":40}`
	museBroken  = `{"task_id":"task_1","status":"failed","error":{"code":"content_blocked","message":"see https://vendor.example/help"}}`
)

// newMuseTestEnv 用真实的网关服务和扣费逻辑，只替换上游、缓存和落库。first 是后台结算的首次查询延迟。
func newMuseTestEnv(t *testing.T, balance float64, first time.Duration) *museTestEnv {
	t.Helper()
	gin.SetMode(gin.TestMode)
	timing := museSettlementTiming
	museSettlementTiming.first, museSettlementTiming.interval = first, 5*time.Millisecond
	t.Cleanup(func() { museSettlementTiming = timing })

	env := &museTestEnv{
		upstream: &museTestUpstream{status: musePending}, logs: &cachedBillingUsageRepo{}, balance: museTestBalance{newHandlerInflightCache(balance)},
		cfg: &config.Config{},
		accounts: []service.Account{{ID: 1, Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey, Status: service.StatusActive,
			Schedulable: true, Concurrency: 50, GroupIDs: []int64{24}, Credentials: map[string]any{
				"api_key": "k", "base_url": "https://vendor.example/v1",
				"model_mapping": map[string]any{service.MuseVideoModel: service.MuseVideoModel, service.MuseImageModel: service.MuseImageModel}}}},
	}
	env.cfg.Billing.InflightReservation = config.InflightReservationConfig{Enabled: true, TTLSeconds: 60}
	slots := &grokMediaSlotsCache{accounts: map[string]int64{}, users: map[string]int64{}}
	concurrency := service.NewConcurrencyService(slots)
	cache := &museTestCache{accounts: map[string]int64{}, pending: map[string][]byte{}, billed: map[string]bool{}}
	billingCache := service.NewBillingCacheService(env.balance, nil, nil, nil, nil, nil, env.cfg, nil)
	t.Cleanup(billingCache.Stop)
	repo := openAIImagesFailoverAccountRepo{accounts: env.accounts}
	gateway := service.NewOpenAIGatewayService(repo, env.logs, &compatStreamUsageBillingRepo{}, nil, nil, nil, cache, env.cfg, nil, concurrency,
		service.NewBillingService(env.cfg, nil), nil, billingCache, env.upstream, &service.DeferredService{}, nil, service.NewGrokTokenProvider(repo, nil), nil, nil, nil, nil, nil)
	env.h = NewOpenAIGatewayHandler(gateway, concurrency, billingCache, service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, env.cfg), nil, nil, nil, nil, env.cfg)
	return env
}

func (e *museTestEnv) call(method, path, body string, edit func(*service.APIKey, *gin.Context)) *httptest.ResponseRecorder {
	groupID := int64(24)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(method, "https://api.example.com"+path, strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Params = gin.Params{{Key: "request_id", Value: "task_1"}}
	key := &service.APIKey{ID: 20, UserID: 10, GroupID: &groupID, User: &service.User{ID: 10}, Group: &service.Group{
		ID: groupID, Platform: service.PlatformGrok, AllowImageGeneration: true, RateMultiplier: 2,
		VideoModelPrices: map[string]map[string]float64{service.MuseVideoModel: {"720p": 0.1}},
	}}
	price := 0.05
	key.Group.ImagePrice1K, key.Group.ImagePrice2K, key.Group.ImagePrice4K = &price, &price, &price
	c.Set(string(middleware2.ContextKeyAPIKey), key)
	c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 10, Concurrency: 5})
	if edit != nil {
		edit(key, c)
	}
	switch {
	case strings.Contains(path, "/images/"):
		e.h.GrokImages(c)
	case strings.HasSuffix(path, "/chat/completions"):
		e.h.ChatCompletions(c)
	case method == http.MethodPost:
		e.h.GrokVideoGeneration(c)
	case strings.HasSuffix(path, "/content"):
		e.h.GrokVideoContent(c)
	default:
		e.h.GrokVideoStatus(c)
	}
	c.Writer.WriteHeaderNow()
	return w
}

const museCreate = `{"model":"muse-video-2.0","prompt":"a","seconds":"30","aspect_ratio":"16:9"}`

func (e *museTestEnv) create(t *testing.T) {
	t.Helper()
	w := e.call(http.MethodPost, "/v1/videos", museCreate, nil)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Equal(t, "task_1", gjson.Get(w.Body.String(), "id").String())
}

func (e *museTestEnv) requireOneVideoBill(t *testing.T) {
	t.Helper()
	require.Eventually(t, func() bool { return len(e.logs.totals()) == 1 }, 3*time.Second, 5*time.Millisecond)
	log := e.logs.first()
	require.InDelta(t, 3.0, log.TotalCost, 1e-9, "30 秒 × $0.1")
	require.InDelta(t, 6.0, log.ActualCost, 1e-9, "再乘分组倍率 2")
	require.Equal(t, service.MuseVideoModel, log.Model)
	require.Equal(t, 30, *log.VideoDurationSeconds)
	require.Equal(t, "720p", *log.VideoResolution)
}

func TestMuseVideoCustomerPollsAndIsBilledOnce(t *testing.T) {
	env := newMuseTestEnv(t, 100, time.Hour)
	env.create(t)
	w := env.call(http.MethodGet, "/v1/videos/task_1", "", nil)
	require.Equal(t, "in_progress", gjson.Get(w.Body.String(), "status").String())
	require.EqualValues(t, 40, gjson.Get(w.Body.String(), "progress").Int())
	require.Empty(t, env.logs.totals())

	env.upstream.set(museDone)
	for range 5 {
		w = env.call(http.MethodGet, "/v1/videos/task_1", "", nil)
		require.Equal(t, 200, w.Code, w.Body.String())
	}
	require.Equal(t, "completed", gjson.Get(w.Body.String(), "status").String())
	require.Equal(t, "30", gjson.Get(w.Body.String(), "seconds").String())
	require.Equal(t, "https://api.example.com/v1/videos/task_1/content", gjson.Get(w.Body.String(), "video_url").String())
	require.NotContains(t, w.Body.String(), "vendor")

	w = env.call(http.MethodGet, "/v1/videos/task_1/content", "", nil)
	require.Equal(t, 200, w.Code)
	require.Equal(t, "video-bytes", w.Body.String())
	time.Sleep(30 * time.Millisecond)
	env.requireOneVideoBill(t)
}

func TestMuseVideoIsBilledWhenCustomerNeverPolls(t *testing.T) {
	env := newMuseTestEnv(t, 100, 5*time.Millisecond)
	env.create(t)
	require.Equal(t, 1, env.balance.count(), "生成期间占住余额")
	time.Sleep(30 * time.Millisecond)
	require.Equal(t, 1, env.balance.count())
	env.upstream.set(museDone)
	env.requireOneVideoBill(t)
	require.Eventually(t, func() bool { return env.balance.count() == 0 }, 3*time.Second, 5*time.Millisecond)
	env.call(http.MethodGet, "/v1/videos/task_1", "", nil)
	time.Sleep(30 * time.Millisecond)
	require.Len(t, env.logs.totals(), 1)
	require.InDelta(t, 94.0, env.balance.left(), 1e-9)
}

func TestMuseVideoFailureIsFree(t *testing.T) {
	env := newMuseTestEnv(t, 100, 5*time.Millisecond)
	env.create(t)
	env.upstream.set(museBroken)
	require.Eventually(t, func() bool { return env.balance.count() == 0 }, 3*time.Second, 5*time.Millisecond)
	w := env.call(http.MethodGet, "/v1/videos/task_1", "", nil)
	require.Equal(t, "failed", gjson.Get(w.Body.String(), "status").String())
	require.Equal(t, "content_blocked", gjson.Get(w.Body.String(), "error.code").String())
	require.NotContains(t, w.Body.String(), "vendor.example")
	require.Equal(t, 404, env.call(http.MethodGet, "/v1/videos/task_1/content", "", nil).Code)
	require.Empty(t, env.logs.totals())
}

// 一条 30 秒视频要 $6：余额 $10 时第二条要等第一条结算，不能一直提交。
func TestMuseVideoUnsettledTaskHoldsBalance(t *testing.T) {
	env := newMuseTestEnv(t, 10, time.Hour)
	env.create(t)
	w := env.call(http.MethodPost, "/v1/videos", museCreate, nil)
	require.NotEqual(t, 200, w.Code)
	posts, _ := env.upstream.counts()
	require.Equal(t, 1, posts)
}

func TestMuseVideoLookupSurvivesPausedAccountAndEmptyBalance(t *testing.T) {
	env := newMuseTestEnv(t, 100, time.Hour)
	env.create(t)
	env.upstream.set(museDone)
	env.accounts[0].Schedulable = false
	env.balance.mu.Lock()
	env.balance.balance = 0
	env.balance.mu.Unlock()
	require.Equal(t, 200, env.call(http.MethodGet, "/v1/videos/task_1", "", nil).Code)
	env.requireOneVideoBill(t)
}

func TestMuseVideoLookupRequiresOwner(t *testing.T) {
	env := newMuseTestEnv(t, 100, time.Hour)
	env.create(t)
	env.upstream.set(museDone)
	_, before := env.upstream.counts()
	other := int64(25)
	for name, edit := range map[string]func(*service.APIKey, *gin.Context){
		"user": func(_ *service.APIKey, c *gin.Context) {
			c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 11, Concurrency: 5})
		},
		"key":   func(k *service.APIKey, _ *gin.Context) { k.ID = 21 },
		"group": func(k *service.APIKey, _ *gin.Context) { k.GroupID = &other },
		"task":  func(_ *service.APIKey, c *gin.Context) { c.Params = gin.Params{{Key: "request_id", Value: "task_2"}} },
	} {
		for _, path := range []string{"/v1/videos/task_1", "/v1/videos/task_1/content"} {
			require.Equal(t, 404, env.call(http.MethodGet, path, "", edit).Code, name)
		}
	}
	_, after := env.upstream.counts()
	require.Equal(t, before, after)
	require.Empty(t, env.logs.totals())
}

func TestMuseVideoDownloadRedirectsToDownloadHost(t *testing.T) {
	env := newMuseTestEnv(t, 100, time.Hour)
	env.create(t)
	require.Equal(t, 409, env.call(http.MethodGet, "/v1/videos/task_1/content", "", nil).Code)
	env.upstream.set(museDone)
	env.cfg.Gateway.MediaDownload = config.MediaDownloadConfig{BaseURL: "https://dl.example.com", Secret: strings.Repeat("s", 32)}
	w := env.call(http.MethodGet, "/v1/videos/task_1/content", "", nil)
	require.Equal(t, 302, w.Code)
	require.True(t, strings.HasPrefix(w.Header().Get("Location"), "https://dl.example.com/"))
	w = env.call(http.MethodGet, "/v1/videos/task_1", "", nil)
	link := gjson.Get(w.Body.String(), "video_url").String()
	require.True(t, strings.HasPrefix(link, "https://dl.example.com/"), link)
	require.True(t, strings.HasSuffix(link, "/task_1.mp4"), link)
}

func TestMuseImageIsBilledPerImage(t *testing.T) {
	env := newMuseTestEnv(t, 100, time.Hour)
	w := env.call(http.MethodPost, "/v1/images/generations", `{"model":"muse-image-2.0","prompt":"a","n":2,"size":"1024x1024"}`, nil)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Len(t, gjson.Get(w.Body.String(), "data").Array(), 2)
	require.Eventually(t, func() bool { return len(env.logs.totals()) == 1 }, 3*time.Second, 5*time.Millisecond)
	require.InDelta(t, 0.1, env.logs.first().TotalCost, 1e-9)
	require.Equal(t, 2, env.logs.first().ImageCount)
}

func TestMuseInvalidRequestsNeverReachUpstream(t *testing.T) {
	env := newMuseTestEnv(t, 100, time.Hour)
	require.Equal(t, 400, env.call(http.MethodPost, "/v1/videos", `{"model":"muse-video-2.0","prompt":"a","seconds":60}`, nil).Code)
	require.Equal(t, 400, env.call(http.MethodPost, "/v1/images/generations", `{"model":"muse-image-2.0","prompt":"a","async":true}`, nil).Code)
	w := env.call(http.MethodPost, "/v1/chat/completions", `{"model":"muse-image-2.0","messages":[{"role":"user","content":"a"}]}`, nil)
	require.Equal(t, 400, w.Code)
	require.Contains(t, w.Body.String(), "/v1/images/generations")
	posts, gets := env.upstream.counts()
	require.Zero(t, posts+gets)
}
