package repository

// Fork: hourly per-API-key usage rollup (migration 259_usage_key_hourly_rollups).
//
// Readers split a time range into complete hours below the published watermark
// (read from usage_key_hourly_rollups) and the rest (read from raw usage_logs).
// The job in UsageKeyRollupService keeps the table and the watermark current.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
)

const (
	usageKeyRollupBucket = time.Hour
	// usageKeyRollupCloseLag: an hour is closed this long after it ends.
	// created_at is stamped when the usage record is built, and the record is
	// written within seconds, so a few minutes is ample; the last closed hour is
	// also recomputed once more on the next run.
	usageKeyRollupCloseLag = 10 * time.Minute
	// usageKeyRollupAdvisoryLockID serialises hour rebuilds across instances.
	usageKeyRollupAdvisoryLockID int64 = 0x5553_4b52_4f4c_4c55 // "USKROLLU"
	// usageKeyRollupDisableEnv turns both the job and the readers off.
	usageKeyRollupDisableEnv = "USAGE_KEY_ROLLUP_DISABLED"
)

var (
	usageKeyRollupMinTime = time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC)
	usageKeyRollupMaxTime = time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)
)

func usageKeyRollupDisabled() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(usageKeyRollupDisableEnv)))
	return v == "1" || v == "true" || v == "yes" || v == "on"
}

func floorUsageKeyRollupHour(t time.Time) time.Time {
	return t.UTC().Truncate(usageKeyRollupBucket)
}

func ceilUsageKeyRollupHour(t time.Time) time.Time {
	f := floorUsageKeyRollupHour(t)
	if f.Equal(t) {
		return f
	}
	return f.Add(usageKeyRollupBucket)
}

// usageKeyRollupRange is a half-open time range [From, To).
type usageKeyRollupRange struct {
	From time.Time
	To   time.Time
}

// usageKeyRollupPlan says where each part of a query range is read from.
type usageKeyRollupPlan struct {
	// Rollup is the bucket_start range read from usage_key_hourly_rollups; nil if none.
	Rollup *usageKeyRollupRange
	// Raw are the created_at ranges read from usage_logs.
	Raw []usageKeyRollupRange
}

// planUsageKeyRollup splits [start, end) into whole hours below closedBefore,
// which come from the rollup, and the edges, which come from usage_logs. A zero
// start or end means unbounded. A zero closedBefore means nothing is rolled up.
func planUsageKeyRollup(start, end, closedBefore time.Time) usageKeyRollupPlan {
	if start.IsZero() {
		start = usageKeyRollupMinTime
	}
	if end.IsZero() {
		end = usageKeyRollupMaxTime
	}
	start, end = start.UTC(), end.UTC()
	if !end.After(start) {
		return usageKeyRollupPlan{}
	}
	if closedBefore.IsZero() {
		return usageKeyRollupPlan{Raw: []usageKeyRollupRange{{From: start, To: end}}}
	}
	rollupFrom := ceilUsageKeyRollupHour(start)
	rollupTo := floorUsageKeyRollupHour(end)
	if closed := floorUsageKeyRollupHour(closedBefore); closed.Before(rollupTo) {
		rollupTo = closed
	}
	if !rollupTo.After(rollupFrom) {
		return usageKeyRollupPlan{Raw: []usageKeyRollupRange{{From: start, To: end}}}
	}
	plan := usageKeyRollupPlan{Rollup: &usageKeyRollupRange{From: rollupFrom, To: rollupTo}}
	if rollupFrom.After(start) {
		plan.Raw = append(plan.Raw, usageKeyRollupRange{From: start, To: rollupFrom})
	}
	if end.After(rollupTo) {
		plan.Raw = append(plan.Raw, usageKeyRollupRange{From: rollupTo, To: end})
	}
	return plan
}

// usageKeyRollupUnion describes one aggregate read as a UNION ALL of a rollup
// part and raw parts. Both sides must return the same columns in the same order.
type usageKeyRollupUnion struct {
	RollupSelect string // columns over alias r (usage_key_hourly_rollups)
	RollupWhere  string // filter over r, may reference the base args
	RollupGroup  string // e.g. "GROUP BY r.model", or ""
	RawSelect    string // columns over alias ul (usage_logs)
	RawJoins     string // e.g. LEFT JOINs needed by RawSelect, or ""
	RawWhere     string // filter over ul, may reference the base args
	RawGroup     string // e.g. "GROUP BY 1", or ""
}

// build returns "part UNION ALL part ..." and the args (base args first).
// It returns "" when the plan has no parts.
func (u usageKeyRollupUnion) build(plan usageKeyRollupPlan, baseArgs []any) (string, []any) {
	args := append([]any{}, baseArgs...)
	next := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	parts := make([]string, 0, 1+len(plan.Raw))
	if plan.Rollup != nil {
		parts = append(parts, fmt.Sprintf(
			"SELECT %s FROM usage_key_hourly_rollups r WHERE %s AND r.bucket_start >= %s AND r.bucket_start < %s %s",
			u.RollupSelect, u.RollupWhere, next(plan.Rollup.From), next(plan.Rollup.To), u.RollupGroup,
		))
	}
	for _, raw := range plan.Raw {
		parts = append(parts, fmt.Sprintf(
			"SELECT %s FROM usage_logs ul %s WHERE %s AND ul.created_at >= %s AND ul.created_at < %s %s",
			u.RawSelect, u.RawJoins, u.RawWhere, next(raw.From), next(raw.To), u.RawGroup,
		))
	}
	if len(parts) == 0 {
		return "", args
	}
	return strings.Join(parts, "\nUNION ALL\n"), args
}

// usageKeyRollupClosedBefore returns the published watermark, or ok=false when
// readers must fall back to raw usage_logs (disabled, not started, or missing).
func usageKeyRollupClosedBefore(ctx context.Context, q sqlExecutor) (time.Time, bool) {
	if q == nil || usageKeyRollupDisabled() {
		return time.Time{}, false
	}
	var closed sql.NullTime
	if err := scanSingleRow(ctx, q, "SELECT closed_before FROM usage_key_rollup_state WHERE id = 1", nil, &closed); err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			slog.Warn("usage key rollup: read watermark failed, using raw usage_logs", "error", err)
		}
		return time.Time{}, false
	}
	if !closed.Valid || closed.Time.IsZero() {
		return time.Time{}, false
	}
	return closed.Time.UTC(), true
}

// usageKeyRollupSessionHourAligned reports whether the DB session time zone
// (the configured app time zone) has a whole-hour UTC offset now, so TO_CHAR
// day/hour buckets of an hourly rollup row match the rows inside it.
func usageKeyRollupSessionHourAligned(now time.Time) bool {
	_, offset := now.In(timezone.Location()).Zone()
	return offset%3600 == 0
}

const (
	// Columns: requests, input, output, cache_creation, cache_read, total_cost,
	// actual_cost, duration_ms_sum, duration_ms_count.
	usageKeyRollupTotalsRollupSelect = `
		COALESCE(SUM(r.requests), 0), COALESCE(SUM(r.input_tokens), 0), COALESCE(SUM(r.output_tokens), 0),
		COALESCE(SUM(r.cache_creation_tokens), 0), COALESCE(SUM(r.cache_read_tokens), 0),
		COALESCE(SUM(r.total_cost), 0), COALESCE(SUM(r.actual_cost), 0),
		COALESCE(SUM(r.duration_ms_sum), 0), COALESCE(SUM(r.duration_ms_count), 0)`
	usageKeyRollupTotalsRawSelect = `
		COUNT(*), COALESCE(SUM(ul.input_tokens), 0), COALESCE(SUM(ul.output_tokens), 0),
		COALESCE(SUM(ul.cache_creation_tokens), 0), COALESCE(SUM(ul.cache_read_tokens), 0),
		COALESCE(SUM(ul.total_cost), 0), COALESCE(SUM(ul.actual_cost), 0),
		COALESCE(SUM(ul.duration_ms), 0), COUNT(ul.duration_ms)`
)

type usageKeyRollupTotals struct {
	Requests            int64
	InputTokens         int64
	OutputTokens        int64
	CacheCreationTokens int64
	CacheReadTokens     int64
	TotalCost           float64
	ActualCost          float64
	AvgDurationMs       float64
}

// usageKeyRollupSumTotals sums usage over [start, end) for one user or one key.
// filterColumn is "user_id" or "api_key_id".
func usageKeyRollupSumTotals(ctx context.Context, q sqlExecutor, filterColumn string, id int64, start, end, closedBefore time.Time) (*usageKeyRollupTotals, error) {
	union := usageKeyRollupUnion{
		RollupSelect: usageKeyRollupTotalsRollupSelect,
		RollupWhere:  "r." + filterColumn + " = $1",
		RawSelect:    usageKeyRollupTotalsRawSelect,
		RawWhere:     "ul." + filterColumn + " = $1",
	}
	parts, args := union.build(planUsageKeyRollup(start, end, closedBefore), []any{id})
	out := &usageKeyRollupTotals{}
	if parts == "" {
		return out, nil
	}
	query := `
		SELECT
			COALESCE(SUM(p.requests), 0)::bigint,
			COALESCE(SUM(p.input_tokens), 0)::bigint,
			COALESCE(SUM(p.output_tokens), 0)::bigint,
			COALESCE(SUM(p.cache_creation_tokens), 0)::bigint,
			COALESCE(SUM(p.cache_read_tokens), 0)::bigint,
			COALESCE(SUM(p.total_cost), 0),
			COALESCE(SUM(p.actual_cost), 0),
			CASE WHEN COALESCE(SUM(p.duration_ms_count), 0) > 0
			     THEN SUM(p.duration_ms_sum)::float8 / SUM(p.duration_ms_count)
			     ELSE 0 END
		FROM (` + parts + `) AS p(requests, input_tokens, output_tokens, cache_creation_tokens, cache_read_tokens,
		                     total_cost, actual_cost, duration_ms_sum, duration_ms_count)`
	if err := scanSingleRow(ctx, q, query, args,
		&out.Requests, &out.InputTokens, &out.OutputTokens, &out.CacheCreationTokens, &out.CacheReadTokens,
		&out.TotalCost, &out.ActualCost, &out.AvgDurationMs,
	); err != nil {
		return nil, err
	}
	return out, nil
}

// fillDashboardStatsFromRollup fills the total/today usage fields of stats
// (and, for users, the per-platform breakdown). It returns handled=false when
// the rollup cannot be used; the caller then runs the raw queries.
func (r *usageLogRepository) fillDashboardStatsFromRollup(ctx context.Context, filterColumn string, id int64, today time.Time, withPlatforms bool, stats *UserDashboardStats) bool {
	closedBefore, ok := usageKeyRollupClosedBefore(ctx, r.sql)
	if !ok {
		return false
	}
	total, err := usageKeyRollupSumTotals(ctx, r.sql, filterColumn, id, time.Time{}, time.Time{}, closedBefore)
	if err != nil {
		slog.Warn("usage key rollup: total stats failed, using raw usage_logs", "filter", filterColumn, "id", id, "error", err)
		return false
	}
	todayTotals, err := usageKeyRollupSumTotals(ctx, r.sql, filterColumn, id, today, time.Time{}, closedBefore)
	if err != nil {
		slog.Warn("usage key rollup: today stats failed, using raw usage_logs", "filter", filterColumn, "id", id, "error", err)
		return false
	}
	var platforms []PlatformDashboardStats
	if withPlatforms {
		platforms, ok = r.userPlatformStatsFromRollup(ctx, id, today, time.Time{}, closedBefore)
		if !ok {
			return false
		}
	}

	stats.TotalRequests = total.Requests
	stats.TotalInputTokens = total.InputTokens
	stats.TotalOutputTokens = total.OutputTokens
	stats.TotalCacheCreationTokens = total.CacheCreationTokens
	stats.TotalCacheReadTokens = total.CacheReadTokens
	stats.TotalCost = total.TotalCost
	stats.TotalActualCost = total.ActualCost
	stats.AverageDurationMs = total.AvgDurationMs
	stats.TotalTokens = stats.TotalInputTokens + stats.TotalOutputTokens + stats.TotalCacheCreationTokens + stats.TotalCacheReadTokens

	stats.TodayRequests = todayTotals.Requests
	stats.TodayInputTokens = todayTotals.InputTokens
	stats.TodayOutputTokens = todayTotals.OutputTokens
	stats.TodayCacheCreationTokens = todayTotals.CacheCreationTokens
	stats.TodayCacheReadTokens = todayTotals.CacheReadTokens
	stats.TodayCost = todayTotals.TotalCost
	stats.TodayActualCost = todayTotals.ActualCost
	stats.TodayTokens = stats.TodayInputTokens + stats.TodayOutputTokens + stats.TodayCacheCreationTokens + stats.TodayCacheReadTokens

	if withPlatforms {
		stats.ByPlatform = append(stats.ByPlatform, platforms...)
	}
	return true
}

// userPlatformStatsFromRollup mirrors the raw per-platform query in
// GetUserDashboardStats: only rows with actual_cost > 0, platform must be set,
// ordered by total actual cost. A zero end means up to now.
func (r *usageLogRepository) userPlatformStatsFromRollup(ctx context.Context, userID int64, today, end, closedBefore time.Time) ([]PlatformDashboardStats, bool) {
	// The today split below compares bucket starts, so today must be on an hour.
	if !today.Equal(floorUsageKeyRollupHour(today)) {
		return nil, false
	}
	union := usageKeyRollupUnion{
		RollupSelect: `r.platform,
			SUM(r.requests),
			SUM(r.input_tokens + r.output_tokens + r.cache_creation_tokens + r.cache_read_tokens),
			SUM(r.actual_cost),
			COALESCE(SUM(r.requests) FILTER (WHERE r.bucket_start >= $2), 0),
			COALESCE(SUM(r.input_tokens + r.output_tokens + r.cache_creation_tokens + r.cache_read_tokens) FILTER (WHERE r.bucket_start >= $2), 0),
			COALESCE(SUM(r.actual_cost) FILTER (WHERE r.bucket_start >= $2), 0)`,
		RollupWhere: "r.user_id = $1 AND r.has_cost AND r.platform <> ''",
		RollupGroup: "GROUP BY r.platform",
		RawSelect: `COALESCE(` + usageLogEffectivePlatformExpr + `, ''),
			COUNT(*),
			SUM(ul.input_tokens + ul.output_tokens + ul.cache_creation_tokens + ul.cache_read_tokens),
			SUM(ul.actual_cost),
			COUNT(*) FILTER (WHERE ul.created_at >= $2),
			COALESCE(SUM(ul.input_tokens + ul.output_tokens + ul.cache_creation_tokens + ul.cache_read_tokens) FILTER (WHERE ul.created_at >= $2), 0),
			COALESCE(SUM(ul.actual_cost) FILTER (WHERE ul.created_at >= $2), 0)`,
		RawJoins: "LEFT JOIN groups g ON g.id = ul.group_id LEFT JOIN accounts a ON a.id = ul.account_id",
		RawWhere: "ul.user_id = $1 AND " + usageLogSuccessFilterUL,
		RawGroup: "GROUP BY 1",
	}
	parts, args := union.build(planUsageKeyRollup(time.Time{}, end, closedBefore), []any{userID, today})
	if parts == "" {
		return nil, true
	}
	query := `
		SELECT
			p.platform,
			COALESCE(SUM(p.requests), 0)::bigint,
			COALESCE(SUM(p.tokens), 0)::bigint,
			COALESCE(SUM(p.actual_cost), 0) AS total_actual_cost,
			COALESCE(SUM(p.today_requests), 0)::bigint,
			COALESCE(SUM(p.today_tokens), 0)::bigint,
			COALESCE(SUM(p.today_actual_cost), 0)
		FROM (` + parts + `) AS p(platform, requests, tokens, actual_cost, today_requests, today_tokens, today_actual_cost)
		WHERE p.platform <> ''
		GROUP BY p.platform
		ORDER BY total_actual_cost DESC`
	rows, err := r.sql.QueryContext(ctx, query, args...)
	if err != nil {
		slog.Warn("usage key rollup: platform stats failed, using raw usage_logs", "user_id", userID, "error", err)
		return nil, false
	}
	defer func() { _ = rows.Close() }()
	out := make([]PlatformDashboardStats, 0)
	for rows.Next() {
		var p PlatformDashboardStats
		if err := rows.Scan(&p.Platform, &p.TotalRequests, &p.TotalTokens, &p.TotalActualCost, &p.TodayRequests, &p.TodayTokens, &p.TodayActualCost); err != nil {
			slog.Warn("usage key rollup: scan platform stats failed", "user_id", userID, "error", err)
			return nil, false
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		slog.Warn("usage key rollup: platform stats rows failed", "user_id", userID, "error", err)
		return nil, false
	}
	return out, true
}

// usageKeyRollupSumActualCostByKeys returns SUM(actual_cost) per key over [start, end).
func usageKeyRollupSumActualCostByKeys(ctx context.Context, q sqlExecutor, apiKeyIDs []int64, start, end, closedBefore time.Time) (map[int64]float64, error) {
	union := usageKeyRollupUnion{
		RollupSelect: "r.api_key_id, SUM(r.actual_cost)",
		RollupWhere:  "r.api_key_id = ANY($1)",
		RollupGroup:  "GROUP BY r.api_key_id",
		RawSelect:    "ul.api_key_id, SUM(ul.actual_cost)",
		RawWhere:     "ul.api_key_id = ANY($1)",
		RawGroup:     "GROUP BY ul.api_key_id",
	}
	out := make(map[int64]float64, len(apiKeyIDs))
	parts, args := union.build(planUsageKeyRollup(start, end, closedBefore), []any{pq.Array(apiKeyIDs)})
	if parts == "" {
		return out, nil
	}
	query := `
		SELECT p.api_key_id, COALESCE(SUM(p.actual_cost), 0)
		FROM (` + parts + `) AS p(api_key_id, actual_cost)
		GROUP BY p.api_key_id`
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		var cost float64
		if err := rows.Scan(&id, &cost); err != nil {
			return nil, err
		}
		out[id] = cost
	}
	return out, rows.Err()
}

// batchAPIKeyUsageFromRollup is the rollup path of GetBatchAPIKeyUsageStats.
func (r *usageLogRepository) batchAPIKeyUsageFromRollup(ctx context.Context, apiKeyIDs []int64, startTime, endTime, today time.Time, result map[int64]*BatchAPIKeyUsageStats) bool {
	closedBefore, ok := usageKeyRollupClosedBefore(ctx, r.sql)
	if !ok {
		return false
	}
	window, err := usageKeyRollupSumActualCostByKeys(ctx, r.sql, apiKeyIDs, startTime, endTime, closedBefore)
	if err != nil {
		slog.Warn("usage key rollup: batch key cost failed, using raw usage_logs", "error", err)
		return false
	}
	todayCost, err := usageKeyRollupSumActualCostByKeys(ctx, r.sql, apiKeyIDs, today, time.Time{}, closedBefore)
	if err != nil {
		slog.Warn("usage key rollup: batch key today cost failed, using raw usage_logs", "error", err)
		return false
	}
	for id, stats := range result {
		stats.TotalActualCost = window[id]
		stats.TodayActualCost = todayCost[id]
	}
	return true
}

// GetAPIKeyModelStatsFast serves /v1/usage model_stats: per requested model over
// [startTime, endTime) for one key. AccountCost is left 0; that endpoint never
// shows it. ok=false means the caller should use the raw query.
func (r *usageLogRepository) GetAPIKeyModelStatsFast(ctx context.Context, apiKeyID int64, startTime, endTime time.Time) ([]ModelStat, bool, error) {
	closedBefore, ok := usageKeyRollupClosedBefore(ctx, r.sql)
	if !ok {
		return nil, false, nil
	}
	union := usageKeyRollupUnion{
		RollupSelect: `r.model, SUM(r.requests), SUM(r.input_tokens), SUM(r.output_tokens),
			SUM(r.cache_creation_tokens), SUM(r.cache_read_tokens), SUM(r.total_cost), SUM(r.actual_cost)`,
		RollupWhere: "r.api_key_id = $1",
		RollupGroup: "GROUP BY r.model",
		RawSelect: resolveModelDimensionExpressionWithAlias("", "ul") + `, COUNT(*), SUM(ul.input_tokens), SUM(ul.output_tokens),
			SUM(ul.cache_creation_tokens), SUM(ul.cache_read_tokens), SUM(ul.total_cost), SUM(ul.actual_cost)`,
		RawWhere: "ul.api_key_id = $1",
		RawGroup: "GROUP BY 1",
	}
	parts, args := union.build(planUsageKeyRollup(startTime, endTime, closedBefore), []any{apiKeyID})
	if parts == "" {
		return []ModelStat{}, true, nil
	}
	query := `
		SELECT
			p.model,
			COALESCE(SUM(p.requests), 0)::bigint,
			COALESCE(SUM(p.input_tokens), 0)::bigint,
			COALESCE(SUM(p.output_tokens), 0)::bigint,
			COALESCE(SUM(p.cache_creation_tokens), 0)::bigint,
			COALESCE(SUM(p.cache_read_tokens), 0)::bigint,
			COALESCE(SUM(p.input_tokens + p.output_tokens + p.cache_creation_tokens + p.cache_read_tokens), 0)::bigint AS total_tokens,
			COALESCE(SUM(p.total_cost), 0),
			COALESCE(SUM(p.actual_cost), 0),
			0::float8
		FROM (` + parts + `) AS p(model, requests, input_tokens, output_tokens, cache_creation_tokens, cache_read_tokens, total_cost, actual_cost)
		GROUP BY p.model
		ORDER BY total_tokens DESC`
	rows, err := r.sql.QueryContext(ctx, query, args...)
	if err != nil {
		slog.Warn("usage key rollup: key model stats failed, using raw usage_logs", "api_key_id", apiKeyID, "error", err)
		return nil, false, nil
	}
	defer func() { _ = rows.Close() }()
	stats, err := scanModelStatsRows(rows)
	if err != nil {
		return nil, false, err
	}
	return stats, true, nil
}

// GetAPIKeyDailyUsageFast serves the daily usage of one key ("day" buckets in
// the DB session time zone, same as GetUsageTrendWithFilters). ok=false means
// the caller should use the raw query.
func (r *usageLogRepository) GetAPIKeyDailyUsageFast(ctx context.Context, userID, apiKeyID int64, startTime, endTime time.Time) ([]TrendDataPoint, bool, error) {
	if !usageKeyRollupSessionHourAligned(time.Now()) {
		return nil, false, nil
	}
	closedBefore, ok := usageKeyRollupClosedBefore(ctx, r.sql)
	if !ok {
		return nil, false, nil
	}
	dateFormat := safeDateFormat("day")
	userFilterRollup, userFilterRaw := "", ""
	baseArgs := []any{apiKeyID}
	if userID > 0 {
		baseArgs = append(baseArgs, userID)
		userFilterRollup, userFilterRaw = " AND r.user_id = $2", " AND ul.user_id = $2"
	}
	union := usageKeyRollupUnion{
		RollupSelect: fmt.Sprintf(`TO_CHAR(r.bucket_start, '%s'), SUM(r.requests), SUM(r.input_tokens), SUM(r.output_tokens),
			SUM(r.cache_creation_tokens), SUM(r.cache_read_tokens), SUM(r.total_cost), SUM(r.actual_cost)`, dateFormat),
		RollupWhere: "r.api_key_id = $1" + userFilterRollup,
		RollupGroup: "GROUP BY 1",
		RawSelect: fmt.Sprintf(`TO_CHAR(ul.created_at, '%s'), COUNT(*), SUM(ul.input_tokens), SUM(ul.output_tokens),
			SUM(ul.cache_creation_tokens), SUM(ul.cache_read_tokens), SUM(ul.total_cost), SUM(ul.actual_cost)`, dateFormat),
		RawWhere: "ul.api_key_id = $1" + userFilterRaw,
		RawGroup: "GROUP BY 1",
	}
	parts, args := union.build(planUsageKeyRollup(startTime, endTime, closedBefore), baseArgs)
	if parts == "" {
		return []TrendDataPoint{}, true, nil
	}
	query := `
		SELECT
			p.date,
			COALESCE(SUM(p.requests), 0)::bigint,
			COALESCE(SUM(p.input_tokens), 0)::bigint,
			COALESCE(SUM(p.output_tokens), 0)::bigint,
			COALESCE(SUM(p.cache_creation_tokens), 0)::bigint,
			COALESCE(SUM(p.cache_read_tokens), 0)::bigint,
			COALESCE(SUM(p.input_tokens + p.output_tokens + p.cache_creation_tokens + p.cache_read_tokens), 0)::bigint,
			COALESCE(SUM(p.total_cost), 0),
			COALESCE(SUM(p.actual_cost), 0)
		FROM (` + parts + `) AS p(date, requests, input_tokens, output_tokens, cache_creation_tokens, cache_read_tokens, total_cost, actual_cost)
		GROUP BY p.date
		ORDER BY p.date ASC`
	rows, err := r.sql.QueryContext(ctx, query, args...)
	if err != nil {
		slog.Warn("usage key rollup: key daily usage failed, using raw usage_logs", "api_key_id", apiKeyID, "error", err)
		return nil, false, nil
	}
	defer func() { _ = rows.Close() }()
	points, err := scanTrendRows(rows)
	if err != nil {
		return nil, false, err
	}
	return points, true, nil
}

// --- Job side -----------------------------------------------------------------

// SyncUsageKeyRollups implements service.UsageKeyRollupSyncer. It rebuilds the
// last closed hour once more, closes every hour that ended more than
// usageKeyRollupCloseLag ago, then rebuilds dirty hours, until done or budget
// runs out. Each hour is one transaction, so a timeout loses no work.
func (r *dashboardAggregationRepository) SyncUsageKeyRollups(ctx context.Context, budget time.Duration) (service.UsageKeyRollupSyncResult, error) {
	var result service.UsageKeyRollupSyncResult
	if usageKeyRollupDisabled() {
		result.Disabled = true
		return result, nil
	}
	db, ok := r.sql.(*sql.DB)
	if !ok || db == nil {
		return result, errors.New("usage key rollup: sql.DB required")
	}
	deadline := time.Now().Add(budget)
	target := floorUsageKeyRollupHour(time.Now().Add(-usageKeyRollupCloseLag))

	var closed sql.NullTime
	if err := scanSingleRow(ctx, db, "SELECT closed_before FROM usage_key_rollup_state WHERE id = 1", nil, &closed); err != nil {
		return result, fmt.Errorf("read watermark: %w", err)
	}

	var next time.Time
	if closed.Valid {
		next = floorUsageKeyRollupHour(closed.Time)
		result.ClosedBefore = next
		// Recompute the newest closed hour again on every run (every few
		// minutes) so rows written late into it are picked up.
		if err := r.rebuildUsageKeyRollupHour(ctx, db, next.Add(-usageKeyRollupBucket), false); err != nil {
			return result, err
		}
		result.Hours++
	} else {
		var oldest sql.NullTime
		if err := scanSingleRow(ctx, db, "SELECT MIN(created_at) FROM usage_logs", nil, &oldest); err != nil {
			return result, fmt.Errorf("find oldest usage log: %w", err)
		}
		if !oldest.Valid {
			next = target
		} else {
			next = floorUsageKeyRollupHour(oldest.Time)
		}
	}

	for next.Before(target) {
		if time.Now().After(deadline) || ctx.Err() != nil {
			result.Behind = true
			return result, nil
		}
		if err := r.rebuildUsageKeyRollupHour(ctx, db, next, true); err != nil {
			return result, err
		}
		result.Hours++
		result.ClosedBefore = next.Add(usageKeyRollupBucket)
		next = next.Add(usageKeyRollupBucket)
	}
	if !closed.Valid && result.Hours == 0 {
		// Empty usage_logs: publish the watermark so readers switch over.
		if _, err := db.ExecContext(ctx, `UPDATE usage_key_rollup_state SET closed_before = $1, updated_at = NOW() WHERE id = 1 AND closed_before IS NULL`, target); err != nil {
			return result, fmt.Errorf("publish empty watermark: %w", err)
		}
		result.ClosedBefore = target
	}

	dirty, err := r.rebuildUsageKeyRollupDirtyHours(ctx, db, deadline)
	result.DirtyHours = dirty
	if err != nil {
		return result, err
	}
	return result, nil
}

// rebuildUsageKeyRollupHour replaces the rollup rows of one hour from
// usage_logs and, when advance is set, moves the watermark past it.
func (r *dashboardAggregationRepository) rebuildUsageKeyRollupHour(ctx context.Context, db *sql.DB, hour time.Time, advance bool) (err error) {
	hour = floorUsageKeyRollupHour(hour)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin rollup hour %s: %w", hour.Format(time.RFC3339), err)
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock($1)", usageKeyRollupAdvisoryLockID); err != nil {
		return fmt.Errorf("lock rollup hour: %w", err)
	}
	if err = rebuildUsageKeyRollupHourTx(ctx, tx, hour); err != nil {
		return err
	}
	if advance {
		if _, err = tx.ExecContext(ctx, `
			UPDATE usage_key_rollup_state
			SET closed_before = GREATEST(COALESCE(closed_before, $1), $1), updated_at = NOW()
			WHERE id = 1`, hour.Add(usageKeyRollupBucket)); err != nil {
			return fmt.Errorf("advance rollup watermark: %w", err)
		}
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("commit rollup hour %s: %w", hour.Format(time.RFC3339), err)
	}
	return nil
}

func rebuildUsageKeyRollupHourTx(ctx context.Context, tx *sql.Tx, hour time.Time) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM usage_key_hourly_rollups WHERE bucket_start = $1", hour); err != nil {
		return fmt.Errorf("clear rollup hour: %w", err)
	}
	query := `
		INSERT INTO usage_key_hourly_rollups (
			bucket_start, api_key_id, user_id, model, platform, has_cost,
			requests, input_tokens, output_tokens, cache_creation_tokens, cache_read_tokens,
			total_cost, actual_cost, duration_ms_sum, duration_ms_count
		)
		SELECT
			$1::timestamptz,
			ul.api_key_id,
			ul.user_id,
			` + resolveModelDimensionExpressionWithAlias("", "ul") + `,
			COALESCE(` + usageLogEffectivePlatformExpr + `, ''),
			ul.actual_cost > 0,
			COUNT(*),
			COALESCE(SUM(ul.input_tokens), 0),
			COALESCE(SUM(ul.output_tokens), 0),
			COALESCE(SUM(ul.cache_creation_tokens), 0),
			COALESCE(SUM(ul.cache_read_tokens), 0),
			COALESCE(SUM(ul.total_cost), 0),
			COALESCE(SUM(ul.actual_cost), 0),
			COALESCE(SUM(ul.duration_ms), 0),
			COUNT(ul.duration_ms)
		FROM usage_logs ul
		LEFT JOIN groups g ON g.id = ul.group_id
		LEFT JOIN accounts a ON a.id = ul.account_id
		WHERE ul.created_at >= $1 AND ul.created_at < $2
		GROUP BY 2, 3, 4, 5, 6`
	if _, err := tx.ExecContext(ctx, query, hour, hour.Add(usageKeyRollupBucket)); err != nil {
		return fmt.Errorf("aggregate rollup hour %s: %w", hour.Format(time.RFC3339), err)
	}
	return nil
}

// rebuildUsageKeyRollupDirtyHours recomputes hours marked by the usage_logs
// DELETE trigger that are already below the watermark. A mark that is
// refreshed while its hour is being rebuilt survives for the next run.
func (r *dashboardAggregationRepository) rebuildUsageKeyRollupDirtyHours(ctx context.Context, db *sql.DB, deadline time.Time) (int, error) {
	rebuilt := 0
	for {
		if time.Now().After(deadline) || ctx.Err() != nil {
			return rebuilt, nil
		}
		var hour, markedAt time.Time
		err := scanSingleRow(ctx, db, `
			SELECT d.bucket_start, d.marked_at
			FROM usage_key_rollup_dirty_hours d
			JOIN usage_key_rollup_state s ON s.id = 1
			WHERE s.closed_before IS NOT NULL AND d.bucket_start < s.closed_before
			ORDER BY d.bucket_start
			LIMIT 1`, nil, &hour, &markedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return rebuilt, nil
		}
		if err != nil {
			return rebuilt, fmt.Errorf("read dirty rollup hour: %w", err)
		}
		if err := r.rebuildUsageKeyRollupDirtyHour(ctx, db, hour, markedAt); err != nil {
			return rebuilt, err
		}
		rebuilt++
	}
}

func (r *dashboardAggregationRepository) rebuildUsageKeyRollupDirtyHour(ctx context.Context, db *sql.DB, hour, markedAt time.Time) (err error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin dirty rollup hour: %w", err)
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock($1)", usageKeyRollupAdvisoryLockID); err != nil {
		return fmt.Errorf("lock dirty rollup hour: %w", err)
	}
	if err = rebuildUsageKeyRollupHourTx(ctx, tx, hour); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM usage_key_rollup_dirty_hours WHERE bucket_start = $1 AND marked_at = $2`, hour, markedAt); err != nil {
		return fmt.Errorf("clear dirty rollup hour: %w", err)
	}
	return tx.Commit()
}
