package service

import (
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

// ErrUnpricedModelRejected 请求的模型分组内有账号能服务，但没有任何可用价格：
// 放行就会按 $0 计费，因此在转发前拒绝（需 billing.inflight_reservation.fail_closed_on_unpriced）。
// 文案不提"价格"，对客户只表现为模型暂未开放。
var ErrUnpricedModelRejected = infraerrors.ServiceUnavailable(
	"MODEL_NOT_AVAILABLE_YET",
	"This model is not available yet, please contact support / 该模型暂未开放，请联系客服",
)

// UnpricedModelEvent 一次"能服务但没有价格"的请求。
type UnpricedModelEvent struct {
	Model     string
	GroupID   int64
	GroupName string
	UserID    int64
	// Rejected 为 true 表示请求已被拒绝；false 表示已放行（将按 $0 计费）。
	Rejected bool
	At       time.Time
}

// UnpricedModelNotifier 接收无价模型事件（实现方负责节流与去重，不得阻塞）。
type UnpricedModelNotifier interface {
	NotifyUnpricedModel(ev UnpricedModelEvent)
}

type unpricedModelNotifierHolder struct {
	notifier UnpricedModelNotifier
}

var unpricedModelNotifier atomic.Pointer[unpricedModelNotifierHolder]

// SetUnpricedModelNotifier 注册无价模型事件的接收方；传 nil 取消注册。
func (s *BillingCacheService) SetUnpricedModelNotifier(n UnpricedModelNotifier) {
	if n == nil {
		unpricedModelNotifier.Store(nil)
		return
	}
	unpricedModelNotifier.Store(&unpricedModelNotifierHolder{notifier: n})
}

// ReportUnpricedModel 上报一次无价模型请求（非阻塞；未注册接收方时为空操作）。
func (s *BillingCacheService) ReportUnpricedModel(ev UnpricedModelEvent) {
	holder := unpricedModelNotifier.Load()
	if holder == nil || holder.notifier == nil {
		return
	}
	if ev.At.IsZero() {
		ev.At = time.Now()
	}
	holder.notifier.NotifyUnpricedModel(ev)
}

// NotifyUnpricedModel 实现 UnpricedModelNotifier：同一分组+模型在本实例 10 分钟内只入队一次，
// 写入时再按「分组+模型+处理方式+日期」去重，即每天最多推一条。
func (s *SecurityAlertService) NotifyUnpricedModel(ev UnpricedModelEvent) {
	if s == nil || ev.Model == "" {
		return
	}
	now := s.now()
	key := "unpriced:" + strconv.FormatInt(ev.GroupID, 10) + ":" + strconv.FormatBool(ev.Rejected) + ":" + truncateRunes(ev.Model, 100)
	s.mu.Lock()
	if seen, ok := s.localSeen[key]; ok && now.Sub(seen) < securityAlertLocalSeenTTL {
		s.mu.Unlock()
		return
	}
	s.localSeen[key] = now
	if len(s.localSeen) > 4096 {
		for k, v := range s.localSeen {
			if now.Sub(v) >= securityAlertLocalSeenTTL {
				delete(s.localSeen, k)
			}
		}
	}
	s.mu.Unlock()
	if ev.At.IsZero() {
		ev.At = now
	}
	s.enqueue(securityObservation{unpriced: &ev})
}

func evaluateUnpricedModel(snap securityRuleSnapshot, ev UnpricedModelEvent) securityAlertDraft {
	model := sanitizeSecurityText(ev.Model, 100)
	group := "#" + strconv.FormatInt(ev.GroupID, 10)
	if strings.TrimSpace(ev.GroupName) != "" {
		group = sanitizeSecurityText(ev.GroupName, 60) + "（" + group + "）"
	}
	d := securityAlertDraft{
		DedupeKey: "unpriced_model:" + strconv.FormatInt(ev.GroupID, 10) + ":" + strconv.FormatBool(ev.Rejected) + ":" + model + ":" + ev.At.In(snap.loc).Format("2006-01-02"),
		Kind:      "unpriced_model",
	}
	lines := []string{
		"模型：" + model,
		"分组：" + group,
		"用户：#" + strconv.FormatInt(ev.UserID, 10),
		"时间：" + formatSecurityTime(ev.At, snap.loc),
	}
	if ev.Rejected {
		d.Severity = SecurityAlertWarning
		d.Title = "模型没有价格，请求已拦截"
		lines = append(lines, "分组里有账号能服务这个模型，但查不到任何价格，已在转发前拒绝（客户看到「该模型暂未开放」）。")
	} else {
		d.Severity = SecurityAlertCritical
		d.Title = "模型没有价格，正在按 $0 放行"
		lines = append(lines, "分组里有账号能服务这个模型，但查不到任何价格，请求已放行并会按 $0 计费。")
	}
	lines = append(lines, "处理：到「渠道管理 → 模型定价」给这个模型补一张价格卡；同一分组同一模型每天只提醒一次。")
	d.Lines = lines
	return d
}
