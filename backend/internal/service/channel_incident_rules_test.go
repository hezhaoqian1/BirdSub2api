package service

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestClassifyUpstreamFailure(t *testing.T) {
	// 都是线上出现过的报错。
	for _, tc := range []struct {
		status int
		msg    string
		want   incidentCause
	}{
		{404, `Model "gpt-5.6-terra" is not supported by any configured account in this group`, incidentCauseNoModel},
		{502, `Model "gpt-6.1-terra" is not available for this group`, incidentCauseNoModel},
		{401, "Upstream authentication failed, please contact administrator", incidentCauseAuth},
		{403, "API Key 所属分组已停用", incidentCauseAuth},
		{429, "Insufficient account balance", incidentCauseAuth},
		{403, "用户额度不足, 剩余额度: ＄-0.12", incidentCauseAuth},
		{429, "Upstream rate limit exceeded, please retry later", incidentCauseLimit},
		{502, "Concurrency limit exceeded for account, please retry later", incidentCauseLimit},
		{504, "Chat Completions upstream produced no semantic output before the deadline", incidentCauseTimeout},
		{524, "", incidentCauseTimeout},
		{0, `Post "https://x/v1/responses": dial tcp 1.2.3.4:443: i/o timeout`, incidentCauseConn},
		{0, `Post "https://x": http2: timeout awaiting response headers`, incidentCauseTimeout},
		{503, "Service temporarily unavailable", incidentCauseServer},
		// 客户自己造成的，换哪个渠道都一样。
		{500, "error getting file type: failed to download file from https://x", incidentCauseNone},
		{502, "Unable to download content from the provided URL before the timeout. Check", incidentCauseNone},
		{502, "Error while downloading file. Upstream status code: 403.", incidentCauseNone},
		{400, "请求被拒绝", incidentCauseNone},
		{503, "高危请求，正在二次审核，不用管", incidentCauseNone},
		{400, "messages.1.content.0: Invalid `signature` in `thinking` block", incidentCauseNone},
		{400, "`temperature` is deprecated for this model.", incidentCauseNone},
		{503, "No available accounts: this group only allows Claude Code clients", incidentCauseNone},
	} {
		require.Equal(t, tc.want, classifyUpstreamFailure(tc.status, tc.msg), "%d %s", tc.status, tc.msg)
	}
}

func TestIncidentVendorMergesHostsOfOneCompany(t *testing.T) {
	require.Equal(t, incidentVendor("https://www.my-relay.com/v1"), incidentVendor("https://myrelay.eu.cc"))
	require.Equal(t, incidentVendor("https://fast.relayapi.xyz"), incidentVendor("https://relayapi.xyz/"))
	require.NotEqual(t, incidentVendor("https://ai.relay-one.cc/"), incidentVendor("https://api.relay-two.xyz"))
	require.Equal(t, "203.0.113.18", incidentVendor("http://203.0.113.18:17777"))
	require.Empty(t, incidentVendor(""))
}

// spread 造一个首字都是 seconds 秒的分布。
func spread(n int, seconds float64) ttftHistogram {
	h := ttftHistogram{N: n}
	for i, bound := range ttftBounds {
		if seconds > bound {
			h.Over[i] = n
		}
	}
	return h
}

func TestTTFTHistogramQuantile(t *testing.T) {
	require.Zero(t, ttftHistogram{}.quantile(0.5))
	require.InDelta(t, 2.5, spread(10, 2.5).quantile(0.5), 0.6)
	h := spread(60, 2.5)
	h.add(spread(40, 25))
	require.InDelta(t, 0.4, h.slowShare(), 0.001)
	require.Less(t, h.quantile(0.5), 3.1)
	require.Greater(t, h.quantile(0.7), 20.0)
	require.Equal(t, 60.0, spread(10, 100).quantile(0.5))
}

// incidentFixture 按分钟填数据；back 0 是最近一分钟。
type incidentFixture struct {
	now  time.Time
	data *channelHealthData
}

func newIncidentFixture() *incidentFixture {
	now := time.Date(2026, 12, 24, 3, 30, 0, 0, time.UTC)
	return &incidentFixture{now: now, data: newChannelHealthData(now, map[channelKey]ttftHistogram{})}
}

func (f *incidentFixture) ok(id, group int64, model string, from, to, perMinute int, seconds float64) {
	for back := from; back <= to; back++ {
		f.data.addUsage(channelUsageSample{Minute: f.now.Add(-time.Duration(back+1) * time.Minute),
			AccountID: id, GroupID: group, Model: model, Requests: perMinute, TTFT: spread(perMinute, seconds)})
	}
}

func (f *incidentFixture) fail(id, group int64, model string, from, to, perMinute, visible, status int, msg string) {
	for back := from; back <= to; back++ {
		f.data.addFailure(channelFailureSample{Minute: f.now.Add(-time.Duration(back+1) * time.Minute),
			AccountID: id, GroupID: group, Model: model, Status: status, Message: msg, Count: perMinute, Visible: visible})
	}
}

func (f *incidentFixture) usual(id int64, family string, seconds float64) {
	f.data.baseline[channelKey{id, family}] = spread(1000, seconds)
}

func TestVerdictFailureNeedsVolumeAndShare(t *testing.T) {
	f := newIncidentFixture()
	f.ok(1, 38, "gpt-6.3-astra", 0, 35, 20, 2)
	f.fail(1, 38, "gpt-6.3-astra", 0, 4, 1, 1, 503, "Service temporarily unavailable")
	require.False(t, f.data.verdict(channelKey{1, "GPT"}, 0).Fail, "100 次里失败 5 次不算")

	f.fail(2, 38, "gpt-6.3-astra", 0, 4, 4, 4, 503, "Service temporarily unavailable")
	v := f.data.verdict(channelKey{2, "GPT"}, 0)
	require.True(t, v.Fail)
	require.Equal(t, incidentCauseServer, v.Cause)
	st := f.data.state(channelKey{2, "GPT"})
	require.Equal(t, 3, st.FailFor, "窗口往回退到 10 次以下就不算了")
	require.True(t, st.confirmed(false))
}

// 一个模型全坏、其他模型照常：按整个渠道算失败率只有一成，也要认出来。
func TestVerdictFindsSingleBrokenModel(t *testing.T) {
	f := newIncidentFixture()
	f.ok(41, 38, "gpt-6.3-astra", 0, 35, 40, 2)
	f.fail(41, 38, "gpt-5.6-terra", 0, 10, 4, 4, 401, "Upstream authentication failed")
	v := f.data.verdict(channelKey{41, "GPT"}, 0)
	require.True(t, v.Fail)
	require.Equal(t, []string{"gpt-5.6-terra"}, v.FailModels)
}

func TestVerdictSlowIsRelativeToItself(t *testing.T) {
	f := newIncidentFixture()
	f.usual(1, "GPT", 2.5)
	f.usual(2, "GPT", 11)
	f.ok(1, 38, "gpt-6.3-astra", 0, 20, 10, 18)
	f.ok(2, 38, "gpt-6.3-astra", 0, 20, 10, 11)
	require.True(t, f.data.verdict(channelKey{1, "GPT"}, 0).Slow)
	require.False(t, f.data.verdict(channelKey{2, "GPT"}, 0).Slow, "平时就是 11 秒的渠道不算变慢")
	require.True(t, f.data.state(channelKey{1, "GPT"}).confirmed(false), "一半以上超过 15 秒，6 分钟就确认")
	require.False(t, f.data.state(channelKey{1, "GPT"}).confirmed(true), "自己出口有问题时不怪渠道")
}

func TestEgressSuspectNeedsUnrelatedVendorsAndNoHealthyBusyChannel(t *testing.T) {
	vendors := map[int64]string{1: "a", 2: "b", 3: "c", 4: "d"}
	vendorOf := func(id int64) string { return vendors[id] }
	f := newIncidentFixture()
	for id, model := range map[int64]string{1: "gpt-6.3-astra", 2: "claude-opus-5-5", 3: "deepseek-v4.1-flash"} {
		f.usual(id, incidentModelFamily(model), 2.5)
		f.ok(id, 1, model, 0, 5, 10, 6)
	}
	ok, slow := f.data.egressSuspect(0, vendorOf)
	require.True(t, ok)
	require.Len(t, slow, 3)

	f.usual(4, "Kimi", 2.5)
	f.ok(4, 1, "kimi-k3.1-pro", 0, 5, 10, 2.5)
	ok, _ = f.data.egressSuspect(0, vendorOf)
	require.False(t, ok, "有一个大流量的渠道正常，就不是出口的问题")
}

// 流量很大的渠道：失败率只有 5%，但半小时客户看到几百次报错。
func TestVerdictManyCustomerErrorsAtLowShare(t *testing.T) {
	f := newIncidentFixture()
	f.ok(25, 92, "gpt-6-luna", 0, 35, 200, 2)
	f.fail(25, 92, "gpt-6-luna", 0, 20, 12, 12, 0, "http2: server sent GOAWAY and closed the connection")
	v := f.data.verdict(channelKey{25, "GPT"}, 0)
	require.True(t, v.Fail)
	require.True(t, v.Many)
	require.Equal(t, 252, v.ManyVisible)
	require.Equal(t, []string{"gpt-6-luna"}, v.FailModels)

	// 已经过去的尖峰不算。
	f = newIncidentFixture()
	f.ok(25, 92, "gpt-6-luna", 0, 35, 200, 2)
	f.fail(25, 92, "gpt-6-luna", 10, 12, 200, 200, 0, "http2: server sent GOAWAY and closed the connection")
	require.False(t, f.data.verdict(channelKey{25, "GPT"}, 0).Fail)
}

func TestDominantModelsAlwaysNamesOne(t *testing.T) {
	require.Equal(t, []string{"a"}, dominantModels(map[string]int{"a": 2, "b": 2, "c": 2, "d": 2, "e": 2, "f": 2}))
	require.Empty(t, dominantModels(nil))
}

// 线上遇到过：有人拿 8 个旧模型名和写错的名字各试了 3 次。全站从没成功过，不是渠道的问题。
func TestUnknownModelNamesAreNotChannelFailures(t *testing.T) {
	const msg = `Model "x" is not supported by any configured account in this group`
	f := newIncidentFixture()
	f.data.served = map[string]bool{"gpt-5.6-terra": true}
	f.ok(28, 13, "claude-opus-5-5", 0, 35, 1, 2)
	for _, m := range []string{"claude-haiku-5.5", "claude-opus-5.5", "claude-sonnet-4-5", "claude-opus-4-20250514"} {
		f.fail(28, 13, m, 0, 0, 3, 3, 404, msg)
	}
	require.False(t, f.data.verdict(channelKey{28, "Claude"}, 0).Fail)
	require.True(t, f.data.served["claude-opus-5-5"], "这段时间里成功过的也算")

	// 平时能用的模型突然没了，照样要报。
	f.fail(10, 38, "gpt-5.6-terra", 0, 5, 5, 5, 404, msg)
	require.True(t, f.data.verdict(channelKey{10, "GPT"}, 0).Fail)
}

// blind 填没有首字时间的（非流式）请求，其中 stalled 次多等了很久。
func (f *incidentFixture) blind(id, group int64, model string, from, to, perMinute, stalled int) {
	for back := from; back <= to; back++ {
		f.data.addUsage(channelUsageSample{Minute: f.now.Add(-time.Duration(back+1) * time.Minute), AccountID: id, GroupID: group,
			Model: model, Requests: perMinute, TTFT: ttftHistogram{Blind: perMinute, Stalled: stalled}})
	}
}

// 线上遇到过：上游卡住，非流式请求拖 100 秒后仍返回 200，流式的等到超时。失败只占不到两成，
// 首字样本几乎没有，原来的两条判断线都看不出来。
func TestVerdictSeesStalledRequestsWithoutFirstToken(t *testing.T) {
	const model = "deepseek-v4.1-flash"
	key := channelKey{35, "DeepSeek"}
	f := newIncidentFixture()
	f.data.baseline[key] = ttftHistogram{N: 1000, Blind: 1000, Stalled: 6}
	f.blind(35, 42, model, 0, 9, 12, 11)
	f.fail(35, 42, model, 0, 9, 2, 1, 504, "Chat Completions upstream produced no semantic output before the deadline")
	f.blind(35, 42, model, 10, 35, 12, 0)
	v := f.data.verdict(key, 0)
	require.False(t, v.Fail)
	require.True(t, v.Slow)
	require.True(t, v.Severe)
	require.False(t, v.BusyOK)
	require.Equal(t, 70, v.Blind, "等到超时的也算")
	require.Equal(t, 65, v.Stalls)
	require.True(t, f.data.state(key).confirmed(false))
	require.Equal(t, "近 5 分钟 70 次非流式或一直没出字的请求，有 65 次多等了 30 秒以上（平时占 1%）", v.slowText())
	require.False(t, f.data.verdict(key, 12).Slow, "出事之前是正常的")
}

func TestVerdictStallIsRelativeToItself(t *testing.T) {
	const model = "gpt-6.3-astra"
	for _, tc := range []struct {
		name    string
		base    ttftHistogram
		stalled int
		slow    bool
	}{
		{"平时就有四成要等很久", ttftHistogram{Blind: 1000, Stalled: 400}, 5, false},
		{"平时没有，现在三成", ttftHistogram{Blind: 1000}, 3, true},
		{"平时没有，现在两成", ttftHistogram{Blind: 1000}, 2, false},
		{"没有平时的数据，三成不下结论", ttftHistogram{}, 3, false},
		{"没有平时的数据，六成", ttftHistogram{}, 6, true},
	} {
		f := newIncidentFixture()
		f.data.baseline[channelKey{1, "GPT"}] = tc.base
		f.blind(1, 38, model, 0, 9, 10, tc.stalled)
		require.Equal(t, tc.slow, f.data.verdict(channelKey{1, "GPT"}, 0).Slow, tc.name)
	}
	f := newIncidentFixture()
	f.blind(1, 38, model, 0, 9, 1, 1)
	require.False(t, f.data.verdict(channelKey{1, "GPT"}, 0).Slow, "5 分钟不到 10 次，样本太少")
}
