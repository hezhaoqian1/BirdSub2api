package repository

// Fork: readers of usage_admin_hourly_rollups (migration 260). Every reader
// returns ok=false when the rollup cannot serve the request faithfully, and the
// caller then runs the unchanged raw query. See usage_admin_rollup.go for the
// table contract and the sync job.
//
// Every reader is shaped the same way: a CTE `src` holds base-granularity rows
// from the rollup (complete hours) UNION ALL usage_logs (the open edges of the
// range), and the outer query then groups/joins exactly as the original raw
// query did. That keeps the semantics identical while only the complete hours
// are pre-aggregated.

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
)

// usageAdminRollupSrcColumns is the CTE contract:
// requests, input, output, cache_creation, cache_read, total_cost, actual_cost,
// account_cost, duration_ms_sum, duration_ms_count.
const (
	usageAdminRollupSrcRollupMeasures = `
		r.requests, r.input_tokens, r.output_tokens, r.cache_creation_tokens, r.cache_read_tokens,
		r.total_cost, r.actual_cost, r.account_cost, r.duration_ms_sum, r.duration_ms_count`
	usageAdminRollupSrcRawMeasures = `
		1, COALESCE(ul.input_tokens, 0), COALESCE(ul.output_tokens, 0),
		COALESCE(ul.cache_creation_tokens, 0), COALESCE(ul.cache_read_tokens, 0),
		COALESCE(ul.total_cost, 0), COALESCE(ul.actual_cost, 0),
		COALESCE(COALESCE(ul.account_stats_cost, ul.total_cost) * COALESCE(ul.account_rate_multiplier, 1), 0),
		COALESCE(ul.duration_ms, 0), CASE WHEN ul.duration_ms IS NULL THEN 0 ELSE 1 END`
)

// usageAdminRollupSrc builds `WITH src(...) AS (rollup ∪ raw)` and its args.
// It returns "" when the plan has no parts at all.
func usageAdminRollupSrc(plan usageAdminRollupPlan, args []any, rollupSelect, rawSelect, rollupWhere, rawWhere string) (string, []any) {
	rollupCols := usageAdminRollupJoinColumns(rollupSelect, usageAdminRollupSrcRollupMeasures)
	rawCols := usageAdminRollupJoinColumns(rawSelect, usageAdminRollupSrcRawMeasures)
	union := usageAdminRollupUnion{
		RollupSelect: rollupCols,
		RollupWhere:  rollupWhere,
		RawSelect:    rawCols,
		RawWhere:     rawWhere,
	}
	parts, fullArgs := union.build(plan, args)
	if parts == "" {
		return "", fullArgs
	}
	return parts, fullArgs
}

// usageAdminRollupJoinColumns joins a select list, skipping empty pieces.
func usageAdminRollupJoinColumns(parts ...string) string {
	kept := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			kept = append(kept, p)
		}
	}
	return strings.Join(kept, ", ")
}

// usageAdminRollupPlanFor resolves the plan once per request. ok=false means the
// caller must use the raw query.
func (r *usageLogRepository) usageAdminRollupPlanFor(ctx context.Context, filters UsageLogFilters) (usageAdminRollupFilters, usageAdminRollupPlan, bool) {
	state, ok := usageAdminRollupStateOf(ctx, r.sql)
	if !ok {
		return usageAdminRollupFilters{}, usageAdminRollupPlan{}, false
	}
	translated, ok := tryUsageAdminRollupFilters(filters)
	if !ok {
		return usageAdminRollupFilters{}, usageAdminRollupPlan{}, false
	}
	start, end := usageAdminRollupTimeBounds(filters)
	plan := planUsageAdminRollup(start, end, state)
	if plan.Rollup == nil {
		// Nothing in the range is closed yet (or the range is empty): the raw
		// query is already the cheapest faithful path.
		return translated, plan, false
	}
	return translated, plan, true
}

// usageAdminRollupTimeBounds reads the requested range, zero meaning unbounded.
func usageAdminRollupTimeBounds(filters UsageLogFilters) (start, end time.Time) {
	if filters.StartTime != nil {
		start = *filters.StartTime
	}
	if filters.EndTime != nil {
		end = *filters.EndTime
	}
	return start, end
}

// --- /admin/usage/stats -------------------------------------------------------

// getStatsWithFiltersFromRollup serves GetStatsWithFilters: grand totals plus
// the inbound / upstream / path breakdowns, with the same GROUPING SETS shape.
func (r *usageLogRepository) getStatsWithFiltersFromRollup(ctx context.Context, filters UsageLogFilters) (*UsageStats, bool) {
	translated, plan, ok := r.usageAdminRollupPlanFor(ctx, filters)
	if !ok {
		return nil, false
	}
	parts, args := usageAdminRollupSrc(plan, translated.Args,
		"r.inbound_endpoint, r.upstream_endpoint",
		usageAdminRollupInboundEndpointExpr+", "+usageAdminRollupUpstreamEndpointExpr,
		usageAdminRollupWhere(translated.Rollup), usageAdminRollupWhere(translated.Raw))
	if parts == "" {
		// Same shape the raw GROUPING SETS query returns for an empty range.
		zero := 0.0
		return &UsageStats{TotalAccountCost: &zero}, true
	}
	query := `
		WITH src(inbound_endpoint, upstream_endpoint, requests, input_tokens, output_tokens,
		         cache_creation_tokens, cache_read_tokens, total_cost, actual_cost, account_cost,
		         duration_ms_sum, duration_ms_count) AS (` + parts + `)
		SELECT
			GROUPING(inbound_endpoint) AS inbound_grouped,
			GROUPING(upstream_endpoint) AS upstream_grouped,
			inbound_endpoint,
			upstream_endpoint,
			COALESCE(SUM(requests), 0)::bigint,
			COALESCE(SUM(input_tokens), 0)::bigint,
			COALESCE(SUM(output_tokens), 0)::bigint,
			COALESCE(SUM(cache_creation_tokens), 0)::bigint,
			COALESCE(SUM(cache_read_tokens), 0)::bigint,
			COALESCE(SUM(total_cost), 0),
			COALESCE(SUM(actual_cost), 0),
			COALESCE(SUM(account_cost), 0),
			CASE WHEN COALESCE(SUM(duration_ms_count), 0) > 0
			     THEN SUM(duration_ms_sum)::float8 / SUM(duration_ms_count)
			     ELSE 0 END
		FROM src
		GROUP BY GROUPING SETS (
			(),
			(inbound_endpoint),
			(upstream_endpoint),
			(inbound_endpoint, upstream_endpoint)
		)`

	rows, err := r.sql.QueryContext(ctx, query, args...)
	if err != nil {
		slog.Warn("usage admin rollup: stats failed, using raw usage_logs", "error", err)
		return nil, false
	}
	defer func() { _ = rows.Close() }()

	stats := &UsageStats{}
	var totalAccountCost float64
	for rows.Next() {
		var (
			inboundGrouped, upstreamGrouped                                      int
			inboundEndpoint, upstreamEndpoint                                    sql.NullString
			requests, inputTokens, outputTokens, cacheCreationTokens, cacheReads int64
			cost, actualCost, accountCost, averageDurationMs                     float64
		)
		if err := rows.Scan(&inboundGrouped, &upstreamGrouped, &inboundEndpoint, &upstreamEndpoint,
			&requests, &inputTokens, &outputTokens, &cacheCreationTokens, &cacheReads,
			&cost, &actualCost, &accountCost, &averageDurationMs); err != nil {
			slog.Warn("usage admin rollup: scan stats failed, using raw usage_logs", "error", err)
			return nil, false
		}
		totalTokens := inputTokens + outputTokens + cacheCreationTokens + cacheReads
		switch {
		case inboundGrouped == 1 && upstreamGrouped == 1:
			stats.TotalRequests = requests
			stats.TotalInputTokens = inputTokens
			stats.TotalOutputTokens = outputTokens
			stats.TotalCacheCreationTokens = cacheCreationTokens
			stats.TotalCacheReadTokens = cacheReads
			stats.TotalCacheTokens = cacheCreationTokens + cacheReads
			stats.TotalCost = cost
			stats.TotalActualCost = actualCost
			totalAccountCost = accountCost
			stats.AverageDurationMs = averageDurationMs
		case inboundGrouped == 0 && upstreamGrouped == 1:
			stats.Endpoints = append(stats.Endpoints, EndpointStat{
				Endpoint: inboundEndpoint.String, Requests: requests, TotalTokens: totalTokens,
				Cost: cost, ActualCost: actualCost, AccountCost: accountCost,
			})
		case inboundGrouped == 1 && upstreamGrouped == 0:
			stats.UpstreamEndpoints = append(stats.UpstreamEndpoints, EndpointStat{
				Endpoint: upstreamEndpoint.String, Requests: requests, TotalTokens: totalTokens,
				Cost: cost, ActualCost: actualCost, AccountCost: accountCost,
			})
		case inboundGrouped == 0 && upstreamGrouped == 0:
			stats.EndpointPaths = append(stats.EndpointPaths, EndpointStat{
				Endpoint: inboundEndpoint.String + " -> " + upstreamEndpoint.String,
				Requests: requests, TotalTokens: totalTokens, Cost: cost, ActualCost: actualCost, AccountCost: accountCost,
			})
		}
	}
	if err := rows.Err(); err != nil {
		slog.Warn("usage admin rollup: stats rows failed, using raw usage_logs", "error", err)
		return nil, false
	}

	sortEndpointStats := func(values []EndpointStat) {
		sort.Slice(values, func(i, j int) bool {
			if values[i].Requests != values[j].Requests {
				return values[i].Requests > values[j].Requests
			}
			return values[i].Endpoint < values[j].Endpoint
		})
	}
	sortEndpointStats(stats.Endpoints)
	sortEndpointStats(stats.UpstreamEndpoints)
	sortEndpointStats(stats.EndpointPaths)

	stats.TotalAccountCost = &totalAccountCost
	stats.TotalTokens = stats.TotalInputTokens + stats.TotalOutputTokens + stats.TotalCacheTokens
	return stats, true
}

// --- /admin/dashboard/models --------------------------------------------------

// getModelStatsFromRollup serves getModelStatsWithFiltersBySource.
func (r *usageLogRepository) getModelStatsFromRollup(ctx context.Context, filters UsageLogFilters, source string) ([]ModelStat, bool) {
	translated, plan, ok := r.usageAdminRollupPlanFor(ctx, filters)
	if !ok {
		return nil, false
	}
	rollupModel, rawModel := "", resolveModelDimensionExpressionWithAlias(source, "ul")
	switch usagestats.NormalizeModelSource(source) {
	case usagestats.ModelSourceUpstream:
		rollupModel = "r.upstream_model"
	case usagestats.ModelSourceMapping:
		rollupModel = "(r.requested_model || ' -> ' || r.upstream_model)"
	default:
		rollupModel = "r.requested_model"
	}
	parts, args := usageAdminRollupSrc(plan, translated.Args,
		rollupModel, rawModel, usageAdminRollupWhere(translated.Rollup), usageAdminRollupWhere(translated.Raw))
	if parts == "" {
		return []ModelStat{}, true
	}
	query := `
		WITH src(model, requests, input_tokens, output_tokens, cache_creation_tokens, cache_read_tokens,
		         total_cost, actual_cost, account_cost, duration_ms_sum, duration_ms_count) AS (` + parts + `)
		SELECT
			model,
			COALESCE(SUM(requests), 0)::bigint,
			COALESCE(SUM(input_tokens), 0)::bigint,
			COALESCE(SUM(output_tokens), 0)::bigint,
			COALESCE(SUM(cache_creation_tokens), 0)::bigint,
			COALESCE(SUM(cache_read_tokens), 0)::bigint,
			COALESCE(SUM(input_tokens + output_tokens + cache_creation_tokens + cache_read_tokens), 0)::bigint,
			COALESCE(SUM(total_cost), 0),
			COALESCE(SUM(actual_cost), 0),
			COALESCE(SUM(account_cost), 0)
		FROM src
		GROUP BY model
		ORDER BY 7 DESC`
	rows, err := r.sql.QueryContext(ctx, query, args...)
	if err != nil {
		slog.Warn("usage admin rollup: model stats failed, using raw usage_logs", "error", err)
		return nil, false
	}
	defer func() { _ = rows.Close() }()
	results, err := scanModelStatsRows(rows)
	if err != nil {
		slog.Warn("usage admin rollup: scan model stats failed, using raw usage_logs", "error", err)
		return nil, false
	}
	return results, true
}

// --- /admin/dashboard/groups --------------------------------------------------

// getGroupStatsFromRollup serves getGroupStatsWithFilters.
func (r *usageLogRepository) getGroupStatsFromRollup(ctx context.Context, filters UsageLogFilters) ([]usagestats.GroupStat, bool) {
	translated, plan, ok := r.usageAdminRollupPlanFor(ctx, filters)
	if !ok {
		return nil, false
	}
	parts, args := usageAdminRollupSrc(plan, translated.Args,
		"r.group_id", "COALESCE(ul.group_id, 0)",
		usageAdminRollupWhere(translated.Rollup), usageAdminRollupWhere(translated.Raw))
	if parts == "" {
		return []usagestats.GroupStat{}, true
	}
	query := `
		WITH src(group_id, requests, input_tokens, output_tokens, cache_creation_tokens, cache_read_tokens,
		         total_cost, actual_cost, account_cost, duration_ms_sum, duration_ms_count) AS (` + parts + `),
		agg AS (
			SELECT
				group_id,
				COALESCE(SUM(requests), 0)::bigint AS requests,
				COALESCE(SUM(input_tokens + output_tokens + cache_creation_tokens + cache_read_tokens), 0)::bigint AS total_tokens,
				COALESCE(SUM(total_cost), 0) AS cost,
				COALESCE(SUM(actual_cost), 0) AS actual_cost,
				COALESCE(SUM(account_cost), 0) AS account_cost
			FROM src
			GROUP BY group_id
		)
		SELECT a.group_id, COALESCE(g.name, ''), a.requests, a.total_tokens, a.cost, a.actual_cost, a.account_cost
		FROM agg a
		LEFT JOIN groups g ON g.id = a.group_id
		ORDER BY a.total_tokens DESC, a.group_id ASC`
	rows, err := r.sql.QueryContext(ctx, query, args...)
	if err != nil {
		slog.Warn("usage admin rollup: group stats failed, using raw usage_logs", "error", err)
		return nil, false
	}
	defer func() { _ = rows.Close() }()
	out := make([]usagestats.GroupStat, 0)
	for rows.Next() {
		var row usagestats.GroupStat
		if err := rows.Scan(&row.GroupID, &row.GroupName, &row.Requests, &row.TotalTokens,
			&row.Cost, &row.ActualCost, &row.AccountCost); err != nil {
			slog.Warn("usage admin rollup: scan group stats failed, using raw usage_logs", "error", err)
			return nil, false
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		slog.Warn("usage admin rollup: group stats rows failed, using raw usage_logs", "error", err)
		return nil, false
	}
	return out, true
}

// --- /admin/dashboard/accounts ------------------------------------------------

// getAccountStatsFromRollup serves GetAccountStatsWithUsageFilters.
func (r *usageLogRepository) getAccountStatsFromRollup(ctx context.Context, filters UsageLogFilters) ([]usagestats.AccountStat, bool) {
	translated, plan, ok := r.usageAdminRollupPlanFor(ctx, filters)
	if !ok {
		return nil, false
	}
	parts, args := usageAdminRollupSrc(plan, translated.Args,
		"r.account_id", "COALESCE(ul.account_id, 0)",
		usageAdminRollupWhere(translated.Rollup), usageAdminRollupWhere(translated.Raw))
	if parts == "" {
		return []usagestats.AccountStat{}, true
	}
	query := `
		WITH src(account_id, requests, input_tokens, output_tokens, cache_creation_tokens, cache_read_tokens,
		         total_cost, actual_cost, account_cost, duration_ms_sum, duration_ms_count) AS (` + parts + `),
		agg AS (
			SELECT
				account_id,
				COALESCE(SUM(requests), 0)::bigint AS requests,
				COALESCE(SUM(input_tokens + output_tokens + cache_creation_tokens + cache_read_tokens), 0)::bigint AS total_tokens,
				COALESCE(SUM(total_cost), 0) AS cost,
				COALESCE(SUM(actual_cost), 0) AS actual_cost,
				COALESCE(SUM(account_cost), 0) AS account_cost
			FROM src
			GROUP BY account_id
		)
		SELECT a.account_id, COALESCE(ac.name, ''), a.requests, a.total_tokens, a.cost, a.actual_cost, a.account_cost
		FROM agg a
		LEFT JOIN accounts ac ON ac.id = a.account_id
		ORDER BY a.account_cost DESC, a.account_id ASC`
	rows, err := r.sql.QueryContext(ctx, query, args...)
	if err != nil {
		slog.Warn("usage admin rollup: account stats failed, using raw usage_logs", "error", err)
		return nil, false
	}
	defer func() { _ = rows.Close() }()
	out := make([]usagestats.AccountStat, 0)
	for rows.Next() {
		var row usagestats.AccountStat
		if err := rows.Scan(&row.AccountID, &row.AccountName, &row.Requests, &row.TotalTokens,
			&row.Cost, &row.ActualCost, &row.AccountCost); err != nil {
			slog.Warn("usage admin rollup: scan account stats failed, using raw usage_logs", "error", err)
			return nil, false
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		slog.Warn("usage admin rollup: account stats rows failed, using raw usage_logs", "error", err)
		return nil, false
	}
	return out, true
}

// --- /admin/dashboard/trend ---------------------------------------------------

// getUsageTrendFromRollup serves getUsageTrendWithFilters for any whole-hour
// session offset (hour and day buckets both stay on hour boundaries then).
func (r *usageLogRepository) getUsageTrendFromRollup(ctx context.Context, filters UsageLogFilters, granularity string) ([]TrendDataPoint, bool) {
	if !usageAdminRollupSessionHourAligned(time.Now()) {
		return nil, false
	}
	dateFormat := safeDateFormat(granularity)
	translated, plan, ok := r.usageAdminRollupPlanFor(ctx, filters)
	if !ok {
		return nil, false
	}
	parts, args := usageAdminRollupSrc(plan, translated.Args,
		fmt.Sprintf("TO_CHAR(r.bucket_start, '%s')", dateFormat),
		fmt.Sprintf("TO_CHAR(ul.created_at, '%s')", dateFormat),
		usageAdminRollupWhere(translated.Rollup), usageAdminRollupWhere(translated.Raw))
	if parts == "" {
		return []TrendDataPoint{}, true
	}
	query := `
		WITH src(date, requests, input_tokens, output_tokens, cache_creation_tokens, cache_read_tokens,
		         total_cost, actual_cost, account_cost, duration_ms_sum, duration_ms_count) AS (` + parts + `)
		SELECT
			date,
			COALESCE(SUM(requests), 0)::bigint,
			COALESCE(SUM(input_tokens), 0)::bigint,
			COALESCE(SUM(output_tokens), 0)::bigint,
			COALESCE(SUM(cache_creation_tokens), 0)::bigint,
			COALESCE(SUM(cache_read_tokens), 0)::bigint,
			COALESCE(SUM(input_tokens + output_tokens + cache_creation_tokens + cache_read_tokens), 0)::bigint,
			COALESCE(SUM(total_cost), 0),
			COALESCE(SUM(actual_cost), 0)
		FROM src
		GROUP BY date
		ORDER BY date ASC`
	rows, err := r.sql.QueryContext(ctx, query, args...)
	if err != nil {
		slog.Warn("usage admin rollup: trend failed, using raw usage_logs", "error", err)
		return nil, false
	}
	defer func() { _ = rows.Close() }()
	points, err := scanTrendRows(rows)
	if err != nil {
		slog.Warn("usage admin rollup: scan trend failed, using raw usage_logs", "error", err)
		return nil, false
	}
	return points, true
}

// --- /admin/dashboard/users-ranking -------------------------------------------

// getUserSpendingRankingFromRollup serves GetUserSpendingRanking.
func (r *usageLogRepository) getUserSpendingRankingFromRollup(ctx context.Context, startTime, endTime time.Time, limit int) (*UserSpendingRankingResponse, bool) {
	if limit <= 0 {
		limit = 12
	}
	filters := UsageLogFilters{StartTime: &startTime, EndTime: &endTime}
	translated, plan, ok := r.usageAdminRollupPlanFor(ctx, filters)
	if !ok {
		return nil, false
	}
	parts, args := usageAdminRollupSrc(plan, translated.Args,
		"r.user_id", "ul.user_id",
		usageAdminRollupWhere(translated.Rollup), usageAdminRollupWhere(translated.Raw))
	if parts == "" {
		return &UserSpendingRankingResponse{Ranking: []UserSpendingRankingItem{}}, true
	}
	args = append(args, limit)
	query := fmt.Sprintf(`
		WITH src(user_id, requests, input_tokens, output_tokens, cache_creation_tokens, cache_read_tokens,
		         total_cost, actual_cost, account_cost, duration_ms_sum, duration_ms_count) AS (%s),
		user_spend AS (
			SELECT
				user_id,
				COALESCE(SUM(actual_cost), 0) AS actual_cost,
				COALESCE(SUM(requests), 0)::bigint AS requests,
				COALESCE(SUM(input_tokens + output_tokens + cache_creation_tokens + cache_read_tokens), 0)::bigint AS tokens
			FROM src
			GROUP BY user_id
		),
		ranked AS (
			SELECT
				s.user_id,
				COALESCE(us.email, '') AS email,
				COALESCE(us.username, '') AS username,
				s.actual_cost, s.requests, s.tokens,
				COALESCE(SUM(s.actual_cost) OVER (), 0) AS total_actual_cost,
				COALESCE(SUM(s.requests) OVER (), 0) AS total_requests,
				COALESCE(SUM(s.tokens) OVER (), 0) AS total_tokens
			FROM user_spend s
			LEFT JOIN users us ON us.id = s.user_id
			ORDER BY s.actual_cost DESC, s.tokens DESC, s.user_id ASC
			LIMIT $%d
		)
		SELECT user_id, email, username, actual_cost, requests, tokens, total_actual_cost, total_requests, total_tokens
		FROM ranked
		ORDER BY actual_cost DESC, tokens DESC, user_id ASC`, parts, len(args))

	rows, err := r.sql.QueryContext(ctx, query, args...)
	if err != nil {
		slog.Warn("usage admin rollup: users ranking failed, using raw usage_logs", "error", err)
		return nil, false
	}
	defer func() { _ = rows.Close() }()
	ranking := make([]UserSpendingRankingItem, 0)
	var totalActualCost float64
	var totalRequests, totalTokens int64
	for rows.Next() {
		var row UserSpendingRankingItem
		if err := rows.Scan(&row.UserID, &row.Email, &row.Username, &row.ActualCost, &row.Requests, &row.Tokens,
			&totalActualCost, &totalRequests, &totalTokens); err != nil {
			slog.Warn("usage admin rollup: scan users ranking failed, using raw usage_logs", "error", err)
			return nil, false
		}
		ranking = append(ranking, row)
	}
	if err := rows.Err(); err != nil {
		slog.Warn("usage admin rollup: users ranking rows failed, using raw usage_logs", "error", err)
		return nil, false
	}
	return &UserSpendingRankingResponse{
		Ranking:         ranking,
		TotalActualCost: totalActualCost,
		TotalRequests:   totalRequests,
		TotalTokens:     totalTokens,
	}, true
}

// --- /admin/dashboard/users-trend ---------------------------------------------

// getUserUsageTrendFromRollup serves GetUserUsageTrend (top-N users per period).
func (r *usageLogRepository) getUserUsageTrendFromRollup(ctx context.Context, startTime, endTime time.Time, granularity string, limit int, metric string) ([]UserUsageTrendPoint, bool) {
	if !usageAdminRollupSessionHourAligned(time.Now()) {
		return nil, false
	}
	dateFormat := safeDateFormat(granularity)
	rankExpr := "COALESCE(SUM(input_tokens + output_tokens + cache_creation_tokens + cache_read_tokens), 0)"
	if metric == "actual_cost" {
		rankExpr = "COALESCE(SUM(actual_cost), 0)"
	}
	filters := UsageLogFilters{StartTime: &startTime, EndTime: &endTime}
	translated, plan, ok := r.usageAdminRollupPlanFor(ctx, filters)
	if !ok {
		return nil, false
	}
	parts, args := usageAdminRollupSrc(plan, translated.Args,
		fmt.Sprintf("TO_CHAR(r.bucket_start, '%s'), r.user_id", dateFormat),
		fmt.Sprintf("TO_CHAR(ul.created_at, '%s'), ul.user_id", dateFormat),
		usageAdminRollupWhere(translated.Rollup), usageAdminRollupWhere(translated.Raw))
	if parts == "" {
		return []UserUsageTrendPoint{}, true
	}
	args = append(args, limit)
	query := fmt.Sprintf(`
		WITH src(date, user_id, requests, input_tokens, output_tokens, cache_creation_tokens, cache_read_tokens,
		         total_cost, actual_cost, account_cost, duration_ms_sum, duration_ms_count) AS (%s),
		by_user AS (
			SELECT user_id, %s AS rank_value
			FROM src
			GROUP BY user_id
		),
		top_users AS (
			SELECT user_id FROM by_user ORDER BY rank_value DESC, user_id ASC LIMIT $%d
		)
		SELECT
			s.date,
			s.user_id,
			COALESCE(us.email, ''),
			COALESCE(us.username, ''),
			COALESCE(SUM(s.requests), 0)::bigint,
			COALESCE(SUM(s.input_tokens + s.output_tokens + s.cache_creation_tokens + s.cache_read_tokens), 0)::bigint,
			COALESCE(SUM(s.total_cost), 0),
			COALESCE(SUM(s.actual_cost), 0)
		FROM src s
		LEFT JOIN users us ON us.id = s.user_id
		WHERE s.user_id IN (SELECT user_id FROM top_users)
		GROUP BY s.date, s.user_id, us.email, us.username
		ORDER BY s.date ASC, 6 DESC, s.user_id ASC`, parts, rankExpr, len(args))

	rows, err := r.sql.QueryContext(ctx, query, args...)
	if err != nil {
		slog.Warn("usage admin rollup: users trend failed, using raw usage_logs", "error", err)
		return nil, false
	}
	defer func() { _ = rows.Close() }()
	out := make([]UserUsageTrendPoint, 0)
	for rows.Next() {
		var row UserUsageTrendPoint
		if err := rows.Scan(&row.Date, &row.UserID, &row.Email, &row.Username, &row.Requests, &row.Tokens,
			&row.Cost, &row.ActualCost); err != nil {
			slog.Warn("usage admin rollup: scan users trend failed, using raw usage_logs", "error", err)
			return nil, false
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		slog.Warn("usage admin rollup: users trend rows failed, using raw usage_logs", "error", err)
		return nil, false
	}
	return out, true
}

// --- /admin/dashboard/api-keys-trend ------------------------------------------

// getAPIKeyUsageTrendFromRollup serves GetAPIKeyUsageTrend (top-N keys).
func (r *usageLogRepository) getAPIKeyUsageTrendFromRollup(ctx context.Context, startTime, endTime time.Time, granularity string, limit int) ([]APIKeyUsageTrendPoint, bool) {
	if !usageAdminRollupSessionHourAligned(time.Now()) {
		return nil, false
	}
	dateFormat := safeDateFormat(granularity)
	filters := UsageLogFilters{StartTime: &startTime, EndTime: &endTime}
	translated, plan, ok := r.usageAdminRollupPlanFor(ctx, filters)
	if !ok {
		return nil, false
	}
	parts, args := usageAdminRollupSrc(plan, translated.Args,
		fmt.Sprintf("TO_CHAR(r.bucket_start, '%s'), r.api_key_id", dateFormat),
		fmt.Sprintf("TO_CHAR(ul.created_at, '%s'), ul.api_key_id", dateFormat),
		usageAdminRollupWhere(translated.Rollup), usageAdminRollupWhere(translated.Raw))
	if parts == "" {
		return []APIKeyUsageTrendPoint{}, true
	}
	args = append(args, limit)
	query := fmt.Sprintf(`
		WITH src(date, api_key_id, requests, input_tokens, output_tokens, cache_creation_tokens, cache_read_tokens,
		         total_cost, actual_cost, account_cost, duration_ms_sum, duration_ms_count) AS (%s),
		by_key AS (
			SELECT api_key_id,
				COALESCE(SUM(input_tokens + output_tokens + cache_creation_tokens + cache_read_tokens), 0) AS tokens
			FROM src GROUP BY api_key_id
		),
		top_keys AS (
			SELECT api_key_id FROM by_key ORDER BY tokens DESC LIMIT $%d
		)
		SELECT
			s.date,
			s.api_key_id,
			COALESCE(k.name, ''),
			COALESCE(SUM(s.requests), 0)::bigint,
			COALESCE(SUM(s.input_tokens + s.output_tokens + s.cache_creation_tokens + s.cache_read_tokens), 0)::bigint
		FROM src s
		LEFT JOIN api_keys k ON k.id = s.api_key_id
		WHERE s.api_key_id IN (SELECT api_key_id FROM top_keys)
		GROUP BY s.date, s.api_key_id, k.name
		ORDER BY s.date ASC, 5 DESC, s.api_key_id ASC`, parts, len(args))

	rows, err := r.sql.QueryContext(ctx, query, args...)
	if err != nil {
		slog.Warn("usage admin rollup: api key trend failed, using raw usage_logs", "error", err)
		return nil, false
	}
	defer func() { _ = rows.Close() }()
	out := make([]APIKeyUsageTrendPoint, 0)
	for rows.Next() {
		var row APIKeyUsageTrendPoint
		if err := rows.Scan(&row.Date, &row.APIKeyID, &row.KeyName, &row.Requests, &row.Tokens); err != nil {
			slog.Warn("usage admin rollup: scan api key trend failed, using raw usage_logs", "error", err)
			return nil, false
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		slog.Warn("usage admin rollup: api key trend rows failed, using raw usage_logs", "error", err)
		return nil, false
	}
	return out, true
}

// --- /admin/dashboard/user-breakdown ------------------------------------------

// getUserBreakdownFromRollup serves GetUserBreakdownStats for the dimensions the
// rollup stores (group, requested model, upstream model, inbound/upstream
// endpoint, user, key, account). Mapping-model and path-endpoint filters fall
// back to raw.
func (r *usageLogRepository) getUserBreakdownFromRollup(ctx context.Context, startTime, endTime time.Time, dim usagestats.UserBreakdownDimension, limit int) ([]usagestats.UserBreakdownItem, bool) {
	filters := UsageLogFilters{
		UserID:             dim.UserID,
		APIKeyID:           dim.APIKeyID,
		AccountID:          dim.AccountID,
		GroupID:            dim.GroupID,
		RequestType:        dim.RequestType,
		Stream:             dim.Stream,
		NativeCompactionV2: dim.NativeCompactionV2,
		BillingType:        dim.BillingType,
		StartTime:          &startTime,
		EndTime:            &endTime,
	}
	if dim.Model != "" {
		source := usagestats.NormalizeModelSource(dim.ModelType)
		if source == usagestats.ModelSourceMapping {
			return nil, false
		}
		filters.Model = dim.Model
		filters.ModelFilterSource = source
	}
	if dim.Endpoint != "" {
		switch dim.EndpointType {
		case "upstream":
			filters.UpstreamEndpoint = dim.Endpoint
		case "path":
			return nil, false
		default:
			filters.InboundEndpoint = dim.Endpoint
		}
	}
	translated, plan, ok := r.usageAdminRollupPlanFor(ctx, filters)
	if !ok {
		return nil, false
	}
	// The raw drill-down applies request_type and stream independently, while
	// the shared stats/trend/totals filters treat stream as ignored once a type
	// is set. Add the stream condition back for this reader.
	if dim.RequestType != nil && dim.Stream != nil {
		translated.addEq("stream", *dim.Stream)
	}
	parts, args := usageAdminRollupSrc(plan, translated.Args,
		"r.user_id", "ul.user_id",
		usageAdminRollupWhere(translated.Rollup), usageAdminRollupWhere(translated.Raw))
	if parts == "" {
		return []usagestats.UserBreakdownItem{}, true
	}
	orderBy := "actual_cost"
	switch dim.SortBy {
	case "total_tokens", "input_tokens", "output_tokens", "cache_tokens", "requests", "cost", "actual_cost":
		orderBy = dim.SortBy
	}
	limitSQL := ""
	if limit > 0 {
		limitSQL = fmt.Sprintf(" LIMIT %d", limit)
	}
	query := `
		WITH src(user_id, requests, input_tokens, output_tokens, cache_creation_tokens, cache_read_tokens,
		         total_cost, actual_cost, account_cost, duration_ms_sum, duration_ms_count) AS (` + parts + `),
		agg AS (
			SELECT
				user_id,
				COALESCE(SUM(requests), 0)::bigint AS requests,
				COALESCE(SUM(input_tokens), 0)::bigint AS input_tokens,
				COALESCE(SUM(output_tokens), 0)::bigint AS output_tokens,
				COALESCE(SUM(cache_creation_tokens + cache_read_tokens), 0)::bigint AS cache_tokens,
				COALESCE(SUM(input_tokens + output_tokens + cache_creation_tokens + cache_read_tokens), 0)::bigint AS total_tokens,
				COALESCE(SUM(total_cost), 0) AS cost,
				COALESCE(SUM(actual_cost), 0) AS actual_cost,
				COALESCE(SUM(account_cost), 0) AS account_cost
			FROM src
			GROUP BY user_id
		)
		SELECT a.user_id, COALESCE(u.email, ''), a.requests, a.input_tokens, a.output_tokens, a.cache_tokens,
			a.total_tokens, a.cost, a.actual_cost, a.account_cost
		FROM agg a
		LEFT JOIN users u ON u.id = a.user_id
		ORDER BY ` + orderBy + ` DESC, a.user_id ASC` + limitSQL
	rows, err := r.sql.QueryContext(ctx, query, args...)
	if err != nil {
		slog.Warn("usage admin rollup: user breakdown failed, using raw usage_logs", "error", err)
		return nil, false
	}
	defer func() { _ = rows.Close() }()
	out := make([]usagestats.UserBreakdownItem, 0)
	for rows.Next() {
		var row usagestats.UserBreakdownItem
		if err := rows.Scan(&row.UserID, &row.Email, &row.Requests, &row.InputTokens, &row.OutputTokens,
			&row.CacheTokens, &row.TotalTokens, &row.Cost, &row.ActualCost, &row.AccountCost); err != nil {
			slog.Warn("usage admin rollup: scan user breakdown failed, using raw usage_logs", "error", err)
			return nil, false
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		slog.Warn("usage admin rollup: user breakdown rows failed, using raw usage_logs", "error", err)
		return nil, false
	}
	return out, true
}
