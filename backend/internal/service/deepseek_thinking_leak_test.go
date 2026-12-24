//go:build unit

package service

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func withThinkingOffRecorder(t *testing.T, rec *thinkingOffRecorder) {
	t.Helper()
	prev := thinkingOffStats.Load()
	thinkingOffStats.Store(rec)
	t.Cleanup(func() { thinkingOffStats.Store(prev) })
}

func TestDeepSeekChatAsksThinkingOff(t *testing.T) {
	for body, want := range map[string]bool{
		`{"thinking":{"type":"disabled"}}`:                            true,
		`{"thinking":{"type":" Disabled "},"reasoning_effort":"max"}`: true,
		`{"reasoning_effort":"none"}`:                                 true,
		`{"thinking":{"type":"enabled"},"reasoning_effort":"none"}`:   false,
		`{"thinking":{"type":"enabled"},"reasoning_effort":"max"}`:    false,
		`{"reasoning_effort":"low"}`:                                  false,
		`{"thinking":null}`:                                           false,
		`{"messages":[{"content":"\"reasoning_effort\":\"none\""}]}`:  false,
		`{}`: false,
	} {
		require.Equal(t, want, deepSeekChatAsksThinkingOff([]byte(body)), body)
	}
}

func TestThinkingOffObserver(t *testing.T) {
	cases := []struct {
		name          string
		chunks        []string
		leaked, count bool
	}{
		{"clean stream", []string{
			`{"choices":[{"delta":{"role":"assistant","content":"","reasoning_content":null}}]}`,
			`{"choices":[{"delta":{"content":"42"}}]}`,
			`{"choices":[],"usage":{"completion_tokens":2,"completion_tokens_details":{"reasoning_tokens":0}}}`}, false, true},
		{"reasoning_content delta", []string{`{"choices":[{"delta":{"reasoning_content":"We need"}}]}`}, true, true},
		{"reasoning delta", []string{`{"choices":[{"delta":{"reasoning":"We need"}}]}`}, true, true},
		{"tokens only", []string{
			`{"choices":[{"delta":{"content":"42"}}]}`,
			`{"choices":[],"usage":{"completion_tokens":80,"completion_tokens_details":{"reasoning_tokens":77}}}`}, true, true},
		{"blank reasoning is not thinking", []string{`{"choices":[{"delta":{"reasoning_content":"\n","content":"42"}}]}`}, false, true},
		{"tool call", []string{`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"f"}}]}}]}`}, false, true},
		{"answer that talks about reasoning", []string{`{"choices":[{"message":{"content":"{\"reasoning_content\":\"x\"}"}}]}`}, false, true},
		{"nothing observed", []string{`{"choices":[{"delta":{"role":"assistant","content":""}}]}`, `not json`}, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			obs := &thinkingOffObserver{}
			for _, c := range tc.chunks {
				obs.observe(c)
			}
			require.Equal(t, tc.leaked, obs.leaked)
			require.Equal(t, tc.count, obs.leaked || obs.sawOutput)
		})
	}
	var none *thinkingOffObserver
	none.observe(`{}`)
	finishThinkingOffObservation(context.Background(), none, 1, "m")
}

func TestBeginThinkingOffObservationResetsAfterFailover(t *testing.T) {
	withThinkingOffRecorder(t, &thinkingOffRecorder{now: time.Now, pending: map[thinkingOffKey]*thinkingOffCounts{}})
	off := []byte(`{"reasoning_effort":"none"}`)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	require.Nil(t, beginThinkingOffObservation(c, &Account{Platform: PlatformKimi}, off))
	require.Nil(t, beginThinkingOffObservation(c, &Account{Platform: PlatformDeepseek}, []byte(`{}`)))
	first := beginThinkingOffObservation(c, &Account{Platform: PlatformDeepseek}, off)
	require.NotNil(t, first)
	require.Same(t, first, thinkingOffObserverFromContext(c))
	// 换到另一个 DeepSeek 账号：新的观察器；换到别的平台：不再观察。
	require.NotSame(t, first, beginThinkingOffObservation(c, &Account{Platform: PlatformDeepseek}, off))
	require.Nil(t, beginThinkingOffObservation(c, &Account{Platform: PlatformKimi}, off))
	require.Nil(t, thinkingOffObserverFromContext(c))

	withThinkingOffRecorder(t, nil)
	require.Nil(t, beginThinkingOffObservation(c, &Account{Platform: PlatformDeepseek}, off))
}

func forwardThinkingOffChat(t *testing.T, account *Account, userID int64, body, contentType, response string) string {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader([]byte(body)))
	svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{contentType}},
		Body:       io.NopCloser(strings.NewReader(response)),
	}}}
	ctx := context.WithValue(context.Background(), ctxkey.UserID, userID)
	_, err := svc.forwardAsRawChatCompletions(ctx, c, account, []byte(body), "")
	require.NoError(t, err)
	return rec.Body.String()
}

func TestForwardAsRawChatCompletionsRecordsThinkingOffLeaks(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	rec := newThinkingOffRecorder(db)
	fixed := time.Date(2026, 12, 24, 4, 33, 0, 0, time.UTC)
	rec.now = func() time.Time { return fixed }
	withThinkingOffRecorder(t, rec)

	const (
		sse       = "text/event-stream"
		jsonType  = "application/json"
		usageTail = `data: {"id":"c","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":9}}` + "\n\ndata: [DONE]\n\n"
	)
	messages := `"messages":[{"role":"user","content":"hi"}]`
	streamOff := `{"model":"deepseek-v4.1-flash","stream":true,"thinking":{"type":"disabled"},` + messages + `}`
	plainOff := `{"model":"deepseek-v4.1-flash","reasoning_effort":"none",` + messages + `}`
	thinkingOn := `{"model":"deepseek-v4.1-flash","stream":true,"reasoning_effort":"max",` + messages + `}`
	content := `data: {"id":"c","choices":[{"index":0,"delta":{"content":"42"}}]}` + "\n\n"
	thought := `data: {"id":"c","choices":[{"index":0,"delta":{"reasoning_content":"We need"}}]}` + "\n\n"
	account := deepSeekThinkingOffTestAccount(PlatformDeepseek, true)

	require.Contains(t, forwardThinkingOffChat(t, account, 7, streamOff, sse, content+usageTail), "42")
	// 观察不改变发给客户的内容。
	require.Contains(t, forwardThinkingOffChat(t, account, 7, streamOff, sse, thought+content+usageTail), "We need")
	forwardThinkingOffChat(t, account, 7, plainOff, jsonType, `{"choices":[{"message":{"content":"42"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":80,"completion_tokens_details":{"reasoning_tokens":77}}}`)
	// 客户自己要思考的请求不计。
	forwardThinkingOffChat(t, account, 7, thinkingOn, sse, thought+content+usageTail)

	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO deepseek_thinking_off_stats")).
		WithArgs(account.ID, "deepseek-v4.1-flash", int64(7), fixed.Truncate(thinkingOffBucket).Unix(), int64(3), int64(2)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	rec.flush(context.Background())
	require.NoError(t, mock.ExpectationsWereMet())
	require.Empty(t, rec.pending)
}

func TestThinkingOffExceeded(t *testing.T) {
	require.False(t, thinkingOffExceeded(thinkingOffCounts{Responses: 2, Leaked: 2}, 5))
	require.True(t, thinkingOffExceeded(thinkingOffCounts{Responses: 3, Leaked: 3}, 5))
	require.False(t, thinkingOffExceeded(thinkingOffCounts{Responses: 1000, Leaked: 49}, 5))
	require.True(t, thinkingOffExceeded(thinkingOffCounts{Responses: 1000, Leaked: 50}, 5))
}

func thinkingOffTestService(t *testing.T, now time.Time, cfg string) (*SecurityAlertService, sqlmock.Sqlmock) {
	t.Helper()
	svc, mock, _ := newUserWatchTestService(t, cfg, "")
	svc.now = func() time.Time { return now }
	svc.SetChannelFidelityProber(&channelFidelityProber{accounts: &fidelityAccountRepoStub{accounts: []Account{
		{ID: 11, Name: "relay A", Platform: PlatformDeepseek, Type: AccountTypeAPIKey, Schedulable: true,
			Extra: map[string]any{deepSeekThinkingOffViaEffortExtraKey: true}},
		{ID: 12, Name: "relay B", Platform: PlatformDeepseek, Type: AccountTypeAPIKey, Schedulable: true},
		{ID: 13, Name: "stopped", Platform: PlatformDeepseek, Type: AccountTypeAPIKey},
	}}})
	return svc, mock
}

func expectThinkingOffLoad(mock sqlmock.Sqlmock, since time.Time, stats [][]any, states [][]any) {
	rows := sqlmock.NewRows([]string{"account_id", "model", "user_id", "email", "responses", "leaked"})
	for _, r := range stats {
		rows.AddRow(r[0], r[1], r[2], r[3], r[4], r[5])
	}
	mock.ExpectQuery(regexp.QuoteMeta("FROM deepseek_thinking_off_stats WHERE bucket_start >= $1")).WithArgs(since).WillReturnRows(rows)
	st := sqlmock.NewRows([]string{"subject", "value", "updated_at"})
	for _, r := range states {
		st.AddRow(r[0], r[1], r[2])
	}
	mock.ExpectQuery(regexp.QuoteMeta("FROM security_alert_state WHERE subject LIKE 'thinkoff:%'")).WillReturnRows(st)
}

func TestCheckThinkingOffLeaksAlertsPerAccount(t *testing.T) {
	now := time.Date(2026, 12, 24, 5, 3, 0, 0, time.UTC)
	svc, mock := thinkingOffTestService(t, now, `{"enabled":true}`)
	expectThinkingOffLoad(mock, time.Date(2026, 12, 24, 4, 50, 0, 0, time.UTC), [][]any{
		// 大客户正常，小客户的写法全部失效：整体只有 1%，也要告警。
		{11, "deepseek-v4.1-flash", 21, "big@example.com", 1000, 0},
		{11, "deepseek-v4.1-flash", 22, "small@example.com", 10, 10},
		{12, "deepseek-v4.1-flash", 21, "big@example.com", 500, 2}, // 偶发：不到 3 条
		{13, "deepseek-v4.1-flash", 21, "big@example.com", 50, 50}, // 已停用
	}, nil)
	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO security_alert_state(subject, level, value, updated_at)")).
		WithArgs("thinkoff:11", float64(now.Unix()), now).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO security_alert_events")).
		WithArgs(sqlmock.AnyArg(), securityAlertKindThinkingOff, "critical", "DeepSeek 关不掉思考（真实流量）", bodyContains{
			"账号：relay A（#11）",
			"最近约 10 分钟：客户要求关思考 1010 次，上游仍然思考 10 次（1.0%）",
			"deepseek-v4.1-flash 10/1010",
			"受影响客户（仍思考/总数）：#22 ",
			" 10/10",
			"已经打开「关闭思考改用 reasoning_effort=none」",
		}).WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()
	svc.checkThinkingOffLeaks(context.Background())
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestCheckThinkingOffLeaksEpisode(t *testing.T) {
	now := time.Date(2026, 12, 24, 5, 0, 0, 0, time.UTC)
	since := now.Add(-10 * time.Minute)
	unix := func(d time.Duration) float64 { return float64(now.Add(-d).Unix()) }
	leaking := [][]any{{12, "deepseek-v4-pro", 21, "", 40, 40}}
	clean := [][]any{{12, "deepseek-v4-pro", 21, "", 40, 0}}
	ctx := context.Background()

	t.Run("still leaking only refreshes the state", func(t *testing.T) {
		svc, mock := thinkingOffTestService(t, now, `{"enabled":true}`)
		expectThinkingOffLoad(mock, since, leaking, [][]any{{"thinkoff:12", unix(time.Hour), now.Add(-time.Minute)}})
		mock.ExpectExec(regexp.QuoteMeta("UPDATE security_alert_state SET updated_at = $2")).
			WithArgs("thinkoff:12", now).WillReturnResult(sqlmock.NewResult(0, 1))
		svc.checkThinkingOffLeaks(ctx)
		require.NoError(t, mock.ExpectationsWereMet())
	})
	t.Run("reminds after six hours and suggests the switch", func(t *testing.T) {
		svc, mock := thinkingOffTestService(t, now, `{"enabled":true}`)
		expectThinkingOffLoad(mock, since, leaking, [][]any{{"thinkoff:12", unix(6 * time.Hour), now.Add(-time.Minute)}})
		mock.ExpectBegin()
		mock.ExpectExec(regexp.QuoteMeta("INSERT INTO security_alert_state")).WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectExec(regexp.QuoteMeta("INSERT INTO security_alert_events")).
			WithArgs(sqlmock.AnyArg(), securityAlertKindThinkingOff, "critical", sqlmock.AnyArg(), bodyContains{"先在账号编辑里打开"}).
			WillReturnResult(sqlmock.NewResult(1, 1))
		mock.ExpectCommit()
		svc.checkThinkingOffLeaks(ctx)
		require.NoError(t, mock.ExpectationsWereMet())
	})
	t.Run("recovers after thirty clean minutes", func(t *testing.T) {
		svc, mock := thinkingOffTestService(t, now, `{"enabled":true}`)
		expectThinkingOffLoad(mock, since, clean, [][]any{{"thinkoff:12", unix(2 * time.Hour), now.Add(-31 * time.Minute)}})
		mock.ExpectBegin()
		mock.ExpectExec(regexp.QuoteMeta("DELETE FROM security_alert_state WHERE subject = $1")).
			WithArgs("thinkoff:12").WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectExec(regexp.QuoteMeta("INSERT INTO security_alert_events")).
			WithArgs(sqlmock.AnyArg(), securityAlertKindThinkingOff, "info", "DeepSeek 关思考已恢复（真实流量）", bodyContains{"40 次，上游仍然思考 0 次（0.0%）"}).
			WillReturnResult(sqlmock.NewResult(1, 1))
		mock.ExpectCommit()
		svc.checkThinkingOffLeaks(ctx)
		require.NoError(t, mock.ExpectationsWereMet())
	})
	for name, tc := range map[string]struct {
		stats [][]any
		seen  time.Duration
	}{
		"clean for less than thirty minutes": {clean, 20 * time.Minute},
		"too little traffic to prove it":     {[][]any{{12, "deepseek-v4-pro", 21, "", 5, 0}}, 2 * time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			svc, mock := thinkingOffTestService(t, now, `{"enabled":true}`)
			expectThinkingOffLoad(mock, since, tc.stats, [][]any{{"thinkoff:12", unix(3 * time.Hour), now.Add(-tc.seen)}})
			svc.checkThinkingOffLeaks(ctx)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
	t.Run("drops a stale state silently", func(t *testing.T) {
		svc, mock := thinkingOffTestService(t, now, `{"enabled":true}`)
		expectThinkingOffLoad(mock, since, nil, [][]any{{"thinkoff:13", unix(30 * time.Hour), now.Add(-25 * time.Hour)}})
		mock.ExpectExec(regexp.QuoteMeta("DELETE FROM security_alert_state WHERE subject = $1")).
			WithArgs("thinkoff:13").WillReturnResult(sqlmock.NewResult(0, 1))
		svc.checkThinkingOffLeaks(ctx)
		require.NoError(t, mock.ExpectationsWereMet())
	})
	t.Run("notifications off", func(t *testing.T) {
		svc, mock := thinkingOffTestService(t, now, `{"enabled":true,"channel_fidelity_notify":false}`)
		expectThinkingOffLoad(mock, since, leaking, nil)
		svc.checkThinkingOffLeaks(ctx)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestThinkingOffAlertLimitsUsers(t *testing.T) {
	var rows []thinkingOffRow
	var total thinkingOffCounts
	for i := int64(1); i <= 7; i++ {
		c := thinkingOffCounts{Responses: 10, Leaked: i}
		rows = append(rows, thinkingOffRow{model: "deepseek-v4-pro", userID: i, email: fmt.Sprintf("u%d@example.com", i), counts: c})
		total.add(c)
	}
	body := thinkingOffAlertDraft(&Account{ID: 12, Name: "relay B"}, rows, total, DefaultChannelFidelityConfig()).body()
	require.Contains(t, body, "#7 ")
	require.Contains(t, body, "等 7 个客户")
	require.NotContains(t, body, "#1 u1")
}

func TestThinkingOffUsageStatus(t *testing.T) {
	now := time.Date(2026, 12, 24, 5, 0, 0, 0, time.UTC)
	svc, mock := thinkingOffTestService(t, now, "")
	expectThinkingOffLoad(mock, now.Add(-24*time.Hour), [][]any{{11, "deepseek-v4.1-flash", 21, "a@example.com", 900, 3}},
		[][]any{{"thinkoff:11", float64(now.Unix()), now}})
	require.Equal(t, []ThinkingOffUsage{{AccountID: 11, AccountName: "relay A", Model: "deepseek-v4.1-flash",
		UserID: 21, UserEmail: "a@example.com", Responses: 900, Leaked: 3, Alerting: true}}, svc.loadThinkingOffUsage(context.Background()))
	require.NoError(t, mock.ExpectationsWereMet())
}

func BenchmarkThinkingOffObserveChunk(b *testing.B) {
	chunk := `{"id":"c","object":"chat.completion.chunk","model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{"content":"你好","reasoning_content":null},"finish_reason":null}]}`
	obs := &thinkingOffObserver{}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		obs.observe(chunk)
	}
}
