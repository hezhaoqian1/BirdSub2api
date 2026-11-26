package repository

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func rollupTestTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

func TestPlanUsageKeyRollup(t *testing.T) {
	closed := rollupTestTime("2026-11-26T03:00:00Z")

	t.Run("all time uses rollup below watermark and raw above", func(t *testing.T) {
		plan := planUsageKeyRollup(time.Time{}, time.Time{}, closed)
		require.NotNil(t, plan.Rollup)
		require.Equal(t, usageKeyRollupMinTime, plan.Rollup.From)
		require.Equal(t, closed, plan.Rollup.To)
		require.Equal(t, []usageKeyRollupRange{{From: closed, To: usageKeyRollupMaxTime}}, plan.Raw)
	})

	t.Run("unaligned window start reads the partial first hour raw", func(t *testing.T) {
		start := rollupTestTime("2026-10-27T02:14:30Z")
		end := rollupTestTime("2026-11-26T03:20:00Z")
		plan := planUsageKeyRollup(start, end, closed)
		require.NotNil(t, plan.Rollup)
		require.Equal(t, rollupTestTime("2026-10-27T03:00:00Z"), plan.Rollup.From)
		require.Equal(t, closed, plan.Rollup.To)
		require.Equal(t, []usageKeyRollupRange{
			{From: start, To: rollupTestTime("2026-10-27T03:00:00Z")},
			{From: closed, To: end},
		}, plan.Raw)
	})

	t.Run("end before watermark stops rollup at the last whole hour", func(t *testing.T) {
		start := rollupTestTime("2026-11-25T16:00:00Z")
		end := rollupTestTime("2026-11-26T01:30:00Z")
		plan := planUsageKeyRollup(start, end, closed)
		require.NotNil(t, plan.Rollup)
		require.Equal(t, start, plan.Rollup.From)
		require.Equal(t, rollupTestTime("2026-11-26T01:00:00Z"), plan.Rollup.To)
		require.Equal(t, []usageKeyRollupRange{{From: rollupTestTime("2026-11-26T01:00:00Z"), To: end}}, plan.Raw)
	})

	t.Run("range after watermark is raw only", func(t *testing.T) {
		start := rollupTestTime("2026-11-26T03:00:00Z")
		plan := planUsageKeyRollup(start, time.Time{}, closed)
		require.Nil(t, plan.Rollup)
		require.Equal(t, []usageKeyRollupRange{{From: start, To: usageKeyRollupMaxTime}}, plan.Raw)
	})

	t.Run("range inside one hour is raw only", func(t *testing.T) {
		start := rollupTestTime("2026-11-26T01:10:00Z")
		end := rollupTestTime("2026-11-26T01:50:00Z")
		plan := planUsageKeyRollup(start, end, closed)
		require.Nil(t, plan.Rollup)
		require.Equal(t, []usageKeyRollupRange{{From: start, To: end}}, plan.Raw)
	})

	t.Run("no watermark is raw only", func(t *testing.T) {
		plan := planUsageKeyRollup(time.Time{}, time.Time{}, time.Time{})
		require.Nil(t, plan.Rollup)
		require.Equal(t, []usageKeyRollupRange{{From: usageKeyRollupMinTime, To: usageKeyRollupMaxTime}}, plan.Raw)
	})

	t.Run("empty range has no parts", func(t *testing.T) {
		at := rollupTestTime("2026-11-26T01:00:00Z")
		plan := planUsageKeyRollup(at, at, closed)
		require.Nil(t, plan.Rollup)
		require.Empty(t, plan.Raw)
	})

	t.Run("non-UTC inputs are normalised", func(t *testing.T) {
		shanghai := time.FixedZone("UTC+8", 8*3600)
		today := time.Date(2026, 11, 26, 0, 0, 0, 0, shanghai) // 2026-11-25T16:00Z
		plan := planUsageKeyRollup(today, time.Time{}, closed)
		require.NotNil(t, plan.Rollup)
		require.Equal(t, rollupTestTime("2026-11-25T16:00:00Z"), plan.Rollup.From)
		require.Equal(t, closed, plan.Rollup.To)
		require.Equal(t, []usageKeyRollupRange{{From: closed, To: usageKeyRollupMaxTime}}, plan.Raw)
	})
}

func TestUsageKeyRollupUnionBuild(t *testing.T) {
	closed := rollupTestTime("2026-11-26T03:00:00Z")
	start := rollupTestTime("2026-10-27T02:14:30Z")
	union := usageKeyRollupUnion{
		RollupSelect: "r.api_key_id, SUM(r.actual_cost)",
		RollupWhere:  "r.api_key_id = ANY($1)",
		RollupGroup:  "GROUP BY r.api_key_id",
		RawSelect:    "ul.api_key_id, SUM(ul.actual_cost)",
		RawWhere:     "ul.api_key_id = ANY($1)",
		RawGroup:     "GROUP BY ul.api_key_id",
	}
	query, args := union.build(planUsageKeyRollup(start, time.Time{}, closed), []any{"ids"})
	require.Equal(t, 3, strings.Count(query, "SELECT "))
	require.Equal(t, 2, strings.Count(query, "UNION ALL"))
	require.Contains(t, query, "FROM usage_key_hourly_rollups r WHERE r.api_key_id = ANY($1) AND r.bucket_start >= $2 AND r.bucket_start < $3")
	require.Contains(t, query, "FROM usage_logs ul  WHERE ul.api_key_id = ANY($1) AND ul.created_at >= $4 AND ul.created_at < $5")
	require.Contains(t, query, "ul.created_at >= $6 AND ul.created_at < $7")
	require.Len(t, args, 7)
	require.Equal(t, "ids", args[0])
	require.Equal(t, rollupTestTime("2026-10-27T03:00:00Z"), args[1])
	require.Equal(t, closed, args[2])
	require.Equal(t, start, args[3])

	empty, emptyArgs := union.build(usageKeyRollupPlan{}, []any{"ids"})
	require.Empty(t, empty)
	require.Equal(t, []any{"ids"}, emptyArgs)
}

func TestUsageKeyRollupDisabledEnv(t *testing.T) {
	t.Setenv(usageKeyRollupDisableEnv, "true")
	require.True(t, usageKeyRollupDisabled())
	_, ok := usageKeyRollupClosedBefore(t.Context(), nil)
	require.False(t, ok)
	t.Setenv(usageKeyRollupDisableEnv, "")
	require.False(t, usageKeyRollupDisabled())
}
