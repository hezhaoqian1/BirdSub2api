//go:build unit

package service

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestHandleCheckResults_AlertCarriesRecentFailures(t *testing.T) {
	notifier := &stubChannelMonitorAlertNotifier{sent: false}
	r := newRunnerForTest(&stubMonitorSvc{})
	r.alertNotifier = notifier
	base := time.Date(2026, 11, 8, 8, 0, 0, 0, time.UTC)
	slow := func(i int) []*CheckResult {
		latency := 6000 + i*1000
		return []*CheckResult{{Model: "m", Status: MonitorStatusDegraded, Message: fmt.Sprintf("slow response: %dms", latency),
			LatencyMs: &latency, CheckedAt: base.Add(time.Duration(i) * time.Minute)}}
	}

	for i := 1; i <= channelMonitorDegradedAlertThreshold; i++ {
		r.handleCheckResults(context.Background(), 5, "c", slow(i))
	}
	waitForNotifierCalls(t, notifier, 1)
	waitForAlertIdle(t, r, 5)
	// 通知没落定（sent=false），下一次降级会重试：只带最近 3 次。
	r.handleCheckResults(context.Background(), 5, "c", slow(4))
	waitForNotifierCalls(t, notifier, 2)
	waitForAlertIdle(t, r, 5)

	notifier.mu.Lock()
	first, second := notifier.alerts[0], notifier.alerts[1]
	notifier.mu.Unlock()
	if got := len(first.Failures); got != 3 || first.Failures[0].Message != "slow response: 7000ms" || first.Failures[2].Message != "slow response: 9000ms" {
		t.Fatalf("first alert failures = %+v", first.Failures)
	}
	if got := len(second.Failures); got != 3 || second.Failures[0].Message != "slow response: 8000ms" || second.Failures[2].Message != "slow response: 10000ms" {
		t.Fatalf("second alert failures = %+v", second.Failures)
	}
	if !second.Failures[0].CheckedAt.Equal(base.Add(2 * time.Minute)) {
		t.Fatalf("expected sample check time kept, got %s", second.Failures[0].CheckedAt)
	}
	if second.Failures[2].LatencyMs == nil || *second.Failures[2].LatencyMs != 10000 {
		t.Fatalf("expected sample latency kept, got %+v", second.Failures[2])
	}

	r.handleCheckResults(context.Background(), 5, "c", []*CheckResult{{Model: "m", Status: MonitorStatusOperational}})
	waitForAlertIdle(t, r, 5)
	r.failureMu.Lock()
	recent := r.failureStates[5].recent
	r.failureMu.Unlock()
	if len(recent) != 0 {
		t.Fatalf("expected failures cleared after success, got %+v", recent)
	}
}
