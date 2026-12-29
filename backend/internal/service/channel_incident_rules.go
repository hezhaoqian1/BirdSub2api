package service

import (
	"math"
	"net"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
)

// 渠道故障诊断的判定规则（纯逻辑，不查库）。
//
// 每分钟看一遍真实请求：每个「渠道 × 模型家族」最近 5 分钟的失败率和首字，和它自己过去
// 24 小时比（各家快慢本来就不同，不用统一的秒数），再和同一时间的其他渠道比（只有它差是
// 它的问题；互不相干的几家一起差是我们自己的出口）。连续多少分钟算故障、多久算恢复，都从
// 最近 36 分钟的分钟级数据现算，不依赖内存里的计数，所以重启、换实例都不影响。
//
// 阈值是用 2026-12-19 ~ 12-24 的线上数据回放定的，见 docs/channel-incident-alerts.md。

const (
	incidentWindowMinutes = 5
	// incidentStatsMinutes 影响了哪些分组、接手渠道最近正不正常，看近 30 分钟。
	incidentStatsMinutes = 30
	// incidentLookbackMinutes 每次加载的分钟数，够算「连续 16 分钟变慢」和「连续 20 分钟正常」。
	incidentLookbackMinutes = 36

	incidentFailConfirmMinutes   = 3  // 失败：连续 3 分钟
	incidentSlowConfirmMinutes   = 16 // 变慢：连续 16 分钟，多数变慢 10 分钟内自己就好
	incidentSevereConfirmMinutes = 6  // 一半以上请求超过 15 秒：连续 6 分钟
	incidentCalmMinutes          = 20 // 恢复：连续 20 分钟正常
	incidentEgressConfirmMinutes = 2
	incidentEgressCalmMinutes    = 10

	incidentMinFailures    = 10
	incidentFailShare      = 0.3
	incidentModelFailShare = 0.5
	incidentMinStreams     = 10
	incidentMinBaseStreams = 60
	incidentBusyStreams    = 30
	incidentSlowSeconds    = 15.0
	// 非流式请求没有首字时间，看它「多等了多久」：总耗时减去写出这些字该花的时间（按每秒 40 个
	// token 这个偏慢的速度算），所以回答长不会被当成卡住。
	incidentStallSeconds       = 30
	incidentStallTokenMillis   = 25
	incidentStallShareNoRecord = 0.5 // 这个渠道平时没有非流式请求、不知道正常什么样时，要一半以上才算
	// 流量特别大的渠道失败率不高、客户看到的报错却很多，比如半小时上千次、只占 3%，而且一阵一阵的。
	incidentManyVisible      = 200
	incidentManyShare        = 0.01
	incidentManyStillFailing = 10   // 近 5 分钟还在报错才算，已经过去的尖峰不算
	incidentLowShare         = 0.1  // 失败率低于这个数的渠道仍然可以接手别人的流量
	incidentHurtVisible      = 5    // 客户看到报错达到这个数就算影响到客户
	incidentHurtTrafficShare = 0.25 // 或它承担了某个分组至少四分之一的流量
)

// ---- 首字分布 ----

// ttftBounds 首字分桶的上界（秒）。
var ttftBounds = [...]float64{2, 3, 4, 5, 6, 8, 10, 12, 15, 20, 30, 45, 60}

const ttftSlowBucket = 8 // ttftBounds 里 15 秒的位置

// ttftHistogram 首字分布：Over[i] 是首字超过 ttftBounds[i] 秒的请求数。
type ttftHistogram struct {
	N    int
	Over [len(ttftBounds)]int
	// Blind 没有首字时间的请求：非流式的，和一直没出字、等到超时的。Stalled 是其中多等了
	// incidentStallSeconds 秒以上的。上游卡住时首字分布里什么都看不到，只能靠这两个数。
	Blind, Stalled int
}

func (h *ttftHistogram) add(o ttftHistogram) {
	h.N += o.N
	h.Blind += o.Blind
	h.Stalled += o.Stalled
	for i := range h.Over {
		h.Over[i] += o.Over[i]
	}
}

// quantile 在桶内线性插值；超过最大的桶时返回最大上界。
func (h ttftHistogram) quantile(p float64) float64 {
	if h.N == 0 {
		return 0
	}
	target := float64(h.N) * (1 - p)
	prevBound, prevOver := 0.0, float64(h.N)
	for i, bound := range ttftBounds {
		over := float64(h.Over[i])
		if over <= target {
			span := prevOver - over
			if span < 1 {
				span = 1
			}
			return prevBound + (prevOver-target)/span*(bound-prevBound)
		}
		prevBound, prevOver = bound, over
	}
	return ttftBounds[len(ttftBounds)-1]
}

func (h ttftHistogram) slowShare() float64 {
	if h.N == 0 {
		return 0
	}
	return float64(h.Over[ttftSlowBucket]) / float64(h.N)
}

func (h ttftHistogram) stallShare() float64 {
	if h.Blind == 0 {
		return 0
	}
	return float64(h.Stalled) / float64(h.Blind)
}

// stalled 没有首字时间的请求是不是大面积卡住了：和这个渠道自己平时比。
func (h ttftHistogram) stalled(base ttftHistogram) bool {
	if h.Blind < incidentMinStreams {
		return false
	}
	limit := incidentStallShareNoRecord
	if base.Blind >= incidentMinBaseStreams {
		limit = math.Max(0.25, base.stallShare()+0.2)
	}
	return h.stallShare() >= limit
}

// ---- 失败分类 ----

type incidentCause string

const (
	incidentCauseNone    incidentCause = ""        // 客户自己造成的，不算渠道的问题
	incidentCauseNoModel incidentCause = "nomodel" // 上游没有这个模型
	incidentCauseAuth    incidentCause = "auth"    // Key 失效、分组停用、余额不足
	incidentCauseLimit   incidentCause = "limit"   // 被限流
	incidentCauseTimeout incidentCause = "timeout" // 一直没有回应
	incidentCauseConn    incidentCause = "conn"    // 连不上或连接中断
	incidentCauseServer  incidentCause = "server"  // 上游报 5xx
)

func (c incidentCause) label() string {
	switch c {
	case incidentCauseNoModel:
		return "上游没有这个模型"
	case incidentCauseAuth:
		return "上游拒绝了我们的 Key（失效、停用或没余额）"
	case incidentCauseLimit:
		return "被上游限流"
	case incidentCauseTimeout:
		return "上游一直没回应"
	case incidentCauseConn:
		return "连不上上游或连接中断"
	default:
		return "上游报服务错误"
	}
}

var (
	// 客户内容或参数造成的失败：换哪个渠道都一样。上游常用 5xx 报「客户给的链接下载不了」，不能只看状态码。
	incidentCustomerPattern = regexp.MustCompile(`(?i)download(ing)? (file|content)|failed to download|请求被拒绝|请求没有被接受|can't respond to this|高危请求|invalid .?signature|malformed JSON|maximum context|context length|input length|prompt is too long|reduce the number of tokens|content filtering|inappropriate content|content_policy|cache_control|thinking block|this group only allows`)
	incidentNoModelPattern  = regexp.MustCompile(`(?i)not supported by any configured account|not available for this group|model_not_found|no such model|模型不存在`)
	incidentAuthPattern     = regexp.MustCompile(`(?i)insufficient[ _]+(user[ _]+|account[ _]+)?(balance|quota|credit|fund)|余额不足|额度不足|欠费|arrearage|分组已(删除|停用)|不再允许当前用户|authentication failed|access forbidden|invalid api key`)
	incidentLimitPattern    = regexp.MustCompile(`(?i)concurrency limit|too many (pending )?requests|rate.?limit`)
	incidentTimeoutPattern  = regexp.MustCompile(`(?i)timeout awaiting|deadline|timed out|no semantic output|did not return a complete response`)
)

// classifyUpstreamFailure 判断一次上游失败是谁的问题。status 为 0 表示没拿到响应（网络错误）。
func classifyUpstreamFailure(status int, message string) incidentCause {
	switch {
	case incidentCustomerPattern.MatchString(message):
		return incidentCauseNone
	case incidentNoModelPattern.MatchString(message):
		return incidentCauseNoModel
	case incidentAuthPattern.MatchString(message):
		return incidentCauseAuth
	case status == 401 || status == 402 || status == 403:
		return incidentCauseAuth
	case status == 429 || incidentLimitPattern.MatchString(message):
		return incidentCauseLimit
	case status == 504 || status == 524 || incidentTimeoutPattern.MatchString(message):
		return incidentCauseTimeout
	case status == 0:
		return incidentCauseConn
	case status >= 400 && status < 500:
		return incidentCauseNone
	default:
		return incidentCauseServer
	}
}

// ---- 模型家族与厂商 ----

var incidentFamilies = []struct{ needle, name string }{
	{"gpt", "GPT"}, {"codex", "GPT"}, {"claude", "Claude"}, {"gemini", "Gemini"}, {"deepseek", "DeepSeek"},
	{"kimi", "Kimi"}, {"moonshot", "Kimi"}, {"glm", "GLM"}, {"minimax", "MiniMax"}, {"qwen", "Qwen"},
	{"grok", "Grok"}, {"hunyuan", "混元"}, {"hy4", "混元"}, {"doubao", "豆包"}, {"muse", "Muse"},
}

func incidentModelFamily(model string) string {
	lower := strings.ToLower(strings.TrimSpace(model))
	for _, f := range incidentFamilies {
		if strings.Contains(lower, f.needle) {
			return f.name
		}
	}
	if lower == "" {
		return "其他"
	}
	return truncateRunes(lower, 60)
}

// incidentVendor 从上游地址认出是哪一家，同一家的不同域名（api. / fast.、my-relay.com /
// myrelay.example.cc）算一家：取域名里除后缀外最长的一段，去掉连字符。
func incidentVendor(baseURL string) string {
	raw := strings.TrimSpace(baseURL)
	if u, err := url.Parse(raw); err == nil && u.Hostname() != "" {
		raw = u.Hostname()
	}
	raw = strings.ToLower(strings.TrimSuffix(raw, "."))
	if raw == "" || net.ParseIP(raw) != nil {
		return raw
	}
	labels := strings.Split(raw, ".")
	if len(labels) < 2 {
		return raw
	}
	best := ""
	for _, l := range labels[:len(labels)-1] {
		if len(l) >= len(best) {
			best = l
		}
	}
	return strings.ReplaceAll(best, "-", "")
}

// ---- 分钟级数据 ----

// channelKey 一个渠道在一个模型家族上的表现。
type channelKey struct {
	AccountID int64
	Family    string
}

// channelUsageSample 某分钟某渠道某模型在某分组成功的请求。
type channelUsageSample struct {
	Minute    time.Time
	AccountID int64
	GroupID   int64
	Model     string
	Requests  int
	TTFT      ttftHistogram
}

// channelFailureSample 某分钟某渠道某模型在某分组的上游失败。Visible 是客户最终看到报错的次数。
type channelFailureSample struct {
	Minute    time.Time
	AccountID int64
	GroupID   int64
	Model     string
	Status    int
	Message   string
	Count     int
	Visible   int
}

type channelMinute struct {
	requests int
	ttft     ttftHistogram
	failures int
	visible  int
	okModel  map[string]int
	badModel map[string]int
	causes   map[incidentCause]int
	messages map[string]int
	groups   map[int64]int
}

// channelHealthData 最近 incidentLookbackMinutes 分钟的数据，按渠道 × 家族归好。
type channelHealthData struct {
	end      time.Time // 最后一个完整分钟的结束时刻
	keys     map[channelKey]*[incidentLookbackMinutes]channelMinute
	baseline map[channelKey]ttftHistogram
	// served 最近 24 小时全站成功过的模型名；nil 表示不知道。从没成功过的名字报「没有这个模型」，
	// 是客户写错了名字或我们没开，换哪个渠道都一样。
	served map[string]bool
}

func newChannelHealthData(end time.Time, baseline map[channelKey]ttftHistogram) *channelHealthData {
	return &channelHealthData{
		end:      end.Truncate(time.Minute),
		keys:     map[channelKey]*[incidentLookbackMinutes]channelMinute{},
		baseline: baseline,
	}
}

// slot 返回该分钟的格子，下标 0 是最近一分钟；不在范围内返回 nil。
func (d *channelHealthData) slot(key channelKey, minute time.Time) *channelMinute {
	back := int(d.end.Sub(minute.Truncate(time.Minute))/time.Minute) - 1
	if back < 0 || back >= incidentLookbackMinutes {
		return nil
	}
	row := d.keys[key]
	if row == nil {
		row = new([incidentLookbackMinutes]channelMinute)
		d.keys[key] = row
	}
	return &row[back]
}

func addCount[K comparable](m *map[K]int, key K, n int) {
	if n == 0 {
		return
	}
	if *m == nil {
		*m = map[K]int{}
	}
	(*m)[key] += n
}

func (d *channelHealthData) addUsage(u channelUsageSample) {
	slot := d.slot(channelKey{u.AccountID, incidentModelFamily(u.Model)}, u.Minute)
	if slot == nil {
		return
	}
	if d.served != nil && !d.served[u.Model] {
		d.served[u.Model] = true
	}
	slot.requests += u.Requests
	slot.ttft.add(u.TTFT)
	addCount(&slot.okModel, u.Model, u.Requests)
	addCount(&slot.groups, u.GroupID, u.Requests)
}

func (d *channelHealthData) addFailure(f channelFailureSample) {
	cause := classifyUpstreamFailure(f.Status, f.Message)
	if cause == incidentCauseNone || (cause == incidentCauseNoModel && d.served != nil && !d.served[f.Model]) {
		return
	}
	slot := d.slot(channelKey{f.AccountID, incidentModelFamily(f.Model)}, f.Minute)
	if slot == nil {
		return
	}
	slot.failures += f.Count
	slot.visible += f.Visible
	if cause == incidentCauseTimeout {
		// 等到超时的也是「慢」：不算进来的话，卡得越死，慢的样本反而越少。
		slot.ttft.Blind += f.Count
		slot.ttft.Stalled += f.Count
	}
	addCount(&slot.badModel, f.Model, f.Count)
	addCount(&slot.causes, cause, f.Count)
	addCount(&slot.messages, strings.TrimSpace(f.Message), f.Count)
	addCount(&slot.groups, f.GroupID, f.Count)
}

// tally 和 sum 一样，但只合并次数和首字分布，不合并明细。每分钟每个渠道要算二十多个窗口，绝大多数没有失败，不需要明细。
func (d *channelHealthData) tally(key channelKey, back, minutes int) channelMinute {
	var out channelMinute
	row := d.keys[key]
	if row == nil {
		return out
	}
	for i := back; i < back+minutes && i < incidentLookbackMinutes; i++ {
		out.requests += row[i].requests
		out.failures += row[i].failures
		out.visible += row[i].visible
		out.ttft.add(row[i].ttft)
	}
	return out
}

// sum 合并从 back 分钟前开始往回 minutes 分钟的数据。
func (d *channelHealthData) sum(key channelKey, back, minutes int) channelMinute {
	var out channelMinute
	row := d.keys[key]
	if row == nil {
		return out
	}
	for i := back; i < back+minutes && i < incidentLookbackMinutes; i++ {
		m := &row[i]
		out.requests += m.requests
		out.failures += m.failures
		out.visible += m.visible
		out.ttft.add(m.ttft)
		for k, n := range m.okModel {
			addCount(&out.okModel, k, n)
		}
		for k, n := range m.badModel {
			addCount(&out.badModel, k, n)
		}
		for k, n := range m.causes {
			addCount(&out.causes, k, n)
		}
		for k, n := range m.messages {
			addCount(&out.messages, k, n)
		}
		for k, n := range m.groups {
			addCount(&out.groups, k, n)
		}
	}
	return out
}

// topKeys 按次数从多到少排（次数相同按键排，保证稳定）。
func topKeys[K interface{ ~string | ~int64 }](m map[K]int) []K {
	keys := make([]K, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if m[keys[i]] != m[keys[j]] {
			return m[keys[i]] > m[keys[j]]
		}
		return keys[i] < keys[j]
	})
	return keys
}

// ---- 判定 ----

// channelVerdict 一个渠道在某个 5 分钟窗口里的表现。
type channelVerdict struct {
	Requests, Streams, Failures, Visible int
	P50, BaseP50, SlowShare              float64
	Blind, Stalls                        int     // 没有首字时间的请求数，和其中卡住的
	BaseStallShare                       float64 // 平时卡住的比例，-1 表示不知道
	ManyVisible                          int
	ManyShare                            float64
	Cause                                incidentCause
	Message                              string   // 出现最多的上游报错原文
	FailModels                           []string // 在失败的模型

	Fail   bool
	Many   bool // 失败率不高，但客户看到的报错很多；这时 ManyVisible / ManyShare 是近 30 分钟的数
	Slow   bool // 首字慢，或者 Stalled
	Late   bool // 首字比平时慢很多
	Stall  bool // 非流式请求大面积卡住
	Severe bool // 一半以上请求首字超过 15 秒，或一半以上非流式请求卡住
	Mild   bool // 比平时明显慢，但不一定到告警线；只用来判断是不是大家一起慢
	BusyOK bool // 流量不小而且正常，可以证明我们自己的出口没问题
}

func (v channelVerdict) bad() bool { return v.Fail || v.Slow }

// full 号满了：主要是被限流，但接到的请求首字正常，客户也基本没看到报错。
func (v channelVerdict) full() bool {
	return v.Fail && v.Cause == incidentCauseLimit && !v.Slow && v.Streams >= incidentMinStreams && v.Visible < incidentHurtVisible
}

func (d *channelHealthData) verdict(key channelKey, back int) channelVerdict {
	w := d.tally(key, back, incidentWindowMinutes)
	v := channelVerdict{Requests: w.requests, Streams: w.ttft.N, Failures: w.failures, Visible: w.visible,
		Blind: w.ttft.Blind, Stalls: w.ttft.Stalled}
	if w.ttft.N > 0 {
		v.P50, v.SlowShare = w.ttft.quantile(0.5), w.ttft.slowShare()
	}
	base := d.baseline[key]
	if w.ttft.N >= incidentMinStreams && base.N >= incidentMinBaseStreams {
		v.BaseP50 = base.quantile(0.5)
		v.Mild = v.P50 >= 1.7*v.BaseP50 && v.P50-v.BaseP50 >= 1.2
		v.BusyOK = !v.Mild && w.ttft.N >= incidentBusyStreams
		v.Late = (v.P50 >= math.Max(6, 2.2*v.BaseP50) && v.SlowShare >= 0.1) ||
			v.SlowShare >= math.Max(0.25, base.slowShare()+0.2)
		v.Severe = v.Late && v.SlowShare >= 0.5
	}
	if v.Stall = w.ttft.stalled(base); v.Stall {
		v.BaseStallShare = -1
		if base.Blind >= incidentMinBaseStreams {
			v.BaseStallShare = base.stallShare()
		}
		v.Mild, v.BusyOK = true, false
		v.Severe = v.Severe || w.ttft.stallShare() >= 0.5
	}
	v.Slow = v.Late || v.Stall
	if w.failures >= incidentMinFailures {
		w = d.sum(key, back, incidentWindowMinutes)
		v.Fail = float64(w.failures) >= incidentFailShare*float64(w.failures+w.requests)
		for _, m := range topKeys(w.badModel) {
			n := w.badModel[m]
			if n >= incidentMinFailures && float64(n) >= incidentModelFailShare*float64(n+w.okModel[m]) {
				// 其他模型都好、只有这一个模型坏了，按整个渠道算失败率会被摊薄。
				v.Fail = true
				v.FailModels = append(v.FailModels, m)
			}
		}
		if !v.Fail && w.visible >= incidentManyStillFailing {
			half := d.tally(key, back, incidentStatsMinutes)
			if share := float64(half.visible) / float64(half.requests+half.failures); half.visible >= incidentManyVisible && share >= incidentManyShare {
				v.Fail, v.Many, v.ManyVisible, v.ManyShare = true, true, half.visible, share
			}
		}
		if len(v.FailModels) == 0 {
			v.FailModels = dominantModels(w.badModel)
		}
		if causes := topKeys(w.causes); len(causes) > 0 {
			v.Cause = causes[0]
		}
		if msgs := topKeys(w.messages); len(msgs) > 0 {
			v.Message = msgs[0]
		}
	}
	return v
}

// dominantModels 占比至少两成的模型，最多 3 个；都很分散时给最多的那个。
func dominantModels(m map[string]int) []string {
	total := 0
	for _, n := range m {
		total += n
	}
	var out []string
	for _, k := range topKeys(m) {
		if len(out) == 0 || (len(out) < 3 && float64(m[k]) >= 0.2*float64(total)) {
			out = append(out, k)
		}
	}
	return out
}

// channelState 一个渠道当前的状态和已经持续了多久（分钟，封顶于加载的数据量）。
type channelState struct {
	Key                         channelKey
	Now                         channelVerdict
	FailFor, SlowFor, SevereFor int
	CalmFor                     int // 连续多少分钟没有异常（没流量也算没异常）
}

func (st channelState) confirmed(ignoreSlow bool) bool {
	if st.FailFor >= incidentFailConfirmMinutes {
		return true
	}
	return !ignoreSlow && (st.SevereFor >= incidentSevereConfirmMinutes || st.SlowFor >= incidentSlowConfirmMinutes)
}

func (d *channelHealthData) state(key channelKey) channelState {
	st := channelState{Key: key, Now: d.verdict(key, 0)}
	fail, slow, severe, calm := true, true, true, true
	for back := 0; back < incidentCalmMinutes && (fail || slow || severe || calm); back++ {
		v := st.Now
		if back > 0 {
			v = d.verdict(key, back)
		}
		if fail = fail && v.Fail; fail {
			st.FailFor++
		}
		if slow = slow && v.Slow; slow {
			st.SlowFor++
		}
		if severe = severe && v.Severe; severe {
			st.SevereFor++
		}
		if calm = calm && !v.bad(); calm {
			st.CalmFor++
		}
	}
	return st
}

// states 所有渠道的当前状态，按账号、家族排序。
func (d *channelHealthData) states() []channelState {
	out := make([]channelState, 0, len(d.keys))
	for key := range d.keys {
		out = append(out, d.state(key))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Key.AccountID != out[j].Key.AccountID {
			return out[i].Key.AccountID < out[j].Key.AccountID
		}
		return out[i].Key.Family < out[j].Key.Family
	})
	return out
}

// egressSuspect 某个窗口里是不是「互不相干的几家一起变慢」：至少 3 家厂商、2 个模型家族都比平时
// 明显慢，而且没有任何一个流量不小的渠道是正常的——只要有一家大流量的正常，就不是我们的出口。
func (d *channelHealthData) egressSuspect(back int, vendorOf func(accountID int64) string) (bool, []channelKey) {
	vendors, families := map[string]bool{}, map[string]bool{}
	var slow []channelKey
	for key := range d.keys {
		vendor := vendorOf(key.AccountID)
		if vendor == "" {
			continue
		}
		v := d.verdict(key, back)
		if v.BusyOK {
			return false, nil
		}
		if v.Mild {
			vendors[vendor], families[key.Family] = true, true
			slow = append(slow, key)
		}
	}
	return len(vendors) >= 3 && len(families) >= 2, slow
}

// impact 渠道影响到的分组（近 30 分钟至少 5 次请求，从多到少）和它在这些分组里最高的流量占比。
func (d *channelHealthData) impact(key channelKey) (groups []int64, counts map[int64]int, share float64) {
	counts = map[int64]int{}
	for g, n := range d.sum(key, 0, incidentStatsMinutes).groups {
		if g > 0 && n >= 5 {
			counts[g] = n
		}
	}
	if len(counts) == 0 {
		return nil, counts, 0
	}
	total := map[int64]int{}
	for other := range d.keys {
		if other.Family != key.Family {
			continue
		}
		for g, n := range d.sum(other, 0, incidentStatsMinutes).groups {
			total[g] += n
		}
	}
	for g, n := range counts {
		share = math.Max(share, float64(n)/float64(total[g]))
	}
	return topKeys(counts), counts, share
}

// hurts 这个故障值不值得推送：客户真的看到报错，或它承担着某个分组不小的流量。
func (v channelVerdict) hurts(groups []int64, share float64) bool {
	if len(groups) == 0 {
		return false
	}
	if v.Visible >= incidentHurtVisible {
		return true
	}
	// 客户没看到报错时，只坏一个冷门模型不值得打扰，要整个渠道的失败率都高才推。
	broad := float64(v.Failures) >= incidentFailShare*float64(v.Failures+v.Requests)
	return share >= incidentHurtTrafficShare && (v.Slow || (v.Requests > 0 && broad))
}
