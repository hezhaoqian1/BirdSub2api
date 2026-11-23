package service

import (
	"context"
	"sort"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
)

// UserSortByCurrentConcurrency is the admin user list sort key for live
// concurrency. The value lives in Redis, not in the users table, so the list
// is assembled from two parts instead of one ORDER BY.
const UserSortByCurrentConcurrency = "current_concurrency"

// Idle users (current concurrency 0) keep the list's default order.
const (
	currentConcurrencyIdleSortBy    = "created_at"
	currentConcurrencyIdleSortOrder = pagination.SortOrderDesc
	activeUsersFetchChunk           = 1000
)

// IsUserSortByCurrentConcurrency reports whether sortBy asks for the live
// concurrency order.
func IsUserSortByCurrentConcurrency(sortBy string) bool {
	return strings.EqualFold(strings.TrimSpace(sortBy), UserSortByCurrentConcurrency)
}

// UserPageLister has the shape of AdminService.ListUsers.
type UserPageLister func(ctx context.Context, page, pageSize int, filters UserListFilters, sortBy, sortOrder string) ([]User, int64, error)

// ListUsersByCurrentConcurrency returns one page of users ordered by current
// concurrency, plus the total number of users matching filters.
//
// active maps userID -> current concurrency for users holding slots (count > 0).
// Users that match filters and appear in active are ordered by that count
// (ties by ID). Every other matching user counts as 0 and keeps the default
// created_at desc order. With desc the active users come first; with asc the
// idle ones do. Pages stay consistent across the whole list, not just within
// one page, because the active part is sorted in memory and the idle part is
// paged by the database with the active users excluded.
func ListUsersByCurrentConcurrency(
	ctx context.Context,
	list UserPageLister,
	active map[int64]int,
	page, pageSize int,
	filters UserListFilters,
	sortOrder string,
) ([]User, int64, error) {
	params := pagination.PaginationParams{Page: page, PageSize: pageSize}
	offset, limit := params.Offset(), params.Limit()
	desc := pagination.NormalizeSortOrder(sortOrder, pagination.SortOrderDesc) == pagination.SortOrderDesc

	activeUsers, err := listActiveMatchingUsers(ctx, list, active, filters)
	if err != nil {
		return nil, 0, err
	}
	sortUsersByCurrentConcurrency(activeUsers, active, desc)

	idleFilters := filters
	idleFilters.ExcludeIDs = make([]int64, 0, len(filters.ExcludeIDs)+len(activeUsers))
	idleFilters.ExcludeIDs = append(idleFilters.ExcludeIDs, filters.ExcludeIDs...)
	for i := range activeUsers {
		idleFilters.ExcludeIDs = append(idleFilters.ExcludeIDs, activeUsers[i].ID)
	}

	activeCount := len(activeUsers)
	if desc {
		out := userWindow(activeUsers, offset, limit)
		idleOffset := max(0, offset-activeCount)
		idle, idleTotal, err := listUserWindow(ctx, list, idleFilters, idleOffset, limit-len(out), limit)
		if err != nil {
			return nil, 0, err
		}
		return append(out, idle...), int64(activeCount) + idleTotal, nil
	}

	out, idleTotal, err := listUserWindow(ctx, list, idleFilters, offset, limit, limit)
	if err != nil {
		return nil, 0, err
	}
	if rest := limit - len(out); rest > 0 {
		activeOffset := max(0, offset-int(idleTotal))
		out = append(out, userWindow(activeUsers, activeOffset, rest)...)
	}
	return out, int64(activeCount) + idleTotal, nil
}

// listActiveMatchingUsers loads the users in active that also match filters.
func listActiveMatchingUsers(ctx context.Context, list UserPageLister, active map[int64]int, filters UserListFilters) ([]User, error) {
	var allowed map[int64]struct{}
	if len(filters.IDs) > 0 {
		allowed = make(map[int64]struct{}, len(filters.IDs))
		for _, id := range filters.IDs {
			allowed[id] = struct{}{}
		}
	}
	ids := make([]int64, 0, len(active))
	for id, count := range active {
		if id <= 0 || count <= 0 {
			continue
		}
		if allowed != nil {
			if _, ok := allowed[id]; !ok {
				continue
			}
		}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return []User{}, nil
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })

	out := make([]User, 0, len(ids))
	for start := 0; start < len(ids); start += activeUsersFetchChunk {
		chunk := ids[start:min(start+activeUsersFetchChunk, len(ids))]
		chunkFilters := filters
		chunkFilters.IDs = chunk
		users, _, err := list(ctx, 1, len(chunk), chunkFilters, "id", pagination.SortOrderAsc)
		if err != nil {
			return nil, err
		}
		out = append(out, users...)
	}
	return out, nil
}

func sortUsersByCurrentConcurrency(users []User, counts map[int64]int, desc bool) {
	sort.SliceStable(users, func(i, j int) bool {
		ci, cj := counts[users[i].ID], counts[users[j].ID]
		if ci == cj {
			if desc {
				return users[i].ID > users[j].ID
			}
			return users[i].ID < users[j].ID
		}
		if desc {
			return ci > cj
		}
		return ci < cj
	})
}

// userWindow returns users[offset : offset+count], clamped to the slice.
func userWindow(users []User, offset, count int) []User {
	if count <= 0 || offset >= len(users) {
		return []User{}
	}
	end := min(offset+count, len(users))
	return append([]User(nil), users[offset:end]...)
}

// listUserWindow returns up to count idle users starting at offset, plus the
// total. The lister pages by page number, so a window that does not start on
// a page boundary is read from (at most) two adjacent pages of pageSize.
// pageSize must be >= count.
func listUserWindow(ctx context.Context, list UserPageLister, filters UserListFilters, offset, count, pageSize int) ([]User, int64, error) {
	if count <= 0 {
		// The page is already full; only the total is needed.
		_, total, err := list(ctx, 1, 1, filters, currentConcurrencyIdleSortBy, currentConcurrencyIdleSortOrder)
		return []User{}, total, err
	}

	page := offset/pageSize + 1
	skip := offset % pageSize
	items, total, err := list(ctx, page, pageSize, filters, currentConcurrencyIdleSortBy, currentConcurrencyIdleSortOrder)
	if err != nil {
		return nil, 0, err
	}
	out := make([]User, 0, count)
	if skip < len(items) {
		out = append(out, items[skip:]...)
	}
	if len(out) < count && skip > 0 && int64(page)*int64(pageSize) < total {
		more, _, err := list(ctx, page+1, pageSize, filters, currentConcurrencyIdleSortBy, currentConcurrencyIdleSortOrder)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, more...)
	}
	if len(out) > count {
		out = out[:count]
	}
	return out, total, nil
}
