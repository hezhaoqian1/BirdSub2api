package admin

import (
	"context"
	"log/slog"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

// listUsersByCurrentConcurrency serves sort_by=current_concurrency on the admin
// user list. It returns the page, the total and the counts the order was built
// from. When the live counts cannot be read it falls back to the default order
// and returns nil counts, so the caller reads per-row counts as usual.
func (h *UserHandler) listUsersByCurrentConcurrency(
	ctx context.Context,
	page, pageSize int,
	filters service.UserListFilters,
	sortOrder string,
) ([]service.User, int64, map[int64]int, error) {
	var (
		active map[int64]int
		err    error
	)
	if h.concurrencyService != nil {
		active, err = h.concurrencyService.ListActiveUserConcurrency(ctx)
	}
	if h.concurrencyService == nil || err != nil {
		if err != nil {
			slog.Warn("admin users: current concurrency sort unavailable, using default order", "error", err)
		}
		users, total, listErr := h.adminService.ListUsers(ctx, page, pageSize, filters, "created_at", "desc")
		return users, total, nil, listErr
	}

	users, total, err := service.ListUsersByCurrentConcurrency(ctx, h.adminService.ListUsers, active, page, pageSize, filters, sortOrder)
	if err != nil {
		return nil, 0, nil, err
	}
	return users, total, active, nil
}
