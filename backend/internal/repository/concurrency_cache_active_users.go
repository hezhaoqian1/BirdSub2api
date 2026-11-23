package repository

import (
	"context"
	"strconv"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

// ListActiveUserConcurrency returns the current concurrency (regular slots plus
// live leases, the same number the admin user list shows) of every user in the
// user active index whose count is above zero.
//
// The active index only tracks users that took a regular slot or are waiting,
// so a user holding nothing but an OpenAI Live lease for longer than the slot
// TTL is not listed. The admin list treats such a user as idle when sorting.
func (c *concurrencyCache) ListActiveUserConcurrency(ctx context.Context) (map[int64]int, error) {
	out := make(map[int64]int)
	if c == nil || c.rdb == nil {
		return out, nil
	}
	members, err := c.allIndexMembers(ctx, userActiveIndexKey)
	if err != nil {
		return nil, err
	}

	users := make([]service.UserWithConcurrency, 0, len(members))
	for _, member := range members {
		id, parseErr := strconv.ParseInt(member, 10, 64)
		if parseErr != nil || id <= 0 {
			continue
		}
		users = append(users, service.UserWithConcurrency{ID: id})
	}

	for start := 0; start < len(users); start += activeIndexPipelineChunkSize {
		end := min(start+activeIndexPipelineChunkSize, len(users))
		loads, loadErr := c.GetUsersLoadBatch(ctx, users[start:end])
		if loadErr != nil {
			return nil, loadErr
		}
		for id, info := range loads {
			if info != nil && info.CurrentConcurrency > 0 {
				out[id] = info.CurrentConcurrency
			}
		}
	}
	return out, nil
}
