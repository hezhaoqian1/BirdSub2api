//go:build integration

package repository

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// TestUsageKeyRollupMatchesRawUsageLogs checks every rollup reader against the
// raw usage_logs path (USAGE_KEY_ROLLUP_DISABLED) before and after a delete.
func TestUsageKeyRollupMatchesRawUsageLogs(t *testing.T) {
	ctx := context.Background()
	suffix := time.Now().UnixNano()
	user := mustCreateUser(t, integrationEntClient, &service.User{Email: fmt.Sprintf("rollup-%d@example.com", suffix)})
	group := mustCreateGroup(t, integrationEntClient, &service.Group{Name: fmt.Sprintf("rollup-group-%d", suffix), Platform: service.PlatformAnthropic})
	account := mustCreateAccount(t, integrationEntClient, &service.Account{Name: fmt.Sprintf("rollup-account-%d", suffix), Platform: service.PlatformOpenAI})
	key1 := mustCreateApiKey(t, integrationEntClient, &service.APIKey{UserID: user.ID, Key: fmt.Sprintf("sk-rollup-a-%d", suffix)})
	key2 := mustCreateApiKey(t, integrationEntClient, &service.APIKey{UserID: user.ID, Key: fmt.Sprintf("sk-rollup-b-%d", suffix)})

	// These rows are committed to the shared integration DB, and other suites
	// assert absolute usage counts for "today", so remove everything this test
	// created. Order matters: deleting usage_logs marks dirty hours, which the
	// rollup reset then clears.
	t.Cleanup(func() {
		cleanupCtx := context.Background()
		_, _ = integrationDB.ExecContext(cleanupCtx, `DELETE FROM usage_logs WHERE user_id = $1`, user.ID)
		_, _ = integrationDB.ExecContext(cleanupCtx, `UPDATE usage_key_rollup_state SET closed_before = NULL WHERE id = 1`)
		_, _ = integrationDB.ExecContext(cleanupCtx, `DELETE FROM usage_key_hourly_rollups`)
		_, _ = integrationDB.ExecContext(cleanupCtx, `DELETE FROM usage_key_rollup_dirty_hours`)
		_, _ = integrationDB.ExecContext(cleanupCtx, `DELETE FROM api_keys WHERE user_id = $1`, user.ID)
		_, _ = integrationDB.ExecContext(cleanupCtx, `DELETE FROM users WHERE id = $1`, user.ID)
		_, _ = integrationDB.ExecContext(cleanupCtx, `DELETE FROM accounts WHERE id = $1`, account.ID)
		_, _ = integrationDB.ExecContext(cleanupCtx, `DELETE FROM groups WHERE id = $1`, group.ID)
	})

	now := time.Now().UTC()
	base := floorUsageKeyRollupHour(now).Add(-6 * time.Hour)
	type row struct {
		key       int64
		groupID   any
		model     string
		requested any
		in, out   int
		cost      float64
		actual    float64
		duration  any
		at        time.Time
	}
	rows := []row{
		{key1.ID, group.ID, "claude-opus-5-5", nil, 100, 20, 0.50, 0.40, 1200, base.Add(10 * time.Minute)},
		{key1.ID, group.ID, "claude-opus-5-5", "", 50, 0, 0.10, 0, nil, base.Add(80 * time.Minute)}, // failure placeholder
		{key1.ID, nil, "gpt-6", nil, 30, 30, 0.20, 0.20, 900, base.Add(2 * time.Hour)},              // no group: account platform
		{key2.ID, group.ID, "claude-upstream", "alias-x", 70, 10, 0.30, 0.15, nil, base.Add(150 * time.Minute)},
		{key2.ID, group.ID, "claude-opus-5-5", nil, 10, 10, 0.05, 0.05, 300, base.Add(3*time.Hour + 5*time.Minute)},
		{key1.ID, group.ID, "claude-opus-5-5", nil, 5, 5, 0.01, 0.01, 100, now.Add(-time.Minute)}, // open hour: raw tail
	}
	ids := make([]int64, 0, len(rows))
	for _, r := range rows {
		var id int64
		require.NoError(t, integrationDB.QueryRowContext(ctx, `
			INSERT INTO usage_logs (user_id, api_key_id, account_id, group_id, model, requested_model,
				input_tokens, output_tokens, total_cost, actual_cost, duration_ms, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
			RETURNING id`,
			user.ID, r.key, account.ID, r.groupID, r.model, r.requested, r.in, r.out, r.cost, r.actual, r.duration, r.at,
		).Scan(&id))
		ids = append(ids, id)
	}

	// Start the rollup just before the test rows.
	_, err := integrationDB.ExecContext(ctx, `UPDATE usage_key_rollup_state SET closed_before = $1 WHERE id = 1`, base)
	require.NoError(t, err)

	agg := newDashboardAggregationRepositoryWithSQL(integrationDB)
	res, err := agg.SyncUsageKeyRollups(ctx, time.Minute)
	require.NoError(t, err)
	require.False(t, res.Behind)
	require.True(t, res.ClosedBefore.After(base.Add(3*time.Hour)))

	repo := newUsageLogRepositoryWithSQL(integrationEntClient, integrationDB)
	assertRollupMatchesRaw(t, ctx, repo, user.ID, []int64{key1.ID, key2.ID})

	// The rollup really serves the closed hours.
	var rolled int64
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT COALESCE(SUM(requests), 0) FROM usage_key_hourly_rollups WHERE user_id = $1`, user.ID).Scan(&rolled))
	require.Equal(t, int64(5), rolled)

	// Deleting a source row marks its hour dirty; the next sync rebuilds it.
	_, err = integrationDB.ExecContext(ctx, `DELETE FROM usage_logs WHERE id = $1`, ids[3])
	require.NoError(t, err)
	var dirty int
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT count(*) FROM usage_key_rollup_dirty_hours WHERE bucket_start = $1`, floorUsageKeyRollupHour(rows[3].at)).Scan(&dirty))
	require.Equal(t, 1, dirty)
	res, err = agg.SyncUsageKeyRollups(ctx, time.Minute)
	require.NoError(t, err)
	require.GreaterOrEqual(t, res.DirtyHours, 1)
	assertRollupMatchesRaw(t, ctx, repo, user.ID, []int64{key1.ID, key2.ID})
}

func assertRollupMatchesRaw(t *testing.T, ctx context.Context, repo *usageLogRepository, userID int64, keyIDs []int64) {
	t.Helper()
	read := func() (*UserDashboardStats, []*UserDashboardStats, map[int64]*BatchAPIKeyUsageStats, [][]ModelStat, [][]TrendDataPoint) {
		user, err := repo.GetUserDashboardStats(ctx, userID)
		require.NoError(t, err)
		keys := make([]*UserDashboardStats, 0, len(keyIDs))
		models := make([][]ModelStat, 0, len(keyIDs))
		days := make([][]TrendDataPoint, 0, len(keyIDs))
		start := time.Now().Add(-30 * 24 * time.Hour)
		end := time.Now().Add(time.Hour)
		dayStart := timezone.Today().AddDate(0, 0, -2)
		dayEnd := timezone.Today().AddDate(0, 0, 1)
		svc := service.NewUsageService(repo, nil, nil, nil)
		for _, id := range keyIDs {
			k, err := repo.GetAPIKeyDashboardStats(ctx, id)
			require.NoError(t, err)
			keys = append(keys, k)
			m, err := svc.GetAPIKeyModelStats(ctx, id, start, end)
			require.NoError(t, err)
			for i := range m {
				m[i].AccountCost = 0 // the rollup path never fills it; /v1/usage hides it
			}
			models = append(models, m)
			pts, err := repo.GetUsageTrendWithFilters(ctx, dayStart, dayEnd, "day", userID, id, 0, 0, "", nil, nil, nil)
			require.NoError(t, err)
			if fast, ok, err := repo.GetAPIKeyDailyUsageFast(ctx, userID, id, dayStart, dayEnd); err == nil && ok {
				pts = fast
			}
			days = append(days, pts)
		}
		batch, err := repo.GetBatchAPIKeyUsageStats(ctx, keyIDs, time.Time{}, time.Time{})
		require.NoError(t, err)
		return user, keys, batch, models, days
	}

	fastUser, fastKeys, fastBatch, fastModels, fastDays := read()
	t.Setenv(usageKeyRollupDisableEnv, "true")
	rawUser, rawKeys, rawBatch, rawModels, rawDays := read()
	t.Setenv(usageKeyRollupDisableEnv, "")

	fastUser.Rpm, fastUser.Tpm, rawUser.Rpm, rawUser.Tpm = 0, 0, 0, 0
	require.InDelta(t, rawUser.AverageDurationMs, fastUser.AverageDurationMs, 1e-6)
	fastUser.AverageDurationMs = rawUser.AverageDurationMs
	require.Equal(t, rawUser, fastUser)
	for i := range keyIDs {
		fastKeys[i].Rpm, fastKeys[i].Tpm, rawKeys[i].Rpm, rawKeys[i].Tpm = 0, 0, 0, 0
		require.InDelta(t, rawKeys[i].AverageDurationMs, fastKeys[i].AverageDurationMs, 1e-6)
		fastKeys[i].AverageDurationMs = rawKeys[i].AverageDurationMs
		require.Equal(t, rawKeys[i], fastKeys[i])
		require.ElementsMatch(t, rawModels[i], fastModels[i])
		require.Equal(t, rawDays[i], fastDays[i])
	}
	require.Equal(t, rawBatch, fastBatch)
}
