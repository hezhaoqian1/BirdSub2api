//go:build unit

package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

type pricingBoardAccountRepoStub struct {
	AccountRepository
	byGroup map[int64][]Account
	err     error
	calls   int
}

func (s *pricingBoardAccountRepoStub) ListByGroup(_ context.Context, groupID int64) ([]Account, error) {
	s.calls++
	if s.err != nil {
		return nil, s.err
	}
	return s.byGroup[groupID], nil
}

func boardAccount(id int64, platform string, mapping map[string]any) Account {
	return Account{ID: id, Platform: platform, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Credentials: map[string]any{"model_mapping": mapping}}
}

func boardSeedNames(seeds []pricingBoardSeed) []string {
	names := make([]string, 0, len(seeds))
	for _, s := range seeds {
		names = append(names, s.Name)
	}
	return names
}

func boardSeedByName(seeds []pricingBoardSeed, name string) *pricingBoardSeed {
	for i := range seeds {
		if seeds[i].Name == name {
			return &seeds[i]
		}
	}
	return nil
}

const pricingBoardCatalogJSON = `{
	"gpt-5.4": {"litellm_provider": "openai", "mode": "chat",
		"input_cost_per_token": 2.5e-06, "output_cost_per_token": 1.5e-05,
		"cache_read_input_token_cost": 2.5e-07,
		"input_cost_per_token_above_272k_tokens": 5e-06,
		"output_cost_per_token_above_272k_tokens": 2.25e-05,
		"cache_read_input_token_cost_above_272k_tokens": 5e-07},
	"gpt-5.4-mini": {"litellm_provider": "openai", "mode": "chat",
		"input_cost_per_token": 7.5e-07, "output_cost_per_token": 4.5e-06,
		"cache_read_input_token_cost": 7.5e-08}
}`

func newPricingBoardServiceForTest(t *testing.T, groups []Group, accounts map[int64][]Account) (*PricingBoardService, *pricingBoardAccountRepoStub, *stubGroupRepoForAvailable) {
	t.Helper()
	catalog := newStubPricingServiceFromJSON(t, pricingBoardCatalogJSON)
	channelRepo := &mockChannelRepository{
		listAllFn: func(ctx context.Context) ([]Channel, error) { return nil, nil },
		getGroupPlatformsFn: func(ctx context.Context, _ []int64) (map[int64]string, error) {
			return map[int64]string{}, nil
		},
	}
	cs := NewChannelService(channelRepo, nil, nil, nil, nil)
	bs := NewBillingService(&config.Config{}, catalog)
	groupRepo := &stubGroupRepoForAvailable{activeGroups: groups}
	plaza := NewModelPlazaService(channelRepo, groupRepo, catalog, bs, NewModelPricingResolver(cs, bs))
	accountRepo := &pricingBoardAccountRepoStub{byGroup: accounts}
	return NewPricingBoardService(groupRepo, accountRepo, plaza), accountRepo, groupRepo
}

func TestPricingBoardSeeds_MergesSpellingsAndAliases(t *testing.T) {
	group := &Group{ID: 1, Platform: PlatformAnthropic}
	accounts := []Account{
		boardAccount(1, PlatformAnthropic, map[string]any{
			"claude-opus-4-8":          "claude-opus-4-8",
			"claude-opus-4.8":          "claude-opus-4-8", // 仅拼写不同
			"claude-opus-4-5":          "claude-opus-4-5-20251101",
			"claude-opus-4-5-20251101": "claude-opus-4-5-20251101",
			"claude-latest":            "claude-opus-4-8", // 别名 → 并入目标
			"claude-*":                 "claude-opus-4-8", // 通配不是可售模型名
			"upstream-only":            "vendor-internal-name",
		}),
		boardAccount(2, PlatformOpenAI, map[string]any{"gpt-5.4": "gpt-5.4"}), // 平台不符
	}
	seeds := pricingBoardSeeds(group, accounts, nil)
	require.ElementsMatch(t, []string{"claude-opus-4-8", "claude-opus-4-5", "upstream-only"}, boardSeedNames(seeds))

	opus48 := boardSeedByName(seeds, "claude-opus-4-8")
	require.Equal(t, []string{"claude-latest"}, opus48.Aliases)
	// 目标只是带日期的快照名：保留更短的公开名，快照名记为别名。
	require.Equal(t, []string{"claude-opus-4-5-20251101"}, boardSeedByName(seeds, "claude-opus-4-5").Aliases)
	// 映射到未在售的上游内部名：公开名照常展示。
	require.Empty(t, boardSeedByName(seeds, "upstream-only").Aliases)
}

func TestPricingBoardSeeds_AliasNeedsEveryAccountToAgree(t *testing.T) {
	group := &Group{ID: 1, Platform: PlatformOpenAI}
	accounts := []Account{
		boardAccount(1, PlatformOpenAI, map[string]any{"gpt-5.4": "gpt-5.4", "gpt-5.4-mini": "gpt-5.4"}),
		boardAccount(2, PlatformOpenAI, map[string]any{"gpt-5.4-mini": "gpt-5.4-mini"}),
	}
	seeds := pricingBoardSeeds(group, accounts, nil)
	require.ElementsMatch(t, []string{"gpt-5.4", "gpt-5.4-mini"}, boardSeedNames(seeds))
	require.Empty(t, boardSeedByName(seeds, "gpt-5.4").Aliases)
}

func TestPricingBoardSeeds_PrefersCanonicalSpelling(t *testing.T) {
	group := &Group{ID: 1, Platform: PlatformOpenAI}
	accounts := []Account{boardAccount(1, PlatformOpenAI, map[string]any{
		"Codex Auto Review": "codex-auto-review",
		"codex-auto-review": "codex-auto-review",
		"gpt-5-4":           "gpt-5.4",
		"gpt-5.4":           "gpt-5.4",
	})}
	require.ElementsMatch(t, []string{"codex-auto-review", "gpt-5.4"}, boardSeedNames(pricingBoardSeeds(group, accounts, nil)))
}

func TestPricingBoardSeeds_FallsBackToPlatformDefaults(t *testing.T) {
	group := &Group{ID: 1, Platform: PlatformAnthropic}
	accounts := []Account{{ID: 1, Platform: PlatformAnthropic, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, Credentials: map[string]any{}}}

	require.Empty(t, pricingBoardSeeds(group, accounts, nil))

	seeds := pricingBoardSeeds(group, accounts, func(platform string) []string {
		require.Equal(t, PlatformAnthropic, platform)
		return []string{"claude-opus-4-8", "claude-sonnet-4-6"}
	})
	require.ElementsMatch(t, []string{"claude-opus-4-8", "claude-sonnet-4-6"}, boardSeedNames(seeds))
}

func TestPricingBoardSeeds_IgnoresDisabledAccountsAndEmptyGroups(t *testing.T) {
	group := &Group{ID: 1, Platform: PlatformAnthropic}
	defaults := func(string) []string { return []string{"claude-opus-4-8"} }

	// 没有可用账号的分组不靠默认模型表「撑」出来。
	require.Empty(t, pricingBoardSeeds(group, nil, defaults))

	paused := boardAccount(1, PlatformAnthropic, map[string]any{"claude-fable-5-2": "claude-fable-5-2"})
	paused.Schedulable = false
	require.Empty(t, pricingBoardSeeds(group, []Account{paused}, defaults))

	live := boardAccount(2, PlatformAnthropic, map[string]any{"claude-opus-5-5": "claude-opus-5-5"})
	require.Equal(t, []string{"claude-opus-5-5"}, boardSeedNames(pricingBoardSeeds(group, []Account{paused, live}, defaults)))
}

func TestPricingBoardSeeds_HonoursGroupAllowlist(t *testing.T) {
	group := &Group{ID: 1, Platform: PlatformOpenAI, ModelAllowlist: GroupModelAllowlist{Enabled: true, Models: []string{"gpt-5.4"}}}
	accounts := []Account{boardAccount(1, PlatformOpenAI, map[string]any{"gpt-5.4": "gpt-5.4", "gpt-5.4-mini": "gpt-5.4-mini"})}
	require.Equal(t, []string{"gpt-5.4"}, boardSeedNames(pricingBoardSeeds(group, accounts, nil)))
}

func TestFoldPricingBoardVariants(t *testing.T) {
	price := func(in, out float64) PricingBoardPrices {
		return PricingBoardPrices{Input: &in, Output: &out}
	}
	models := []PricingBoardModel{
		{Name: "gemini-3.6-flash", Price: price(0.75e-6, 3.75e-6)},
		{Name: "gemini-3.6-flash-high", Price: price(0.75e-6, 3.75e-6)},
		{Name: "gemini-3.6-flash-tiered", Price: price(0.75e-6, 3.75e-6)},
		{Name: "deepseek-v4-flash", Price: price(1e-6, 4e-6)},
		{Name: "deepseek-v4-flash-0731", Price: price(1.5e-6, 4.5e-6)}, // 价格不同：不折叠
		{Name: "gpt-6-astra", Price: price(10e-6, 50e-6)},              // 不是已知变体后缀
		{Name: "gpt-6", Price: price(10e-6, 50e-6)},
		{Name: "claude-sonnet-4-20250514", Price: price(3e-6, 15e-6)}, // 基础名不在售
	}
	out := foldPricingBoardVariants(models)
	names := make([]string, 0, len(out))
	for _, m := range out {
		names = append(names, m.Name)
	}
	require.Equal(t, []string{"gemini-3.6-flash", "deepseek-v4-flash", "deepseek-v4-flash-0731", "gpt-6-astra", "gpt-6", "claude-sonnet-4-20250514"}, names)
	require.Equal(t, []string{"gemini-3.6-flash-high", "gemini-3.6-flash-tiered"}, out[0].Aliases)
}

func TestPricingBoardModelVersionAndSort(t *testing.T) {
	cases := map[string]float64{
		"gpt-6.2-sol":              6.02,
		"claude-fable-5-2":         5.02,
		"claude-opus-4-5-20251101": 4.05,
		"claude-opus-4-20250514":   4,
		"gemini-4-argon":           4,
		"kimi-k3.1-pro":            3.01,
		"kimi-k3.2-flash":          3.02,
		"deepseek-v4.1-flash":      4.01,
		"gpt-4o-mini":              4,
		"codex-auto-review":        0,
	}
	for name, want := range cases {
		require.InDelta(t, want, pricingBoardModelVersion(name), 1e-9, name)
	}

	in := func(v float64) PricingBoardPrices { return PricingBoardPrices{Input: &v} }
	models := []PricingBoardModel{
		{Name: "gpt-5.4", Price: in(2.5e-6)},
		{Name: "gpt-6.2-sol", Price: in(2e-6)},
		{Name: "codex-auto-review", Price: in(0.2e-6)},
		{Name: "gpt-6.2-astra", Price: in(8e-6)},
	}
	sortPricingBoardModels(models)
	require.Equal(t, "gpt-6.2-astra", models[0].Name) // 同版本旗舰在前
	require.Equal(t, "gpt-6.2-sol", models[1].Name)
	require.Equal(t, "gpt-5.4", models[2].Name)
	require.Equal(t, "codex-auto-review", models[3].Name)
}

func TestPricingBoardCurrency(t *testing.T) {
	for _, model := range []string{"deepseek-v4-pro", "deepseek-v4.1-flash", "kimi-k3", "glm-5.3"} {
		require.Equal(t, PricingBoardCurrencyCNY, pricingBoardCurrency(model), model)
	}
	for _, model := range []string{"gpt-6.2-sol", "claude-opus-5-5", "gemini-4-argon", "grok-4.7"} {
		require.Equal(t, PricingBoardCurrencyUSD, pricingBoardCurrency(model), model)
	}
}

func TestDeepseekPeakSchedule_MatchesBillingWindows(t *testing.T) {
	schedule, mult := deepseekPeakSchedule()
	require.NotNil(t, schedule)
	require.Equal(t, 2.0, mult)
	require.Equal(t, "Asia/Shanghai", schedule.Timezone)
	require.Equal(t, []TimePricingPeriod{
		{StartTime: "09:00", EndTime: "12:00", Multiplier: 2},
		{StartTime: "14:00", EndTime: "18:00", Multiplier: 2},
	}, schedule.Periods)
}

func TestNormalizeDeepSeekPeakPricing(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	official := func() *PricingBoardPrices {
		return &PricingBoardPrices{Input: f(4.5e-6), Output: f(13.5e-6), CacheRead: f(0.15e-6)}
	}

	// 高峰时段探针拿到的是 2× 价：还原为低谷价并标注高峰。
	peak := PricingBoardModel{Name: "deepseek-v4-pro", Official: official(),
		Price: PricingBoardPrices{Input: f(9e-6), Output: f(27e-6), CacheRead: f(0.3e-6)}}
	normalizeDeepSeekPeakPricing(&peak)
	require.InDelta(t, 4.5e-6, *peak.Price.Input, 1e-15)
	require.InDelta(t, 13.5e-6, *peak.Price.Output, 1e-15)
	require.InDelta(t, 0.15e-6, *peak.Price.CacheRead, 1e-15)
	require.NotNil(t, peak.Peak)

	// 低谷时段：价格不动，同样标注高峰。
	offPeak := PricingBoardModel{Name: "deepseek-v4-pro", Official: official(),
		Price: PricingBoardPrices{Input: f(4.5e-6), Output: f(13.5e-6), CacheRead: f(0.15e-6)}}
	normalizeDeepSeekPeakPricing(&offPeak)
	require.InDelta(t, 4.5e-6, *offPeak.Price.Input, 1e-15)
	require.NotNil(t, offPeak.Peak)

	// 分组/渠道自定义定价不叠加峰价：原样保留、不标高峰。
	custom := PricingBoardModel{Name: "deepseek-v4-pro", Official: official(),
		Price: PricingBoardPrices{Input: f(3e-6), Output: f(10e-6)}}
	normalizeDeepSeekPeakPricing(&custom)
	require.InDelta(t, 3e-6, *custom.Price.Input, 1e-15)
	require.Nil(t, custom.Peak)

	// 非 DeepSeek 模型不处理。
	other := PricingBoardModel{Name: "gpt-5.4", Official: &PricingBoardPrices{Input: f(1e-6), Output: f(2e-6)},
		Price: PricingBoardPrices{Input: f(2e-6), Output: f(4e-6)}}
	normalizeDeepSeekPeakPricing(&other)
	require.InDelta(t, 2e-6, *other.Price.Input, 1e-15)
	require.Nil(t, other.Peak)
}

func TestPricingBoardListGroups_PricesModelsFromAccountMappings(t *testing.T) {
	groups := []Group{
		{ID: 10, Name: "GPT 标准", Platform: PlatformOpenAI, RateMultiplier: 0.5, LongContextPricingEnabled: true},
		{ID: 20, Name: "GPT 特价", Platform: PlatformOpenAI, RateMultiplier: 0.2, LongContextPricingEnabled: true},
		{ID: 30, Name: "空分组", Platform: PlatformOpenAI, RateMultiplier: 0.1},
	}
	accounts := map[int64][]Account{
		10: {boardAccount(1, PlatformOpenAI, map[string]any{
			"gpt-5.4":      "gpt-5.4",
			"gpt-5.4-mini": "gpt-5.4-mini",
			"no-price-yet": "no-price-yet", // 没有价卡：不上价目页
			"gpt-image-2":  "gpt-image-2",  // 生图模型：只列名字
		})},
		20: {boardAccount(2, PlatformOpenAI, map[string]any{"gpt-5.4-mini": "gpt-5.4-mini"})},
	}
	svc, _, _ := newPricingBoardServiceForTest(t, groups, accounts)

	out, err := svc.ListGroups(context.Background())
	require.NoError(t, err)
	require.Len(t, out, 2) // 没有可售模型的分组不展示

	require.Equal(t, int64(20), out[0].ID) // 倍率升序
	require.Equal(t, int64(10), out[1].ID)

	std := out[1]
	require.Equal(t, []string{"gpt-image-2"}, std.MediaModels)
	require.Len(t, std.Models, 2)
	gpt54 := std.Models[0]
	require.Equal(t, "gpt-5.4", gpt54.Name)
	require.Equal(t, PricingBoardCurrencyUSD, gpt54.Currency)
	require.InDelta(t, 2.5e-6, *gpt54.Price.Input, 1e-15)
	require.InDelta(t, 15e-6, *gpt54.Price.Output, 1e-15)
	require.InDelta(t, 0.25e-6, *gpt54.Price.CacheRead, 1e-15)
	require.NotNil(t, gpt54.Official)
	require.InDelta(t, 2.5e-6, *gpt54.Official.Input, 1e-15)
	require.Len(t, gpt54.LongContext, 1)
	require.Equal(t, ">272K", gpt54.LongContext[0].Label)
	require.InDelta(t, 5e-6, *gpt54.LongContext[0].Input, 1e-15)
	require.Equal(t, "gpt-5.4-mini", std.Models[1].Name)
	require.Empty(t, std.Models[1].LongContext)
}

func TestPricingBoardListGroups_DeepSeekShowsOffPeakPriceAtAnyHour(t *testing.T) {
	groups := []Group{{ID: 42, Name: "DeepSeek", Platform: PlatformDeepseek, RateMultiplier: 0.4, LongContextPricingEnabled: true}}
	accounts := map[int64][]Account{
		42: {boardAccount(1, PlatformDeepseek, map[string]any{"deepseek-v4-pro": "deepseek-v4-pro"})},
	}
	svc, _, _ := newPricingBoardServiceForTest(t, groups, accounts)

	out, err := svc.ListGroups(context.Background())
	require.NoError(t, err)
	require.Len(t, out, 1)
	require.Len(t, out[0].Models, 1)
	m := out[0].Models[0]
	// 探针按当前时刻计费；无论此刻是否高峰，价目页都给低谷价 + 高峰时段。
	require.Equal(t, PricingBoardCurrencyCNY, m.Currency)
	require.InDelta(t, deepseekProOffPeakInputPrice, *m.Price.Input, 1e-15)
	require.InDelta(t, deepseekProOffPeakOutputPrice, *m.Price.Output, 1e-15)
	require.InDelta(t, deepseekProOffPeakCacheRead, *m.Price.CacheRead, 1e-15)
	require.NotNil(t, m.Peak)
	require.Len(t, m.Peak.Periods, 2)
}

func TestPricingBoardListGroups_CachesAndPropagatesErrors(t *testing.T) {
	groups := []Group{{ID: 10, Name: "GPT", Platform: PlatformOpenAI, RateMultiplier: 1, LongContextPricingEnabled: true}}
	accounts := map[int64][]Account{10: {boardAccount(1, PlatformOpenAI, map[string]any{"gpt-5.4": "gpt-5.4"})}}
	svc, accountRepo, groupRepo := newPricingBoardServiceForTest(t, groups, accounts)
	now := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	svc.now = func() time.Time { return now }

	_, err := svc.ListGroups(context.Background())
	require.NoError(t, err)
	_, err = svc.ListGroups(context.Background())
	require.NoError(t, err)
	require.Equal(t, 1, groupRepo.listActiveCalls) // TTL 内走缓存
	require.Equal(t, 1, accountRepo.calls)

	now = now.Add(pricingBoardCacheTTL + time.Second)
	sentinel := errors.New("boom")
	accountRepo.err = sentinel
	_, err = svc.ListGroups(context.Background())
	require.ErrorIs(t, err, sentinel) // 失败不缓存、不吞错

	accountRepo.err = nil
	out, err := svc.ListGroups(context.Background())
	require.NoError(t, err)
	require.Len(t, out, 1)
}

func TestPricingBoardExampleGroupIDs(t *testing.T) {
	t.Setenv(pricingBoardExampleGroupsEnv, "")
	require.Nil(t, PricingBoardExampleGroupIDs())

	// 保持配置顺序；非法项、非正数和重复项被忽略；中英文逗号、分号、空格都可分隔。
	t.Setenv(pricingBoardExampleGroupsEnv, " 38, 13，30;42 abc,-5,0,13 ")
	require.Equal(t, []int64{38, 13, 30, 42}, PricingBoardExampleGroupIDs())

	t.Setenv(pricingBoardExampleGroupsEnv, "1,2,3,4,5,6,7,8")
	require.Len(t, PricingBoardExampleGroupIDs(), pricingBoardMaxExampleGroups)

	t.Setenv(pricingBoardExampleGroupsEnv, "none")
	require.Nil(t, PricingBoardExampleGroupIDs())
}

func TestPricingBoardUSDCNYRate(t *testing.T) {
	t.Setenv(pricingBoardUSDCNYRateEnv, "")
	require.Equal(t, pricingBoardDefaultUSDCNYRate, PricingBoardUSDCNYRate())
	t.Setenv(pricingBoardUSDCNYRateEnv, "7.15")
	require.Equal(t, 7.15, PricingBoardUSDCNYRate())
	for _, bad := range []string{"abc", "0", "-3", "NaN"} {
		t.Setenv(pricingBoardUSDCNYRateEnv, bad)
		require.Equal(t, pricingBoardDefaultUSDCNYRate, PricingBoardUSDCNYRate(), bad)
	}
}
