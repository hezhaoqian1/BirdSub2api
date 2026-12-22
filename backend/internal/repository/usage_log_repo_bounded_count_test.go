package repository

import (
	"context"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/stretchr/testify/require"
)

const boundedCountUserQuery = "SELECT COUNT\\(\\*\\) FROM \\(SELECT 1 FROM usage_logs WHERE user_id = \\$1 LIMIT 10001\\) AS bounded"

func TestUsageLogRepositoryListWithFiltersBoundedCountSmallResultIsExact(t *testing.T) {
	db, mock := newSQLMock(t)
	repo := &usageLogRepository{sql: db}

	mock.ExpectQuery(boundedCountUserQuery).
		WithArgs(int64(43)).
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(int64(37)))
	mock.ExpectQuery("SELECT .* FROM usage_logs WHERE user_id = \\$1 ORDER BY id DESC LIMIT \\$2 OFFSET \\$3").
		WithArgs(int64(43), 20, 0).
		WillReturnRows(sqlmock.NewRows([]string{"id"}))

	_, page, err := repo.ListWithFilters(context.Background(), pagination.PaginationParams{Page: 1, PageSize: 20}, usagestats.UsageLogFilters{UserID: 43})
	require.NoError(t, err)
	require.Equal(t, int64(37), page.Total)
	require.False(t, page.TotalIsLowerBound)
	require.Equal(t, 2, page.Pages)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestUsageLogRepositoryListWithFiltersBoundedCountAtLimitIsStillExact(t *testing.T) {
	db, mock := newSQLMock(t)
	repo := &usageLogRepository{sql: db}

	mock.ExpectQuery(boundedCountUserQuery).
		WithArgs(int64(43)).
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(int64(usageLogBoundedCountLimit)))
	mock.ExpectQuery("SELECT .* FROM usage_logs WHERE user_id = \\$1 ORDER BY id DESC LIMIT \\$2 OFFSET \\$3").
		WithArgs(int64(43), 20, 0).
		WillReturnRows(sqlmock.NewRows([]string{"id"}))

	_, page, err := repo.ListWithFilters(context.Background(), pagination.PaginationParams{Page: 1, PageSize: 20}, usagestats.UsageLogFilters{UserID: 43})
	require.NoError(t, err)
	require.Equal(t, int64(usageLogBoundedCountLimit), page.Total)
	require.NoError(t, mock.ExpectationsWereMet())
}

// Past the cap the repository must not run an exact COUNT(*): it switches to
// "has more" paging (LIMIT pageSize+1) and reports at least cap+1 rows.
func TestUsageLogRepositoryListWithFiltersBoundedCountOverLimitFallsBackToHasMore(t *testing.T) {
	db, mock := newSQLMock(t)
	repo := &usageLogRepository{sql: db}

	mock.ExpectQuery(boundedCountUserQuery).
		WithArgs(int64(43)).
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(int64(usageLogBoundedCountLimit + 1)))
	mock.ExpectQuery("SELECT .* FROM usage_logs WHERE user_id = \\$1 ORDER BY id DESC LIMIT \\$2 OFFSET \\$3").
		WithArgs(int64(43), 21, 0).
		WillReturnRows(sqlmock.NewRows([]string{"id"}))

	_, page, err := repo.ListWithFilters(context.Background(), pagination.PaginationParams{Page: 1, PageSize: 20}, usagestats.UsageLogFilters{UserID: 43})
	require.NoError(t, err)
	require.Equal(t, int64(usageLogBoundedCountLimit+1), page.Total)
	require.True(t, page.TotalIsLowerBound)
	require.Equal(t, 501, page.Pages)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestUsageLogRepositoryListWithFiltersBoundedCountCoversAccountAndAPIKeyFilters(t *testing.T) {
	for name, tc := range map[string]struct {
		filters usagestats.UsageLogFilters
		column  string
		arg     int64
	}{
		"account": {usagestats.UsageLogFilters{AccountID: 225}, "account_id", 225},
		"api_key": {usagestats.UsageLogFilters{APIKeyID: 815}, "api_key_id", 815},
	} {
		t.Run(name, func(t *testing.T) {
			db, mock := newSQLMock(t)
			repo := &usageLogRepository{sql: db}

			mock.ExpectQuery("SELECT COUNT\\(\\*\\) FROM \\(SELECT 1 FROM usage_logs WHERE " + tc.column + " = \\$1 LIMIT 10001\\) AS bounded").
				WithArgs(tc.arg).
				WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(int64(0)))
			mock.ExpectQuery("SELECT .* FROM usage_logs WHERE "+tc.column+" = \\$1 ORDER BY id DESC LIMIT \\$2 OFFSET \\$3").
				WithArgs(tc.arg, 20, 0).
				WillReturnRows(sqlmock.NewRows([]string{"id"}))

			_, page, err := repo.ListWithFilters(context.Background(), pagination.PaginationParams{Page: 1, PageSize: 20}, tc.filters)
			require.NoError(t, err)
			require.Equal(t, int64(0), page.Total)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

// Exports ask for exact_total=true and must keep getting a real COUNT(*).
func TestUsageLogRepositoryListWithFiltersExactTotalKeepsExactCount(t *testing.T) {
	db, mock := newSQLMock(t)
	repo := &usageLogRepository{sql: db}

	mock.ExpectQuery("SELECT COUNT\\(\\*\\) FROM usage_logs WHERE user_id = \\$1").
		WithArgs(int64(43)).
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(int64(9000000)))
	mock.ExpectQuery("SELECT .* FROM usage_logs WHERE user_id = \\$1 ORDER BY id DESC LIMIT \\$2 OFFSET \\$3").
		WithArgs(int64(43), 20, 0).
		WillReturnRows(sqlmock.NewRows([]string{"id"}))

	_, page, err := repo.ListWithFilters(context.Background(), pagination.PaginationParams{Page: 1, PageSize: 20}, usagestats.UsageLogFilters{UserID: 43, ExactTotal: true})
	require.NoError(t, err)
	require.Equal(t, int64(9000000), page.Total)
	require.NoError(t, mock.ExpectationsWereMet())
}
