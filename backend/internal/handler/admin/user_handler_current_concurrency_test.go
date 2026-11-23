package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// currentConcurrencyListStub pages an in-memory user list, honouring the ID
// filters the current-concurrency sort relies on. Users are listed in slice
// order, which the tests set up as the created_at desc order.
type currentConcurrencyListStub struct {
	service.AdminService
	users []service.User
	sorts []string
}

func (s *currentConcurrencyListStub) ListUsers(_ context.Context, page, pageSize int, filters service.UserListFilters, sortBy, sortOrder string) ([]service.User, int64, error) {
	s.sorts = append(s.sorts, sortBy+" "+sortOrder)
	include := map[int64]bool{}
	for _, id := range filters.IDs {
		include[id] = true
	}
	exclude := map[int64]bool{}
	for _, id := range filters.ExcludeIDs {
		exclude[id] = true
	}
	matched := []service.User{}
	for _, u := range s.users {
		if (len(filters.IDs) > 0 && !include[u.ID]) || exclude[u.ID] {
			continue
		}
		matched = append(matched, u)
	}
	offset := (page - 1) * pageSize
	if offset >= len(matched) {
		return []service.User{}, int64(len(matched)), nil
	}
	return matched[offset:min(offset+pageSize, len(matched))], int64(len(matched)), nil
}

// currentConcurrencyCacheStub reports active users; listErr makes the lookup
// fail so the handler falls back to the default order.
type currentConcurrencyCacheStub struct {
	service.ConcurrencyCache
	active  map[int64]int
	listErr error
	perPage map[int64]int
}

func (s *currentConcurrencyCacheStub) ListActiveUserConcurrency(context.Context) (map[int64]int, error) {
	if s.listErr != nil {
		return nil, s.listErr
	}
	return s.active, nil
}

func (s *currentConcurrencyCacheStub) GetUsersLoadBatch(_ context.Context, users []service.UserWithConcurrency) (map[int64]*service.UserLoadInfo, error) {
	out := make(map[int64]*service.UserLoadInfo, len(users))
	for _, u := range users {
		out[u.ID] = &service.UserLoadInfo{UserID: u.ID, CurrentConcurrency: s.perPage[u.ID]}
	}
	return out, nil
}

type userListEnvelope struct {
	Code int `json:"code"`
	Data struct {
		Items []struct {
			ID                 int64 `json:"id"`
			CurrentConcurrency int   `json:"current_concurrency"`
		} `json:"items"`
		Total int64 `json:"total"`
	} `json:"data"`
}

func getUserList(t *testing.T, adminSvc service.AdminService, cache service.ConcurrencyCache, query string) userListEnvelope {
	t.Helper()
	gin.SetMode(gin.TestMode)
	h := NewUserHandler(adminSvc, service.NewConcurrencyService(cache), nil, nil, nil, nil, nil)
	r := gin.New()
	r.GET("/admin/users", h.List)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin/users"+query, nil))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var env userListEnvelope
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &env))
	return env
}

func listedIDsAndCounts(env userListEnvelope) ([]int64, []int) {
	ids := make([]int64, 0, len(env.Data.Items))
	counts := make([]int, 0, len(env.Data.Items))
	for _, item := range env.Data.Items {
		ids = append(ids, item.ID)
		counts = append(counts, item.CurrentConcurrency)
	}
	return ids, counts
}

func TestAdminUserList_SortByCurrentConcurrency(t *testing.T) {
	users := []service.User{{ID: 5}, {ID: 4}, {ID: 3}, {ID: 2}, {ID: 1}}
	cache := &currentConcurrencyCacheStub{active: map[int64]int{2: 7, 4: 1}}

	env := getUserList(t, &currentConcurrencyListStub{users: users}, cache, "?sort_by=current_concurrency&sort_order=desc&page=1&page_size=3")
	ids, counts := listedIDsAndCounts(env)
	require.Equal(t, int64(5), env.Data.Total)
	require.Equal(t, []int64{2, 4, 5}, ids)
	require.Equal(t, []int{7, 1, 0}, counts)

	env = getUserList(t, &currentConcurrencyListStub{users: users}, cache, "?sort_by=current_concurrency&sort_order=desc&page=2&page_size=3")
	ids, counts = listedIDsAndCounts(env)
	require.Equal(t, []int64{3, 1}, ids)
	require.Equal(t, []int{0, 0}, counts)

	env = getUserList(t, &currentConcurrencyListStub{users: users}, cache, "?sort_by=current_concurrency&sort_order=asc&page=1&page_size=10")
	ids, _ = listedIDsAndCounts(env)
	require.Equal(t, []int64{5, 3, 1, 4, 2}, ids)
}

func TestAdminUserList_CurrentConcurrencySortFallsBackWhenUnavailable(t *testing.T) {
	stub := &currentConcurrencyListStub{users: []service.User{{ID: 2}, {ID: 1}}}
	cache := &currentConcurrencyCacheStub{listErr: errors.New("redis down"), perPage: map[int64]int{1: 3}}

	env := getUserList(t, stub, cache, "?sort_by=current_concurrency&sort_order=asc")
	ids, counts := listedIDsAndCounts(env)
	require.Equal(t, []int64{2, 1}, ids)
	require.Equal(t, []int{0, 3}, counts)
	require.Equal(t, []string{"created_at desc"}, stub.sorts)
}
