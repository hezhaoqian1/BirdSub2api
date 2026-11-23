package repository

import (
	"context"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

type activeUserConcurrencyLister interface {
	ListActiveUserConcurrency(ctx context.Context) (map[int64]int, error)
}

func TestListActiveUserConcurrencyReadsIndexedUsers(t *testing.T) {
	redisServer := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: redisServer.Addr()})
	cache := NewConcurrencyCache(client, 15, 900)
	lister, ok := cache.(activeUserConcurrencyLister)
	require.True(t, ok)
	ctx := context.Background()

	empty, err := lister.ListActiveUserConcurrency(ctx)
	require.NoError(t, err)
	require.Empty(t, empty)

	for _, req := range []string{"a", "b", "c"} {
		acquired, err := cache.AcquireUserSlot(ctx, 7, 10, req)
		require.NoError(t, err)
		require.True(t, acquired)
	}
	acquired, err := cache.AcquireUserSlot(ctx, 9, 10, "d")
	require.NoError(t, err)
	require.True(t, acquired)
	// User 11 only waits: it is in the index but holds no slot.
	waiting, err := cache.IncrementWaitCount(ctx, 11, 5)
	require.NoError(t, err)
	require.True(t, waiting)
	// Garbage index members are skipped.
	require.NoError(t, client.ZAdd(ctx, userActiveIndexKey, redis.Z{Score: 9e9, Member: "not-a-number"}).Err())

	counts, err := lister.ListActiveUserConcurrency(ctx)
	require.NoError(t, err)
	require.Equal(t, map[int64]int{7: 3, 9: 1}, counts)

	require.NoError(t, cache.ReleaseUserSlot(ctx, 9, "d"))
	counts, err = lister.ListActiveUserConcurrency(ctx)
	require.NoError(t, err)
	require.Equal(t, map[int64]int{7: 3}, counts)
}
