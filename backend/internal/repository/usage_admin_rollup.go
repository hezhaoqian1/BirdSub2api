package repository

// Fork: hourly admin analytics rollup (migration 260_usage_admin_hourly_rollups).
//
// The admin analytics endpoints used to aggregate raw usage_logs on every
// request; at 29M rows a 24h range with one group filter took 9-11s and 30d
// ranges hit the client timeout. Readers now take whole hours from
// usage_admin_hourly_rollups and read raw usage_logs only for the open edges of
// a range. The job in UsageAdminRollupService keeps the table and the watermark
// current.
//
// Scope of the fallback: every reader that uses this file only accepts the
// filters the table stores. Anything else (billing-mode derived filters, model
// mapping with a partial dimension, unknown request types) makes the caller fall
// back to the raw query, so results never drift from the raw path.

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
	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

const (
	usageAdminRollupBucket = time.Hour
	// usageAdminRollupSeedHours is how much history the first run builds before it
	// publishes any watermark, so day ranges work immediately.
	usageAdminRollupSeedHours = 24
	// usageAdminRollupCloseLag: an hour is closed this long after it ends.
	// created_at is stamped when the usage record is built and the row is
	// written within seconds, so a few minutes is ample; the last closed hour is
	// also recomputed once more on every run.
	usageAdminRollupCloseLag = 10 * time.Minute
	// usageAdminRollupAdvisoryLockID serialises hour rebuilds across instances.
	usageAdminRollupAdvisoryLockID int64 = 0x5553_4144_524f_4c55 // "USADROLU"
	// usageAdminRollupDisableEnv turns both the job and the readers off.
	usageAdminRollupDisableEnv = "USAGE_ADMIN_ROLLUP_DISABLED"
)

var (
	usageAdminRollupMinTime = time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC)
	usageAdminRollupMaxTime = time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)
)

func usageAdminRollupDisabled() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(usageAdminRollupDisableEnv)))
	return v == "1" || v == "true" || v == "yes" || v == "on"
}

func floorUsageAdminRollupHour(t time.Time) time.Time {
	return t.UTC().Truncate(usageAdminRollupBucket)
}

func ceilUsageAdminRollupHour(t time.Time) time.Time {
	f := floorUsageAdminRollupHour(t)
	if f.Equal(t) {
		return f
	}
	return f.Add(usageAdminRollupBucket)
}

// usageAdminRollupRange is a half-open time range [From, To).
type usageAdminRollupRange struct {
	From time.Time
	To   time.Time
}

// usageAdminRollupPlan says where each part of a query range is read from.
type usageAdminRollupPlan struct {
	// Rollup is the bucket_start range read from usage_admin_hourly_rollups; nil if none.
	Rollup *usageAdminRollupRange
	// Raw are the created_at ranges read from usage_logs.
	Raw []usageAdminRollupRange
}

// usageAdminRollupState is the published complete window.
type usageAdminRollupState struct {
	// CoveredFrom is the oldest complete hour; zero means complete back to the
	// oldest usage_logs row.
	CoveredFrom time.Time
	// ClosedBefore is the first hour that is not complete yet.
	ClosedBefore time.Time
}

// planUsageAdminRollup splits [start, end) into hours inside the complete
// window, which come from the rollup, and the edges, which come from
// usage_logs. A zero start or end means unbounded. A zero state means nothing
// is rolled up.
func planUsageAdminRollup(start, end time.Time, state usageAdminRollupState) usageAdminRollupPlan {
	if start.IsZero() {
		start = usageAdminRollupMinTime
	}
	if end.IsZero() {
		end = usageAdminRollupMaxTime
	}
	start, end = start.UTC(), end.UTC()
	if !end.After(start) || state.ClosedBefore.IsZero() {
		if !end.After(start) {
			return usageAdminRollupPlan{}
		}
		return usageAdminRollupPlan{Raw: []usageAdminRollupRange{{From: start, To: end}}}
	}
	rollupFrom := ceilUsageAdminRollupHour(start)
	if !state.CoveredFrom.IsZero() && state.CoveredFrom.After(rollupFrom) {
		rollupFrom = ceilUsageAdminRollupHour(state.CoveredFrom)
	}
	rollupTo := floorUsageAdminRollupHour(end)
	if closed := floorUsageAdminRollupHour(state.ClosedBefore); closed.Before(rollupTo) {
		rollupTo = closed
	}
	if !rollupTo.After(rollupFrom) {
		return usageAdminRollupPlan{Raw: []usageAdminRollupRange{{From: start, To: end}}}
	}
	plan := usageAdminRollupPlan{Rollup: &usageAdminRollupRange{From: rollupFrom, To: rollupTo}}
	if rollupFrom.After(start) {
		plan.Raw = append(plan.Raw, usageAdminRollupRange{From: start, To: rollupFrom})
	}
	if end.After(rollupTo) {
		plan.Raw = append(plan.Raw, usageAdminRollupRange{From: rollupTo, To: end})
	}
	return plan
}

// usageAdminRollupUnion describes one aggregate read as a UNION ALL of a rollup
// part and raw parts. Both sides must return the same columns in the same order.
type usageAdminRollupUnion struct {
	RollupSelect string // columns over alias r (usage_admin_hourly_rollups)
	RollupWhere  string // filter over r, may reference the base args
	RollupGroup  string // e.g. "GROUP BY r.requested_model", or ""
	RawSelect    string // columns over alias ul (usage_logs)
	RawJoins     string // e.g. LEFT JOINs needed by RawSelect, or ""
	RawWhere     string // filter over ul, may reference the base args
	RawGroup     string // e.g. "GROUP BY 1", or ""
	// RollupOnly forces the reader to use only the rollup part (no raw edges):
	// readers use it when the range must be exact and the plan covers it fully.
	RollupOnly bool
}

// build returns "part UNION ALL part ..." and the args (base args first).
// It returns "" when the plan has no parts.
func (u usageAdminRollupUnion) build(plan usageAdminRollupPlan, baseArgs []any) (string, []any) {
	args := append([]any{}, baseArgs...)
	next := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	parts := make([]string, 0, 1+len(plan.Raw))
	if plan.Rollup != nil {
		parts = append(parts, fmt.Sprintf(
			"SELECT %s FROM usage_admin_hourly_rollups r WHERE %s AND r.bucket_start >= %s AND r.bucket_start < %s %s",
			u.RollupSelect, u.RollupWhere, next(plan.Rollup.From), next(plan.Rollup.To), u.RollupGroup,
		))
	}
	if !u.RollupOnly {
		for _, raw := range plan.Raw {
			parts = append(parts, fmt.Sprintf(
				"SELECT %s FROM usage_logs ul %s WHERE %s AND ul.created_at >= %s AND ul.created_at < %s %s",
				u.RawSelect, u.RawJoins, u.RawWhere, next(raw.From), next(raw.To), u.RawGroup,
			))
		}
	}
	if len(parts) == 0 {
		return "", args
	}
	return strings.Join(parts, "\nUNION ALL\n"), args
}

// usageAdminRollupStateOf returns the published complete window. ok=false means
// readers must fall back to raw usage_logs (disabled, not started, or missing).
func usageAdminRollupStateOf(ctx context.Context, q sqlExecutor) (usageAdminRollupState, bool) {
	if q == nil || usageAdminRollupDisabled() {
		return usageAdminRollupState{}, false
	}
	var covered, closed sql.NullTime
	if err := scanSingleRow(ctx, q, "SELECT covered_from, closed_before FROM usage_admin_rollup_state WHERE id = 1", nil, &covered, &closed); err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			slog.Warn("usage admin rollup: read watermark failed, using raw usage_logs", "error", err)
		}
		return usageAdminRollupState{}, false
	}
	if !closed.Valid || closed.Time.IsZero() {
		return usageAdminRollupState{}, false
	}
	state := usageAdminRollupState{ClosedBefore: closed.Time.UTC()}
	if covered.Valid && !covered.Time.IsZero() {
		state.CoveredFrom = covered.Time.UTC()
	}
	return state, true
}

// --- Filter translation -------------------------------------------------------

// usageAdminRollupFilters is a reader filter set translated into rollup columns.
// The raw side keeps the original SQL so both sides aggregate the same rows;
// the rollup side needs the filters as plain equality on pre-resolved columns.
type usageAdminRollupFilters struct {
	// Rollup alias-qualified conditions, e.g. "r.group_id = $1".
	Rollup []string
	// Raw alias-qualified conditions, e.g. "ul.group_id = $1".
	Raw []string
	// Args used by both sides, in order.
	Args []any
	// RequestedModel is the model dimension value when the reader groups or
	// filters by requested model; "" when not applicable.
	RequestedModel string
	// UpstreamModel likewise for the upstream model dimension.
	UpstreamModel string
}

// add appends one condition that is identical on both sides once aliased.
func (f *usageAdminRollupFilters) addEq(column string, value any) {
	idx := len(f.Args) + 1
	f.Args = append(f.Args, value)
	f.Rollup = append(f.Rollup, fmt.Sprintf("r.%s = $%d", column, idx))
	f.Raw = append(f.Raw, fmt.Sprintf("ul.%s = $%d", column, idx))
}

// tryUsageAdminRollupFilters translates UsageLogFilters. ok=false means the
// filter set is not representable in the rollup and the caller must use raw.
func tryUsageAdminRollupFilters(filters UsageLogFilters) (usageAdminRollupFilters, bool) {
	var out usageAdminRollupFilters
	if filters.RequestID != "" {
		return out, false
	}
	if filters.UserID > 0 {
		out.addEq("user_id", filters.UserID)
	}
	if filters.APIKeyID > 0 {
		out.addEq("api_key_id", filters.APIKeyID)
	}
	if filters.AccountID > 0 {
		out.addEq("account_id", filters.AccountID)
	}
	if filters.GroupID > 0 {
		out.addEq("group_id", filters.GroupID)
	}
	if model := strings.TrimSpace(filters.Model); model != "" {
		// An empty source keeps the legacy raw `model` column semantics
		// (appendUsageLogModelWhereCondition), which the rollup does not store.
		if strings.TrimSpace(filters.ModelFilterSource) == "" {
			return out, false
		}
		switch usagestats.NormalizeModelSource(filters.ModelFilterSource) {
		case usagestats.ModelSourceUpstream:
			out.addEq("upstream_model", model)
			out.UpstreamModel = model
		case usagestats.ModelSourceRequested:
			out.addEq("requested_model", model)
			out.RequestedModel = model
		default:
			// Mapping is not stored as a dimension; readers that group by it
			// derive it from the two stored columns instead.
			return out, false
		}
	}
	if !appendUsageAdminRollupRequestType(&out, filters.RequestType) {
		return out, false
	}
	// appendRequestTypeOrStreamQueryFilter ignores stream once request_type is
	// set; mirror that so both sides scope the same rows.
	if filters.RequestType == nil && filters.Stream != nil {
		out.addEq("stream", *filters.Stream)
	}
	if filters.NativeCompactionV2 != nil {
		out.addEq("native_compaction_v2", *filters.NativeCompactionV2)
	}
	if filters.BillingType != nil {
		out.addEq("billing_type", int16(*filters.BillingType))
	}
	if v := strings.TrimSpace(filters.BillingMode); v != "" {
		// billing_mode is stored folded (NULL/'' resolved by image_count), so
		// equality here matches the raw mode = $1 OR (legacy row) condition.
		out.addEq("billing_mode", v)
	}
	if filters.UpstreamModelMismatch != nil {
		v := int16(0)
		if *filters.UpstreamModelMismatch {
			v = 1
		}
		out.addEq("upstream_model_mismatch", v)
	}
	// The stored endpoint columns are the folded values the readers group by,
	// while the raw drill-down filters the unfolded column. Only a literal
	// 'unknown' can differ (it also matches NULL/empty rows when grouped), so
	// that one value stays on the raw path.
	if v := strings.TrimSpace(filters.InboundEndpoint); v != "" {
		if v == usageAdminRollupUnknownEndpoint {
			return out, false
		}
		out.addEq("inbound_endpoint", v)
	}
	if v := strings.TrimSpace(filters.UpstreamEndpoint); v != "" {
		if v == usageAdminRollupUnknownEndpoint {
			return out, false
		}
		out.addEq("upstream_endpoint", v)
	}
	return out, true
}

// appendUsageAdminRollupRequestType mirrors buildRequestTypeFilterCondition:
// the rollup column already folds legacy request_type rows, so an exact match on
// the effective type is enough. With neither filter set, nothing is added.
func appendUsageAdminRollupRequestType(out *usageAdminRollupFilters, requestType *int16) bool {
	if requestType == nil {
		return true
	}
	normalized := service.RequestTypeFromInt16(*requestType)
	if normalized == service.RequestTypeUnknown {
		// Every legacy 0 row is folded into sync/stream/ws v2, so the rollup
		// holds no unknown rows and only raw usage_logs can answer this.
		return false
	}
	// The stored column is the effective type, exactly what the raw condition
	// matches for sync / stream / ws v2, and kept as-is for cyber or live.
	out.addEq("request_type", int16(normalized))
	return true
}

// usageAdminRollupWhere joins the conditions of one side.
func usageAdminRollupWhere(conditions []string) string {
	if len(conditions) == 0 {
		return "TRUE"
	}
	return strings.Join(conditions, " AND ")
}

// withShiftedArgs moves $n placeholders to $n+shift, so a reader can put its own
// args (dimension joins, extra filters) before the translated filter args.
func withShiftedArgs(conditions []string, shift int) []string {
	if shift == 0 || len(conditions) == 0 {
		return conditions
	}
	out := make([]string, len(conditions))
	for i, c := range conditions {
		out[i] = shiftPlaceholders(c, shift)
	}
	return out
}

func shiftPlaceholders(condition string, shift int) string {
	var b strings.Builder
	for i := 0; i < len(condition); i++ {
		if condition[i] != '$' {
			b.WriteByte(condition[i])
			continue
		}
		j := i + 1
		for j < len(condition) && condition[j] >= '0' && condition[j] <= '9' {
			j++
		}
		if j == i+1 {
			b.WriteByte(condition[i])
			continue
		}
		n := 0
		for k := i + 1; k < j; k++ {
			n = n*10 + int(condition[k]-'0')
		}
		b.WriteString(fmt.Sprintf("$%d", n+shift))
		i = j - 1
	}
	return b.String()
}

// --- Shared dimension expressions ---------------------------------------------

// usageAdminRollupRequestTypeExpr folds legacy request_type rows (0 = unknown)
// into the effective type using the same rules as buildRequestTypeFilterCondition:
// openai_ws_mode wins over stream, which wins over sync.
func usageAdminRollupRequestTypeExpr(alias string) string {
	col := func(name string) string {
		if alias == "" {
			return name
		}
		return alias + "." + name
	}
	return fmt.Sprintf(`(CASE WHEN %s = %d THEN (CASE WHEN %s THEN %d WHEN %s THEN %d ELSE %d END) ELSE %s END)`,
		col("request_type"), int16(service.RequestTypeUnknown),
		col("openai_ws_mode"), int16(service.RequestTypeWSV2),
		col("stream"), int16(service.RequestTypeStream),
		int16(service.RequestTypeSync),
		col("request_type"))
}

// usageAdminRollupBillingModeExpr folds legacy billing_mode rows the same way
// appendUsageLogBillingModeWhereConditionWithAlias interprets them.
func usageAdminRollupBillingModeExpr(alias string) string {
	col := func(name string) string {
		if alias == "" {
			return name
		}
		return alias + "." + name
	}
	return fmt.Sprintf(`(CASE WHEN %s IS NULL OR %s = '' THEN (CASE WHEN COALESCE(%s, 0) > 0 THEN %s ELSE %s END) ELSE %s END)`,
		col("billing_mode"), col("billing_mode"), col("image_count"),
		sqlQuoteLiteral(string(service.BillingModeImage)), sqlQuoteLiteral(string(service.BillingModeToken)), col("billing_mode"))
}

// usageAdminRollupUpstreamMismatchExpr encodes upstream_model_mismatch as -1/0/1.
func usageAdminRollupUpstreamMismatchExpr(alias string) string {
	col := "upstream_model_mismatch"
	if alias != "" {
		col = alias + "." + col
	}
	return fmt.Sprintf("(CASE WHEN %s IS NULL THEN -1 WHEN %s THEN 1 ELSE 0 END)", col, col)
}

// usageAdminRollupInboundEndpointExpr matches the raw 'unknown' folding.
const usageAdminRollupUnknownEndpoint = "unknown"

const usageAdminRollupInboundEndpointExpr = "COALESCE(NULLIF(TRIM(ul.inbound_endpoint), ''), 'unknown')"

// usageAdminRollupUpstreamEndpointExpr matches the raw 'unknown' folding.
const usageAdminRollupUpstreamEndpointExpr = "COALESCE(NULLIF(TRIM(ul.upstream_endpoint), ''), 'unknown')"

func sqlQuoteLiteral(v string) string {
	return "'" + strings.ReplaceAll(v, "'", "''") + "'"
}

// --- Job side -----------------------------------------------------------------

// usageAdminRollupInsertColumns is the shared INSERT ... SELECT body used by
// both the hourly rebuild and any one-off backfill.
func usageAdminRollupInsertSelect() string {
	return `
		INSERT INTO usage_admin_hourly_rollups (
			bucket_start, user_id, api_key_id, account_id, group_id,
			requested_model, upstream_model, inbound_endpoint, upstream_endpoint,
			request_type, stream, billing_type, billing_mode,
			native_compaction_v2, upstream_model_mismatch,
			requests, input_tokens, output_tokens, cache_creation_tokens, cache_read_tokens,
			total_cost, actual_cost, account_cost, duration_ms_sum, duration_ms_count
		)
		SELECT
			$1::timestamptz,
			ul.user_id,
			ul.api_key_id,
			ul.account_id,
			COALESCE(ul.group_id, 0),
			` + resolveModelDimensionExpressionWithAlias(usagestats.ModelSourceRequested, "ul") + `,
			` + resolveModelDimensionExpressionWithAlias(usagestats.ModelSourceUpstream, "ul") + `,
			` + usageAdminRollupInboundEndpointExpr + `,
			` + usageAdminRollupUpstreamEndpointExpr + `,
			` + usageAdminRollupRequestTypeExpr("ul") + `,
			ul.stream,
			ul.billing_type,
			` + usageAdminRollupBillingModeExpr("ul") + `,
			ul.native_compaction_v2,
			` + usageAdminRollupUpstreamMismatchExpr("ul") + `,
			COUNT(*),
			COALESCE(SUM(ul.input_tokens), 0),
			COALESCE(SUM(ul.output_tokens), 0),
			COALESCE(SUM(ul.cache_creation_tokens), 0),
			COALESCE(SUM(ul.cache_read_tokens), 0),
			COALESCE(SUM(ul.total_cost), 0),
			COALESCE(SUM(ul.actual_cost), 0),
			COALESCE(SUM(COALESCE(ul.account_stats_cost, ul.total_cost) * COALESCE(ul.account_rate_multiplier, 1)), 0),
			COALESCE(SUM(ul.duration_ms), 0),
			COUNT(ul.duration_ms)
		FROM usage_logs ul
		WHERE ul.created_at >= $1 AND ul.created_at < $2
		GROUP BY 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15`
}

// SyncUsageAdminRollups implements service.UsageAdminRollupSyncer. It closes
// every hour that ended more than usageAdminRollupCloseLag ago, re-checks the
// last closed hour once, walks history backwards from covered_from, then
// rebuilds dirty hours, until done or the budget runs out. Each hour is one
// transaction, so a timeout loses no work.
func (r *dashboardAggregationRepository) SyncUsageAdminRollups(ctx context.Context, budget time.Duration) (service.UsageAdminRollupSyncResult, error) {
	var result service.UsageAdminRollupSyncResult
	if usageAdminRollupDisabled() {
		result.Disabled = true
		return result, nil
	}
	db, ok := r.sql.(*sql.DB)
	if !ok || db == nil {
		return result, errors.New("usage admin rollup: sql.DB required")
	}
	deadline := time.Now().Add(budget)
	target := floorUsageAdminRollupHour(time.Now().Add(-usageAdminRollupCloseLag))

	var oldest sql.NullTime
	if err := scanSingleRow(ctx, db, "SELECT MIN(created_at) FROM usage_logs", nil, &oldest); err != nil {
		return result, fmt.Errorf("find oldest usage log: %w", err)
	}

	var covered, closed sql.NullTime
	if err := scanSingleRow(ctx, db, "SELECT covered_from, closed_before FROM usage_admin_rollup_state WHERE id = 1", nil, &covered, &closed); err != nil {
		return result, fmt.Errorf("read watermark: %w", err)
	}

	// First run: seed the window at the current hour so recent ranges switch over
	// immediately; the backwards walk below fills history.
	if !closed.Valid || closed.Time.IsZero() {
		if !oldest.Valid {
			// Empty usage_logs: publish an empty window so readers switch over.
			if _, err := db.ExecContext(ctx, `UPDATE usage_admin_rollup_state SET covered_from = $1, closed_before = $1, updated_at = NOW() WHERE id = 1`, target); err != nil {
				return result, fmt.Errorf("publish empty watermark: %w", err)
			}
			result.ClosedBefore = target
			return result, nil
		}
		// Seed the last day of history in one go so the common 24h ranges switch
		// to the rollup on the very first run; older history follows through the
		// backwards walk. Nothing is published unless every seed hour succeeded.
		seed := target.Add(-usageAdminRollupSeedHours * usageAdminRollupBucket)
		if oldest.Valid && floorUsageAdminRollupHour(oldest.Time).After(seed) {
			seed = floorUsageAdminRollupHour(oldest.Time)
		}
		for hour := seed; hour.Before(target); hour = hour.Add(usageAdminRollupBucket) {
			if time.Now().After(deadline) || ctx.Err() != nil {
				result.Behind = true
				return result, nil
			}
			if err := r.rebuildUsageAdminRollupHourWindow(ctx, db, hour); err != nil {
				return result, err
			}
			result.Hours++
		}
		if err := r.publishUsageAdminRollupState(ctx, db, sql.NullTime{Time: seed, Valid: true}, target); err != nil {
			return result, err
		}
		result.Seeded = true
		result.ClosedBefore = target
		covered = sql.NullTime{Time: seed, Valid: true}
		closed = sql.NullTime{Time: target, Valid: true}
	}

	// Recompute the newest closed hour on every run (every few minutes) so rows
	// written late into it are picked up.
	newest := floorUsageAdminRollupHour(closed.Time).Add(-usageAdminRollupBucket)
	if err := r.rebuildUsageAdminRollupHour(ctx, db, newest, false); err != nil {
		return result, err
	}
	result.Hours++

	// Close anything that ended while the job was not running.
	next := floorUsageAdminRollupHour(closed.Time)
	for next.Before(target) {
		if time.Now().After(deadline) || ctx.Err() != nil {
			result.Behind = true
			return result, nil
		}
		if err := r.rebuildUsageAdminRollupHour(ctx, db, next, true); err != nil {
			return result, err
		}
		result.Hours++
		result.ClosedBefore = next.Add(usageAdminRollupBucket)
		next = next.Add(usageAdminRollupBucket)
	}

	// Walk history backwards from covered_from until it reaches the oldest row.
	if covered.Valid && !covered.Time.IsZero() {
		back := floorUsageAdminRollupHour(covered.Time)
		for {
			if time.Now().After(deadline) || ctx.Err() != nil {
				result.BackfillBehind = true
				return result, nil
			}
			if !oldest.Valid || floorUsageAdminRollupHour(oldest.Time).After(back.Add(-usageAdminRollupBucket)) {
				// Every hour that has rows is covered: publish the open end.
				if _, err := db.ExecContext(ctx, `UPDATE usage_admin_rollup_state SET covered_from = NULL, updated_at = NOW() WHERE id = 1`); err != nil {
					return result, fmt.Errorf("open rollup window: %w", err)
				}
				result.BackfillDone = true
				break
			}
			back = back.Add(-usageAdminRollupBucket)
			if err := r.rebuildUsageAdminRollupHourWindow(ctx, db, back); err != nil {
				return result, err
			}
			result.BackfillHours++
		}
	}

	// Prune hours whose raw rows are gone (retention) so a reader that asks
	// without a start never shows history the raw path no longer has. Only whole
	// hours strictly below the oldest surviving row are dropped; the hour that
	// still holds rows stays and is recomputed by the dirty-hour path.
	if oldest.Valid {
		if err := r.pruneUsageAdminRollupHours(ctx, db, floorUsageAdminRollupHour(oldest.Time)); err != nil {
			return result, err
		}
	}

	dirty, err := r.rebuildUsageAdminRollupDirtyHours(ctx, db, deadline)
	result.DirtyHours = dirty
	if err != nil {
		return result, err
	}
	return result, nil
}

// rebuildUsageAdminRollupHourWindow rebuilds one hour backwards and narrows
// covered_from to it, in one transaction.
// publishUsageAdminRollupState sets the complete window in one statement.
func (r *dashboardAggregationRepository) publishUsageAdminRollupState(ctx context.Context, db *sql.DB, covered sql.NullTime, closedBefore time.Time) error {
	if _, err := db.ExecContext(ctx, `
		UPDATE usage_admin_rollup_state
		SET covered_from = $1, closed_before = $2, updated_at = NOW()
		WHERE id = 1`, covered, closedBefore); err != nil {
		return fmt.Errorf("publish admin rollup watermark: %w", err)
	}
	return nil
}

func (r *dashboardAggregationRepository) rebuildUsageAdminRollupHourWindow(ctx context.Context, db *sql.DB, hour time.Time) (err error) {
	hour = floorUsageAdminRollupHour(hour)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin admin rollup window %s: %w", hour.Format(time.RFC3339), err)
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock($1)", usageAdminRollupAdvisoryLockID); err != nil {
		return fmt.Errorf("lock admin rollup window: %w", err)
	}
	if err = rebuildUsageAdminRollupHourTx(ctx, tx, hour); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `
		UPDATE usage_admin_rollup_state
		SET covered_from = LEAST(COALESCE(covered_from, $1), $1), updated_at = NOW()
		WHERE id = 1`, hour); err != nil {
		return fmt.Errorf("move covered_from backwards: %w", err)
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("commit admin rollup window %s: %w", hour.Format(time.RFC3339), err)
	}
	return nil
}

// rebuildUsageAdminRollupHour replaces the rollup rows of one hour from
// usage_logs and, when advance is set, moves closed_before past it.
func (r *dashboardAggregationRepository) rebuildUsageAdminRollupHour(ctx context.Context, db *sql.DB, hour time.Time, advance bool) (err error) {
	hour = floorUsageAdminRollupHour(hour)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin admin rollup hour %s: %w", hour.Format(time.RFC3339), err)
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock($1)", usageAdminRollupAdvisoryLockID); err != nil {
		return fmt.Errorf("lock admin rollup hour: %w", err)
	}
	if err = rebuildUsageAdminRollupHourTx(ctx, tx, hour); err != nil {
		return err
	}
	if advance {
		if _, err = tx.ExecContext(ctx, `
			UPDATE usage_admin_rollup_state
			SET closed_before = GREATEST(COALESCE(closed_before, $1), $1),
			    covered_from = CASE WHEN covered_from IS NOT NULL AND covered_from > $2 THEN $1 ELSE covered_from END,
			    updated_at = NOW()
			WHERE id = 1`, hour.Add(usageAdminRollupBucket), hour); err != nil {
			return fmt.Errorf("advance admin rollup watermark: %w", err)
		}
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("commit admin rollup hour %s: %w", hour.Format(time.RFC3339), err)
	}
	return nil
}

func rebuildUsageAdminRollupHourTx(ctx context.Context, tx *sql.Tx, hour time.Time) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM usage_admin_hourly_rollups WHERE bucket_start = $1", hour); err != nil {
		return fmt.Errorf("clear admin rollup hour: %w", err)
	}
	if _, err := tx.ExecContext(ctx, usageAdminRollupInsertSelect(), hour, hour.Add(usageAdminRollupBucket)); err != nil {
		return fmt.Errorf("aggregate admin rollup hour %s: %w", hour.Format(time.RFC3339), err)
	}
	return nil
}

// rebuildUsageAdminRollupDirtyHours recomputes hours marked by the usage_logs
// DELETE/UPDATE triggers that are inside the published window. A mark that is
// refreshed while its hour is being rebuilt survives for the next run.
func (r *dashboardAggregationRepository) rebuildUsageAdminRollupDirtyHours(ctx context.Context, db *sql.DB, deadline time.Time) (int, error) {
	rebuilt := 0
	for {
		if time.Now().After(deadline) || ctx.Err() != nil {
			return rebuilt, nil
		}
		var hour, markedAt time.Time
		err := scanSingleRow(ctx, db, `
			SELECT d.bucket_start, d.marked_at
			FROM usage_admin_rollup_dirty_hours d
			JOIN usage_admin_rollup_state s ON s.id = 1
			WHERE s.closed_before IS NOT NULL
			  AND d.bucket_start < s.closed_before
			  AND (s.covered_from IS NULL OR d.bucket_start >= s.covered_from)
			ORDER BY d.bucket_start DESC
			LIMIT 1`, nil, &hour, &markedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return rebuilt, nil
		}
		if err != nil {
			return rebuilt, fmt.Errorf("read dirty admin rollup hour: %w", err)
		}
		if err := r.rebuildUsageAdminRollupDirtyHour(ctx, db, hour, markedAt); err != nil {
			return rebuilt, err
		}
		rebuilt++
	}
}

// pruneUsageAdminRollupHours drops rollup rows and dirty marks strictly before
// the given hour.
func (r *dashboardAggregationRepository) pruneUsageAdminRollupHours(ctx context.Context, db *sql.DB, before time.Time) error {
	if _, err := db.ExecContext(ctx, `DELETE FROM usage_admin_hourly_rollups WHERE bucket_start < $1`, before); err != nil {
		return fmt.Errorf("prune admin rollup hours: %w", err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM usage_admin_rollup_dirty_hours WHERE bucket_start < $1`, before); err != nil {
		return fmt.Errorf("prune admin rollup dirty hours: %w", err)
	}
	return nil
}

func (r *dashboardAggregationRepository) rebuildUsageAdminRollupDirtyHour(ctx context.Context, db *sql.DB, hour, markedAt time.Time) (err error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin dirty admin rollup hour: %w", err)
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock($1)", usageAdminRollupAdvisoryLockID); err != nil {
		return fmt.Errorf("lock dirty admin rollup hour: %w", err)
	}
	if err = rebuildUsageAdminRollupHourTx(ctx, tx, hour); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM usage_admin_rollup_dirty_hours WHERE bucket_start = $1 AND marked_at = $2`, hour, markedAt); err != nil {
		return fmt.Errorf("clear dirty admin rollup hour: %w", err)
	}
	return tx.Commit()
}

// usageAdminRollupSessionHourAligned reports whether the DB session time zone
// (the configured app time zone) has a whole-hour UTC offset now, so TO_CHAR
// day/hour buckets of an hourly rollup row match the rows inside it.
func usageAdminRollupSessionHourAligned(now time.Time) bool {
	_, offset := now.In(timezone.Location()).Zone()
	return offset%3600 == 0
}
