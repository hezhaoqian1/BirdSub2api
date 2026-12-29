package service

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
)

// 渠道故障的生命周期、该不该推送、怎么调优先级（纯逻辑：查库和测试请求由调用方注入）。
// 判定规则见 channel_incident_rules.go。

const (
	securityAlertKindChannelIncident = "channel_incident"

	incidentCauseSlow incidentCause = "slow"
	incidentCauseFull incidentCause = "full" // 号满了：被限流，但接到的请求都正常

	incidentReopenWindow    = 60 * time.Minute // 恢复后这段时间内又坏，算同一次故障
	incidentVendorMerge     = 10 * time.Minute // 同一家上游这段时间内只推一条
	incidentRecoveryMinimum = 30 * time.Minute // 短于这个时长、又没调过优先级的故障，恢复时不打扰

	incidentReminderVisible   = 20 // 再次提醒的前提：近 5 分钟仍有这么多客户看到报错
	incidentReminderCauseGap  = 10 * time.Minute
	incidentReminderWorseGap  = 20 * time.Minute
	incidentReminderWorseBase = 60

	incidentVerifiedStreams = 10
	incidentProbeOKSeconds  = 10.0
	incidentProbesPerAlert  = 3
	incidentProbesPerRun    = 8
	incidentAdviceModels    = 4
	// incidentWorthSwitching 能切走的流量不到这个比例时，不建议动优先级。
	incidentWorthSwitching = 0.3
	// incidentQuietFailMinutes 客户没看到报错（都自动切走了）的失败，持续这么久才推。
	incidentQuietFailMinutes = 10

	incidentRecheckEvery     = 10 * time.Minute // 没流量的坏渠道，隔这么久测一次
	incidentRecheckSlowEvery = 30 * time.Minute // 坏了 2 小时以后
	incidentRecheckGiveUp    = 24 * time.Hour
	incidentRecheckPasses    = 2
	// incidentRecoveredRequests 坏掉的模型至少成功这么多次，才算「有真实流量证明它好了」。
	incidentRecoveredRequests = 5

	incidentLossPercent = 1.0 // TCP 重传率，正常线路在 0.1% 以下
	incidentLossMinutes = 5
)

// incidentReminderAfter 第几次「还没好」提醒，距上次推送至少多久。
var incidentReminderAfter = [...]time.Duration{time.Hour, 4 * time.Hour, 12 * time.Hour}

// incidentChannel 引擎需要的渠道信息。
type incidentChannel struct {
	ID        int64
	Name      string
	Platform  string
	Vendor    string
	Priority  int
	Groups    []int64
	Enabled   bool // 没有被停用、暂停
	Available bool // 现在能接新请求（没有在冷却、限流中）
	Models    int  // 模型列表里有几个；0 表示没配列表，放行所有模型
	Supports  func(model string) bool
}

func (c *incidentChannel) label() string { return channelAccountLabel(c.ID, c.Name) }

func (c *incidentChannel) inGroup(id int64) bool {
	for _, g := range c.Groups {
		if g == id {
			return true
		}
	}
	return false
}

func (c *incidentChannel) supportsAll(models []string) bool {
	for _, m := range models {
		if c.Supports != nil && !c.Supports(m) {
			return false
		}
	}
	return true
}

type incidentGroup struct {
	Name     string
	Platform string
}

// channelIncident 一次故障。json 部分存在 channel_incidents.state 里。
type channelIncident struct {
	Key       channelKey `json:"-"`
	OpenedAt  time.Time  `json:"-"`
	LastBadAt time.Time  `json:"-"`
	ClosedAt  time.Time  `json:"-"` // 零值表示还没恢复
	Archived  bool       `json:"-"`

	Cause    incidentCause `json:"cause"`
	Models   []string      `json:"models,omitempty"`
	Priority int           `json:"priority"` // 出故障时的优先级，恢复时提示调回
	Listed   bool          `json:"listed"`   // 出故障时渠道的模型列表里有这些模型；后来没有了，说明是人去掉的
	Visible  int           `json:"visible"`  // 累计客户看到的报错

	Pushed         bool      `json:"pushed,omitempty"`
	Muted          bool      `json:"muted,omitempty"` // 变慢但已经排在别人后面，只进日报
	RecoveryPushed bool      `json:"recovery_pushed,omitempty"`
	LastPushAt     time.Time `json:"last_push_at,omitzero"`
	Level          int       `json:"level,omitempty"` // 推送时近 5 分钟客户看到的报错数，取最高的一次
	Reminders      int       `json:"reminders,omitempty"`
	// Told 已经告诉过的原因。同一次故障里原因常常来回变（限流、超时、5xx），只有出现新的原因才值得再说。
	Told    []incidentCause `json:"told,omitempty"`
	Lowered bool            `json:"lowered,omitempty"` // 建议过调低优先级；同一次故障里不再改口说去掉模型

	ProbePasses int       `json:"probe_passes,omitempty"`
	NextProbeAt time.Time `json:"next_probe_at,omitzero"`
	CountedTo   time.Time `json:"counted_to,omitzero"`

	Measured bool `json:"measured,omitempty"` // 出口故障：实际量到了丢包
}

func (i *channelIncident) open() bool { return i != nil && !i.Archived && i.ClosedAt.IsZero() }

func (i *channelIncident) told(cause incidentCause) bool {
	for _, c := range i.Told {
		if c == cause {
			return true
		}
	}
	return false
}

// incidentProbe 用这个渠道自己的 Key 直接发一次测试请求。
type incidentProbe struct {
	AccountID int64
	Model     string
}

type incidentProbeResult struct {
	Supported bool // 这种渠道能不能自动测
	OK        bool
	Seconds   float64
	Error     string
}

func (r incidentProbeResult) usable() bool {
	return r.Supported && r.OK && r.Seconds <= incidentProbeOKSeconds
}

func (r incidentProbeResult) text() string {
	switch {
	case !r.OK:
		return "刚测过，不通：" + r.Error
	case r.Seconds > incidentProbeOKSeconds:
		return fmt.Sprintf("刚测过，太慢（%.1f 秒）", r.Seconds)
	default:
		return fmt.Sprintf("刚测过，%.1f 秒", r.Seconds)
	}
}

// egressLoss 一台网关实例量到的出口丢包。
type egressLoss struct {
	Instance    string
	IP          string
	LossPercent float64
	BadMinutes  int // 连续多少分钟超过 incidentLossPercent
}

type incidentEngine struct {
	now       time.Time
	data      *channelHealthData
	channels  map[int64]*incidentChannel
	groups    map[int64]incidentGroup
	incidents map[channelKey]*channelIncident
	losses    []egressLoss
	lossKnown bool // 有没有拿到最近的丢包数据

	// probe 并行执行一批测试请求；为 nil 时按「不能自动测」处理。
	probe func([]incidentProbe) map[incidentProbe]incidentProbeResult
	// customers 受影响客户的一行说明；为 nil 或返回空串时不写这行。
	customers func(channelKey) string

	states map[channelKey]channelState
	order  []channelKey
	probed map[incidentProbe]incidentProbeResult
	drafts []securityAlertDraft
}

// egressIncidentKey 我们自己出口的故障和渠道故障存在同一张表里。
var egressIncidentKey = channelKey{AccountID: 0, Family: "egress"}

func (e *incidentEngine) run() []securityAlertDraft {
	e.states = map[channelKey]channelState{}
	e.probed = map[incidentProbe]incidentProbeResult{}
	for _, st := range e.data.states() {
		e.states[st.Key] = st
		e.order = append(e.order, st.Key)
	}
	for key := range e.incidents {
		if _, ok := e.states[key]; !ok && key != egressIncidentKey {
			e.states[key] = channelState{Key: key, CalmFor: incidentCalmMinutes}
			e.order = append(e.order, key)
		}
	}
	// 客户看到报错多的排前面：同一家上游合并成一条时，以影响最大的那个为主。
	sort.SliceStable(e.order, func(i, j int) bool {
		a, b := e.states[e.order[i]], e.states[e.order[j]]
		if a.Now.Visible != b.Now.Visible {
			return a.Now.Visible > b.Now.Visible
		}
		if a.Key.AccountID != b.Key.AccountID {
			return a.Key.AccountID < b.Key.AccountID
		}
		return a.Key.Family < b.Key.Family
	})

	e.runEgress()
	var pushes, recoveries []*channelIncident
	for _, key := range e.order {
		push, recovered := e.advance(e.states[key])
		if push != nil {
			pushes = append(pushes, push)
		}
		if recovered != nil {
			recoveries = append(recoveries, recovered)
		}
	}
	e.runProbes(pushes, recoveries)
	for _, inc := range recoveries {
		e.finishRecovery(inc)
	}
	e.renderPushes(pushes)
	return e.drafts
}

func (e *incidentEngine) emit(sev SecurityAlertSeverity, title string, lines []string) {
	e.drafts = append(e.drafts, securityAlertDraft{
		Kind: securityAlertKindChannelIncident, Severity: sev, Title: title, Lines: lines,
	})
}

// ---- 我们自己的出口 ----

func (e *incidentEngine) vendorOf(id int64) string {
	if ch := e.channels[id]; ch != nil {
		return ch.Vendor
	}
	return ""
}

func (e *incidentEngine) runEgress() {
	inc := e.incidents[egressIncidentKey]
	var bad []egressLoss
	for _, l := range e.losses {
		if l.BadMinutes >= incidentLossMinutes {
			bad = append(bad, l)
		}
	}
	suspect, slow := true, []channelKey(nil)
	for back := 0; back < incidentEgressConfirmMinutes && suspect; back++ {
		ok, keys := e.data.egressSuspect(back, e.vendorOf)
		if suspect = ok; back == 0 {
			slow = keys
		}
	}
	active := len(bad) > 0 || suspect

	if inc != nil && inc.ClosedAt.IsZero() {
		if active || e.mildVendors() >= 2 {
			inc.LastBadAt = e.now
		}
		if e.now.Sub(inc.LastBadAt) >= incidentEgressCalmMinutes*time.Minute {
			inc.ClosedAt, inc.Archived = e.now, true
			e.emit(SecurityAlertInfo, "我们自己的出口恢复了", []string{
				"持续约 " + formatAlertDuration(inc.LastBadAt.Sub(inc.OpenedAt)) + "，各家首字已回到平时水平。",
			})
			return
		}
		// 先看到一起变慢、后来才量到丢包：结论变了，要补一条。
		if len(bad) > 0 && !inc.Measured {
			inc.Measured, inc.LastPushAt = true, e.now
			e.pushEgress(bad, slow)
		}
		return
	}
	if !active {
		return
	}
	e.incidents[egressIncidentKey] = &channelIncident{
		Key: egressIncidentKey, OpenedAt: e.now, LastBadAt: e.now, LastPushAt: e.now,
		Cause: incidentCauseConn, Pushed: true, Measured: len(bad) > 0,
	}
	e.pushEgress(bad, slow)
}

func (e *incidentEngine) mildVendors() int {
	vendors := map[string]bool{}
	for _, key := range e.order {
		if v := e.vendorOf(key.AccountID); v != "" && e.states[key].Now.Mild {
			vendors[v] = true
		}
	}
	return len(vendors)
}

func (e *incidentEngine) pushEgress(bad []egressLoss, slow []channelKey) {
	var lines []string
	if len(bad) > 0 {
		for _, l := range bad {
			ip := l.IP
			if ip == "" {
				ip = "未知"
			}
			lines = append(lines, fmt.Sprintf("现象：服务器出口 %s 丢包 %.1f%%（正常在 0.1%% 以下）", ip, l.LossPercent))
		}
	} else {
		lines = append(lines, "现象：互不相干的几家上游同时变慢，没有一家大流量的渠道是正常的")
	}
	sort.SliceStable(slow, func(i, j int) bool {
		a, b := e.states[slow[i]].Now, e.states[slow[j]].Now
		return a.P50*b.BaseP50 > b.P50*a.BaseP50
	})
	for i, key := range slow {
		if ch := e.channels[key.AccountID]; ch != nil && i < 4 {
			v := e.states[key].Now
			lines = append(lines, fmt.Sprintf("· %s：首字 %.1f 秒 → %.1f 秒", ch.label(), v.BaseP50, v.P50))
		}
	}
	if len(bad) > 0 {
		e.emit(SecurityAlertCritical, "我们自己的服务器出口丢包，别调优先级", append(lines,
			"建议：把当前版本重新部署一次（约 35 秒），会换一个出口",
			"不要做：调优先级、停渠道，切到哪家都一样慢"))
		return
	}
	why := "量过服务器出口，没有丢包，原因还不确定，先不要重新部署"
	if !e.lossKnown {
		why = "没有出口丢包的数据，原因还不确定"
	}
	e.emit(SecurityAlertCritical, "多家上游同时变慢，像是我们自己的网络，先别调优先级", append(lines, why,
		"建议：先等 10 分钟，好了会再通知；一直不好再重新部署一次试试"))
}

// ---- 单个渠道 ----

// advance 推进一个渠道的状态，返回这一分钟要推的故障和要宣布恢复的故障。
func (e *incidentEngine) advance(st channelState) (push, recovered *channelIncident) {
	inc := e.incidents[st.Key]
	ch := e.channels[st.Key.AccountID]
	if ch == nil {
		if inc != nil {
			inc.Archived = true
		}
		return nil, nil
	}
	ignoreSlow := e.incidents[egressIncidentKey].open()
	// 已经暂停或停用的渠道不再接请求，窗口里剩下的是暂停前的失败。
	bad := ch.Enabled && (st.Now.Fail || (st.Now.Slow && !ignoreSlow))

	if inc != nil {
		e.countVisible(inc)
		if bad {
			inc.LastBadAt = e.now
			if !inc.ClosedAt.IsZero() && st.confirmed(ignoreSlow) {
				inc.ClosedAt = time.Time{}
			}
			inc.ProbePasses = 0
		} else if inc.ClosedAt.IsZero() {
			if e.recoveryReady(inc, st) {
				return nil, inc
			}
		} else if e.now.Sub(inc.ClosedAt) >= incidentReopenWindow {
			inc.Archived = true
		}
	}
	if !bad || !st.confirmed(ignoreSlow) {
		return nil, nil
	}

	cause := incidentCauseSlow
	if st.Now.Fail {
		cause = st.Now.Cause
		if st.Now.full() {
			cause = incidentCauseFull
		}
	}
	groups, _, share := e.data.impact(st.Key)
	hurts := st.Now.hurts(groups, share)
	if inc == nil || inc.Archived {
		inc = &channelIncident{Key: st.Key, OpenedAt: e.now, LastBadAt: e.now, Priority: ch.Priority}
		e.incidents[st.Key] = inc
		e.countVisible(inc)
	}
	defer func() {
		if push == nil && !inc.Pushed {
			inc.Cause, inc.Models = cause, e.badModels(st)
		}
	}()
	if !inc.Pushed {
		// 客户没受影响的失败多半几分钟就过去了，等久一点再说。
		if st.Now.Fail && st.Now.Visible < incidentHurtVisible && st.FailFor < incidentQuietFailMinutes &&
			(ignoreSlow || st.SlowFor < incidentSlowConfirmMinutes) {
			return nil, nil
		}
		if !hurts || (inc.Muted && !st.Now.Fail) {
			return nil, nil
		}
		inc.Cause, inc.Models = cause, e.badModels(st)
		if e.justCovered(inc, groups, incidentVendorMerge) {
			return nil, nil
		}
		return inc, nil
	}
	if !e.reminderDue(inc, st, cause) {
		return nil, nil
	}
	inc.Cause, inc.Models = cause, e.badModels(st)
	if inc.told(cause) && e.justCovered(inc, groups, incidentReminderAfter[0]) {
		return nil, nil // 一小时内已经从另一个渠道的角度提醒过同一件事
	}
	return inc, nil
}

func (e *incidentEngine) countVisible(inc *channelIncident) {
	minutes := incidentWindowMinutes
	if !inc.CountedTo.IsZero() {
		minutes = min(int(e.data.end.Sub(inc.CountedTo)/time.Minute), incidentLookbackMinutes)
	}
	if minutes > 0 {
		inc.Visible += e.data.tally(inc.Key, 0, minutes).visible
		inc.CountedTo = e.data.end
	}
}

func (e *incidentEngine) badModels(st channelState) []string {
	if st.Now.Fail {
		return st.Now.FailModels
	}
	return dominantModels(e.data.sum(st.Key, 0, incidentStatsMinutes).okModel)
}

// justCovered 刚推过的消息已经包含了这个问题：同一家上游，或者同一批请求（同分组、同模型）换到
// 另一个渠道也失败了。只是压后，过了合并窗口还没好就会单独推。
func (e *incidentEngine) justCovered(inc *channelIncident, groups []int64, within time.Duration) bool {
	for _, other := range e.incidents {
		if other == inc || other.LastPushAt.IsZero() || e.now.Sub(other.LastPushAt) >= within {
			continue
		}
		if e.related(inc, other, groups) {
			return true
		}
	}
	return false
}

func (e *incidentEngine) related(a, b *channelIncident, groupsOfA []int64) bool {
	ca, cb := e.channels[a.Key.AccountID], e.channels[b.Key.AccountID]
	if ca == nil || cb == nil || (a.Cause == incidentCauseFull) != (b.Cause == incidentCauseFull) {
		return false // 「号满了」和真的出错要做的事正好相反，不能并成一条
	}
	if ca.Vendor != "" && ca.Vendor == cb.Vendor {
		return true
	}
	if a.Key.Family != b.Key.Family || len(groupsOfA) == 0 || !cb.inGroup(groupsOfA[0]) || len(a.Models) == 0 {
		return false
	}
	for _, m := range b.Models {
		if m == a.Models[0] {
			return true
		}
	}
	return false
}

func (e *incidentEngine) reminderDue(inc *channelIncident, st channelState, cause incidentCause) bool {
	if !st.Now.Fail || st.Now.Visible < incidentReminderVisible {
		return false
	}
	since := e.now.Sub(inc.LastPushAt)
	switch {
	case !inc.told(cause) && since >= incidentReminderCauseGap:
		return true
	case st.Now.Visible >= max(incidentReminderWorseBase, 3*inc.Level) && since >= incidentReminderWorseGap:
		return true
	default:
		return since >= incidentReminderAfter[min(inc.Reminders, len(incidentReminderAfter)-1)]
	}
}

// ---- 恢复 ----

// recoveryReady 有流量的看流量；已经调走、暂停而没流量的，要用测试请求证明它好了。
func (e *incidentEngine) recoveryReady(inc *channelIncident, st channelState) bool {
	if e.now.Sub(inc.LastBadAt) < incidentCalmMinutes*time.Minute {
		return false
	}
	if e.recentOK(inc) >= incidentRecoveredRequests {
		return true
	}
	if !inc.Pushed || e.now.Sub(inc.LastBadAt) >= incidentRecheckGiveUp {
		// 没推过的不值得花请求去测；一天都没好的不再测，下次有流量再说。
		inc.ClosedAt, inc.Archived = e.now, true
		return false
	}
	return !e.now.Before(inc.NextProbeAt)
}

// recentOK 坏掉的那几个模型最近 20 分钟成功了多少次。渠道的其他模型一直正常，不能算它恢复了。
func (e *incidentEngine) recentOK(inc *channelIncident) int {
	w := e.data.sum(inc.Key, 0, incidentCalmMinutes)
	if len(inc.Models) == 0 {
		return w.requests
	}
	n := 0
	for _, m := range inc.Models {
		n += w.okModel[m]
	}
	return n
}

func (e *incidentEngine) finishRecovery(inc *channelIncident) {
	ch := e.channels[inc.Key.AccountID]
	how := "最近 20 分钟的真实请求正常"
	if e.recentOK(inc) < incidentRecoveredRequests {
		res := e.probed[incidentProbe{inc.Key.AccountID, e.probeModel(inc)}]
		if !res.Supported {
			inc.ClosedAt, inc.Archived = e.now, true
			return
		}
		every := incidentRecheckEvery
		if e.now.Sub(inc.LastBadAt) >= 2*time.Hour {
			every = incidentRecheckSlowEvery
		}
		inc.NextProbeAt = e.now.Add(every - 30*time.Second)
		if !res.usable() {
			inc.ProbePasses = 0
			return
		}
		if inc.ProbePasses++; inc.ProbePasses < incidentRecheckPasses {
			return
		}
		how = fmt.Sprintf("现在没有客户请求走它，我们用 %s 连测 %d 次都正常（%.1f 秒）", e.probeModel(inc), incidentRecheckPasses, res.Seconds)
	}
	inc.ClosedAt, inc.ProbePasses = e.now, 0
	lasted := inc.LastBadAt.Sub(inc.OpenedAt)
	moved := ch.Priority != inc.Priority
	removed := inc.Listed && !ch.supportsAll(inc.Models)
	if !inc.Pushed || inc.RecoveryPushed || (!moved && inc.Cause == incidentCauseFull) || (!moved && !removed && ch.Enabled && lasted < incidentRecoveryMinimum) {
		return
	}
	inc.RecoveryPushed = true
	lines := []string{"坏了约 " + formatAlertDuration(lasted) + "，" + how}
	if inc.Visible > 0 {
		lines = append(lines, fmt.Sprintf("期间客户看到报错 %d 次", inc.Visible))
	}
	switch {
	case !ch.Enabled:
		lines = append(lines, "建议：它现在是暂停或停用状态，要用的话可以重新打开")
	case removed:
		lines = append(lines, fmt.Sprintf("建议：可以把 %s 加回 #%d 的模型列表", modelList(inc.Models), ch.ID))
	case moved:
		lines = append(lines, fmt.Sprintf("建议：出故障时它是 p%d，现在是 p%d，可以调回 p%d", inc.Priority, ch.Priority, inc.Priority))
	default:
		lines = append(lines, "不用做什么")
	}
	e.emit(SecurityAlertInfo, fmt.Sprintf("%s 恢复了（%s）", ch.label(), inc.Key.Family), lines)
}

func (e *incidentEngine) probeModel(inc *channelIncident) string {
	if len(inc.Models) > 0 {
		return inc.Models[0]
	}
	return ""
}

// ---- 谁来接手 ----

// troubled 这个渠道自己在这个模型上是不是也有问题。full 表示只是号满了：接不了更多，但也不该往后调。
func (e *incidentEngine) troubled(id int64, family, model string) (bad, full bool) {
	key := channelKey{id, family}
	v := e.states[key].Now
	hit := func(models []string) bool {
		for _, m := range models {
			if m == model {
				return true
			}
		}
		return len(models) == 0 || model == ""
	}
	if _, few := e.lowFailShare(key, model); few && !v.Slow && (!v.Fail || v.Many) {
		if inc := e.incidents[key]; !inc.open() || (inc.Cause != incidentCauseSlow && inc.Cause != incidentCauseFull) {
			return false, false // 只是少量报错，比已经坏掉的强，接手时会注明
		}
	}
	if inc := e.incidents[key]; inc.open() && (inc.Cause == incidentCauseSlow || inc.Cause == incidentCauseFull || hit(inc.Models)) {
		return true, inc.Cause == incidentCauseFull
	}
	if v.Slow || (v.Fail && hit(v.FailModels)) {
		return true, v.full()
	}
	return false, false
}

// lowFailShare 近半小时这个模型的失败率；流量够大、失败率又低时 few 为 true。
func (e *incidentEngine) lowFailShare(key channelKey, model string) (share float64, few bool) {
	w := e.data.sum(key, 0, incidentStatsMinutes)
	ok, bad := w.okModel[model], w.badModel[model]
	if model == "" {
		ok, bad = w.requests, w.failures
	}
	if ok+bad < 100 {
		return 0, false
	}
	share = float64(bad) / float64(ok+bad)
	return share, share < incidentLowShare
}

// candidates 同分组里能接手某个模型的渠道，按优先级排，因为调走之后流量就是按这个顺序去的。
// paused 为 true 时改找被暂停、停用的渠道（测通了可以建议重新打开）。
func (e *incidentEngine) candidates(inc *channelIncident, model string, group int64, paused bool) []*incidentChannel {
	var out []*incidentChannel
	for id, ch := range e.channels {
		if id == inc.Key.AccountID || !ch.inGroup(group) || (model != "" && ch.Supports != nil && !ch.Supports(model)) {
			continue
		}
		if paused != !ch.Enabled || (!paused && !ch.Available) {
			continue
		}
		if bad, _ := e.troubled(id, inc.Key.Family, model); bad {
			continue
		}
		out = append(out, ch)
	}
	sortChannels(out)
	return out
}

func sortChannels(list []*incidentChannel) {
	sort.Slice(list, func(i, j int) bool {
		if list[i].Priority != list[j].Priority {
			return list[i].Priority < list[j].Priority
		}
		return list[i].ID < list[j].ID
	})
}

func (e *incidentEngine) recentTTFT(id int64, family string) (seconds float64, verified bool) {
	h := e.data.tally(channelKey{id, family}, 0, incidentStatsMinutes).ttft
	return h.quantile(0.5), h.N >= incidentVerifiedStreams
}

// adviceModels 逐个判断谁能接手的模型；太多时只看影响最大的几个。
func adviceModels(inc *channelIncident) []string {
	if len(inc.Models) == 0 {
		return []string{""}
	}
	return inc.Models[:min(len(inc.Models), incidentAdviceModels)]
}

func (e *incidentEngine) runProbes(pushes, recoveries []*channelIncident) {
	var want []incidentProbe
	seen := map[incidentProbe]bool{}
	add := func(p incidentProbe) bool {
		if p.Model == "" || seen[p] || len(want) >= incidentProbesPerRun {
			return false
		}
		seen[p] = true
		want = append(want, p)
		return true
	}
	for _, inc := range pushes {
		if inc.Cause == incidentCauseFull {
			continue
		}
		left := incidentProbesPerAlert
		groups, _, _ := e.data.impact(inc.Key)
		for _, m := range adviceModels(inc) {
			for _, g := range groups {
				ready := false
				for _, c := range e.candidates(inc, m, g, false) {
					if _, ready = e.recentTTFT(c.ID, inc.Key.Family); ready || left <= 0 {
						break // 流量会停在第一个能用的渠道上，后面的不用测
					}
					if add(incidentProbe{c.ID, m}) {
						left--
					}
				}
				if ready {
					continue
				}
				for _, c := range e.candidates(inc, m, g, true) {
					if left > 0 && add(incidentProbe{c.ID, m}) {
						left--
					}
				}
			}
		}
	}
	for _, inc := range recoveries {
		if e.recentOK(inc) < incidentRecoveredRequests {
			add(incidentProbe{inc.Key.AccountID, e.probeModel(inc)})
		}
	}
	if len(want) > 0 && e.probe != nil {
		e.probed = e.probe(want)
	}
}

// takeover 一个接手的渠道，和它能接的分组、模型。
type takeover struct {
	ch     *incidentChannel
	model  string // 用来描述它正不正常的模型
	groups map[int64]int
	models map[string]int
}

// takeoverPlan 调走之后各分组、各模型的流量会去哪。
type takeoverPlan struct {
	ok       map[int64]*takeover // 渠道 ID → 接手的渠道（真实流量或测试证明可用）
	unsure   []*takeover         // 只有没验证过的备用渠道
	paused   []*takeover         // 没人能接，但有个被暂停的渠道测通了
	blockers map[int64]string    // 排在接手渠道前面、自己也不能用的渠道 → 原因
	lost     map[string]int      // 没有渠道能接的模型
	saved    map[string]int      // 有渠道接的模型
	covered  float64             // 有接手渠道的流量占比
}

func (e *incidentEngine) plan(inc *channelIncident, groups []int64, counts map[int64]int) takeoverPlan {
	p := takeoverPlan{ok: map[int64]*takeover{}, blockers: map[int64]string{}, lost: map[string]int{}, saved: map[string]int{}}
	w := e.data.sum(inc.Key, 0, incidentStatsMinutes)
	total, covered := 0, 0
	for _, m := range adviceModels(inc) {
		weight := max(1, w.badModel[m])
		if inc.Cause == incidentCauseSlow {
			weight = max(1, w.okModel[m])
		}
		for _, g := range groups {
			total += weight * counts[g]
			found, unsure, blockers := e.firstUsable(inc, m, g)
			switch {
			case found != nil:
				covered += weight * counts[g]
				p.saved[m]++
				t := p.ok[found.ID]
				if t == nil {
					t = &takeover{ch: found, model: m, groups: map[int64]int{}, models: map[string]int{}}
					p.ok[found.ID] = t
				}
				t.groups[g] += counts[g]
				t.models[m]++
				for id, why := range blockers {
					p.blockers[id] = why
				}
			case unsure != nil:
				p.unsure = append(p.unsure, &takeover{ch: unsure, model: m, groups: map[int64]int{g: counts[g]}})
			default:
				p.lost[m]++
				for _, c := range e.candidates(inc, m, g, true) {
					if res := e.probed[incidentProbe{c.ID, m}]; res.usable() {
						p.paused = append(p.paused, &takeover{ch: c, model: m, groups: map[int64]int{g: counts[g]}})
						break
					}
				}
			}
		}
	}
	if total > 0 {
		p.covered = float64(covered) / float64(total)
	}
	return p
}

// firstUsable 按优先级找第一个证明可用的渠道；blockers 是排在它前面（或同级）却不能用的。
func (e *incidentEngine) firstUsable(inc *channelIncident, model string, group int64) (found, unsure *incidentChannel, blockers map[int64]string) {
	blockers = map[int64]string{}
	for _, c := range e.candidates(inc, model, group, false) {
		_, verified := e.recentTTFT(c.ID, inc.Key.Family)
		res, tested := e.probed[incidentProbe{c.ID, model}]
		if verified || (tested && res.usable()) {
			found = c
			break
		}
		if tested && res.Supported {
			blockers[c.ID] = res.text()
		} else if unsure == nil {
			unsure = c
		}
	}
	if found == nil {
		return nil, unsure, nil
	}
	for id, c := range e.channels {
		if id != inc.Key.AccountID && c.Enabled && c.Available && c.Priority <= found.Priority && c.inGroup(group) &&
			(c.Supports == nil || c.Supports(model)) {
			if bad, full := e.troubled(id, inc.Key.Family, model); bad && !full {
				blockers[id] = "自己也在出问题"
			}
		}
	}
	return found, nil, blockers
}

func (e *incidentEngine) healthText(id int64, family, model string) string {
	if res, ok := e.probed[incidentProbe{id, model}]; ok && res.Supported {
		return res.text()
	}
	if s, ok := e.recentTTFT(id, family); ok {
		text := fmt.Sprintf("近半小时首字 %.1f 秒", s)
		if share, _ := e.lowFailShare(channelKey{id, family}, model); share >= 0.01 {
			text += fmt.Sprintf("，自己也有 %.0f%% 报错", share*100)
		}
		return text
	}
	if n := e.data.tally(channelKey{id, family}, 0, incidentStatsMinutes).requests; n >= incidentVerifiedStreams {
		return fmt.Sprintf("近半小时正常处理了 %d 次", n)
	}
	return "近半小时没流量，没验证过"
}

// advise 给出「怎么调」。muted 表示它本来就排在别人后面，变慢也不用专门推送。
func (e *incidentEngine) advise(inc *channelIncident, st channelState, groups []int64, counts map[int64]int) (lines []string, muted bool) {
	ch := e.channels[inc.Key.AccountID]
	if inc.Cause == incidentCauseFull {
		return e.adviseFull(inc, groups, counts), false
	}
	p := e.plan(inc, groups, counts)
	if len(p.ok) == 0 && len(p.unsure) > 0 {
		c := p.unsure[0].ch
		return []string{fmt.Sprintf("建议：先别动。备用的 %s 近半小时没流量，也没法自动测；先在后台测一下，能用再把 #%d 调到 p%d",
			c.label(), ch.ID, max(ch.Priority, c.Priority+1))}, false
	}
	if p.covered < incidentWorthSwitching {
		lines = e.adviseNoTakeover(inc, p, groups)
		return append(lines, e.partialLine(p)...), false
	}

	target := 0
	for _, t := range p.ok {
		target = max(target, t.ch.Priority+1)
	}
	visible := st.Now.Visible >= incidentHurtVisible
	switch {
	case st.Now.Fail && !inc.Lowered && e.canDropModels(inc, ch):
		lines = append(lines, fmt.Sprintf("建议：从 #%d 的模型列表里先去掉 %s，好了再加回来；优先级不用动，其他模型不受影响", ch.ID, modelList(inc.Models)))
	case target > ch.Priority:
		inc.Lowered = true
		lines = append(lines, fmt.Sprintf("建议：把 #%d 从 p%d 调到 p%d", ch.ID, ch.Priority, target))
		if visible {
			lines[0] += "；老对话最多还会粘 1 小时，要马上切走就先暂停它"
		}
	case !st.Now.Fail:
		return nil, true
	case visible:
		lines = append(lines, fmt.Sprintf("建议：先暂停 #%d。它已经是 p%d、排在后面了，但老对话还粘在它上面，调优先级切不走", ch.ID, ch.Priority))
	default:
		lines = append(lines, fmt.Sprintf("建议：不用动。#%d 已经是 p%d、排在后面，失败的都自动切走了", ch.ID, ch.Priority))
	}
	lines = append(lines, e.takeoverLines(inc, p)...)
	if len(p.lost) > 0 {
		var lost []string
		for _, m := range topKeys(p.lost) {
			if p.saved[m] == 0 {
				lost = append(lost, m)
			}
		}
		line := fmt.Sprintf("· 约 %.0f%% 的流量能切走，剩下的没有别的渠道能接", p.covered*100)
		if len(lost) > 0 {
			line = fmt.Sprintf("· 约 %.0f%% 的流量能切走；%s 没有别的渠道有，要补渠道", p.covered*100, modelList(lost))
		}
		lines = append(lines, line)
	}
	return lines, false
}

// partialLine 只有一小部分流量切得走时，说清是哪些模型、哪些分组。
func (e *incidentEngine) partialLine(p takeoverPlan) []string {
	weight := map[int64]int{}
	for id, t := range p.ok {
		for _, n := range t.groups {
			weight[id] += n
		}
	}
	ids := topKeys(weight)
	if len(ids) == 0 {
		return nil
	}
	t := p.ok[ids[0]]
	what := "分组 " + joinGroupIDs(topKeys(t.groups))
	if models := topKeys(t.models); len(models) > 0 && models[0] != "" {
		what = modelList(models) + "（" + what + "）"
	}
	return []string{fmt.Sprintf("· 能切走的只有 %s，切到 %s，约占 %.0f%% 的流量", what, t.ch.label(), p.covered*100)}
}

// canDropModels 能不能只去掉坏掉的模型。列表删空等于放行所有模型，所以必须还剩别的。
func (e *incidentEngine) canDropModels(inc *channelIncident, ch *incidentChannel) bool {
	return modelSpecific(inc) && ch.Models > len(inc.Models) && (inc.Cause == incidentCauseNoModel || e.servesOthers(inc))
}

// modelSpecific 是不是某个模型自己的问题。限流、超时、连不上是整个渠道的事，去掉一个模型没有用。
func modelSpecific(inc *channelIncident) bool {
	switch inc.Cause {
	case incidentCauseNoModel:
		return true
	case incidentCauseAuth, incidentCauseServer:
		return len(inc.Models) == 1
	default:
		return false
	}
}

func (e *incidentEngine) adviseNoTakeover(inc *channelIncident, p takeoverPlan, groups []int64) []string {
	if len(p.paused) > 0 {
		t := p.paused[0]
		return []string{fmt.Sprintf("建议：重新打开 %s。它也在这个分组、有 %s，现在是暂停状态，%s",
			t.ch.label(), t.model, e.healthText(t.ch.ID, inc.Key.Family, t.model))}
	}
	contact := "联系上游"
	switch inc.Cause {
	case incidentCauseLimit:
		contact = "联系上游提高并发或限额"
	case incidentCauseAuth:
		contact = "检查这个渠道的 Key 和余额"
	}
	why := "分组里没有别的可用渠道支持 " + modelList(inc.Models)
	if sick := e.sickPeers(inc, groups); len(sick) > 0 {
		why = "能接的 " + strings.Join(sick, "、") + " 自己也在出问题"
	}
	lines := []string{fmt.Sprintf("建议：调优先级没用，%s。%s，或者给分组补一个渠道", why, contact)}
	if c := e.outsider(inc, groups); c != nil {
		lines = append(lines, fmt.Sprintf("· 可以考虑把 %s 加进这个分组：它有这个模型，%s（先看下成本和分组要求）",
			c.label(), e.healthText(c.ID, inc.Key.Family, e.probeModel(inc))))
	}
	return lines
}

// sickPeers 同分组里开着、也有这些模型，但自己正在出问题的渠道。
func (e *incidentEngine) sickPeers(inc *channelIncident, groups []int64) []string {
	found := map[int64]*incidentChannel{}
	for _, g := range groups {
		for id, c := range e.channels {
			if id == inc.Key.AccountID || !c.Enabled || !c.inGroup(g) || !c.supportsAll(inc.Models) {
				continue
			}
			if bad, _ := e.troubled(id, inc.Key.Family, adviceModels(inc)[0]); bad {
				found[id] = c
			}
		}
	}
	list := make([]*incidentChannel, 0, len(found))
	for _, c := range found {
		list = append(list, c)
	}
	sortChannels(list)
	var out []string
	for _, c := range list[:min(len(list), 2)] {
		out = append(out, c.label())
	}
	return out
}

func (e *incidentEngine) takeoverLines(inc *channelIncident, p takeoverPlan) []string {
	weight := map[int64]int{}
	for id, t := range p.ok {
		for _, n := range t.groups {
			weight[id] += n
		}
	}
	models := adviceModels(inc)
	var lines []string
	for i, id := range topKeys(weight) {
		if i == 3 {
			break
		}
		t := p.ok[id]
		line := fmt.Sprintf("· 接手：%s（p%d，%s）→ 分组 %s", t.ch.label(), t.ch.Priority,
			e.healthText(id, inc.Key.Family, t.model), joinGroupIDs(topKeys(t.groups)))
		if len(t.models) < len(models) && len(models) > 1 {
			line += "，只接 " + modelList(topKeys(t.models))
		}
		lines = append(lines, line)
	}
	var blockers []*incidentChannel
	for id := range p.blockers {
		if p.ok[id] == nil {
			blockers = append(blockers, e.channels[id])
		}
	}
	sortChannels(blockers)
	for i, c := range blockers {
		if i < 2 {
			lines = append(lines, fmt.Sprintf("· 注意：%s（p%d）排在前面但%s，要一起往后调", c.label(), c.Priority, p.blockers[c.ID]))
		}
	}
	return lines
}

func modelList(models []string) string {
	clean := make([]string, 0, len(models))
	for _, m := range models {
		clean = append(clean, sanitizeSecurityText(m, 40))
	}
	return joinLimited(clean, incidentAdviceModels)
}

// adviseFull 号满了：降它没有意义，要找一个排在后面的渠道提上来分担。
func (e *incidentEngine) adviseFull(inc *channelIncident, groups []int64, counts map[int64]int) []string {
	ch := e.channels[inc.Key.AccountID]
	cover := map[int64]int{}
	for _, m := range adviceModels(inc) {
		for _, g := range groups {
			for _, c := range e.candidates(inc, m, g, false) {
				if _, ok := e.recentTTFT(c.ID, inc.Key.Family); ok && c.Priority > ch.Priority {
					cover[c.ID] += counts[g]
				}
			}
		}
	}
	// 优先级本身就是「更想用谁」，先提排在下一位的；同级里选能分担最多的。
	var best *incidentChannel
	for _, id := range topKeys(cover) {
		if c := e.channels[id]; best == nil || c.Priority < best.Priority {
			best = c
		}
	}
	if best == nil {
		return []string{fmt.Sprintf("建议：不要降 #%d，多出来的请求已经自动切走。想让它们一次就成功，要再接一个渠道", ch.ID)}
	}
	return []string{fmt.Sprintf("建议：不要降 #%d，要加人分担：把 %s 从 p%d 提到 p%d（%s）",
		ch.ID, best.label(), best.Priority, ch.Priority, e.healthText(best.ID, inc.Key.Family, e.probeModel(inc)))}
}

// servesOthers 这个渠道近半小时还有不少其他模型的正常请求，不该为一个模型整个往后调。
func (e *incidentEngine) servesOthers(inc *channelIncident) bool {
	broken := map[string]bool{}
	for _, m := range inc.Models {
		broken[m] = true
	}
	ok := 0
	for key := range e.data.keys {
		if key.AccountID != inc.Key.AccountID {
			continue
		}
		for m, n := range e.data.sum(key, 0, incidentStatsMinutes).okModel {
			if !broken[m] {
				ok += n
			}
		}
	}
	return ok >= incidentVerifiedStreams
}

// outsider 不在这些分组里、但正在正常服务这些模型的渠道（同平台才能加进分组）。
func (e *incidentEngine) outsider(inc *channelIncident, groups []int64) *incidentChannel {
	if len(groups) == 0 || len(inc.Models) == 0 {
		return nil
	}
	var best *incidentChannel
	bestN := 0
	for id, c := range e.channels {
		key := channelKey{id, inc.Key.Family}
		if id == inc.Key.AccountID || !c.Enabled || !c.Available || c.inGroup(groups[0]) || !c.supportsAll(inc.Models) ||
			c.Platform != e.groups[groups[0]].Platform {
			continue
		}
		if bad, _ := e.troubled(id, inc.Key.Family, inc.Models[0]); bad {
			continue
		}
		n := math.MaxInt
		served := e.data.sum(key, 0, incidentStatsMinutes).okModel
		for _, m := range inc.Models {
			n = min(n, served[m])
		}
		if n >= incidentVerifiedStreams && (n > bestN || (n == bestN && best != nil && id < best.ID)) {
			best, bestN = c, n
		}
	}
	return best
}

func joinGroupIDs(ids []int64) string {
	parts := make([]string, 0, len(ids))
	for i, id := range ids {
		if i == 6 {
			parts = append(parts, fmt.Sprintf("等 %d 个", len(ids)))
			break
		}
		parts = append(parts, strconv.FormatInt(id, 10))
	}
	return strings.Join(parts, "、")
}

// ---- 写成消息 ----

func (e *incidentEngine) renderPushes(pushes []*channelIncident) {
	done := map[*channelIncident]bool{}
	for _, inc := range pushes {
		if done[inc] {
			continue
		}
		done[inc] = true
		st := e.states[inc.Key]
		groups, counts, _ := e.data.impact(inc.Key)
		advice, muted := e.advise(inc, st, groups, counts)
		if muted {
			inc.Muted = true
			continue
		}
		// 同一分钟里同一家上游、或同一批请求涉及的其他渠道并进这一条。
		var together []string
		for _, other := range pushes {
			if other == inc || done[other] || !e.related(inc, other, groups) {
				continue
			}
			done[other] = true
			e.markPushed(other)
			together = append(together, e.channels[other.Key.AccountID].label())
		}
		reminder := inc.Pushed
		e.emitIncident(inc, st, groups, advice, together, reminder)
		e.markPushed(inc)
	}
}

func (e *incidentEngine) markPushed(inc *channelIncident) {
	if inc.Pushed {
		inc.Reminders++
	}
	inc.Pushed, inc.Muted, inc.RecoveryPushed = true, false, false
	if ch := e.channels[inc.Key.AccountID]; ch != nil && ch.Models > 0 && ch.supportsAll(inc.Models) {
		inc.Listed = true
	}
	inc.LastPushAt, inc.Level = e.now, max(inc.Level, e.states[inc.Key].Now.Visible)
	if !inc.told(inc.Cause) {
		inc.Told = append(inc.Told, inc.Cause)
	}
}

func (e *incidentEngine) emitIncident(inc *channelIncident, st channelState, groups []int64, advice, together []string, reminder bool) {
	ch, v := e.channels[inc.Key.AccountID], st.Now
	what := "变慢"
	switch {
	case inc.Cause == incidentCauseFull:
		what = "号满了"
	case v.Fail && v.Visible >= incidentHurtVisible:
		what = "出错，客户受影响"
	case v.Fail && v.Visible > 0:
		what = "出错，大多已自动切走"
	case v.Fail:
		what = "出错，已自动切走"
	}
	switch {
	case reminder && inc.RecoveryPushed:
		what = "恢复后又" + what
	case reminder:
		what = "还没好，已经 " + formatAlertDuration(e.now.Sub(inc.OpenedAt))
	}

	slow := v.slowText()
	var lines []string
	switch {
	case inc.Cause == incidentCauseFull:
		lines = append(lines, fmt.Sprintf("现象：近 5 分钟 %d 次请求有 %d 次被限流，基本都自动切走了；它接到的请求正常（首字 %.1f 秒）",
			v.Requests+v.Failures, v.Failures, v.P50))
	case v.Fail:
		line := fmt.Sprintf("现象：近 5 分钟 %d 次请求失败 %d 次，客户看到报错 %d 次", v.Requests+v.Failures, v.Failures, v.Visible)
		if v.Many {
			line += fmt.Sprintf("；近 30 分钟共 %d 次，占 %.0f%%", v.ManyVisible, v.ManyShare*100)
		}
		if v.Late || v.Stalls > v.Failures { // 卡住的全是超时失败时，前面已经说过了
			line += "；" + slow
		}
		lines = append(lines, line)
	default:
		line := "现象：" + slow
		if v.Visible > 0 {
			line += fmt.Sprintf("；客户看到报错 %d 次", v.Visible)
		}
		lines = append(lines, line)
	}
	// 怎么调紧跟在现象后面，细节放最后：手机上只看前几行也够。
	lines = append(lines, advice...)
	if len(inc.Models) > 0 {
		lines = append(lines, "影响模型："+modelList(inc.Models))
	}
	if text := e.groupText(groups); text != "" {
		lines = append(lines, "影响分组："+text)
	}
	if e.customers != nil && v.Visible > 0 {
		if text := e.customers(inc.Key); text != "" {
			lines = append(lines, "影响客户："+text)
		}
	}
	if len(together) > 0 {
		lines = append(lines, "同时出问题的还有："+joinLimited(together, 3))
	}
	if v.Fail && inc.Cause != incidentCauseFull {
		cause := "原因：" + v.Cause.label()
		if v.Message != "" {
			cause += "。上游原话：" + sanitizeSecurityText(v.Message, 90)
		}
		lines = append(lines, cause)
	}
	if text := e.normalPeers(ch); text != "" {
		lines = append(lines, "不是我们的网络：同一时间 "+text+" 正常")
	}
	sev := SecurityAlertWarning
	if v.Visible >= incidentHurtVisible {
		sev = SecurityAlertCritical
	}
	e.emit(sev, fmt.Sprintf("%s %s（%s）", ch.label(), what, inc.Key.Family), lines)
}

// slowText 慢在哪里：首字慢、非流式请求卡住，或两样都有。
func (v channelVerdict) slowText() string {
	var parts []string
	if v.Late || !v.Stall {
		parts = append(parts, fmt.Sprintf("首字 %.1f 秒（平时 %.1f 秒），%.0f%% 的请求超过 15 秒", v.P50, v.BaseP50, v.SlowShare*100))
	}
	if v.Stall {
		text := fmt.Sprintf("近 5 分钟 %d 次非流式或一直没出字的请求，有 %d 次多等了 %d 秒以上", v.Blind, v.Stalls, incidentStallSeconds)
		if v.BaseStallShare >= 0 {
			text += fmt.Sprintf("（平时占 %.0f%%）", v.BaseStallShare*100)
		}
		parts = append(parts, text)
	}
	return strings.Join(parts, "；")
}

func (e *incidentEngine) groupText(groups []int64) string {
	parts := make([]string, 0, 3)
	for i, g := range groups {
		if i == 3 {
			break
		}
		name := sanitizeSecurityText(e.groups[g].Name, 24)
		parts = append(parts, fmt.Sprintf("%s（%d）", name, g))
	}
	text := strings.Join(parts, "、")
	if len(groups) > 3 {
		text += fmt.Sprintf(" 等 %d 个", len(groups))
	}
	return text
}

// normalPeers 同一时间流量不小而且正常的其他厂商，用来说明不是我们自己的网络。
func (e *incidentEngine) normalPeers(ch *incidentChannel) string {
	var out []string
	for _, key := range e.order {
		c, st := e.channels[key.AccountID], e.states[key]
		if c == nil || c.Vendor == "" || c.Vendor == ch.Vendor || !st.Now.BusyOK || st.Now.bad() {
			continue
		}
		if out = append(out, c.label()); len(out) == 2 {
			break
		}
	}
	return strings.Join(out, "、")
}
