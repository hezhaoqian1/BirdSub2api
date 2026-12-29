package service

import (
	"context"
	"database/sql"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/Wei-Shaw/sub2api/internal/config"
)

func TestParseTCPCountersAndSampler(t *testing.T) {
	raw := "Ip: Forwarding DefaultTTL\nIp: 1 64\n" +
		"Tcp: RtoAlgorithm RtoMin RtoMax MaxConn ActiveOpens PassiveOpens AttemptFails EstabResets CurrEstab InSegs OutSegs RetransSegs InErrs OutRsts InCsumErrors\n" +
		"Tcp: 1 200 120000 -1 10 20 0 0 5 900 100000 40 0 3 0\n"
	got, ok := parseTCPCounters(raw)
	require.True(t, ok)
	require.Equal(t, tcpCounters{sent: 100000, retransmitted: 40}, got)
	_, ok = parseTCPCounters("Udp: 1 2\n")
	require.False(t, ok)

	var s egressSampler
	require.False(t, s.observe(got), "第一次只有起点")
	require.True(t, s.observe(tcpCounters{110000, 440}))
	require.InDelta(t, 4.0, s.loss, 0.001)
	require.Equal(t, 1, s.badMinutes)
	require.False(t, s.observe(tcpCounters{110100, 500}), "报文太少不下结论")
	require.Equal(t, 1, s.badMinutes)
	require.True(t, s.observe(tcpCounters{120100, 502}))
	require.Zero(t, s.badMinutes)
	require.False(t, s.observe(tcpCounters{5, 0}), "计数器归零")
}

func TestReadFirstTokenSkipsPlaceholders(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		ok   bool
		err  string
	}{
		"chat":        {"data: {\"choices\":[{\"delta\":{\"role\":\"assistant\",\"content\":\"\"}}]}\n\ndata: {\"choices\":[{\"delta\":{\"content\":\"Hi\"}}]}\n", true, ""},
		"reasoning":   {"data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"嗯\"}}]}\n", true, ""},
		"responses":   {"data: {\"type\":\"response.output_text.delta\",\"delta\":\"Hi\"}\n", true, ""},
		"placeholder": {"data: {\"type\":\"response.created\"}\n\ndata: {\"type\":\"response.queued\"}\n\ndata: {\"type\":\"response.audio.delta\",\"delta\":\"\"}\n", false, ""},
		"anthropic":   {"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"Hi\"}}\n", true, ""},
		"gemini":      {"data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"Hi\"}]}}]}\n", true, ""},
		"error":       {"data: {\"type\":\"error\",\"error\":{\"message\":\"overloaded\"}}\n", false, "overloaded"},
		"done only":   {"data: [DONE]\n", false, ""},
	} {
		ok, msg := readFirstToken(strings.NewReader(tc.body))
		require.Equal(t, tc.ok, ok, name)
		require.Equal(t, tc.err, msg, name)
	}
}

type incidentProbeUpstream struct {
	HTTPUpstream
	req    *http.Request
	body   string
	status int
	reply  string
}

func (u *incidentProbeUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	raw, _ := io.ReadAll(req.Body)
	u.req, u.body = req, string(raw)
	return &http.Response{StatusCode: u.status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(u.reply))}, nil
}

type incidentProbeAccounts struct {
	AccountRepository
	account *Account
}

func (r incidentProbeAccounts) GetByID(context.Context, int64) (*Account, error) {
	return r.account, nil
}

// 测试请求只读结果：401 / 403 也不能改账号状态（桩没有实现 SetError，调用了会 panic）。
func TestIncidentProbeUsesChannelFormat(t *testing.T) {
	up := &incidentProbeUpstream{status: 200, reply: "data: {\"choices\":[{\"delta\":{\"content\":\"Hi\"}}]}\n"}
	account := &Account{ID: 7, Platform: PlatformDeepseek, Type: AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "sk-test", "base_url": "https://up.example.com", "model_mapping": map[string]any{"flash": "deepseek-real"}}}
	p := newIncidentProber(&channelFidelityProber{accounts: incidentProbeAccounts{account: account}, http: up, cfg: &config.Config{}})
	probe := incidentProbe{7, "flash"}
	res := p.run(context.Background(), []incidentProbe{probe})[probe]
	require.True(t, res.usable(), res.Error)
	require.Equal(t, "/v1/chat/completions", up.req.URL.Path)
	require.Equal(t, "Bearer sk-test", up.req.Header.Get("Authorization"))
	require.Contains(t, up.body, `"model":"deepseek-real"`, "要用映射后的模型名")

	up.status, up.reply = 403, `{"error":{"message":"Insufficient account balance"}}`
	res = p.run(context.Background(), []incidentProbe{probe})[probe]
	require.True(t, res.Supported)
	require.False(t, res.OK)
	require.Contains(t, res.Error, "HTTP 403")
	require.NotContains(t, res.text(), "sk-test")

	account.Platform, account.Credentials = PlatformAnthropic, map[string]any{"api_key": "sk-test", "base_url": "https://up.example.com"}
	up.status, up.reply = 200, "data: {\"type\":\"content_block_delta\",\"delta\":{\"text\":\"Hi\"}}\n"
	require.True(t, p.probeOne(context.Background(), incidentProbe{7, "claude-opus-5-5"}).usable())
	require.Equal(t, "/v1/messages", up.req.URL.Path)

	account.Type = AccountTypeOAuth
	require.False(t, p.probeOne(context.Background(), incidentProbe{7, "claude-opus-5-5"}).Supported)
}

func TestMonitorPushLeavesRealTrafficToDiagnosis(t *testing.T) {
	checkedAt := time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name     string
		badFor   time.Duration // 连续不正常多久（包括只是慢）
		failFor  time.Duration // 连续失败多久
		ownKey   bool
		requests int
		pushed   bool // 诊断已经推过这个分组的问题
		hold     bool
	}{
		{"刚坏两分钟", 2 * time.Minute, 2 * time.Minute, true, 0, false, true},
		{"有真实流量，坏了 6 分钟但中间有成功的", 6 * time.Minute, 3 * time.Minute, true, 40, false, true},
		{"有真实流量，连续失败 6 分钟，诊断已经推过", 6 * time.Minute, 6 * time.Minute, true, 40, true, true},
		{"有真实流量，连续失败 6 分钟，诊断没看出来", 6 * time.Minute, 6 * time.Minute, true, 40, false, false},
		{"坏了 6 分钟、分组没流量", 6 * time.Minute, 0, true, 0, false, false},
		{"外部地址坏了 6 分钟", 6 * time.Minute, 0, false, 0, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, mock, _ := newUserWatchTestService(t, "", "")
			svc.incidentProber = &incidentProber{}
			n := newChannelMonitorWeComNotifier(svc)
			n.monitors = stubChannelMonitorLookup{&ChannelMonitor{ID: 36, APIKey: "sk-monitor"}}
			mock.ExpectQuery(regexp.QuoteMeta("FROM channel_monitor_histories")).
				WillReturnRows(sqlmock.NewRows([]string{"since", "failing"}).AddRow(checkedAt.Add(-tc.badFor), checkedAt.Add(-tc.failFor)))
			if tc.badFor >= channelMonitorSustainedFor {
				keys := sqlmock.NewRows([]string{"id", "group_id", "name"})
				if tc.ownKey {
					keys.AddRow(370, 38, "GPT")
				}
				mock.ExpectQuery(regexp.QuoteMeta("FROM api_keys")).WillReturnRows(keys)
				if tc.ownKey {
					mock.ExpectQuery(regexp.QuoteMeta("FROM usage_logs")).WithArgs(sqlmock.AnyArg(), int64(38), int64(370)).
						WillReturnRows(sqlmock.NewRows([]string{"n"}).AddRow(tc.requests))
				}
				if tc.requests > 0 && tc.failFor >= channelMonitorSustainedFor {
					mock.ExpectQuery(regexp.QuoteMeta("FROM channel_incidents")).
						WithArgs(checkedAt.Add(-5*time.Minute), checkedAt.Add(-tc.failFor-30*time.Minute), int64(0), "GPT", int64(38)).
						WillReturnRows(sqlmock.NewRows([]string{"pushed"}).AddRow(tc.pushed))
				}
			}
			require.Equal(t, tc.hold, n.leaveToRealTraffic(context.Background(), 36, "gpt-6.3-astra", checkedAt))
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}

	// 诊断关掉时，监控按原来的方式推。
	svc, _, _ := newUserWatchTestService(t, `{"enabled":true,"channel_incident_notify":false}`, "")
	svc.incidentProber = &incidentProber{}
	n := newChannelMonitorWeComNotifier(svc)
	n.monitors = stubChannelMonitorLookup{&ChannelMonitor{ID: 36}}
	require.False(t, n.leaveToRealTraffic(context.Background(), 36, "gpt-6.3-astra", checkedAt))
}

// 设置 INCIDENT_TEST_DATABASE_URL（隔离的本地库）时，用真实 PostgreSQL 验证建表、取数和存取。
func TestIncidentPostgresRoundTrip(t *testing.T) {
	dsn := os.Getenv("INCIDENT_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set INCIDENT_TEST_DATABASE_URL to an isolated local test database")
	}
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	schema := "incident_test_" + uuid.NewString()[:8]
	exec := func(q string, args ...any) {
		_, err := db.Exec(q, args...)
		require.NoError(t, err)
	}
	exec("CREATE SCHEMA " + schema)
	defer func() { _, _ = db.Exec("DROP SCHEMA " + schema + " CASCADE") }()
	exec("SET search_path TO " + schema)
	exec(`CREATE TABLE usage_logs(id bigserial, account_id bigint, group_id bigint, api_key_id bigint, requested_model text, model text, first_token_ms int, duration_ms int, output_tokens int, image_count int, video_count int, created_at timestamptz);
 CREATE TABLE ops_error_logs(id bigserial, user_id bigint, group_id bigint, api_key_id bigint, requested_model text, model text, status_code int, upstream_errors jsonb, created_at timestamptz);
 CREATE TABLE channel_monitor_histories(monitor_id bigint, model text, status text, checked_at timestamptz);
 CREATE TABLE account_groups(account_id bigint, group_id bigint);
 CREATE TABLE api_keys(id bigint, key text, group_id bigint, deleted_at timestamptz); CREATE TABLE groups(id bigint, name text);
 CREATE TABLE users(id bigint, username text); CREATE TABLE accounts(id bigint, name text);
 CREATE TABLE security_alert_events(dedupe_key text UNIQUE, kind text, severity text, title text, body text)`)
	migration, err := os.ReadFile(filepath.Join("..", "..", "migrations", "262_channel_incidents.sql"))
	require.NoError(t, err)
	exec(string(migration))
	exec(string(migration)) // 可重复执行

	now := time.Now().UTC().Truncate(time.Minute)
	svc := NewSecurityAlertService(db, nil, nil)
	svc.now = func() time.Time { return now }
	ctx := context.Background()
	exec(`INSERT INTO users VALUES (12, 'acme')`)
	exec(`INSERT INTO accounts VALUES (41, '渠道甲')`)
	exec(`INSERT INTO usage_logs(account_id, group_id, model, first_token_ms, created_at) VALUES (41, 38, 'gpt-6.3-astra', 16000, $1), (41, 38, 'gpt-6.3-astra', NULL, $1), (41, 38, 'gpt-6.3-astra', 2500, $2)`,
		now.Add(-90*time.Second), now.Add(-3*time.Hour))
	// 非流式：干等 100 秒的算卡住；写了 4000 个 token 用掉 100 秒的不算；图片不看。
	exec(`INSERT INTO usage_logs(account_id, group_id, model, duration_ms, output_tokens, image_count, created_at) VALUES
 (41, 38, 'gpt-6.3-astra', 100000, 200, 0, $1), (41, 38, 'gpt-6.3-astra', 100000, 4000, 0, $1), (41, 38, 'gpt-6.3-astra', 100000, 10, 1, $1)`,
		now.Add(-90*time.Second))
	// 同一个请求在同一渠道重试两次：失败算两次，客户只看到一次报错。
	exec(`INSERT INTO ops_error_logs(user_id, group_id, model, status_code, upstream_errors, created_at) VALUES
 (12, 38, 'gpt-6.3-astra', 503, '[{"account_id":41,"upstream_status_code":503,"message":"down"},{"account_id":41,"upstream_status_code":503,"message":"down"}]', $1),
 (12, 38, 'gpt-6.3-astra', 200, '[{"account_id":41,"message":"dial tcp"}]', $1), (12, 38, 'x', 500, NULL, $1), (12, 38, 'x', 500, 'null', $1)`, now.Add(-90*time.Second))

	base, served, err := svc.incidentBaseline(ctx, now)
	require.NoError(t, err)
	require.Equal(t, 1, base[channelKey{41, "GPT"}].N)
	require.Equal(t, map[string]bool{"gpt-6.3-astra": true}, served)
	data := newChannelHealthData(now, base)
	require.NoError(t, svc.loadIncidentUsage(ctx, data, now.Add(-36*time.Minute), now))
	require.NoError(t, svc.loadIncidentFailures(ctx, data, now.Add(-36*time.Minute), now))
	w := data.sum(channelKey{41, "GPT"}, 0, 5)
	require.Equal(t, 5, w.requests)
	require.Equal(t, 1, w.ttft.N)
	require.Equal(t, 3, w.ttft.Blind)
	require.Equal(t, 1, w.ttft.Stalled)
	require.InDelta(t, 1.0, w.ttft.slowShare(), 0.001)
	require.Equal(t, 3, w.failures)
	require.Equal(t, 1, w.visible)
	require.Equal(t, "#12 acme（1 次）", svc.incidentCustomers(ctx, 41, now))

	inc := &channelIncident{Key: channelKey{41, "GPT"}, OpenedAt: now.Add(-time.Hour), LastBadAt: now, Pushed: true, Visible: 9,
		Priority: 1, Models: []string{"gpt-6.3-astra"}, Cause: incidentCauseServer, LastPushAt: now, Told: []incidentCause{incidentCauseServer}}
	require.NoError(t, svc.saveIncidents(ctx, map[channelKey]*channelIncident{inc.Key: inc}, nil, []securityAlertDraft{{Kind: securityAlertKindChannelIncident, Severity: SecurityAlertWarning, Title: "t"}}))
	loaded, err := svc.loadIncidents(ctx)
	require.NoError(t, err)
	got := loaded[inc.Key]
	require.NotNil(t, got)
	require.True(t, got.Pushed)
	require.Equal(t, inc.Models, got.Models)
	require.True(t, got.LastPushAt.Equal(now))
	require.True(t, got.ClosedAt.IsZero())
	require.Contains(t, svc.buildIncidentDigestLines(ctx, now.Add(-24*time.Hour), now)[0], "#41 渠道甲 GPT（客户报错 9 次）")

	// 探测连续失败：诊断刚推过这个分组就不再推；几小时前推的，或别的分组、别的模型，都不算。
	n := newChannelMonitorWeComNotifier(svc)
	exec(`INSERT INTO account_groups VALUES (41, 38)`)
	require.True(t, n.incidentAlreadyPushed(ctx, 38, "gpt-6.3-astra", now.Add(-6*time.Minute), now))
	require.False(t, n.incidentAlreadyPushed(ctx, 92, "gpt-6.3-astra", now.Add(-6*time.Minute), now))
	require.False(t, n.incidentAlreadyPushed(ctx, 38, "deepseek-v4.1-flash", now.Add(-6*time.Minute), now))
	require.False(t, n.incidentAlreadyPushed(ctx, 38, "gpt-6.3-astra", now.Add(3*time.Hour), now.Add(3*time.Hour)))
	svc.incidentProber = &incidentProber{}
	n.monitors = stubChannelMonitorLookup{&ChannelMonitor{ID: 36, APIKey: "sk-monitor"}}
	exec(`INSERT INTO api_keys VALUES (370, 'sk-monitor', 38, NULL)`)
	exec(`INSERT INTO usage_logs(account_id, group_id, api_key_id, model, created_at) SELECT 41, 38, 7, 'gpt-6.3-astra', $1 FROM generate_series(1, 5)`, now.Add(-time.Minute))
	exec(`INSERT INTO channel_monitor_histories SELECT 36, 'gpt-6.3-astra', CASE WHEN i > 6 THEN 'operational' ELSE 'error' END, $1::timestamptz - i * interval '1 minute' FROM generate_series(0, 20) i`, now)
	require.True(t, n.leaveToRealTraffic(ctx, 36, "gpt-6.3-astra", now), "诊断刚推过")
	exec(`UPDATE channel_incidents SET last_bad_at = $1`, now.Add(-10*time.Minute))
	require.False(t, n.leaveToRealTraffic(ctx, 36, "gpt-6.3-astra", now), "诊断推的那个已经好了，探测还在失败")
	exec(`UPDATE channel_monitor_histories SET status = 'degraded' WHERE checked_at = $1`, now.Add(-2*time.Minute))
	require.True(t, n.leaveToRealTraffic(ctx, 36, "gpt-6.3-astra", now), "中间成功过一次，不算连续失败")

	// 归档后同一渠道可以再开新的一条。
	before := incidentStates(loaded)
	got.ClosedAt, got.Archived = now, true
	require.NoError(t, svc.saveIncidents(ctx, loaded, before, nil))
	loaded, err = svc.loadIncidents(ctx)
	require.NoError(t, err)
	require.Empty(t, loaded)
	require.NoError(t, svc.saveIncidents(ctx, map[channelKey]*channelIncident{inc.Key: {Key: inc.Key, OpenedAt: now, LastBadAt: now}}, nil, nil))
	var rows int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM channel_incidents`).Scan(&rows))
	require.Equal(t, 2, rows)

	svc.saveEgressSample("203.0.113.242", egressSampler{loss: 4.1, badMinutes: 5, segments: 9000})
	svc.saveEgressSample("203.0.113.242", egressSampler{loss: 4.2, badMinutes: 6, segments: 9000})
	losses, err := svc.loadEgressLosses(ctx, time.Now())
	require.NoError(t, err)
	require.Len(t, losses, 1)
	require.Equal(t, 6, losses[0].BadMinutes)
	svc.cleanupChannelIncidents(ctx)
}
