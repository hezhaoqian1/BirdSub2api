package service

import (
	"context"
	"fmt"
	"math"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 价格看板（fork 专属）：面向客户的公开价目页数据。
//
// 与上游「模型广场」的区别只在模型枚举口径：广场从渠道配置枚举模型，而本站
// 绝大多数分组没有渠道，实际能调用哪些模型由分组内账号的 model_mapping 决定
// （与 /v1/models 同源）。与 /v1/models 不同的是这里只看账号的长期配置（启用且
// 允许调度），不看限流/过载等瞬时状态——价目页不应随某个账号被临时限流而增减模型。
// 单价复用广场的解析链（分组价卡 → 渠道 → 目录），因此与实际扣费一致。

const (
	// PricingBoardCurrencyUSD / CNY 标记官方标价的币种：国产模型的价卡直接使用
	// 官方人民币数值（本站 ¥1 = $1 额度），其余模型为美元。
	PricingBoardCurrencyUSD = "USD"
	PricingBoardCurrencyCNY = "CNY"

	pricingBoardUSDCNYRateEnv     = "PRICING_BOARD_USD_CNY_RATE"
	pricingBoardDefaultUSDCNYRate = 6.7
	pricingBoardCacheTTL          = 60 * time.Second

	pricingBoardExampleGroupsEnv = "PRICING_BOARD_EXAMPLE_GROUP_IDS"
	// pricingBoardMaxExampleGroups 演示区是一排按钮，放太多会挤成多行。
	pricingBoardMaxExampleGroups = 6
)

// PricingBoardUSDCNYRate 返回价目页把美元官方价折成人民币时使用的参考汇率。
// 可用环境变量 PRICING_BOARD_USD_CNY_RATE 覆盖；非法值回落默认。
func PricingBoardUSDCNYRate() float64 {
	raw := strings.TrimSpace(os.Getenv(pricingBoardUSDCNYRateEnv))
	if raw == "" {
		return pricingBoardDefaultUSDCNYRate
	}
	rate, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(rate) || math.IsInf(rate, 0) || rate <= 0 {
		return pricingBoardDefaultUSDCNYRate
	}
	return rate
}

// PricingBoardExampleGroupIDs 返回价目页顶部「折扣怎么算」演示区指定展示的分组，
// 顺序即按钮顺序。由环境变量 PRICING_BOARD_EXAMPLE_GROUP_IDS 配置（逗号分隔的分组 ID）；
// 未配置时返回 nil，页面按「各模型家族倍率最低的分组」自动挑选。
// 非法项与重复项被忽略，最多取 pricingBoardMaxExampleGroups 个。
func PricingBoardExampleGroupIDs() []int64 {
	raw := strings.TrimSpace(os.Getenv(pricingBoardExampleGroupsEnv))
	if raw == "" {
		return nil
	}
	isSeparator := func(r rune) bool { return r == ',' || r == '，' || r == ';' || r == ' ' }
	seen := make(map[int64]struct{})
	var ids []int64
	for _, part := range strings.FieldsFunc(raw, isSeparator) {
		id, err := strconv.ParseInt(part, 10, 64)
		if err != nil || id <= 0 {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
		if len(ids) == pricingBoardMaxExampleGroups {
			break
		}
	}
	return ids
}

// PricingBoardPrices token 单价（额度/token）。nil 表示该项无价。
type PricingBoardPrices struct {
	Input      *float64
	Output     *float64
	CacheRead  *float64
	CacheWrite *float64
}

// PricingBoardTier 长上下文加价档：单次输入落入该档时的单价。
type PricingBoardTier struct {
	Label string
	PricingBoardPrices
}

// PricingBoardModel 价目页中的单个模型。
type PricingBoardModel struct {
	Name string
	// Aliases 折叠进本条目的其它名字：映射到本模型的别名、同价的带日期/档位后缀变体。
	Aliases []string
	// Currency 官方标价币种（USD / CNY）。
	Currency string
	// Official 官方标价（与计费目录同源，DeepSeek 为低谷价）；目录未覆盖为 nil。
	Official *PricingBoardPrices
	// Price 本站计费基准价（未乘分组倍率）：通常等于官方价，分组/渠道自定义定价时不同。
	Price PricingBoardPrices
	// LongContext 基准价之上的长上下文档位（升序）；无阶梯为空。
	LongContext []PricingBoardTier
	// Peak 计费会生效的分时倍率；无分时为 nil。
	Peak *TimePricingSchedule
}

// PricingBoardGroup 价目页中的分组。
type PricingBoardGroup struct {
	ID                 int64
	Name               string
	Description        string
	I18n               GroupI18n
	Platform           string
	SubscriptionType   string
	RateMultiplier     float64
	IsExclusive        bool
	PeakRateEnabled    bool
	PeakStart          string
	PeakEnd            string
	PeakRateMultiplier float64
	// 生图按张价（额度/张，未乘倍率）；分组未配置为 nil。
	ImagePrice1K *float64
	ImagePrice2K *float64
	ImagePrice4K *float64
	// ImageRateIndependent 为 true 时生图按 ImageRateMultiplier 计，不乘分组/专属倍率。
	ImageRateIndependent bool
	ImageRateMultiplier  float64
	Models               []PricingBoardModel
	// MediaModels 分组内可用的生图/视频模型：它们不按 token 表计价，只列名字。
	MediaModels []string
}

// PricingBoardService 聚合价目页数据，结果按 TTL 缓存（页面可匿名访问）。
type PricingBoardService struct {
	groupRepo   GroupRepository
	accountRepo AccountRepository
	plaza       *ModelPlazaService

	// defaultModels 在分组内没有任何账号配置 model_mapping 时给出平台默认模型表
	// （与 /v1/models 的兜底一致），由 handler 层注入；nil 时这类分组不展示模型。
	defaultModels func(platform string) []string

	now func() time.Time
	ttl time.Duration

	mu       sync.Mutex
	cached   []PricingBoardGroup
	cachedAt time.Time
}

// NewPricingBoardService 创建价格看板服务。
func NewPricingBoardService(groupRepo GroupRepository, accountRepo AccountRepository, plaza *ModelPlazaService) *PricingBoardService {
	return &PricingBoardService{
		groupRepo:   groupRepo,
		accountRepo: accountRepo,
		plaza:       plaza,
		now:         time.Now,
		ttl:         pricingBoardCacheTTL,
	}
}

// SetDefaultModelLister 注入平台默认模型表（无 model_mapping 分组的兜底）。
func (s *PricingBoardService) SetDefaultModelLister(fn func(platform string) []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.defaultModels = fn
	s.cached, s.cachedAt = nil, time.Time{}
}

// ListGroups 返回所有活跃且有可售模型的分组（含专属分组，可见性由 handler 裁剪）。
// 分组按倍率升序、同倍率按名称；返回值为只读快照，调用方不得修改。
func (s *PricingBoardService) ListGroups(ctx context.Context) ([]PricingBoardGroup, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cached != nil && s.now().Sub(s.cachedAt) < s.ttl {
		return s.cached, nil
	}
	built, err := s.build(ctx)
	if err != nil {
		return nil, err
	}
	s.cached, s.cachedAt = built, s.now()
	return built, nil
}

func (s *PricingBoardService) build(ctx context.Context) ([]PricingBoardGroup, error) {
	groups, err := s.groupRepo.ListActive(ctx)
	if err != nil {
		return nil, fmt.Errorf("list active groups: %w", err)
	}
	officialMemo := make(map[string]*PlazaOfficialPricing)
	out := make([]PricingBoardGroup, 0, len(groups))
	for i := range groups {
		g := &groups[i]
		accounts, err := s.accountRepo.ListByGroup(ctx, g.ID)
		if err != nil {
			return nil, fmt.Errorf("list accounts for group %d: %w", g.ID, err)
		}
		seeds := pricingBoardSeeds(g, accounts, s.defaultModels)
		if len(seeds) == 0 {
			continue
		}
		board := PricingBoardGroup{
			ID:                   g.ID,
			Name:                 g.Name,
			Description:          g.Description,
			I18n:                 g.I18n,
			Platform:             g.Platform,
			SubscriptionType:     g.SubscriptionType,
			RateMultiplier:       g.RateMultiplier,
			IsExclusive:          g.IsExclusive,
			PeakRateEnabled:      g.PeakRateEnabled,
			PeakStart:            g.PeakStart,
			PeakEnd:              g.PeakEnd,
			PeakRateMultiplier:   g.PeakRateMultiplier,
			ImagePrice1K:         g.ImagePrice1K,
			ImagePrice2K:         g.ImagePrice2K,
			ImagePrice4K:         g.ImagePrice4K,
			ImageRateIndependent: g.ImageRateIndependent,
			ImageRateMultiplier:  g.ImageRateMultiplier,
		}
		for _, seed := range seeds {
			if pricingBoardIsMediaModel(seed.Name) {
				board.MediaModels = append(board.MediaModels, seed.Name)
				continue
			}
			if model, ok := s.priceModel(ctx, g, seed, officialMemo); ok {
				board.Models = append(board.Models, model)
			}
		}
		board.Models = foldPricingBoardVariants(board.Models)
		sortPricingBoardModels(board.Models)
		sort.Strings(board.MediaModels)
		if len(board.Models) == 0 && len(board.MediaModels) == 0 {
			continue
		}
		out = append(out, board)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].RateMultiplier != out[j].RateMultiplier {
			return out[i].RateMultiplier < out[j].RateMultiplier
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// priceModel 解析单个模型的计费基准价与官方价；查不到 token 价格的模型不上价目页
// （没有价卡的模型扣费为 0，不应对外标价）。
func (s *PricingBoardService) priceModel(ctx context.Context, g *Group, seed pricingBoardSeed, officialMemo map[string]*PlazaOfficialPricing) (PricingBoardModel, bool) {
	if s.plaza == nil {
		return PricingBoardModel{}, false
	}
	pm := PlazaModel{Name: seed.Name, Platform: seed.Platform}
	s.plaza.fillDisplayPricing(ctx, &pm, g)
	p := pm.Pricing
	if p == nil || (p.BillingMode != "" && p.BillingMode != BillingModeToken) || (p.InputPrice == nil && p.OutputPrice == nil) {
		return PricingBoardModel{}, false
	}
	model := PricingBoardModel{
		Name:     seed.Name,
		Aliases:  seed.Aliases,
		Currency: pricingBoardCurrency(seed.Name),
		Price: PricingBoardPrices{
			Input:      p.InputPrice,
			Output:     p.OutputPrice,
			CacheRead:  p.CacheReadPrice,
			CacheWrite: p.CacheWritePrice,
		},
		Peak: pm.TimePricing,
	}
	// Intervals 首档即基准价，其后为长上下文加价档。
	for i := 1; i < len(p.Intervals); i++ {
		iv := p.Intervals[i]
		model.LongContext = append(model.LongContext, PricingBoardTier{
			Label: iv.TierLabel,
			PricingBoardPrices: PricingBoardPrices{
				Input:      iv.InputPrice,
				Output:     iv.OutputPrice,
				CacheRead:  iv.CacheReadPrice,
				CacheWrite: iv.CacheWritePrice,
			},
		})
	}
	if official := s.plaza.lookupOfficialPricing(ctx, seed.Name, officialMemo); official != nil {
		model.Official = &PricingBoardPrices{
			Input:      official.InputPrice,
			Output:     official.OutputPrice,
			CacheRead:  official.CacheReadPrice,
			CacheWrite: official.CacheWritePrice,
		}
	}
	normalizeDeepSeekPeakPricing(&model)
	return model, true
}

// normalizeDeepSeekPeakPricing 把 DeepSeek 默认价卡的展示价还原为低谷价并标注高峰时段。
//
// 阶梯表探针按当前时刻计费，高峰时段内 DeepSeek 默认价卡会带上峰价倍率；价目页要
// 展示的是标准（低谷）价 + 高峰说明，不能随访问时间变化。判定不读时钟：基准价
// 等于「官方低谷价 × 峰价倍率」或「官方低谷价」即视为使用默认价卡；分组/渠道
// 自定义定价不叠加峰价，保持原样。
func normalizeDeepSeekPeakPricing(m *PricingBoardModel) {
	if m == nil || m.Official == nil || !isDeepSeekModel(m.Name) {
		return
	}
	schedule, peakMultiplier := deepseekPeakSchedule()
	if schedule == nil {
		return
	}
	for _, mult := range []float64{peakMultiplier, 1} {
		if !pricingBoardPriceMatches(m.Price.Input, m.Official.Input, mult) ||
			!pricingBoardPriceMatches(m.Price.Output, m.Official.Output, mult) {
			continue
		}
		if mult != 1 {
			m.Price.Input = scalePricingBoardPrice(m.Price.Input, 1/mult)
			m.Price.Output = scalePricingBoardPrice(m.Price.Output, 1/mult)
			m.Price.CacheRead = scalePricingBoardPrice(m.Price.CacheRead, 1/mult)
		}
		m.Peak = schedule
		return
	}
}

func pricingBoardPriceMatches(price, official *float64, mult float64) bool {
	if price == nil || official == nil {
		return false
	}
	want := *official * mult
	return math.Abs(*price-want) <= math.Max(math.Abs(want)*1e-6, 1e-15)
}

func scalePricingBoardPrice(v *float64, factor float64) *float64 {
	if v == nil {
		return nil
	}
	scaled := *v * factor
	return &scaled
}

// deepseekPeakSchedule 从 deepseekPeakMultiplierAt 推导每日高峰时段（北京时间），
// 与计费共用同一个判定函数，时段调整后无需同步。无高峰时返回 (nil, 1)。
func deepseekPeakSchedule() (*TimePricingSchedule, float64) {
	const zone = "Asia/Shanghai"
	location := time.FixedZone(zone, 8*60*60)
	day := time.Date(2026, time.January, 5, 0, 0, 0, 0, location)
	multAt := func(hour int) float64 {
		return deepseekPeakMultiplierAt(day.Add(time.Duration(hour) * time.Hour))
	}
	schedule := &TimePricingSchedule{Timezone: zone}
	peak := 1.0
	for hour := 0; hour < 24; {
		mult := multAt(hour)
		end := hour + 1
		for end < 24 && multAt(end) == mult {
			end++
		}
		if mult != 1 {
			schedule.Periods = append(schedule.Periods, TimePricingPeriod{
				StartTime:  fmt.Sprintf("%02d:00", hour),
				EndTime:    fmt.Sprintf("%02d:00", end%24),
				Multiplier: mult,
			})
			peak = math.Max(peak, mult)
		}
		hour = end
	}
	if len(schedule.Periods) == 0 {
		return nil, 1
	}
	return schedule, peak
}

// pricingBoardCurrency 判断模型官方标价的币种：命中本站人民币价卡的国产模型为 CNY。
func pricingBoardCurrency(model string) string {
	if deepseekDefaultPricing(model) != nil ||
		glmDefaultPricing(model) != nil ||
		kimiDefaultPricing(model) != nil ||
		minimaxDefaultPricing(model) != nil ||
		qwenDefaultPricing(model) != nil ||
		mimoDefaultPricing(model) != nil ||
		hunyuanDefaultPricing(model) != nil {
		return PricingBoardCurrencyCNY
	}
	return PricingBoardCurrencyUSD
}

// pricingBoardIsMediaModel 生图/视频模型按张、按秒计费，不进 token 价格表。
func pricingBoardIsMediaModel(model string) bool {
	lower := strings.ToLower(model)
	for _, marker := range []string{"image", "imagine", "banana", "video", "sora", "veo"} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// ---- 模型枚举 ----

type pricingBoardSeed struct {
	Name     string
	Platform string
	Aliases  []string
}

type pricingBoardListing struct {
	name     string
	platform string
	// targets 该名字在各账号上映射到的目标模型（规范化键）。
	targets map[string]struct{}
}

// pricingBoardModelKey 把模型名规范化为比较键：忽略大小写，点号/空格与连字符等价
// （claude-opus-4.8 与 claude-opus-4-8、"Codex Auto Review" 与 codex-auto-review 视为同名）。
func pricingBoardModelKey(name string) string {
	return strings.Join(strings.FieldsFunc(strings.ToLower(strings.TrimSpace(name)), func(r rune) bool {
		return r == '.' || r == '-' || r == ' ' || r == '_'
	}), "-")
}

var pricingBoardDateSuffix = regexp.MustCompile(`^-\d{8}$`)

// pricingBoardSeeds 由分组内启用且允许调度的账号的 model_mapping 枚举可售模型，并折叠别名：
//   - 只在拼写上不同的名字（点号/连字符/大小写）合并为一条；
//   - 所有账号都把 X 映射到另一个同样在售的模型 Y 时，X 是 Y 的别名，并入 Y
//     （Y 只是 X 加日期后缀的快照名时，保留更短的 X）。
//
// 分组内没有可用账号时返回空（不展示）；有账号但都没配置映射时回落平台默认模型表
// （defaults 为 nil 则返回空）。
func pricingBoardSeeds(group *Group, accounts []Account, defaults func(platform string) []string) []pricingBoardSeed {
	if group == nil {
		return nil
	}
	composite := group.Platform == PlatformComposite
	listings := make(map[string]*pricingBoardListing)
	eligible := 0
	for i := range accounts {
		acc := &accounts[i]
		if !acc.Schedulable || (acc.Status != "" && acc.Status != StatusActive) {
			continue
		}
		if !composite && acc.Platform != group.Platform && !mixedListingAccountAllowed(group.Platform, acc) {
			continue
		}
		eligible++
		// 默认透传的 OpenAI 账号不受 model_mapping 约束，其映射不代表可售范围。
		if acc.Platform == PlatformOpenAI && acc.IsOpenAIPassthroughEnabled() && !acc.IsOpenAIPassthroughModelFilterEnabled() {
			continue
		}
		for model, target := range acc.GetModelMapping() {
			name := strings.TrimSpace(model)
			if name == "" || strings.Contains(name, "*") {
				continue
			}
			if !composite && acc.Platform != group.Platform && !mixedListingModelAllowed(group.Platform, name) {
				continue
			}
			entry, ok := listings[name]
			if !ok {
				entry = &pricingBoardListing{name: name, platform: acc.Platform, targets: make(map[string]struct{})}
				listings[name] = entry
			}
			if target = strings.TrimSpace(target); target == "" {
				target = name
			}
			entry.targets[pricingBoardModelKey(target)] = struct{}{}
		}
	}

	if eligible == 0 {
		return nil
	}
	names := make([]string, 0, len(listings))
	for name := range listings {
		names = append(names, name)
	}
	if len(names) == 0 && defaults != nil {
		for _, name := range defaults(group.Platform) {
			if name = strings.TrimSpace(name); name != "" {
				names = append(names, name)
				listings[name] = &pricingBoardListing{name: name, platform: group.Platform, targets: map[string]struct{}{pricingBoardModelKey(name): {}}}
			}
		}
	}
	if group.ModelAllowlistEnabled() {
		names = group.ModelAllowlist.FilterForListing(names)
	}
	sort.Strings(names)

	// 同键（仅拼写不同）的名字合并：挑一个展示名，目标集合取并集。
	type merged struct {
		name     string
		platform string
		targets  map[string]struct{}
		aliases  []string
		aliasOf  string
	}
	byKey := make(map[string]*merged)
	order := make([]string, 0, len(names))
	for _, name := range names {
		entry := listings[name]
		if entry == nil {
			continue
		}
		key := pricingBoardModelKey(name)
		m, ok := byKey[key]
		if !ok {
			m = &merged{name: name, platform: entry.platform, targets: make(map[string]struct{})}
			byKey[key] = m
			order = append(order, key)
		} else if pricingBoardPreferName(name, m.name) {
			m.name = name
		}
		for target := range entry.targets {
			m.targets[target] = struct{}{}
		}
	}

	// 别名判定：全部账号都映射到同一个「别的」在售模型。
	for _, key := range order {
		m := byKey[key]
		if len(m.targets) != 1 {
			continue
		}
		var target string
		for t := range m.targets {
			target = t
		}
		if target == key {
			continue
		}
		dest, ok := byKey[target]
		if !ok {
			continue
		}
		if _, destSelf := dest.targets[target]; !destSelf || len(dest.targets) != 1 {
			// 目标自己也被映射到别处：不做链式折叠。
			continue
		}
		if strings.HasPrefix(target, key) && pricingBoardDateSuffix.MatchString(target[len(key):]) {
			dest.aliasOf = key // 目标只是带日期的快照名：保留更短的公开名
			continue
		}
		m.aliasOf = target
	}
	for _, key := range order {
		m := byKey[key]
		if m.aliasOf == "" {
			continue
		}
		if dest := byKey[m.aliasOf]; dest != nil && dest.aliasOf == "" {
			dest.aliases = append(dest.aliases, m.name)
		}
	}

	seeds := make([]pricingBoardSeed, 0, len(order))
	for _, key := range order {
		m := byKey[key]
		if m.aliasOf != "" {
			if dest := byKey[m.aliasOf]; dest != nil && dest.aliasOf == "" {
				continue
			}
		}
		platform := group.Platform
		if composite {
			platform = m.platform
		}
		sort.Strings(m.aliases)
		seeds = append(seeds, pricingBoardSeed{Name: m.name, Platform: platform, Aliases: m.aliases})
	}
	return seeds
}

// pricingBoardPreferName 在仅拼写不同的两个名字里挑展示名：优先全小写无空格；
// Claude 系列用连字符版本号（官方写法），其余用点号；仍相同取较短者。
func pricingBoardPreferName(candidate, current string) bool {
	clean := func(s string) bool {
		for _, r := range s {
			switch {
			case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '.', r == '-':
			default:
				return false
			}
		}
		return true
	}
	if a, b := clean(candidate), clean(current); a != b {
		return a
	}
	if a, b := strings.Contains(candidate, "."), strings.Contains(current, "."); a != b {
		if strings.HasPrefix(strings.ToLower(candidate), "claude") {
			return !a
		}
		return a
	}
	if len(candidate) != len(current) {
		return len(candidate) < len(current)
	}
	return candidate < current
}

// ---- 同价变体折叠与排序 ----

// 带日期快照、推理档位、compact 等后缀的变体：与基础模型同价时并入基础模型。
var pricingBoardVariantSuffix = regexp.MustCompile(`-(\d{8}|\d{4}|high|medium|low|minimal|xhigh|tiered|openai-compact)$`)

func foldPricingBoardVariants(models []PricingBoardModel) []PricingBoardModel {
	if len(models) < 2 {
		return models
	}
	index := make(map[string]int, len(models))
	for i := range models {
		index[pricingBoardModelKey(models[i].Name)] = i
	}
	folded := make(map[int]struct{})
	for i := range models {
		key := pricingBoardModelKey(models[i].Name)
		loc := pricingBoardVariantSuffix.FindStringIndex(key)
		if loc == nil {
			continue
		}
		base, ok := index[key[:loc[0]]]
		if !ok || base == i || !samePricingBoardPrices(models[base].Price, models[i].Price) {
			continue
		}
		if _, baseFolded := folded[base]; baseFolded {
			continue
		}
		models[base].Aliases = append(models[base].Aliases, models[i].Name)
		models[base].Aliases = append(models[base].Aliases, models[i].Aliases...)
		folded[i] = struct{}{}
	}
	if len(folded) == 0 {
		return models
	}
	out := make([]PricingBoardModel, 0, len(models)-len(folded))
	for i := range models {
		if _, skip := folded[i]; skip {
			continue
		}
		sort.Strings(models[i].Aliases)
		out = append(out, models[i])
	}
	return out
}

func samePricingBoardPrices(a, b PricingBoardPrices) bool {
	same := func(x, y *float64) bool {
		if x == nil || y == nil {
			return x == y
		}
		return math.Abs(*x-*y) <= math.Max(math.Abs(*x)*1e-9, 1e-18)
	}
	return same(a.Input, b.Input) && same(a.Output, b.Output) && same(a.CacheRead, b.CacheRead)
}

var pricingBoardVersionPattern = regexp.MustCompile(`(?:^|[-a-z])(\d+)(?:[.-](\d{1,2}))?`)

// pricingBoardModelVersion 从模型名提取主版本号用于「新模型在前」排序
// （gpt-6.2-sol → 6.02，claude-opus-4-5-20251101 → 4.05；日期后缀不算次版本）。
func pricingBoardModelVersion(name string) float64 {
	lower := strings.ToLower(name)
	loc := pricingBoardVersionPattern.FindStringSubmatchIndex(lower)
	if loc == nil {
		return 0
	}
	major, err := strconv.Atoi(lower[loc[2]:loc[3]])
	if err != nil {
		return 0
	}
	version := float64(major)
	if loc[4] >= 0 {
		// 次版本后面还跟着数字说明它其实是日期/长编号的开头，不计入。
		if end := loc[5]; end >= len(lower) || lower[end] < '0' || lower[end] > '9' {
			if minor, err := strconv.Atoi(lower[loc[4]:loc[5]]); err == nil {
				version += float64(minor) / 100
			}
		}
	}
	return version
}

// sortPricingBoardModels 新版本在前，同版本按输入价从高到低（旗舰在前），再按名称。
func sortPricingBoardModels(models []PricingBoardModel) {
	price := func(m *PricingBoardModel) float64 {
		if m.Price.Input != nil {
			return *m.Price.Input
		}
		return 0
	}
	sort.SliceStable(models, func(i, j int) bool {
		vi, vj := pricingBoardModelVersion(models[i].Name), pricingBoardModelVersion(models[j].Name)
		if vi != vj {
			return vi > vj
		}
		if pi, pj := price(&models[i]), price(&models[j]); pi != pj {
			return pi > pj
		}
		return models[i].Name < models[j].Name
	})
}
