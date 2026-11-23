package service

import (
	"context"
	"errors"
)

// activeUserConcurrencyLister is implemented by the Redis concurrency cache.
// It is kept out of ConcurrencyCache so test fakes don't need to implement it.
type activeUserConcurrencyLister interface {
	ListActiveUserConcurrency(ctx context.Context) (map[int64]int, error)
}

var errActiveUserConcurrencyUnsupported = errors.New("concurrency cache cannot list active users")

// ListActiveUserConcurrency returns userID -> current concurrency for every
// user that currently holds at least one slot. Idle users are absent.
func (s *ConcurrencyService) ListActiveUserConcurrency(ctx context.Context) (map[int64]int, error) {
	if s == nil || s.cache == nil {
		return map[int64]int{}, nil
	}
	lister, ok := s.cache.(activeUserConcurrencyLister)
	if !ok {
		return nil, errActiveUserConcurrencyUnsupported
	}
	return lister.ListActiveUserConcurrency(ctx)
}
