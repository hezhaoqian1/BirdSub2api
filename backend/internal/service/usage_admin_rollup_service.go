package service

// Fork: keeps usage_admin_hourly_rollups (migration 260) current. See
// repository/usage_admin_rollup.go for the table contract and the readers.

import (
	"context"
	"database/sql"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
)

const (
	usageAdminRollupInterval = 5 * time.Minute
	// usageAdminRollupRunBudget bounds one run; the first backfill takes many runs.
	usageAdminRollupRunBudget  = 4 * time.Minute
	usageAdminRollupStartDelay = 45 * time.Second
	usageAdminRollupLeaderKey  = "usage:admin-rollup:leader"
	// The TTL must exceed the run budget plus the last hour still in flight.
	usageAdminRollupLeaderTTL = usageAdminRollupRunBudget + 2*time.Minute
)

// UsageAdminRollupSyncResult reports one sync run.
type UsageAdminRollupSyncResult struct {
	Hours          int       // closed forward (and the re-checked newest hour)
	BackfillHours  int       // history hours built by the backwards walk
	DirtyHours     int       // hours rebuilt because source rows changed
	ClosedBefore   time.Time // watermark after the run
	Behind         bool      // stopped by the budget before the current hour
	BackfillBehind bool      // stopped by the budget during the history walk
	BackfillDone   bool      // history is complete back to the oldest usage_logs hour
	Seeded         bool      // first run created the initial window
	Disabled       bool      // turned off by USAGE_ADMIN_ROLLUP_DISABLED
}

// UsageAdminRollupSyncer is implemented by the dashboard aggregation repository.
type UsageAdminRollupSyncer interface {
	SyncUsageAdminRollups(ctx context.Context, budget time.Duration) (UsageAdminRollupSyncResult, error)
}

// UsageAdminRollupService runs the admin analytics rollup sync on one instance
// every few minutes.
type UsageAdminRollupService struct {
	syncer      UsageAdminRollupSyncer
	timingWheel *TimingWheelService
	lockCache   LeaderLockCache
	db          *sql.DB
	instanceID  string
	running     int32
}

// StartUsageAdminRollupService schedules the sync and kicks off a first run
// shortly after startup.
func StartUsageAdminRollupService(syncer UsageAdminRollupSyncer, timingWheel *TimingWheelService, lockCache LeaderLockCache, db *sql.DB) *UsageAdminRollupService {
	if syncer == nil || timingWheel == nil {
		return nil
	}
	s := &UsageAdminRollupService{
		syncer:      syncer,
		timingWheel: timingWheel,
		lockCache:   lockCache,
		db:          db,
		instanceID:  uuid.NewString(),
	}
	// The run can take minutes during the first backfill; keep it off the
	// timing wheel goroutine.
	timingWheel.ScheduleRecurring("usage:admin-rollup", usageAdminRollupInterval, func() { go s.runOnce() })
	time.AfterFunc(usageAdminRollupStartDelay, s.runOnce)
	return s
}

func (s *UsageAdminRollupService) runOnce() {
	if !atomic.CompareAndSwapInt32(&s.running, 0, 1) {
		return
	}
	defer atomic.StoreInt32(&s.running, 0)

	ctx, cancel := context.WithTimeout(context.Background(), usageAdminRollupLeaderTTL)
	defer cancel()
	release, ok := tryAcquireSingletonLeaderLock(ctx, s.lockCache, s.db, usageAdminRollupLeaderKey, s.instanceID, usageAdminRollupLeaderTTL)
	if !ok {
		return
	}
	defer release()

	started := time.Now()
	result, err := s.syncer.SyncUsageAdminRollups(ctx, usageAdminRollupRunBudget)
	if err != nil {
		slog.Warn("usage admin rollup: sync failed", "error", err, "hours", result.Hours, "elapsed", time.Since(started))
		return
	}
	if result.Disabled {
		return
	}
	if result.Seeded || result.BackfillDone || result.BackfillBehind || result.Behind ||
		result.Hours > 1 || result.BackfillHours > 0 || result.DirtyHours > 0 {
		slog.Info("usage admin rollup: synced",
			"hours", result.Hours,
			"backfill_hours", result.BackfillHours,
			"dirty_hours", result.DirtyHours,
			"closed_before", result.ClosedBefore,
			"behind", result.Behind,
			"backfill_behind", result.BackfillBehind,
			"backfill_done", result.BackfillDone,
			"elapsed", time.Since(started))
	}
}
