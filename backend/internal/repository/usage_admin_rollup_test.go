package repository

import (
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func adminRollupTestTime(t *testing.T, s string) time.Time {
	t.Helper()
	ts, err := time.Parse(time.RFC3339, s)
	require.NoError(t, err)
	return ts
}

func TestPlanUsageAdminRollup(t *testing.T) {
	state := usageAdminRollupState{
		CoveredFrom:  adminRollupTestTime(t, "2026-10-01T00:00:00Z"),
		ClosedBefore: adminRollupTestTime(t, "2026-12-05T03:00:00Z"),
	}

	t.Run("complete hours come from the rollup, both edges stay raw", func(t *testing.T) {
		start := adminRollupTestTime(t, "2026-12-05T01:14:30Z")
		end := adminRollupTestTime(t, "2026-12-05T05:20:00Z")
		plan := planUsageAdminRollup(start, end, state)
		require.NotNil(t, plan.Rollup)
		require.Equal(t, adminRollupTestTime(t, "2026-12-05T02:00:00Z"), plan.Rollup.From)
		require.Equal(t, adminRollupTestTime(t, "2026-12-05T03:00:00Z"), plan.Rollup.To)
		require.Equal(t, []usageAdminRollupRange{
			{From: start, To: adminRollupTestTime(t, "2026-12-05T02:00:00Z")},
			{From: adminRollupTestTime(t, "2026-12-05T03:00:00Z"), To: end},
		}, plan.Raw)
	})

	t.Run("unbounded start stops at covered_from", func(t *testing.T) {
		plan := planUsageAdminRollup(time.Time{}, adminRollupTestTime(t, "2026-12-05T01:00:00Z"), state)
		require.NotNil(t, plan.Rollup)
		require.Equal(t, state.CoveredFrom, plan.Rollup.From)
		require.Equal(t, adminRollupTestTime(t, "2026-12-05T01:00:00Z"), plan.Rollup.To)
		// History older than the backfill watermark is still raw; the backwards
		// walk shrinks this part on every run until it reaches the oldest row.
		require.Equal(t, []usageAdminRollupRange{{From: usageAdminRollupMinTime, To: state.CoveredFrom}}, plan.Raw)
	})

	t.Run("open history (no covered_from) reaches back to min time", func(t *testing.T) {
		open := usageAdminRollupState{ClosedBefore: state.ClosedBefore}
		plan := planUsageAdminRollup(time.Time{}, time.Time{}, open)
		require.NotNil(t, plan.Rollup)
		require.Equal(t, usageAdminRollupMinTime, plan.Rollup.From)
		require.Equal(t, state.ClosedBefore, plan.Rollup.To)
		require.Equal(t, []usageAdminRollupRange{{From: state.ClosedBefore, To: usageAdminRollupMaxTime}}, plan.Raw)
	})

	t.Run("range entirely inside the open tail is raw only", func(t *testing.T) {
		start := adminRollupTestTime(t, "2026-12-05T03:10:00Z")
		end := adminRollupTestTime(t, "2026-12-05T03:50:00Z")
		plan := planUsageAdminRollup(start, end, state)
		require.Nil(t, plan.Rollup)
		require.Equal(t, []usageAdminRollupRange{{From: start, To: end}}, plan.Raw)
	})

	t.Run("no watermark is raw only", func(t *testing.T) {
		plan := planUsageAdminRollup(time.Time{}, time.Time{}, usageAdminRollupState{})
		require.Nil(t, plan.Rollup)
		require.Equal(t, []usageAdminRollupRange{{From: usageAdminRollupMinTime, To: usageAdminRollupMaxTime}}, plan.Raw)
	})

	t.Run("empty range has no parts", func(t *testing.T) {
		at := adminRollupTestTime(t, "2026-12-05T01:00:00Z")
		plan := planUsageAdminRollup(at, at, state)
		require.Nil(t, plan.Rollup)
		require.Empty(t, plan.Raw)
	})

	t.Run("non-UTC inputs are normalised", func(t *testing.T) {
		shanghai := time.FixedZone("UTC+8", 8*3600)
		day := time.Date(2026, 12, 5, 0, 0, 0, 0, shanghai) // 2026-12-04T16:00Z
		plan := planUsageAdminRollup(day, time.Time{}, state)
		require.NotNil(t, plan.Rollup)
		require.Equal(t, adminRollupTestTime(t, "2026-12-04T16:00:00Z"), plan.Rollup.From)
	})
}

func TestTryUsageAdminRollupFilters(t *testing.T) {
	stream := true
	syncType := int16(service.RequestTypeSync)
	mismatch := false

	t.Run("stored dimensions become plain equality", func(t *testing.T) {
		filters, ok := tryUsageAdminRollupFilters(UsageLogFilters{
			UserID: 7, APIKeyID: 506, AccountID: 111, GroupID: 13,
			Model: "fable-5-2", ModelFilterSource: usagestats.ModelSourceRequested,
			RequestType: &syncType, BillingType: func() *int8 { v := int8(1); return &v }(),
			UpstreamModelMismatch: &mismatch, NativeCompactionV2: &stream,
		})
		require.True(t, ok)
		require.Equal(t, "fable-5-2", filters.RequestedModel)
		for _, want := range []string{
			"r.user_id = $1", "r.api_key_id = $2", "r.account_id = $3", "r.group_id = $4",
			"r.requested_model = $5", "r.request_type = $6", "r.native_compaction_v2 = $7",
			"r.billing_type = $8", "r.upstream_model_mismatch = $9",
		} {
			require.Contains(t, filters.Rollup, want)
		}
		require.Equal(t, []string{
			"ul.user_id = $1", "ul.api_key_id = $2", "ul.account_id = $3", "ul.group_id = $4",
			"ul.requested_model = $5", "ul.request_type = $6", "ul.native_compaction_v2 = $7",
			"ul.billing_type = $8", "ul.upstream_model_mismatch = $9",
		}, filters.Raw)
		require.Len(t, filters.Args, 9)
	})

	t.Run("legacy model filter without a source stays raw", func(t *testing.T) {
		_, ok := tryUsageAdminRollupFilters(UsageLogFilters{Model: "gpt-6.2"})
		require.False(t, ok)
	})

	t.Run("request id stays raw", func(t *testing.T) {
		_, ok := tryUsageAdminRollupFilters(UsageLogFilters{RequestID: "req_1"})
		require.False(t, ok)
	})

	t.Run("stream filter applies on its own", func(t *testing.T) {
		filters, ok := tryUsageAdminRollupFilters(UsageLogFilters{Stream: &stream})
		require.True(t, ok)
		require.Equal(t, []string{"r.stream = $1"}, filters.Rollup)
	})

	t.Run("stream is ignored once request_type is set, like the raw builder", func(t *testing.T) {
		filters, ok := tryUsageAdminRollupFilters(UsageLogFilters{RequestType: &syncType, Stream: &stream})
		require.True(t, ok)
		require.Equal(t, []string{"r.request_type = $1"}, filters.Rollup)
	})

	t.Run("billing mode is equality on the folded column", func(t *testing.T) {
		filters, ok := tryUsageAdminRollupFilters(UsageLogFilters{BillingMode: " image "})
		require.True(t, ok)
		require.Equal(t, []string{"r.billing_mode = $1"}, filters.Rollup)
		require.Equal(t, []any{"image"}, filters.Args)
	})

	t.Run("literal unknown endpoint stays raw", func(t *testing.T) {
		_, ok := tryUsageAdminRollupFilters(UsageLogFilters{InboundEndpoint: "unknown"})
		require.False(t, ok)
	})

	t.Run("endpoint filters are equality on the folded column", func(t *testing.T) {
		filters, ok := tryUsageAdminRollupFilters(UsageLogFilters{UpstreamEndpoint: "/v1/messages"})
		require.True(t, ok)
		require.Equal(t, []string{"r.upstream_endpoint = $1"}, filters.Rollup)
	})
}

func TestUsageAdminRollupUnionBuild(t *testing.T) {
	state := usageAdminRollupState{
		CoveredFrom:  adminRollupTestTime(t, "2026-10-01T00:00:00Z"),
		ClosedBefore: adminRollupTestTime(t, "2026-12-05T03:00:00Z"),
	}
	union := usageAdminRollupUnion{
		RollupSelect: "r.user_id, SUM(r.requests)",
		RollupWhere:  "r.user_id = $1",
		RollupGroup:  "GROUP BY r.user_id",
		RawSelect:    "ul.user_id, 1",
		RawWhere:     "ul.user_id = $1",
		RawGroup:     "GROUP BY ul.user_id",
	}
	start := adminRollupTestTime(t, "2026-12-05T01:14:30Z")
	end := adminRollupTestTime(t, "2026-12-05T05:20:00Z")
	query, args := union.build(planUsageAdminRollup(start, end, state), []any{7})

	require.Equal(t, 2, strings.Count(query, "UNION ALL"))
	require.Contains(t, query, "FROM usage_admin_hourly_rollups r WHERE r.user_id = $1 AND r.bucket_start >= $2 AND r.bucket_start < $3 GROUP BY r.user_id")
	require.Contains(t, query, "FROM usage_logs ul  WHERE ul.user_id = $1 AND ul.created_at >= $4 AND ul.created_at < $5")
	require.Contains(t, query, "ul.created_at >= $6 AND ul.created_at < $7")
	require.Len(t, args, 7)
	require.Equal(t, 7, args[0])

	empty, emptyArgs := union.build(usageAdminRollupPlan{}, []any{7})
	require.Empty(t, empty)
	require.Equal(t, []any{7}, emptyArgs)

	only := union
	only.RollupOnly = true
	query, _ = only.build(planUsageAdminRollup(start, end, state), []any{7})
	require.NotContains(t, query, "usage_logs")
}

func TestShiftPlaceholders(t *testing.T) {
	require.Equal(t, "a = $3 AND b = $4", shiftPlaceholders("a = $1 AND b = $2", 2))
	require.Equal(t, "price > 10 AND x = $2", shiftPlaceholders("price > 10 AND x = $1", 1))
	require.Equal(t, "no placeholders", shiftPlaceholders("no placeholders", 3))
}

// The rollup stores pre-resolved dimensions; these expressions must stay in
// lockstep with the raw WHERE builders they mirror.
func TestUsageAdminRollupDimensionExpressions(t *testing.T) {
	// openai_ws_mode must win over stream, like buildRequestTypeFilterCondition.
	requestType := usageAdminRollupRequestTypeExpr("ul")
	require.Contains(t, requestType, "WHEN ul.openai_ws_mode THEN 3 WHEN ul.stream THEN 2")
	require.Contains(t, requestType, "ul.request_type = 0")

	t.Run("unknown request type stays on the raw path", func(t *testing.T) {
		unknown := int16(service.RequestTypeUnknown)
		_, ok := tryUsageAdminRollupFilters(UsageLogFilters{RequestType: &unknown})
		require.False(t, ok)
	})
	billingMode := usageAdminRollupBillingModeExpr("")
	for _, want := range []string{"billing_mode", "image_count", "'image'", "'token'"} {
		require.Contains(t, billingMode, want)
	}
	require.Equal(t,
		"(CASE WHEN ul.upstream_model_mismatch IS NULL THEN -1 WHEN ul.upstream_model_mismatch THEN 1 ELSE 0 END)",
		usageAdminRollupUpstreamMismatchExpr("ul"))
	// The insert groups the folded values, so its GROUP BY must cover the
	// dimension columns 2..15 and nothing else.
	insert := usageAdminRollupInsertSelect()
	require.Contains(t, insert, "GROUP BY 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15")
	require.Contains(t, insert, "COUNT(ul.duration_ms)")
}

func TestUsageAdminRollupSessionHourAligned(t *testing.T) {
	// Asia/Shanghai is UTC+8 now, so hour and day buckets share boundaries with
	// UTC hours and the TO_CHAR rollup path is faithful.
	require.True(t, usageAdminRollupSessionHourAligned(time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)))
}

func TestUsageAdminRollupDisabledEnv(t *testing.T) {
	t.Setenv(usageAdminRollupDisableEnv, "true")
	require.True(t, usageAdminRollupDisabled())
	_, ok := usageAdminRollupStateOf(t.Context(), nil)
	require.False(t, ok)
	t.Setenv(usageAdminRollupDisableEnv, "")
	require.False(t, usageAdminRollupDisabled())
}
