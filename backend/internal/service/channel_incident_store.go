package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"strings"
	"time"
)

// 渠道故障诊断的取数、存状态和每分钟的调度。规则在 channel_incident_rules.go，
// 生命周期和文案在 channel_incident_engine.go。

const (
	channelIncidentSweepSubject = "channel_incident_sweep"
	channelIncidentSweepTimeout = 35 * time.Second
	channelIncidentBaselineTTL  = 10 * time.Minute
	channelIncidentBaselineSpan = 24 * time.Hour
	channelIncidentRetention    = 90 * 24 * time.Hour
	channelIncidentEgressFresh  = 3 * time.Minute
)

// SetIncidentProber 注入直连测试；未注入时推送里写「没法自动测」。
func (s *SecurityAlertService) SetIncidentProber(p *incidentProber) {
	if s == nil || p == nil {
		return
	}
	s.incidentProber = p
}

// maybeStartChannelIncidents 每分钟在后台诊断一次（leader 触发，不阻塞 tick：推送前可能要发测试请求）。
func (s *SecurityAlertService) maybeStartChannelIncidents(ctx context.Context, snap securityRuleSnapshot) {
	if !snap.cfg.ChannelIncidentNotify || s.incidentProber == nil || s.incidentInProgress.Load() {
		return
	}
	claimed, err := s.claimSweep(ctx, channelIncidentSweepSubject, time.Minute)
	if err != nil {
		slog.Warn("[SecurityAlert] failed to claim channel incident sweep", "error", err)
		return
	}
	if !claimed || !s.incidentInProgress.CompareAndSwap(false, true) {
		return
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer s.incidentInProgress.Store(false)
		defer func() {
			if r := recover(); r != nil {
				slog.Error("[SecurityAlert] channel incident sweep panicked", "panic", r)
			}
		}()
		ctx, cancel := context.WithTimeout(context.Background(), channelIncidentSweepTimeout)
		defer cancel()
		if err := s.sweepChannelIncidents(ctx); err != nil {
			slog.Warn("[SecurityAlert] channel incident sweep failed", "error", err)
		}
	}()
}

func (s *SecurityAlertService) sweepChannelIncidents(ctx context.Context) error {
	e, err := s.loadIncidentEngine(ctx)
	if err != nil {
		return err
	}
	before := incidentStates(e.incidents)
	e.probe = func(list []incidentProbe) map[incidentProbe]incidentProbeResult {
		return s.incidentProber.run(ctx, list)
	}
	e.customers = func(key channelKey) string { return s.incidentCustomers(ctx, key.AccountID, e.now) }
	drafts := e.run()
	return s.saveIncidents(ctx, e.incidents, before, drafts)
}

func (s *SecurityAlertService) loadIncidentEngine(ctx context.Context) (*incidentEngine, error) {
	now := s.now()
	end := now.Truncate(time.Minute)
	baseline, served, err := s.incidentBaseline(ctx, end)
	if err != nil {
		return nil, fmt.Errorf("load baseline: %w", err)
	}
	data := newChannelHealthData(end, baseline)
	data.served = maps.Clone(served)
	since := end.Add(-incidentLookbackMinutes * time.Minute)
	if err := s.loadIncidentUsage(ctx, data, since, end); err != nil {
		return nil, fmt.Errorf("load usage: %w", err)
	}
	if err := s.loadIncidentFailures(ctx, data, since, end); err != nil {
		return nil, fmt.Errorf("load failures: %w", err)
	}
	channels, err := s.incidentProber.channels(ctx)
	if err != nil {
		return nil, fmt.Errorf("load channels: %w", err)
	}
	groups, err := s.loadIncidentGroups(ctx)
	if err != nil {
		return nil, fmt.Errorf("load groups: %w", err)
	}
	incidents, err := s.loadIncidents(ctx)
	if err != nil {
		return nil, fmt.Errorf("load incidents: %w", err)
	}
	losses, err := s.loadEgressLosses(ctx, now)
	if err != nil {
		return nil, fmt.Errorf("load egress health: %w", err)
	}
	return &incidentEngine{
		now: now, data: data, channels: channels, groups: groups,
		incidents: incidents, losses: losses, lossKnown: len(losses) > 0,
	}, nil
}

// ttftBucketColumns 首字超过每个分桶上界的请求数（列的顺序和 ttftBounds 一致），再加没有首字时间的请求数和其中卡住的。
func ttftBucketColumns() string {
	cols := make([]string, len(ttftBounds))
	for i, bound := range ttftBounds {
		cols[i] = fmt.Sprintf("COUNT(*) FILTER (WHERE first_token_ms > %d)", int(bound*1000))
	}
	// 图片、视频本来就要等很久，不算。
	const blind = "first_token_ms IS NULL AND COALESCE(image_count, 0) = 0 AND COALESCE(video_count, 0) = 0"
	cols = append(cols, "COUNT(*) FILTER (WHERE "+blind+")", fmt.Sprintf(
		"COUNT(*) FILTER (WHERE %s AND duration_ms - COALESCE(output_tokens, 0)::bigint * %d > %d)", blind, incidentStallTokenMillis, incidentStallSeconds*1000))
	return strings.Join(cols, ", ")
}

func ttftScanTargets(h *ttftHistogram) []any {
	out := make([]any, 0, len(h.Over)+3)
	out = append(out, &h.N)
	for i := range h.Over {
		out = append(out, &h.Over[i])
	}
	return append(out, &h.Blind, &h.Stalled)
}

const usageModelExpr = `COALESCE(NULLIF(BTRIM(requested_model), ''), model, '')`

// incidentBaseline 每个渠道自己过去 24 小时（不含最近 30 分钟）的首字分布，以及这期间成功过的模型名，在实例内缓存 10 分钟。
func (s *SecurityAlertService) incidentBaseline(ctx context.Context, end time.Time) (map[channelKey]ttftHistogram, map[string]bool, error) {
	if s.incidentBase != nil && end.Sub(s.incidentBaseAt) < channelIncidentBaselineTTL {
		return s.incidentBase, s.incidentServed, nil
	}
	until := end.Add(-incidentStatsMinutes * time.Minute)
	rows, err := s.db.QueryContext(ctx, `SELECT account_id, `+usageModelExpr+`, COUNT(first_token_ms), `+ttftBucketColumns()+`
 FROM usage_logs WHERE created_at >= $1 AND created_at < $2 AND account_id IS NOT NULL
 GROUP BY 1, 2`, until.Add(-channelIncidentBaselineSpan), until)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = rows.Close() }()
	out, served := map[channelKey]ttftHistogram{}, map[string]bool{}
	for rows.Next() {
		var id int64
		var model string
		var h ttftHistogram
		if err := rows.Scan(append([]any{&id, &model}, ttftScanTargets(&h)...)...); err != nil {
			return nil, nil, err
		}
		served[model] = true
		key := channelKey{id, incidentModelFamily(model)}
		sum := out[key]
		sum.add(h)
		out[key] = sum
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	s.incidentBase, s.incidentServed, s.incidentBaseAt = out, served, end
	return out, served, nil
}

func (s *SecurityAlertService) loadIncidentUsage(ctx context.Context, data *channelHealthData, since, until time.Time) error {
	rows, err := s.db.QueryContext(ctx, `SELECT DATE_TRUNC('minute', created_at), account_id, `+usageModelExpr+`, COALESCE(group_id, 0),
 COUNT(*), COUNT(first_token_ms), `+ttftBucketColumns()+`
 FROM usage_logs WHERE created_at >= $1 AND created_at < $2 AND account_id IS NOT NULL
 GROUP BY 1, 2, 3, 4`, since, until)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var u channelUsageSample
		if err := rows.Scan(append([]any{&u.Minute, &u.AccountID, &u.Model, &u.GroupID, &u.Requests}, ttftScanTargets(&u.TTFT)...)...); err != nil {
			return err
		}
		data.addUsage(u)
	}
	return rows.Err()
}

// loadIncidentFailures 失败转移的每次尝试都算在当时那个渠道头上；同一个请求在同一渠道重试几次，
// 「客户看到报错」只算一次。
func (s *SecurityAlertService) loadIncidentFailures(ctx context.Context, data *channelHealthData, since, until time.Time) error {
	rows, err := s.db.QueryContext(ctx, `SELECT DATE_TRUNC('minute', o.created_at), (e->>'account_id')::bigint,
 COALESCE(NULLIF(BTRIM(o.requested_model), ''), o.model, ''), COALESCE(o.group_id, 0),
 COALESCE((e->>'upstream_status_code')::int, 0), LEFT(COALESCE(e->>'message', ''), 200),
 COUNT(*), COUNT(DISTINCT o.id) FILTER (WHERE o.status_code >= 400)
 FROM ops_error_logs o
 CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(o.upstream_errors) = 'array' THEN o.upstream_errors ELSE '[]'::jsonb END) e
 WHERE o.created_at >= $1 AND o.created_at < $2 AND o.upstream_errors IS NOT NULL AND e->>'account_id' IS NOT NULL
 GROUP BY 1, 2, 3, 4, 5, 6`, since, until)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var f channelFailureSample
		if err := rows.Scan(&f.Minute, &f.AccountID, &f.Model, &f.GroupID, &f.Status, &f.Message, &f.Count, &f.Visible); err != nil {
			return err
		}
		data.addFailure(f)
	}
	return rows.Err()
}

func (s *SecurityAlertService) loadIncidentGroups(ctx context.Context) (map[int64]incidentGroup, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, platform FROM groups WHERE deleted_at IS NULL`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[int64]incidentGroup{}
	for rows.Next() {
		var id int64
		var g incidentGroup
		if err := rows.Scan(&id, &g.Name, &g.Platform); err != nil {
			return nil, err
		}
		out[id] = g
	}
	return out, rows.Err()
}

// incidentCustomers 近 5 分钟在这个渠道上看到报错最多的客户。查不到时不写这一行。
func (s *SecurityAlertService) incidentCustomers(ctx context.Context, accountID int64, now time.Time) string {
	rows, err := s.db.QueryContext(ctx, `SELECT o.user_id, COALESCE(MAX(u.username), ''), COUNT(*)
 FROM ops_error_logs o LEFT JOIN users u ON u.id = o.user_id
 WHERE o.created_at >= $1 AND o.status_code >= 400 AND o.user_id IS NOT NULL
   AND o.upstream_errors @> jsonb_build_array(jsonb_build_object('account_id', $2::bigint))
 GROUP BY 1 ORDER BY 3 DESC, 1`, now.Add(-(incidentWindowMinutes+1)*time.Minute), accountID)
	if err != nil {
		slog.Warn("[SecurityAlert] channel incident customer query failed", "account_id", accountID, "error", err)
		return ""
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var id int64
		var name string
		var n int
		if rows.Scan(&id, &name, &n) != nil {
			return ""
		}
		label := fmt.Sprintf("#%d", id)
		if name = sanitizeSecurityText(name, 20); name != "" {
			label += " " + name
		}
		out = append(out, fmt.Sprintf("%s（%d 次）", label, n))
	}
	if rows.Err() != nil || len(out) == 0 {
		return ""
	}
	return joinLimited(out, 3)
}

// ---- 状态 ----

func (s *SecurityAlertService) loadIncidents(ctx context.Context) (map[channelKey]*channelIncident, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT account_id, family, opened_at, last_bad_at, closed_at, state
 FROM channel_incidents WHERE NOT archived`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[channelKey]*channelIncident{}
	for rows.Next() {
		var inc channelIncident
		var closed sql.NullTime
		var state []byte
		if err := rows.Scan(&inc.Key.AccountID, &inc.Key.Family, &inc.OpenedAt, &inc.LastBadAt, &closed, &state); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(state, &inc); err != nil {
			return nil, fmt.Errorf("decode incident %d/%s: %w", inc.Key.AccountID, inc.Key.Family, err)
		}
		if closed.Valid {
			inc.ClosedAt = closed.Time
		}
		out[inc.Key] = &inc
	}
	return out, rows.Err()
}

// incidentStates 记下运行前的样子，之后只写有变化的。
func incidentStates(incidents map[channelKey]*channelIncident) map[channelKey]string {
	out := make(map[channelKey]string, len(incidents))
	for key, inc := range incidents {
		out[key] = inc.fingerprint()
	}
	return out
}

func (i *channelIncident) fingerprint() string {
	state, err := json.Marshal(i)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%d|%d|%d|%t|%s", i.OpenedAt.UnixNano(), i.LastBadAt.UnixNano(), i.ClosedAt.UnixNano(), i.Archived, state)
}

// saveIncidents 状态和告警在同一个事务里写：不会出现「推了但没记住」或「记住了但没推」。
func (s *SecurityAlertService) saveIncidents(ctx context.Context, incidents map[channelKey]*channelIncident, before map[channelKey]string, drafts []securityAlertDraft) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for key, inc := range incidents {
		if before[key] == inc.fingerprint() {
			continue
		}
		state, err := json.Marshal(inc)
		if err != nil {
			return err
		}
		var closed any
		if !inc.ClosedAt.IsZero() {
			closed = inc.ClosedAt
		}
		// 归档要改原来那一行，不能用 ON CONFLICT：archived = true 的新行不在部分唯一索引里，会变成多插一行。
		if _, err := tx.ExecContext(ctx, `WITH updated AS (
 UPDATE channel_incidents SET opened_at = $3, last_bad_at = $4, closed_at = $5, archived = $6, state = $7, updated_at = NOW()
 WHERE account_id = $1 AND family = $2 AND NOT archived RETURNING 1)
 INSERT INTO channel_incidents(account_id, family, opened_at, last_bad_at, closed_at, archived, state)
 SELECT $1, $2, $3, $4, $5, $6, $7 WHERE NOT EXISTS (SELECT 1 FROM updated)`,
			key.AccountID, truncateRunes(key.Family, 100), inc.OpenedAt, inc.LastBadAt, closed, inc.Archived, string(state)); err != nil {
			return err
		}
	}
	for _, d := range drafts {
		if err := emitSecurityAlert(ctx, tx, d); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *SecurityAlertService) cleanupChannelIncidents(ctx context.Context) {
	now := s.now()
	if _, err := s.db.ExecContext(ctx, `DELETE FROM channel_incidents WHERE archived AND opened_at < $1`, now.Add(-channelIncidentRetention)); err != nil {
		slog.Warn("[SecurityAlert] channel incident cleanup failed", "error", err)
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM gateway_egress_health WHERE updated_at < $1`, now.Add(-24*time.Hour)); err != nil {
		slog.Warn("[SecurityAlert] egress health cleanup failed", "error", err)
	}
}

// buildIncidentDigestLines 日报：昨天的渠道故障，以及没达到推送标准的小问题。
func (s *SecurityAlertService) buildIncidentDigestLines(ctx context.Context, start, end time.Time) []string {
	rows, err := s.db.QueryContext(ctx, `SELECT i.account_id, COALESCE(MAX(a.name), ''), i.family,
 BOOL_OR(COALESCE((i.state->>'pushed')::boolean, FALSE)), SUM(COALESCE((i.state->>'visible')::int, 0)), COUNT(*)
 FROM channel_incidents i LEFT JOIN accounts a ON a.id = i.account_id
 WHERE i.opened_at >= $1 AND i.opened_at < $2 AND i.account_id > 0
 GROUP BY 1, 3 ORDER BY 5 DESC, 1`, start, end)
	if err != nil {
		slog.Warn("[SecurityAlert] incident digest query failed", "error", err)
		return nil
	}
	defer func() { _ = rows.Close() }()
	var pushed, quiet []string
	visible := 0
	for rows.Next() {
		var id int64
		var name, family string
		var wasPushed bool
		var errs, n int
		if err := rows.Scan(&id, &name, &family, &wasPushed, &errs, &n); err != nil {
			slog.Warn("[SecurityAlert] incident digest scan failed", "error", err)
			return nil
		}
		visible += errs
		item := channelAccountLabel(id, name) + " " + family
		if errs > 0 {
			item += fmt.Sprintf("（客户报错 %d 次）", errs)
		}
		if wasPushed {
			pushed = append(pushed, item)
		} else {
			quiet = append(quiet, item)
		}
	}
	if rows.Err() != nil || len(pushed)+len(quiet) == 0 {
		return nil
	}
	var lines []string
	if len(pushed) > 0 {
		lines = append(lines, fmt.Sprintf("渠道故障 %d 个，客户看到报错 %d 次：%s", len(pushed), visible, joinLimited(pushed, 3)))
	}
	if len(quiet) > 0 {
		lines = append(lines, "没推送的小问题："+joinLimited(quiet, 4))
	}
	return lines
}
