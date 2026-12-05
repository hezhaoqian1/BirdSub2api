//go:build integration

package repository

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

// TestUsageAdminRollupMatchesRawUsageLogs checks every admin rollup reader
// against the raw usage_logs path (USAGE_ADMIN_ROLLUP_DISABLED) before and
// after a delete, including the legacy folding rules the rollup pre-resolves.
func TestUsageAdminRollupMatchesRawUsageLogs(t *testing.T) {
	ctx := context.Background()
	suffix := time.Now().UnixNano()
	userA := mustCreateUser(t, integrationEntClient, &service.User{Email: fmt.Sprintf("admingroup-a-%d@example.com", suffix)})
	userB := mustCreateUser(t, integrationEntClient, &service.User{Email: fmt.Sprintf("admingroup-b-%d@example.com", suffix)})
	group := mustCreateGroup(t, integrationEntClient, &service.Group{Name: fmt.Sprintf("adminrollup-group-%d", suffix), Platform: service.PlatformAnthropic})
	accountA := mustCreateAccount(t, integrationEntClient, &service.Account{Name: fmt.Sprintf("adminrollup-acc-a-%d", suffix), Platform: service.PlatformAnthropic})
	accountB := mustCreateAccount(t, integrationEntClient, &service.Account{Name: fmt.Sprintf("adminrollup-acc-b-%d", suffix), Platform: service.PlatformOpenAI})
	keyA := mustCreateApiKey(t, integrationEntClient, &service.APIKey{UserID: userA.ID, Key: fmt.Sprintf("sk-adminrollup-a-%d", suffix)})
	keyB := mustCreateApiKey(t, integrationEntClient, &service.APIKey{UserID: userB.ID, Key: fmt.Sprintf("sk-adminrollup-b-%d", suffix)})

	t.Cleanup(func() {
		cleanupCtx := context.Background()
		userIDs := pq.Array([]int64{userA.ID, userB.ID})
		_, _ = integrationDB.ExecContext(cleanupCtx, `DELETE FROM usage_logs WHERE user_id = ANY($1)`, userIDs)
		_, _ = integrationDB.ExecContext(cleanupCtx, `UPDATE usage_admin_rollup_state SET covered_from = NULL, closed_before = NULL WHERE id = 1`)
		_, _ = integrationDB.ExecContext(cleanupCtx, `DELETE FROM usage_admin_hourly_rollups`)
		_, _ = integrationDB.ExecContext(cleanupCtx, `DELETE FROM usage_admin_rollup_dirty_hours`)
		_, _ = integrationDB.ExecContext(cleanupCtx, `DELETE FROM api_keys WHERE user_id = ANY($1)`, userIDs)
		_, _ = integrationDB.ExecContext(cleanupCtx, `DELETE FROM users WHERE id = ANY($1)`, userIDs)
		_, _ = integrationDB.ExecContext(cleanupCtx, `DELETE FROM accounts WHERE id = ANY($1)`, pq.Array([]int64{accountA.ID, accountB.ID}))
		_, _ = integrationDB.ExecContext(cleanupCtx, `DELETE FROM groups WHERE id = $1`, group.ID)
	})

	base := floorUsageAdminRollupHour(time.Now().UTC()).Add(-8 * time.Hour)
	type row struct {
		user, key, account int64
		groupID            any
		model              string
		requested          any
		upstream           any
		inbound            any
		upstreamEndpoint   any
		requestType        int16
		stream             bool
		billingType        int16
		billingMode        any
		imageCount         int
		mismatch           any
		in, out            int
		cacheCreate        int
		cacheRead          int
		cost, actual       float64
		accountStatsCost   any
		rateMultiplier     float64
		duration           any
		at                 time.Time
	}
	rows := []row{
		// requested/upstream model split, both endpoints set.
		{userA.ID, keyA.ID, accountA.ID, group.ID, "claude-opus-5-5", "claude-opus-5-5-alias", "claude-opus-5-5-real",
			"/v1/messages", "/v1/messages", 2, true, 1, "token", 0, true, 100, 20, 5, 40, 0.50, 0.40,
			nil, 1.1, 1200, base.Add(10 * time.Minute)},
		// Legacy request_type 0 folded to sync by stream=false.
		{userA.ID, keyA.ID, accountA.ID, group.ID, "gpt-6.2", nil, nil,
			"/v1/chat/completions", nil, 0, false, 0, nil, 0, nil, 30, 30, 0, 0, 0.20, 0.20,
			nil, 1.0, nil, base.Add(40 * time.Minute)},
		// Legacy billing_mode '' folded to image because image_count > 0.
		{userB.ID, keyB.ID, accountB.ID, group.ID, "gpt-image", "", "", "", "", 1, false, 2, "", 3, false,
			10, 0, 0, 0, 0.15, 0.15, 0.12, 1.25, 900, base.Add(80 * time.Minute)},
		// No group (raw folds to 0), unknown endpoints folded to 'unknown'.
		{userB.ID, keyB.ID, accountB.ID, nil, "claude-sonnet-5-5", "claude-sonnet-5-5", "claude-sonnet-5-5",
			"  ", nil, 3, true, 0, "token", 0, false, 700, 250, 0, 1200, 1.75, 1.50,
			1.60, 1.0, 3000, base.Add(2*time.Hour + 10*time.Minute)},
		// Same hour, second account/model, for ordering and grouping.
		{userA.ID, keyB.ID, accountA.ID, group.ID, "claude-opus-5-5", "claude-opus-5-5", "claude-opus-5-5-20261201",
			"/v1/messages", "/v1/messages", 1, false, 0, "token", 0, true, 60, 12, 0, 30, 0.30, 0.30,
			nil, 1.0, 700, base.Add(2*time.Hour + 50*time.Minute)},
		// Open hour: must come from the raw tail.
		{userA.ID, keyA.ID, accountB.ID, group.ID, "claude-haiku-5-5", nil, nil,
			"/v1/messages", "/v1/messages", 2, true, 1, "token", 0, nil, 5, 5, 0, 0, 0.01, 0.01,
			nil, 1.0, 100, time.Now().UTC().Add(-2 * time.Minute)},
	}
	ids := make([]int64, 0, len(rows))
	for _, r := range rows {
		var id int64
		require.NoError(t, integrationDB.QueryRowContext(ctx, `
			INSERT INTO usage_logs (user_id, api_key_id, account_id, group_id, model, requested_model, upstream_model,
				inbound_endpoint, upstream_endpoint, request_type, stream, billing_type, billing_mode, image_count,
				upstream_model_mismatch, input_tokens, output_tokens, cache_creation_tokens, cache_read_tokens,
				total_cost, actual_cost, account_stats_cost, account_rate_multiplier, duration_ms, created_at,
				image_size)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19,
				$20, $21, $22, $23, $24, $25,
				CASE WHEN $14 > 0 THEN '1K' ELSE NULL END)
			RETURNING id`,
			r.user, r.key, r.account, r.groupID, r.model, r.requested, r.upstream,
			r.inbound, r.upstreamEndpoint, r.requestType, r.stream, r.billingType, r.billingMode, r.imageCount,
			r.mismatch, r.in, r.out, r.cacheCreate, r.cacheRead,
			r.cost, r.actual, r.accountStatsCost, r.rateMultiplier, r.duration, r.at,
		).Scan(&id))
		ids = append(ids, id)
	}

	// Publish the watermark at the first test hour so every row except the open
	// one is served from the rollup.
	_, err := integrationDB.ExecContext(ctx, `UPDATE usage_admin_rollup_state SET covered_from = $1, closed_before = $1 WHERE id = 1`, base)
	require.NoError(t, err)
	agg := newDashboardAggregationRepositoryWithSQL(integrationDB)
	for hour := base; hour.Before(floorUsageAdminRollupHour(time.Now().UTC())); hour = hour.Add(time.Hour) {
		require.NoError(t, agg.rebuildUsageAdminRollupHour(ctx, integrationDB, hour, true))
	}

	start := base.Add(-time.Hour)
	end := time.Now().UTC().Add(time.Hour)
	repo := newUsageLogRepositoryWithSQL(integrationEntClient, integrationDB)
	assertAdminRollupMatchesRaw(t, ctx, repo, start, end, []int64{userA.ID, userB.ID}, []int64{keyA.ID, keyB.ID}, group.ID, userA.ID)

	// Deleting a closed-hour row marks it dirty; the next sync rebuilds it.
	_, err = integrationDB.ExecContext(ctx, `DELETE FROM usage_logs WHERE id = $1`, ids[0])
	require.NoError(t, err)
	res, err := agg.SyncUsageAdminRollups(ctx, time.Minute)
	require.NoError(t, err)
	require.GreaterOrEqual(t, res.DirtyHours, 1)
	assertAdminRollupMatchesRaw(t, ctx, repo, start, end, []int64{userA.ID, userB.ID}, []int64{keyA.ID, keyB.ID}, group.ID, userA.ID)
}

func assertAdminRollupMatchesRaw(t *testing.T, ctx context.Context, repo *usageLogRepository, start, end time.Time, userIDs, keyIDs []int64, groupID, userID int64) {
	t.Helper()
	type snapshot struct {
		stats     *UsageStats
		trend     []TrendDataPoint
		models    map[string][]ModelStat
		groups    []usagestats.GroupStat
		accounts  []usagestats.AccountStat
		ranking   *UserSpendingRankingResponse
		users     []UserUsageTrendPoint
		keys      []APIKeyUsageTrendPoint
		breakdown []usagestats.UserBreakdownItem
	}
	read := func() snapshot {
		var out snapshot
		var err error
		out.stats, err = repo.GetStatsWithFilters(ctx, UsageLogFilters{StartTime: &start, EndTime: &end, GroupID: groupID})
		require.NoError(t, err)
		out.trend, err = repo.GetUsageTrendWithUsageFilters(ctx, start, end, "hour", UsageLogFilters{UserID: userID})
		require.NoError(t, err)
		out.models = map[string][]ModelStat{}
		for _, source := range []string{usagestats.ModelSourceRequested, usagestats.ModelSourceUpstream, usagestats.ModelSourceMapping} {
			out.models[source], err = repo.GetModelStatsWithUsageFiltersBySource(ctx, start, end, UsageLogFilters{}, source)
			require.NoError(t, err)
		}
		out.groups, err = repo.GetGroupStatsWithUsageFilters(ctx, start, end, UsageLogFilters{})
		require.NoError(t, err)
		out.accounts, err = repo.GetAccountStatsWithUsageFilters(ctx, start, end, UsageLogFilters{})
		require.NoError(t, err)
		out.ranking, err = repo.GetUserSpendingRanking(ctx, start, end, 10)
		require.NoError(t, err)
		out.users, err = repo.GetUserUsageTrend(ctx, start, end, "hour", 10, "tokens")
		require.NoError(t, err)
		out.keys, err = repo.GetAPIKeyUsageTrend(ctx, start, end, "hour", 10)
		require.NoError(t, err)
		out.breakdown, err = repo.GetUserBreakdownStats(ctx, start, end, usagestats.UserBreakdownDimension{GroupID: groupID}, 10)
		require.NoError(t, err)
		return out
	}
	// Delete the test rows of other suites? No: the snapshot compares the two
	// paths over the shared table, so unrelated rows cancel out on both sides.
	fast := read()
	t.Setenv(usageAdminRollupDisableEnv, "true")
	raw := read()
	t.Setenv(usageAdminRollupDisableEnv, "")

	require.Equal(t, raw.stats, fast.stats)
	require.Equal(t, raw.trend, fast.trend)
	for source, rawModels := range raw.models {
		require.ElementsMatch(t, rawModels, fast.models[source], "model source %s", source)
	}
	require.ElementsMatch(t, raw.groups, fast.groups)
	require.ElementsMatch(t, raw.accounts, fast.accounts)
	require.Equal(t, raw.ranking, fast.ranking)
	require.ElementsMatch(t, raw.users, fast.users)
	require.ElementsMatch(t, raw.keys, fast.keys)
	require.ElementsMatch(t, raw.breakdown, fast.breakdown)
}
