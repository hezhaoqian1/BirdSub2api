package service

import (
	"context"
	"time"
)

// 渠道监控主模型出错（failed / error）一次就推送告警；降级（degraded，探测成功但慢）
// 连续 channelMonitorDegradedAlertThreshold 次才推送。一轮故障只推一次，主模型回到
// 正常（operational）后再推送一条恢复通知；降级不算恢复。
// 推送走安全告警的企业微信机器人（运营告警），实现见 security_alert_channel_monitor.go。

const (
	channelMonitorDegradedAlertThreshold = 3
	// channelMonitorAlertSampleLimit 告警里最多带这轮最近几次异常检测。
	channelMonitorAlertSampleLimit  = 3
	channelMonitorAlertTimeout      = 12 * time.Second
	channelMonitorAlertMessageRunes = 200
)

type channelMonitorFailureAlert struct {
	MonitorID   int64
	MonitorName string
	Model       string
	Status      string
	Message     string
	CheckedAt   time.Time
	// Consecutive 这轮连续异常（降级或出错）的检测次数，封顶 channelMonitorAlertSampleLimit。
	Consecutive int
	// Failures 这轮连续异常里最近几次检测（按时间先后），推送时据此写原因、回查出错渠道。
	Failures []channelMonitorFailureSample
}

// degradedOnly 触发这次告警的是降级（没有出错）。
func (a channelMonitorFailureAlert) degradedOnly() bool {
	return a.Status == MonitorStatusDegraded
}

// channelMonitorFailureSample 一次异常检测（降级或出错）。CheckedAt 是检测发起的时间。
type channelMonitorFailureSample struct {
	Status    string
	Message   string
	LatencyMs *int
	CheckedAt time.Time
}

type channelMonitorRecoveryAlert struct {
	MonitorID   int64
	MonitorName string
	Model       string
	Status      string
	LatencyMs   *int
	CheckedAt   time.Time
}

// channelMonitorAlertNotifier 返回 handled=true 表示这次状态变化已经落定（已推送，
// 或其他实例已推送过）；false 表示没有处理（如告警关闭），下次检测会再尝试。
type channelMonitorAlertNotifier interface {
	NotifyFailure(ctx context.Context, alert channelMonitorFailureAlert) (bool, error)
	NotifyRecovery(ctx context.Context, alert channelMonitorRecoveryAlert) (bool, error)
	// Forget 监控被停用或删除时清掉它未恢复的告警记录，重新启用后按新故障处理。
	Forget(ctx context.Context, monitorID int64)
}
