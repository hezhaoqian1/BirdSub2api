//go:build unit

package service

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/stretchr/testify/require"
)

// fakeUserPages is an in-memory stand-in for AdminService.ListUsers that
// honours the filters and sort keys ListUsersByCurrentConcurrency uses.
type fakeUserPages struct {
	users []User
	calls int
	err   error
}

func (f *fakeUserPages) list(_ context.Context, page, pageSize int, filters UserListFilters, sortBy, sortOrder string) ([]User, int64, error) {
	f.calls++
	if f.err != nil {
		return nil, 0, f.err
	}
	include := map[int64]bool{}
	for _, id := range filters.IDs {
		include[id] = true
	}
	exclude := map[int64]bool{}
	for _, id := range filters.ExcludeIDs {
		exclude[id] = true
	}
	matched := make([]User, 0, len(f.users))
	for _, u := range f.users {
		if filters.Status != "" && u.Status != filters.Status {
			continue
		}
		if len(filters.IDs) > 0 && !include[u.ID] {
			continue
		}
		if exclude[u.ID] {
			continue
		}
		matched = append(matched, u)
	}
	switch {
	case sortBy == "id" && sortOrder == pagination.SortOrderAsc:
		sort.Slice(matched, func(i, j int) bool { return matched[i].ID < matched[j].ID })
	case sortBy == "created_at" && sortOrder == pagination.SortOrderDesc:
		sort.Slice(matched, func(i, j int) bool {
			if matched[i].CreatedAt.Equal(matched[j].CreatedAt) {
				return matched[i].ID > matched[j].ID
			}
			return matched[i].CreatedAt.After(matched[j].CreatedAt)
		})
	default:
		return nil, 0, fmt.Errorf("unexpected sort %s %s", sortBy, sortOrder)
	}
	params := pagination.PaginationParams{Page: page, PageSize: pageSize}
	offset, limit := params.Offset(), params.Limit()
	if offset >= len(matched) {
		return []User{}, int64(len(matched)), nil
	}
	end := min(offset+limit, len(matched))
	return append([]User(nil), matched[offset:end]...), int64(len(matched)), nil
}

// expectedCurrentConcurrencyOrder sorts the whole filtered list directly.
func expectedCurrentConcurrencyOrder(users []User, active map[int64]int, status string, desc bool) []int64 {
	var hot, idle []User
	for _, u := range users {
		if status != "" && u.Status != status {
			continue
		}
		if active[u.ID] > 0 {
			hot = append(hot, u)
		} else {
			idle = append(idle, u)
		}
	}
	sortUsersByCurrentConcurrency(hot, active, desc)
	sort.Slice(idle, func(i, j int) bool {
		if idle[i].CreatedAt.Equal(idle[j].CreatedAt) {
			return idle[i].ID > idle[j].ID
		}
		return idle[i].CreatedAt.After(idle[j].CreatedAt)
	})
	ordered := append(hot, idle...)
	if !desc {
		ordered = append(idle, hot...)
	}
	ids := make([]int64, len(ordered))
	for i := range ordered {
		ids[i] = ordered[i].ID
	}
	return ids
}

func userIDs(users []User) []int64 {
	ids := make([]int64, len(users))
	for i := range users {
		ids[i] = users[i].ID
	}
	return ids
}

func TestListUsersByCurrentConcurrencyPagesWholeList(t *testing.T) {
	base := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	users := make([]User, 0, 17)
	for id := int64(1); id <= 17; id++ {
		status := StatusActive
		if id%5 == 0 {
			status = StatusDisabled
		}
		// Creation order deliberately differs from ID order.
		created := base.Add(time.Duration((id*7)%17) * time.Hour)
		users = append(users, User{ID: id, Status: status, CreatedAt: created})
	}
	// Includes a tie (3 and 12), a filtered-out active user (10 is disabled),
	// and a user that no longer exists (99).
	active := map[int64]int{3: 2, 12: 2, 8: 5, 10: 9, 15: 1, 1: 1, 99: 4}

	for _, status := range []string{"", StatusActive} {
		for _, desc := range []bool{true, false} {
			order := pagination.SortOrderAsc
			if desc {
				order = pagination.SortOrderDesc
			}
			want := expectedCurrentConcurrencyOrder(users, active, status, desc)
			for pageSize := 1; pageSize <= 8; pageSize++ {
				fake := &fakeUserPages{users: users}
				var got []int64
				for page := 1; page <= len(want)/pageSize+2; page++ {
					items, total, err := ListUsersByCurrentConcurrency(context.Background(), fake.list, active, page, pageSize, UserListFilters{Status: status}, order)
					require.NoError(t, err)
					require.Equal(t, int64(len(want)), total, "status=%q order=%s size=%d page=%d", status, order, pageSize, page)
					require.LessOrEqual(t, len(items), pageSize)
					got = append(got, userIDs(items)...)
				}
				require.Equal(t, want, got, "status=%q order=%s size=%d", status, order, pageSize)
			}
		}
	}
}

func TestListUsersByCurrentConcurrencyNoActiveUsers(t *testing.T) {
	fake := &fakeUserPages{users: []User{
		{ID: 1, CreatedAt: time.Unix(100, 0)},
		{ID: 2, CreatedAt: time.Unix(300, 0)},
		{ID: 3, CreatedAt: time.Unix(200, 0)},
	}}
	items, total, err := ListUsersByCurrentConcurrency(context.Background(), fake.list, nil, 1, 20, UserListFilters{}, "desc")
	require.NoError(t, err)
	require.Equal(t, int64(3), total)
	require.Equal(t, []int64{2, 3, 1}, userIDs(items))
	// No active users → no lookup for them; one page query for the idle part.
	require.Equal(t, 1, fake.calls)
}

func TestListUsersByCurrentConcurrencyRespectsCallerIDFilters(t *testing.T) {
	fake := &fakeUserPages{users: []User{
		{ID: 1, CreatedAt: time.Unix(100, 0)},
		{ID: 2, CreatedAt: time.Unix(200, 0)},
		{ID: 3, CreatedAt: time.Unix(300, 0)},
		{ID: 4, CreatedAt: time.Unix(400, 0)},
	}}
	active := map[int64]int{1: 3, 2: 1}
	items, total, err := ListUsersByCurrentConcurrency(context.Background(), fake.list, active, 1, 20,
		UserListFilters{IDs: []int64{2, 3, 4}, ExcludeIDs: []int64{4}}, "desc")
	require.NoError(t, err)
	require.Equal(t, int64(2), total)
	require.Equal(t, []int64{2, 3}, userIDs(items))
}

func TestListUsersByCurrentConcurrencyPropagatesErrors(t *testing.T) {
	fake := &fakeUserPages{err: errors.New("db down")}
	_, _, err := ListUsersByCurrentConcurrency(context.Background(), fake.list, map[int64]int{1: 1}, 1, 20, UserListFilters{}, "desc")
	require.EqualError(t, err, "db down")
}

func TestIsUserSortByCurrentConcurrency(t *testing.T) {
	require.True(t, IsUserSortByCurrentConcurrency("current_concurrency"))
	require.True(t, IsUserSortByCurrentConcurrency(" Current_Concurrency "))
	require.False(t, IsUserSortByCurrentConcurrency("concurrency"))
	require.False(t, IsUserSortByCurrentConcurrency(""))
}
