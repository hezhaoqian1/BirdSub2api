//go:build integration

package repository

import (
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

func (s *UserRepoSuite) TestListWithFilters_IDsAndExcludeIDs() {
	a := s.mustCreateUser(&service.User{Email: "ids-a@test.com", Status: service.StatusActive})
	b := s.mustCreateUser(&service.User{Email: "ids-b@test.com", Status: service.StatusActive})
	c := s.mustCreateUser(&service.User{Email: "ids-c@test.com", Status: service.StatusDisabled})

	params := pagination.PaginationParams{Page: 1, PageSize: 10, SortBy: "id", SortOrder: "asc"}

	users, page, err := s.repo.ListWithFilters(s.ctx, params, service.UserListFilters{IDs: []int64{a.ID, c.ID}})
	s.Require().NoError(err)
	s.Require().Equal(int64(2), page.Total)
	s.Require().Equal([]int64{a.ID, c.ID}, []int64{users[0].ID, users[1].ID})

	// IDs combine with the other filters (AND).
	users, page, err = s.repo.ListWithFilters(s.ctx, params, service.UserListFilters{IDs: []int64{a.ID, c.ID}, Status: service.StatusActive})
	s.Require().NoError(err)
	s.Require().Equal(int64(1), page.Total)
	s.Require().Equal(a.ID, users[0].ID)

	users, page, err = s.repo.ListWithFilters(s.ctx, params, service.UserListFilters{Search: "ids-", ExcludeIDs: []int64{a.ID}})
	s.Require().NoError(err)
	s.Require().Equal(int64(2), page.Total)
	s.Require().Equal([]int64{b.ID, c.ID}, []int64{users[0].ID, users[1].ID})
}
