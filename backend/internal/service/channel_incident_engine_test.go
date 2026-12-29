package service

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func testIncidentChannel(id int64, name, vendor string, priority int, models []string, groups ...int64) *incidentChannel {
	return &incidentChannel{ID: id, Name: name, Platform: "openai", Vendor: vendor, Priority: priority, Groups: groups,
		Enabled: true, Available: true, Models: len(models), Supports: func(m string) bool {
			for _, x := range models {
				if x == m {
					return true
				}
			}
			return false
		}}
}

func testIncidentEngine(f *incidentFixture, channels ...*incidentChannel) *incidentEngine {
	e := &incidentEngine{now: f.now, data: f.data, channels: map[int64]*incidentChannel{}, lossKnown: true,
		groups:    map[int64]incidentGroup{38: {Name: "GPT 示例分组", Platform: "openai"}, 92: {Name: "GPT 示例分组二", Platform: "openai"}},
		incidents: map[channelKey]*channelIncident{}}
	for _, c := range channels {
		e.channels[c.ID] = c
	}
	return e
}

func draftText(d securityAlertDraft) string { return d.Title + "\n" + strings.Join(d.Lines, "\n") }

func TestIncidentAdvisesPriorityAndTakeover(t *testing.T) {
	f := newIncidentFixture()
	f.fail(41, 38, "gpt-6.3-astra", 0, 6, 10, 8, 503, "Service temporarily unavailable")
	f.ok(58, 38, "gpt-6.3-astra", 0, 35, 10, 2.5)
	f.ok(1, 38, "gpt-6.3-astra", 0, 35, 10, 2.5)
	e := testIncidentEngine(f,
		testIncidentChannel(41, "渠道甲", "vendor-a", 1, []string{"gpt-6.3-astra"}, 38),
		testIncidentChannel(58, "渠道乙", "vendor-b", 2, []string{"gpt-6.3-astra"}, 38),
		testIncidentChannel(1, "渠道丁", "openai-oauth", 3, []string{"gpt-6.3-astra"}, 38))
	e.customers = func(channelKey) string { return "#12 acme（40 次）" }
	drafts := e.run()
	require.Len(t, drafts, 1)
	d := drafts[0]
	require.Equal(t, SecurityAlertCritical, d.Severity)
	require.Equal(t, "#41 渠道甲 出错，客户受影响（GPT）", d.Title)
	text := draftText(d)
	require.Contains(t, text, "近 5 分钟 50 次请求失败 50 次，客户看到报错 40 次")
	require.Contains(t, d.Lines[1], "建议：把 #41 从 p1 调到 p3", "建议紧跟在现象后面")
	require.Contains(t, text, "接手：#58 渠道乙（p2，近半小时首字")
	require.Contains(t, text, "影响分组：GPT 示例分组（38）")
	require.Contains(t, text, "影响客户：#12 acme（40 次）")
	require.NotContains(t, text, "#1 渠道丁（p3", "流量会停在 p2，不会去 p3")

	// 同一次故障下一分钟不再推。
	e2 := testIncidentEngine(f)
	e2.channels, e2.incidents, e2.now = e.channels, e.incidents, f.now.Add(time.Minute)
	require.Empty(t, e2.run())
}

func TestIncidentRemovesOnlyTheBrokenModel(t *testing.T) {
	f := newIncidentFixture()
	f.ok(82, 38, "gpt-6.3-astra", 0, 35, 20, 2.5)
	f.fail(82, 38, "gpt-6.1-sol", 0, 10, 5, 3, 404, `Model "gpt-6.1-sol" is not supported by any configured account in this group`)
	f.ok(1, 38, "gpt-6.1-sol", 0, 35, 10, 2.5)
	e := testIncidentEngine(f,
		testIncidentChannel(82, "渠道戊", "vendor-e", 1, []string{"gpt-6.3-astra", "gpt-6.1-sol"}, 38),
		testIncidentChannel(1, "渠道丁", "openai-oauth", 1, []string{"gpt-6.3-astra", "gpt-6.1-sol"}, 38))
	drafts := e.run()
	require.Len(t, drafts, 1)
	require.Contains(t, drafts[0].Lines[1], "从 #82 的模型列表里先去掉 gpt-6.1-sol")
	require.NotContains(t, draftText(drafts[0]), "影响模型：gpt-6.3-astra")
}

func TestIncidentWithoutBackupSaysPriorityIsUseless(t *testing.T) {
	f := newIncidentFixture()
	f.fail(41, 38, "gpt-5.6-terra", 0, 6, 10, 10, 401, "Upstream authentication failed")
	f.ok(58, 92, "gpt-5.6-terra", 0, 35, 10, 2.5)
	e := testIncidentEngine(f,
		testIncidentChannel(41, "渠道甲", "vendor-a", 1, []string{"gpt-5.6-terra"}, 38),
		testIncidentChannel(1, "渠道丁", "openai-oauth", 1, []string{"gpt-6.3-astra"}, 38),
		testIncidentChannel(58, "渠道乙", "vendor-b", 1, []string{"gpt-5.6-terra"}, 92))
	drafts := e.run()
	require.Len(t, drafts, 1)
	require.Contains(t, drafts[0].Lines[1], "调优先级没用")
	require.Contains(t, drafts[0].Lines[1], "检查这个渠道的 Key 和余额")
	require.Contains(t, draftText(drafts[0]), "可以考虑把 #58 渠道乙 加进这个分组")
}

// 备用渠道最近没流量：先测，测通才推荐；测不通要说明，暂停中的测通了就建议打开。
func TestIncidentProbesUnverifiedBackups(t *testing.T) {
	f := newIncidentFixture()
	f.fail(41, 38, "gpt-6.3-astra", 0, 6, 10, 10, 503, "Service temporarily unavailable")
	first := testIncidentChannel(10, "备用一", "x", 2, []string{"gpt-6.3-astra"}, 38)
	second := testIncidentChannel(11, "备用二", "y", 3, []string{"gpt-6.3-astra"}, 38)
	bad := testIncidentChannel(41, "渠道甲", "vendor-a", 1, []string{"gpt-6.3-astra"}, 38)
	e := testIncidentEngine(f, bad, first, second)
	var asked []incidentProbe
	e.probe = func(list []incidentProbe) map[incidentProbe]incidentProbeResult {
		asked = list
		return map[incidentProbe]incidentProbeResult{
			{10, "gpt-6.3-astra"}: {Supported: true, Error: "HTTP 503"},
			{11, "gpt-6.3-astra"}: {Supported: true, OK: true, Seconds: 2},
		}
	}
	drafts := e.run()
	require.Len(t, asked, 2)
	require.Len(t, drafts, 1)
	text := draftText(drafts[0])
	require.Contains(t, text, "把 #41 从 p1 调到 p4")
	require.Contains(t, text, "接手：#11 备用二（p3，刚测过，2.0 秒）")
	require.Contains(t, text, "注意：#10 备用一（p2）排在前面但刚测过，不通：HTTP 503")

	first.Enabled = false
	e = testIncidentEngine(f, bad, first)
	e.probe = func([]incidentProbe) map[incidentProbe]incidentProbeResult {
		return map[incidentProbe]incidentProbeResult{{10, "gpt-6.3-astra"}: {Supported: true, OK: true, Seconds: 2}}
	}
	drafts = e.run()
	require.Len(t, drafts, 1)
	require.Contains(t, drafts[0].Lines[1], "建议：重新打开 #10 备用一")
}

func TestIncidentFullChannelIsNotLowered(t *testing.T) {
	f := newIncidentFixture()
	f.ok(1, 38, "gpt-6.3-astra", 0, 35, 10, 2.5)
	f.fail(1, 38, "gpt-6.3-astra", 0, 12, 12, 0, 429, "Rate limit exceeded")
	f.ok(68, 38, "gpt-6.3-astra", 0, 35, 5, 3.5)
	e := testIncidentEngine(f,
		testIncidentChannel(1, "渠道丁", "openai-oauth", 1, []string{"gpt-6.3-astra"}, 38),
		testIncidentChannel(68, "渠道己", "vendor-f", 4, []string{"gpt-6.3-astra"}, 38))
	drafts := e.run()
	require.Len(t, drafts, 1)
	require.Contains(t, drafts[0].Title, "号满了")
	require.Contains(t, drafts[0].Lines[1], "不要降 #1，要加人分担：把 #68 渠道己 从 p4 提到 p1")
}

// 客户没受影响的失败，10 分钟内不推。
func TestIncidentQuietFailureWaits(t *testing.T) {
	for minutes, want := range map[int]int{6: 0, 14: 1} {
		f := newIncidentFixture()
		f.ok(41, 38, "gpt-6.3-astra", 0, 35, 5, 2.5)
		f.fail(41, 38, "gpt-6.3-astra", 0, minutes-1, 10, 0, 503, "Service temporarily unavailable")
		f.ok(1, 38, "gpt-6.3-astra", 0, 35, 5, 2.5)
		e := testIncidentEngine(f,
			testIncidentChannel(41, "渠道甲", "vendor-a", 1, []string{"gpt-6.3-astra"}, 38),
			testIncidentChannel(1, "渠道丁", "openai-oauth", 1, []string{"gpt-6.3-astra"}, 38))
		require.Len(t, e.run(), want, "%d 分钟", minutes)
	}
}

// 同一批请求先后在两个渠道失败，只推一条。
func TestIncidentMergesSameRequestsAcrossChannels(t *testing.T) {
	f := newIncidentFixture()
	for _, id := range []int64{85, 99} {
		f.fail(id, 38, "glm-5.3", 0, 6, 10, 10, 503, "Service temporarily unavailable")
	}
	e := testIncidentEngine(f,
		testIncidentChannel(85, "渠道乙 GLM", "vendor-b", 1, []string{"glm-5.3"}, 38),
		testIncidentChannel(99, "渠道丙 GLM", "vendor-c", 1, []string{"glm-5.3"}, 38))
	drafts := e.run()
	require.Len(t, drafts, 1)
	require.Contains(t, draftText(drafts[0]), "同时出问题的还有：#99 渠道丙 GLM")
	require.True(t, e.incidents[channelKey{99, "GLM"}].Pushed)
}

func TestIncidentReminderBacksOff(t *testing.T) {
	key := channelKey{61, "DeepSeek"}
	start := time.Date(2026, 12, 19, 15, 0, 0, 0, time.UTC)
	inc := &channelIncident{Key: key, OpenedAt: start, LastPushAt: start, Pushed: true, Level: 24, Cause: incidentCauseServer, Told: []incidentCause{incidentCauseServer}}
	e := &incidentEngine{}
	due := func(after time.Duration, visible int, cause incidentCause) bool {
		e.now = inc.LastPushAt.Add(after)
		return e.reminderDue(inc, channelState{Now: channelVerdict{Fail: true, Visible: visible}}, cause)
	}
	require.False(t, due(59*time.Minute, 30, incidentCauseServer))
	require.True(t, due(time.Hour, 30, incidentCauseServer))
	require.False(t, due(12*time.Hour, 5, incidentCauseServer), "客户已经基本不受影响")
	require.True(t, due(20*time.Minute, 80, incidentCauseServer), "报错多了三倍")
	require.True(t, due(10*time.Minute, 30, incidentCauseAuth), "出现了新的原因")
	inc.Reminders = 1
	require.False(t, due(3*time.Hour, 30, incidentCauseServer))
	require.True(t, due(4*time.Hour, 30, incidentCauseServer))
}

func TestIncidentRecoveryByTraffic(t *testing.T) {
	f := newIncidentFixture()
	f.ok(41, 38, "gpt-6.3-astra", 0, 35, 10, 2.5)
	ch := testIncidentChannel(41, "渠道甲", "vendor-a", 3, []string{"gpt-6.3-astra"}, 38)
	e := testIncidentEngine(f, ch)
	inc := &channelIncident{Key: channelKey{41, "GPT"}, OpenedAt: f.now.Add(-90 * time.Minute), LastBadAt: f.now.Add(-20 * time.Minute),
		Pushed: true, Priority: 1, Models: []string{"gpt-6.3-astra"}, Cause: incidentCauseServer, Visible: 120, CountedTo: f.now}
	e.incidents[inc.Key] = inc
	drafts := e.run()
	require.Len(t, drafts, 1)
	require.Contains(t, drafts[0].Title, "恢复了")
	require.Contains(t, draftText(drafts[0]), "出故障时它是 p1，现在是 p3，可以调回 p1")
	require.False(t, inc.ClosedAt.IsZero())
}

// 已经调走、没有流量的渠道：要连测两次都通才说恢复；其他模型正常不算。
func TestIncidentRecoveryWithoutTrafficNeedsTwoProbes(t *testing.T) {
	f := newIncidentFixture()
	f.ok(82, 38, "gpt-6.3-astra", 0, 35, 10, 2.5)
	ch := testIncidentChannel(82, "渠道戊", "vendor-e", 1, []string{"gpt-6.3-astra"}, 38) // gpt-6.1-sol 已被去掉
	inc := &channelIncident{Key: channelKey{82, "GPT"}, OpenedAt: f.now.Add(-time.Hour), LastBadAt: f.now.Add(-25 * time.Minute),
		Pushed: true, Listed: true, Priority: 1, Models: []string{"gpt-6.1-sol"}, Cause: incidentCauseNoModel, CountedTo: f.now}
	result := incidentProbeResult{Supported: true, Error: "HTTP 404"}
	probes := 0
	step := func(at time.Time) []securityAlertDraft {
		e := testIncidentEngine(f, ch)
		e.now, e.incidents[inc.Key] = at, inc
		e.probe = func(list []incidentProbe) map[incidentProbe]incidentProbeResult {
			probes += len(list)
			return map[incidentProbe]incidentProbeResult{list[0]: result}
		}
		return e.run()
	}
	require.Empty(t, step(f.now))
	require.Empty(t, step(f.now.Add(time.Minute)))
	require.Equal(t, 1, probes, "10 分钟内不重复测")
	result = incidentProbeResult{Supported: true, OK: true, Seconds: 2.1}
	require.Empty(t, step(f.now.Add(10*time.Minute)))
	drafts := step(f.now.Add(20 * time.Minute))
	require.Len(t, drafts, 1)
	require.Contains(t, draftText(drafts[0]), "连测 2 次都正常")
	require.Contains(t, draftText(drafts[0]), "把 gpt-6.1-sol 加回 #82 的模型列表")
}

func TestIncidentPausedChannelIsNotRepushed(t *testing.T) {
	f := newIncidentFixture()
	f.fail(41, 38, "gpt-6.3-astra", 0, 6, 10, 10, 503, "Service temporarily unavailable")
	ch := testIncidentChannel(41, "渠道甲", "vendor-a", 1, []string{"gpt-6.3-astra"}, 38)
	ch.Enabled = false
	require.Empty(t, testIncidentEngine(f, ch).run())
}

func TestIncidentEgressLossSaysRedeploy(t *testing.T) {
	f := newIncidentFixture()
	e := testIncidentEngine(f)
	e.losses = []egressLoss{{Instance: "a", IP: "203.0.113.240", LossPercent: 0.03}, {Instance: "b", IP: "203.0.113.242", LossPercent: 4.1, BadMinutes: 4}}
	require.Empty(t, e.run(), "满 5 分钟才算")
	e.losses[1].BadMinutes = 5
	drafts := e.run()
	require.Len(t, drafts, 1)
	require.Contains(t, drafts[0].Title, "出口丢包")
	require.Contains(t, draftText(drafts[0]), "203.0.113.242 丢包 4.1%")
	require.Contains(t, draftText(drafts[0]), "重新部署一次")

	// 换了出口：10 分钟没问题就收尾。
	e.losses, e.drafts, e.order = e.losses[:1], nil, nil
	e.now = f.now.Add(10 * time.Minute)
	drafts = e.run()
	require.Len(t, drafts, 1)
	require.Contains(t, drafts[0].Title, "恢复了")
	require.True(t, e.incidents[egressIncidentKey].Archived)
}

func TestIncidentSlowEverywhereWithoutLossDoesNotBlameChannels(t *testing.T) {
	f := newIncidentFixture()
	var channels []*incidentChannel
	for i, model := range []string{"gpt-6.3-astra", "claude-opus-5-5", "deepseek-v4.1-flash"} {
		id := int64(i + 1)
		f.usual(id, incidentModelFamily(model), 2.5)
		f.ok(id, 38, model, 0, 20, 10, 20)
		channels = append(channels, testIncidentChannel(id, model, model, 1, []string{model}, 38))
	}
	drafts := testIncidentEngine(f, channels...).run()
	require.Len(t, drafts, 1, "只有一条，不逐个怪渠道")
	require.Contains(t, drafts[0].Title, "多家上游同时变慢")
	require.Contains(t, draftText(drafts[0]), "没有丢包")
}

// 线上遇到过：#33 大半失败，#25 只有 3% 报错。#25 照样能接，但要写明它自己也有报错。
func TestIncidentLowErrorChannelCanTakeOver(t *testing.T) {
	f := newIncidentFixture()
	f.ok(25, 92, "gpt-6-luna", 0, 35, 300, 2)
	f.fail(25, 92, "gpt-6-luna", 0, 20, 10, 10, 502, "Upstream HTTP/2 stream failed")
	f.ok(33, 92, "gpt-6-luna", 0, 35, 20, 2)
	f.fail(33, 92, "gpt-6-luna", 0, 6, 40, 10, 503, "Service temporarily unavailable")
	e := testIncidentEngine(f,
		testIncidentChannel(33, "示例渠道甲", "vendor-f", 1, []string{"gpt-6-luna"}, 92),
		testIncidentChannel(25, "示例渠道乙", "vendor-g", 2, []string{"gpt-6-luna"}, 92))
	var text string
	for _, d := range e.run() {
		if strings.HasPrefix(d.Title, "#33") {
			text = draftText(d)
		}
	}
	require.Contains(t, text, "把 #33 从 p1 调到 p3")
	require.Contains(t, text, "接手：#25 示例渠道乙（p2，近半小时首字")
	require.Contains(t, text, "自己也有 2% 报错")
}

// 能接的渠道自己也坏着：要说清楚是谁，不能说「没有渠道支持」。
func TestIncidentNamesSickPeers(t *testing.T) {
	f := newIncidentFixture()
	f.fail(41, 38, "gpt-6.3-astra", 0, 6, 10, 10, 503, "Service temporarily unavailable")
	f.fail(58, 38, "gpt-6.3-astra", 0, 6, 10, 0, 429, "Upstream rate limit exceeded")
	e := testIncidentEngine(f,
		testIncidentChannel(41, "渠道甲", "vendor-a", 1, []string{"gpt-6.3-astra"}, 38),
		testIncidentChannel(58, "渠道乙", "vendor-b", 2, []string{"gpt-6.3-astra"}, 38))
	drafts := e.run()
	require.NotEmpty(t, drafts)
	require.Contains(t, drafts[0].Lines[1], "能接的 #58 渠道乙 自己也在出问题")
}

// 上游报错换了种说法，建议也不改口：先说了调优先级，就一直说调优先级。
func TestIncidentAdviceStaysConsistent(t *testing.T) {
	f := newIncidentFixture()
	f.ok(41, 38, "gpt-6.1-sol", 0, 35, 20, 2.5)
	f.fail(41, 38, "gpt-6.3-astra", 0, 6, 10, 8, 503, "Service temporarily unavailable")
	f.ok(58, 38, "gpt-6.3-astra", 0, 35, 10, 2.5)
	run := func(lowered bool) string {
		e := testIncidentEngine(f,
			testIncidentChannel(41, "渠道甲", "vendor-a", 1, []string{"gpt-6.3-astra", "gpt-6.1-sol"}, 38),
			testIncidentChannel(58, "渠道乙", "vendor-b", 2, []string{"gpt-6.3-astra"}, 38))
		if lowered {
			e.incidents[channelKey{41, "GPT"}] = &channelIncident{Key: channelKey{41, "GPT"}, OpenedAt: f.now.Add(-2 * time.Hour), LastBadAt: f.now,
				LastPushAt: f.now.Add(-2 * time.Hour), Pushed: true, Lowered: true, Priority: 1, Models: []string{"gpt-6.3-astra"},
				Cause: incidentCauseLimit, Told: []incidentCause{incidentCauseLimit}, CountedTo: f.now}
		}
		drafts := e.run()
		require.Len(t, drafts, 1)
		return drafts[0].Lines[1]
	}
	require.Contains(t, run(false), "先去掉 gpt-6.3-astra")
	require.Contains(t, run(true), "把 #41 从 p1 调到 p3")
}

// 上游卡住但几乎不报错：要当成「变慢」推送，并建议调走。
func TestIncidentPushesStalledChannel(t *testing.T) {
	const model = "deepseek-v4.1-flash"
	f := newIncidentFixture()
	f.data.baseline[channelKey{35, "DeepSeek"}] = ttftHistogram{N: 1000, Blind: 1000, Stalled: 6}
	f.blind(35, 38, model, 0, 11, 12, 11)
	f.blind(35, 38, model, 12, 35, 12, 0)
	f.ok(61, 38, model, 0, 35, 10, 2.5)
	e := testIncidentEngine(f,
		testIncidentChannel(35, "渠道甲", "vendor-a", 1, []string{model}, 38),
		testIncidentChannel(61, "渠道乙", "vendor-b", 2, []string{model}, 38))
	drafts := e.run()
	require.Len(t, drafts, 1)
	require.Equal(t, "#35 渠道甲 变慢（DeepSeek）", drafts[0].Title)
	text := draftText(drafts[0])
	require.Contains(t, drafts[0].Lines[0], "现象：近 5 分钟 60 次非流式或一直没出字的请求，有 55 次多等了 30 秒以上")
	require.NotContains(t, text, "首字 0.0 秒", "没有首字样本时不写首字")
	require.Contains(t, drafts[0].Lines[1], "把 #35 从 p1 调到 p3")
	require.Contains(t, text, "接手：#61 渠道乙")
}
