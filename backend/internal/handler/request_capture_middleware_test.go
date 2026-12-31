package handler

import (
	"context"
	"database/sql/driver"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type captureArg struct{ got *string }

func (a captureArg) Match(v driver.Value) bool {
	s, ok := v.(string)
	*a.got = s
	return ok
}

type bodyObserver struct{ body []byte }

func (o *bodyObserver) ObserveRequestBody(body []byte) { o.body = body }

// newCaptureRouter 模拟真实链路：外层已有报错快照的观察者 → 认证 → 请求记录 → 业务处理。
func newCaptureRouter(capture *service.RequestCaptureService, userID int64, outer *bodyObserver, seen *string) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	groupID := int64(9)
	r.Use(func(c *gin.Context) {
		c.Request = c.Request.WithContext(pkghttputil.WithRequestBodyObserver(c.Request.Context(), outer))
		c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{ID: 5, UserID: userID, GroupID: &groupID})
	}, RequestCaptureMiddleware(capture))
	r.Any("/v1/responses", func(c *gin.Context) {
		body, _ := pkghttputil.ReadRequestBodyWithPrealloc(c.Request)
		*seen = string(body)
		c.Set(opsAccountIDKey, int64(77))
		c.String(http.StatusTeapot, "ok")
	})
	return r
}

func TestRequestCaptureMiddlewareRecordsOnlyEnabledUser(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	mock.MatchExpectationsInOrder(false)
	expires := time.Now().Add(time.Hour)
	userRows := func() *sqlmock.Rows {
		return sqlmock.NewRows([]string{"user_id", "expires_at"}).AddRow(int64(42), expires)
	}
	mock.ExpectExec("INSERT INTO request_capture_users").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery("SELECT user_id, expires_at").WillReturnRows(userRows())
	mock.ExpectQuery("SELECT user_id, expires_at").WillReturnRows(userRows())
	mock.ExpectQuery("SELECT expires_at").WillReturnRows(sqlmock.NewRows([]string{"expires_at"}).AddRow(expires))
	mock.ExpectExec("DELETE FROM request_captures WHERE created_at").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("DELETE FROM request_captures c").WillReturnResult(sqlmock.NewResult(0, 0))
	var headers, snapshot string
	// 只允许一次写入：多写一条（例如记录了没开启的用户）会让 insert 失败并留下告警，条数由下面断言。
	mock.ExpectExec("INSERT INTO request_captures ").WithArgs(
		sqlmock.AnyArg(), int64(42), int64(5), int64(9), int64(77), "", "POST", "/v1/responses", "gpt-x",
		int64(http.StatusTeapot), sqlmock.AnyArg(), int64(45), captureArg{&headers}, captureArg{&snapshot},
	).WillReturnResult(sqlmock.NewResult(1, 1))

	capture := service.NewRequestCaptureService(db)
	status, err := capture.SetUser(context.Background(), 42, 1, 1)
	require.NoError(t, err)
	require.True(t, status.Enabled)
	require.False(t, capture.Enabled(43))

	const body = `{"model":"gpt-x","prompt_cache_key":"conv-1"}`
	send := func(userID int64, method string) (seen string, outer *bodyObserver) {
		outer = &bodyObserver{}
		req := httptest.NewRequest(method, "/v1/responses", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer sk-secret")
		rec := httptest.NewRecorder()
		newCaptureRouter(capture, userID, outer, &seen).ServeHTTP(rec, req)
		require.Equal(t, http.StatusTeapot, rec.Code)
		out, _ := io.ReadAll(rec.Body)
		require.Equal(t, "ok", string(out))
		return seen, outer
	}
	for _, tc := range []struct {
		user   int64
		method string
	}{{43, "POST"}, {42, "GET"}, {42, "POST"}} {
		seen, outer := send(tc.user, tc.method)
		require.Equal(t, body, seen, "请求体必须原样交给后面的处理")
		require.Equal(t, body, string(outer.body), "已有的观察者不能被顶掉")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	capture.Start(ctx)
	require.Eventually(t, func() bool { return mock.ExpectationsWereMet() == nil }, 5*time.Second, 10*time.Millisecond)
	require.NotContains(t, headers, "sk-secret")
	require.Contains(t, snapshot, "conv-1")
}

func TestRequestCaptureMiddlewareNilServiceAndNoAuth(t *testing.T) {
	var seen string
	outer := &bodyObserver{}
	rec := httptest.NewRecorder()
	newCaptureRouter(nil, 42, outer, &seen).ServeHTTP(rec, httptest.NewRequest("POST", "/v1/responses", strings.NewReader("{}")))
	require.Equal(t, http.StatusTeapot, rec.Code)
	require.Equal(t, "{}", seen)
}
