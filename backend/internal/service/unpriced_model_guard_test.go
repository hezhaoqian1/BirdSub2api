package service

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestNotifyUnpricedModelLocalSuppression(t *testing.T) {
	svc := NewSecurityAlertService(nil, nil, nil)
	svc.NotifyUnpricedModel(UnpricedModelEvent{Model: "new-model", GroupID: 7, Rejected: true})
	svc.NotifyUnpricedModel(UnpricedModelEvent{Model: "new-model", GroupID: 7, Rejected: true}) // 同分组同模型，抑制
	svc.NotifyUnpricedModel(UnpricedModelEvent{Model: "new-model", GroupID: 8, Rejected: true})
	svc.NotifyUnpricedModel(UnpricedModelEvent{Model: "new-model", GroupID: 7, Rejected: false}) // 处理方式不同，单独提醒
	svc.NotifyUnpricedModel(UnpricedModelEvent{GroupID: 7})                                      // 无模型名，忽略
	require.Len(t, svc.observeCh, 3)
}

func TestEvaluateUnpricedModelDraft(t *testing.T) {
	snap := securityTestSnapshot(t)
	at := time.Date(2026, 12, 22, 18, 30, 0, 0, time.UTC) // 北京时间 12-23 02:30

	rejected := evaluateUnpricedModel(snap, UnpricedModelEvent{Model: "new-model", GroupID: 7, GroupName: "国产模型", UserID: 42, Rejected: true, At: at})
	require.Equal(t, "unpriced_model", rejected.Kind)
	require.Equal(t, SecurityAlertWarning, rejected.Severity)
	require.Equal(t, "unpriced_model:7:true:new-model:2026-12-23", rejected.DedupeKey)
	require.Contains(t, rejected.Title, "已拦截")
	body := rejected.body()
	require.Contains(t, body, "模型：new-model")
	require.Contains(t, body, "分组：国产模型（#7）")
	require.Contains(t, body, "用户：#42")

	allowed := evaluateUnpricedModel(snap, UnpricedModelEvent{Model: "new-model", GroupID: 7, UserID: 42, At: at})
	require.Equal(t, SecurityAlertCritical, allowed.Severity)
	require.Contains(t, allowed.Title, "$0")
	require.Contains(t, allowed.body(), "分组：#7")
	require.NotEqual(t, rejected.DedupeKey, allowed.DedupeKey)

	// 客户可控的模型名不能撑爆去重键或带入换行。
	long := evaluateUnpricedModel(snap, UnpricedModelEvent{Model: strings.Repeat("x", 500) + "\nfake line", GroupID: 7, At: at})
	require.LessOrEqual(t, len(long.DedupeKey), 200)
	require.NotContains(t, long.Lines[0], "\n")
}

type recordingUnpricedNotifier struct {
	events []UnpricedModelEvent
}

func (r *recordingUnpricedNotifier) NotifyUnpricedModel(ev UnpricedModelEvent) {
	r.events = append(r.events, ev)
}

func TestBillingCacheServiceReportUnpricedModel(t *testing.T) {
	var billing *BillingCacheService
	billing.ReportUnpricedModel(UnpricedModelEvent{Model: "m"}) // 未注册：空操作

	rec := &recordingUnpricedNotifier{}
	billing.SetUnpricedModelNotifier(rec)
	t.Cleanup(func() { billing.SetUnpricedModelNotifier(nil) })
	billing.ReportUnpricedModel(UnpricedModelEvent{Model: "m", GroupID: 3})
	require.Len(t, rec.events, 1)
	require.False(t, rec.events[0].At.IsZero())

	billing.SetUnpricedModelNotifier(nil)
	billing.ReportUnpricedModel(UnpricedModelEvent{Model: "m"})
	require.Len(t, rec.events, 1)
}
