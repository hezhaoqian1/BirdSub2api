package service

// Fork: keeps usage_key_hourly_rollups (migration 259) current. See
// repository/usage_key_rollup.go for the table contract and the readers.

import (
	"context"
	"database/sql"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/google/uuid"
)

const (
	usageKeyRollupInterval = 5 * time.Minute
	// usageKeyRollupRunBudget bounds one run; the first backfill takes several runs.
	usageKeyRollupRunBudget  = 4 * time.Minute
	usageKeyRollupStartDelay = 30 * time.Second
	usageKeyRollupLeaderKey  = "usage:key-rollup:leader"
	// The TTL must exceed the run budget plus the last hour still in flight.
	usageKeyRollupLeaderTTL = usageKeyRollupRunBudget + 2*time.Minute
)

// UsageKeyRollupSyncResult reports one sync run.
type UsageKeyRollupSyncResult struct {
	Hours        int       // hours rebuilt (including the re-checked last closed hour)
	DirtyHours   int       // hours rebuilt because source rows were deleted
	ClosedBefore time.Time // watermark after the run
	Behind       bool      // stopped by the budget before reaching the current hour
	Disabled     bool      // turned off by USAGE_KEY_ROLLUP_DISABLED
}

// UsageKeyRollupSyncer is implemented by the dashboard aggregation repository.
type UsageKeyRollupSyncer interface {
	SyncUsageKeyRollups(ctx context.Context, budget time.Duration) (UsageKeyRollupSyncResult, error)
}

// apiKeyUsageRollupReader is the optional fast path for /v1/usage.
type apiKeyUsageRollupReader interface {
	GetAPIKeyModelStatsFast(ctx context.Context, apiKeyID int64, startTime, endTime time.Time) ([]usagestats.ModelStat, bool, error)
	GetAPIKeyDailyUsageFast(ctx context.Context, userID, apiKeyID int64, startTime, endTime time.Time) ([]usagestats.TrendDataPoint, bool, error)
}

// UsageKeyRollupService runs the rollup sync on one instance every few minutes.
type UsageKeyRollupService struct {
	syncer      UsageKeyRollupSyncer
	timingWheel *TimingWheelService
	lockCache   LeaderLockCache
	db          *sql.DB
	instanceID  string
	running     int32
}

// StartUsageKeyRollupService schedules the sync and kicks off a first run shortly
// after startup.
func StartUsageKeyRollupService(syncer UsageKeyRollupSyncer, timingWheel *TimingWheelService, lockCache LeaderLockCache, db *sql.DB) *UsageKeyRollupService {
	if syncer == nil || timingWheel == nil {
		return nil
	}
	s := &UsageKeyRollupService{
		syncer:      syncer,
		timingWheel: timingWheel,
		lockCache:   lockCache,
		db:          db,
		instanceID:  uuid.NewString(),
	}
	// The run can take minutes during the first backfill; keep it off the
	// timing wheel goroutine.
	timingWheel.ScheduleRecurring("usage:key-rollup", usageKeyRollupInterval, func() { go s.runOnce() })
	time.AfterFunc(usageKeyRollupStartDelay, s.runOnce)
	return s
}

func (s *UsageKeyRollupService) runOnce() {
	if !atomic.CompareAndSwapInt32(&s.running, 0, 1) {
		return
	}
	defer atomic.StoreInt32(&s.running, 0)

	ctx, cancel := context.WithTimeout(context.Background(), usageKeyRollupLeaderTTL)
	defer cancel()
	release, ok := tryAcquireSingletonLeaderLock(ctx, s.lockCache, s.db, usageKeyRollupLeaderKey, s.instanceID, usageKeyRollupLeaderTTL)
	if !ok {
		return
	}
	defer release()

	started := time.Now()
	result, err := s.syncer.SyncUsageKeyRollups(ctx, usageKeyRollupRunBudget)
	if err != nil {
		slog.Warn("usage key rollup: sync failed", "error", err, "hours", result.Hours, "elapsed", time.Since(started))
		return
	}
	if result.Disabled {
		return
	}
	if result.Behind || result.Hours > 1 || result.DirtyHours > 0 {
		slog.Info("usage key rollup: synced",
			"hours", result.Hours,
			"dirty_hours", result.DirtyHours,
			"closed_before", result.ClosedBefore,
			"behind", result.Behind,
			"elapsed", time.Since(started))
	}
}
