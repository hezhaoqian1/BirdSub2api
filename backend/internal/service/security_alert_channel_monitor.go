package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"
)

// 渠道监控告警走安全告警的企业微信机器人（运营告警）。每个实例都会跑同一批监控，
// security_alert_state 里的 channel_monitor:<id> 记录保证一轮故障只推一次告警、一次恢复。

const securityAlertKindChannelMonitor = "channel_monitor"

func channelMonitorAlertSubject(monitorID int64) string {
	return "channel_monitor:" + strconv.FormatInt(monitorID, 10)
}

type channelMonitorWeComNotifier struct {
	alerts *SecurityAlertService
	// monitors / slots 用于推送时回查出错渠道（见 security_alert_channel_monitor_trace.go），可为空。
	monitors channelMonitorLookup
	slots    channelMonitorSlotLister
}

func newChannelMonitorWeComNotifier(alerts *SecurityAlertService) *channelMonitorWeComNotifier {
	if alerts == nil || alerts.db == nil {
		return nil
	}
	return &channelMonitorWeComNotifier{alerts: alerts}
}

func newChannelMonitorAlertNotifier(alerts *SecurityAlertService) channelMonitorAlertNotifier {
	notifier := newChannelMonitorWeComNotifier(alerts)
	if notifier == nil {
		return nil
	}
	return notifier
}

// channelMonitorNotifyEnabled 告警总开关和渠道监控开关都打开时才推送。
func (s *SecurityAlertService) channelMonitorNotifyEnabled(ctx context.Context) bool {
	s.refreshConfig(ctx, false)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg.Enabled && s.cfg.ChannelMonitorNotify
}

// NotifyFailure 抢到这轮故障的告警记录后写入 outbox；记录已存在说明其他实例推送过。
// 出错推「渠道监控出错」；连续降级推「渠道监控变慢」（全是慢响应时）或「渠道监控连续降级」。
func (n *channelMonitorWeComNotifier) NotifyFailure(ctx context.Context, alert channelMonitorFailureAlert) (bool, error) {
	s := n.alerts
	if !s.channelMonitorNotifyEnabled(ctx) {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, channelMonitorAlertTimeout)
	defer cancel()
	checkedAt := alert.CheckedAt
	if checkedAt.IsZero() {
		checkedAt = s.now()
	}
	if n.leaveToRealTraffic(ctx, alert.MonitorID, alert.Model, checkedAt) {
		return false, nil // 没有落定：下次检测还不正常时会再判断一次
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	var subject string
	err = tx.QueryRowContext(ctx, `INSERT INTO security_alert_state(subject, level, value, updated_at)
 VALUES ($1, 1, $2, NOW()) ON CONFLICT (subject) DO NOTHING RETURNING subject`,
		channelMonitorAlertSubject(alert.MonitorID), float64(checkedAt.Unix())).Scan(&subject)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	message := "未返回错误详情"
	if strings.TrimSpace(alert.Message) != "" {
		message = sanitizeSecurityText(alert.Message, channelMonitorAlertMessageRunes)
	}
	checkedText := formatSecurityTime(checkedAt, s.loc)
	title := "渠道监控出错"
	summary := channelMonitorStatusLabel(alert.Status) + "，检测于 " + checkedText
	slowOnly := alert.degradedOnly() && channelMonitorAllSlow(alert)
	if alert.degradedOnly() {
		title = "渠道监控连续降级"
		if slowOnly {
			title = "渠道监控变慢"
		}
		summary = fmt.Sprintf("连续 %d 次降级（探测成功但耗时超过 %d 秒），最近一次 %s",
			alert.Consecutive, int(monitorDegradedThreshold/time.Second), checkedText)
	}
	lines := []string{
		"监控：" + channelMonitorLabel(alert.MonitorID, alert.MonitorName),
		"模型：" + sanitizeSecurityText(alert.Model, 100),
		summary,
	}
	if slowOnly {
		if latency := channelMonitorLatencyLine(alert); latency != "" {
			lines = append(lines, latency)
		}
	} else {
		lines = append(lines, channelMonitorReasonLine(alert), "错误："+message)
	}
	lines = append(lines, n.channelMonitorChannelLines(ctx, alert)...)
	if err := emitSecurityAlert(ctx, tx, securityAlertDraft{
		Kind:     securityAlertKindChannelMonitor,
		Severity: SecurityAlertWarning,
		Title:    title,
		Lines:    lines,
	}); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

const (
	// 探测单次抖动很常见：线上回放里九成探测告警 5 分钟内自己恢复。
	channelMonitorSustainedFor    = 5 * time.Minute
	channelMonitorTrafficWindow   = 10 * time.Minute
	channelMonitorTrafficRequests = 5
	// channelMonitorIncidentLead 诊断比探测早这么久以内推的，算同一件事。
	channelMonitorIncidentLead = 30 * time.Minute
)

// leaveToRealTraffic 打开「渠道故障诊断」后，探测先让真实请求来判断：监控的分组最近有真实流量时，
// 只是变慢、断断续续出错都不推；没有流量或监控外部地址时，连续异常满 5 分钟才推。
// 但诊断可能看不出来（比如上游只是卡住不返回），所以探测连续失败满 5 分钟、诊断又没有推过这个
// 分组的问题时，有流量也要推。查询失败时照常推送，宁可多推也不漏。
func (n *channelMonitorWeComNotifier) leaveToRealTraffic(ctx context.Context, monitorID int64, model string, checkedAt time.Time) bool {
	if n.monitors == nil || !n.alerts.channelIncidentEnabled(ctx) {
		return false
	}
	monitor, err := n.monitors.Get(ctx, monitorID)
	if err != nil || monitor == nil || defaultCheckMode(monitor.CheckMode) == MonitorCheckModeQuota {
		return false
	}
	// 两个实例轮流检测，各自只看到一部分结果，所以「连续异常多久」以库里的检测历史为准。
	// failing 从什么时候起每次都失败，中间一次「慢但成功」都没有。
	var since, failing sql.NullTime
	if err := n.alerts.db.QueryRowContext(ctx, `WITH h AS (
  SELECT status, checked_at FROM channel_monitor_histories WHERE monitor_id = $1 AND model = $2 AND checked_at > $3)
 SELECT MIN(checked_at) FILTER (WHERE checked_at > COALESCE((SELECT MAX(checked_at) FROM h WHERE status = 'operational'), '-infinity'::timestamptz)),
  MIN(checked_at) FILTER (WHERE checked_at > COALESCE((SELECT MAX(checked_at) FROM h WHERE status IN ('operational', 'degraded')), '-infinity'::timestamptz))
 FROM h`,
		monitorID, model, checkedAt.Add(-time.Hour)).Scan(&since, &failing); err != nil {
		slog.Warn("[SecurityAlert] channel monitor history query failed", "monitor_id", monitorID, "error", err)
		return false
	}
	if !since.Valid || checkedAt.Sub(since.Time) < channelMonitorSustainedFor {
		return true
	}
	key, found, err := n.lookupChannelMonitorAPIKey(ctx, monitor.APIKey)
	if err != nil || !found || key.groupID == 0 {
		return false
	}
	var requests int
	if err := n.alerts.db.QueryRowContext(ctx, `SELECT
 (SELECT COUNT(*) FROM usage_logs WHERE created_at >= $1 AND group_id = $2 AND api_key_id <> $3)
 + (SELECT COUNT(*) FROM ops_error_logs WHERE created_at >= $1 AND group_id = $2 AND api_key_id <> $3 AND upstream_errors IS NOT NULL)`,
		checkedAt.Add(-channelMonitorTrafficWindow), key.groupID, key.id).Scan(&requests); err != nil {
		slog.Warn("[SecurityAlert] channel monitor traffic query failed", "monitor_id", monitorID, "error", err)
		return false
	}
	if requests < channelMonitorTrafficRequests {
		return false
	}
	if !failing.Valid || checkedAt.Sub(failing.Time) < channelMonitorSustainedFor {
		return true
	}
	return n.incidentAlreadyPushed(ctx, key.groupID, model, failing.Time, checkedAt)
}

// incidentAlreadyPushed 这次探测失败是不是已经由诊断说过了：同一个分组、同一类模型的渠道（或我们自己的
// 出口）现在还在出问题，而且差不多就是这段时间推的。几小时前推的旧故障不能算，那多半是另一回事。
func (n *channelMonitorWeComNotifier) incidentAlreadyPushed(ctx context.Context, groupID int64, model string, failingSince, checkedAt time.Time) bool {
	var pushed bool
	if err := n.alerts.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM channel_incidents i
 WHERE NOT i.archived AND i.closed_at IS NULL AND i.last_bad_at >= $1 AND (i.state->>'last_push_at')::timestamptz >= $2
   AND (i.account_id = $3 OR (i.family = $4 AND EXISTS (
     SELECT 1 FROM account_groups ag WHERE ag.account_id = i.account_id AND ag.group_id = $5))))`,
		checkedAt.Add(-channelMonitorSustainedFor), failingSince.Add(-channelMonitorIncidentLead),
		egressIncidentKey.AccountID, incidentModelFamily(model), groupID).Scan(&pushed); err != nil {
		slog.Warn("[SecurityAlert] channel monitor incident query failed", "group_id", groupID, "error", err)
		return false
	}
	return pushed
}

// channelIncidentEnabled 渠道故障诊断是否在工作（关掉时监控恢复原来的推送方式）。
func (s *SecurityAlertService) channelIncidentEnabled(ctx context.Context) bool {
	s.refreshConfig(ctx, false)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg.Enabled && s.cfg.ChannelIncidentNotify && s.incidentProber != nil
}

// NotifyRecovery 删掉这轮故障的告警记录并推送恢复；没有记录（未告警或其他实例已推送恢复）时什么都不做。
// 告警关闭时只清记录不推送。
func (n *channelMonitorWeComNotifier) NotifyRecovery(ctx context.Context, alert channelMonitorRecoveryAlert) (bool, error) {
	s := n.alerts
	notify := s.channelMonitorNotifyEnabled(ctx)
	ctx, cancel := context.WithTimeout(ctx, channelMonitorAlertTimeout)
	defer cancel()
	checkedAt := alert.CheckedAt
	if checkedAt.IsZero() {
		checkedAt = s.now()
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	var alertedUnix float64
	err = tx.QueryRowContext(ctx, `DELETE FROM security_alert_state WHERE subject = $1 RETURNING value`,
		channelMonitorAlertSubject(alert.MonitorID)).Scan(&alertedUnix)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if notify {
		status := channelMonitorStatusLabel(alert.Status)
		if alert.LatencyMs != nil {
			status += fmt.Sprintf("，延迟 %d ms", *alert.LatencyMs)
		}
		lines := []string{
			"监控：" + channelMonitorLabel(alert.MonitorID, alert.MonitorName),
			"模型：" + sanitizeSecurityText(alert.Model, 100),
			"当前状态：" + status + "，检测于 " + formatSecurityTime(checkedAt, s.loc),
		}
		if alertedUnix > 0 {
			alertedAt := time.Unix(int64(alertedUnix), 0)
			lines = append(lines, "告警时间："+formatSecurityTime(alertedAt, s.loc)+
				"，距今约 "+formatAlertDuration(checkedAt.Sub(alertedAt)))
		}
		if err := emitSecurityAlert(ctx, tx, securityAlertDraft{
			Kind:     securityAlertKindChannelMonitor,
			Severity: SecurityAlertInfo,
			Title:    "渠道监控已恢复",
			Lines:    lines,
		}); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

func (n *channelMonitorWeComNotifier) Forget(ctx context.Context, monitorID int64) {
	ctx, cancel := context.WithTimeout(ctx, channelMonitorAlertTimeout)
	defer cancel()
	if _, err := n.alerts.db.ExecContext(ctx, `DELETE FROM security_alert_state WHERE subject = $1`,
		channelMonitorAlertSubject(monitorID)); err != nil {
		slog.Warn("[SecurityAlert] failed to clear channel monitor alert state", "monitor_id", monitorID, "error", err)
	}
}

func channelMonitorLabel(monitorID int64, name string) string {
	return fmt.Sprintf("%s（#%d）", sanitizeSecurityText(name, 100), monitorID)
}

func channelMonitorStatusLabel(status string) string {
	switch status {
	case MonitorStatusOperational:
		return "正常"
	case MonitorStatusDegraded:
		return "降级"
	case MonitorStatusFailed:
		return "检测失败"
	case MonitorStatusError:
		return "请求出错"
	default:
		return sanitizeSecurityText(status, 30)
	}
}

// formatAlertDuration 把时长写成「N 分钟」「H 小时 M 分钟」「D 天 H 小时」。
func formatAlertDuration(d time.Duration) string {
	minutes := int(d.Round(time.Minute) / time.Minute)
	switch {
	case minutes < 1:
		return "不到 1 分钟"
	case minutes < 60:
		return fmt.Sprintf("%d 分钟", minutes)
	case minutes < 24*60:
		return fmt.Sprintf("%d 小时 %d 分钟", minutes/60, minutes%60)
	default:
		return fmt.Sprintf("%d 天 %d 小时", minutes/(24*60), minutes%(24*60)/60)
	}
}
