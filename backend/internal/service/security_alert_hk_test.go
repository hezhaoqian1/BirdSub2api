package service

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
	"github.com/tencentcloud/tencentcloud-sdk-go/tencentcloud/common"
	"github.com/tencentcloud/tencentcloud-sdk-go/tencentcloud/common/profile"
)

func TestHKProbe(t *testing.T) {
	now := time.Unix(1800000000, 0)
	body := `{"status":"ok"}`
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), TLS: &tls.ConnectionState{PeerCertificates: []*x509.Certificate{{NotAfter: now.Add(24 * time.Hour)}}}}, nil
	})}
	probe := func(target string) bool { return hkProbe(t.Context(), client, target, now).ok }
	require.True(t, probe(hkLong+"/health"))
	require.True(t, probe(hkLong443+"/health"))
	require.False(t, probe(hkSites[0]+"/health"))
	body = `{"status":"ok","service":"coincoin-proxy"}`
	require.True(t, probe(hkSites[0]+"/health"))
	good := `{"at":1800000000,"levels":{"disk":0,"bandwidth":0,"traffic":2,"trend":0,"renewal":1}}`
	body = good
	require.True(t, probe(hkPulse))
	for _, bad := range []string{"{", "{}", strings.Repeat(" ", 4096) + good, strings.ReplaceAll(good, "1800000000", "1799999399"), strings.ReplaceAll(good, "1800000000", "1800000121"), strings.ReplaceAll(good, `"disk":0`, `"disk":2`), strings.ReplaceAll(good, `"trend":0`, `"trend":null`), strings.ReplaceAll(good, `"disk":0`, `"other":0`)} {
		body = bad
		require.False(t, probe(hkPulse))
	}
}

func TestHKPublicDebounce(t *testing.T) {
	var st balanceAlertState
	now := time.Now()
	step := func(minutes, level, want int, send bool) {
		t.Helper()
		now = now.Add(time.Duration(minutes) * time.Minute)
		next, notify := hkTransition(st, hkReading{key: "public", level: level}, now)
		require.Equal(t, send, notify)
		require.Equal(t, want, next.Level)
		if notify || st.Value != 0 || next.Value != 0 {
			next.At = now
			st = next
		}
	}
	step(1, 2, 0, false)
	step(1, 0, 0, false)
	step(1, 2, 0, false)
	step(6, 2, 0, false)
	step(1, 2, 2, true)
	step(29, 2, 2, false)
	step(1, 2, 2, true)
	step(1, 0, 2, false)
	step(1, 0, 0, true)
	step(1, 0, 0, false)
}

func TestHKMissingSignalsAndCert(t *testing.T) {
	now := time.Now()
	results := make([]hkResult, len(hkSites)+1)
	results[0] = hkResult{ok: true, expiry: now.Add(7 * 24 * time.Hour)}
	results[1] = hkResult{ok: true, expiry: now.Add(2 * 24 * time.Hour)}
	got := hkReadings(now, results, false)
	require.Len(t, got, 3)
	require.Equal(t, 1, got[0].level)
	require.Equal(t, 2, got[1].level)
	require.Equal(t, "public", got[2].key)
	require.Contains(t, got[2].detail, hkSites[2])
	require.Contains(t, got[2].detail, hkLong)
	results[len(hkSites)] = hkResult{ok: true, levels: map[string]int{"traffic": 2}}
	for _, cloud := range []bool{true, false} {
		estimated := false
		for _, r := range hkReadings(now, results, cloud) {
			if r.key == "traffic" {
				estimated = true
				require.Contains(t, r.detail, "95%")
			}
		}
		require.Equal(t, !cloud, estimated)
	}
}

func TestHKOutboxAndStateAtomic(t *testing.T) {
	require.True(t, isOpsAlertKind(hkKind))
	for _, fail := range []bool{false, true} {
		svc, m, _ := newUserWatchTestService(t, "", "")
		m.ExpectBegin()
		m.ExpectQuery("SELECT subject, level, value, updated_at").WillReturnRows(sqlmock.NewRows([]string{"subject", "level", "value", "updated_at"}))
		m.ExpectExec("INSERT INTO security_alert_state").WithArgs("hk:disk", 1, 0.0).WillReturnResult(sqlmock.NewResult(1, 1))
		event := m.ExpectExec("INSERT INTO security_alert_events").WithArgs(sqlmock.AnyArg(), hkKind, string(SecurityAlertWarning), "香港入口告警", sqlmock.AnyArg())
		if fail {
			event.WillReturnError(errors.New("write failed"))
			m.ExpectRollback()
		} else {
			event.WillReturnResult(sqlmock.NewResult(1, 1))
			m.ExpectCommit()
		}
		err := svc.recordHK(t.Context(), time.Now(), []hkReading{{"disk", 1, "磁盘"}})
		require.Equal(t, fail, err != nil)
		require.NoError(t, m.ExpectationsWereMet())
	}
}

func TestHKDisabledAndOtherReplica(t *testing.T) {
	svc, m, _ := newUserWatchTestService(t, "", "")
	t.Setenv("HK_ENTRY_MONITOR_ENABLED", "")
	svc.checkHK(t.Context())
	t.Setenv("HK_ENTRY_MONITOR_ENABLED", "1")
	m.ExpectQuery("INSERT INTO security_alert_state").WithArgs("sweep:hk_entry", 60).WillReturnRows(sqlmock.NewRows([]string{"subject"}))
	svc.checkHK(t.Context())
	require.NoError(t, m.ExpectationsWereMet())
}

const hkPackage = `{"Response":{"InstanceTrafficPackageSet":[{"InstanceId":"lhins-test","TrafficPackageSet":[{"StartTime":"2026-12-18T02:18:30Z","EndTime":"2027-01-18T02:18:29Z","TrafficPackageTotal":100,"TrafficUsed":85,"TrafficPackageRemaining":15,"TrafficOverflow":0}]}]}}`

func TestHKLighthouseRequest(t *testing.T) {
	p := profile.NewClientProfile()
	p.DisableRegionBreaker = true
	c := common.NewCommonClient(common.NewCredential("example", "example"), "ap-hongkong", p)
	c.WithHttpTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		require.Equal(t, "https://lighthouse.tencentcloudapi.com/", req.URL.String())
		require.Equal(t, "DescribeInstancesTrafficPackages", req.Header.Get("X-TC-Action"))
		require.Equal(t, "2020-03-24", req.Header.Get("X-TC-Version"))
		require.Equal(t, "ap-hongkong", req.Header.Get("X-TC-Region"))
		data, err := io.ReadAll(req.Body)
		require.NoError(t, err)
		require.JSONEq(t, `{"InstanceIds":["lhins-test"]}`, string(data))
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(hkPackage))}, nil
	}))
	r, ok := queryHKQuota(t.Context(), c, "lhins-test", time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC))
	require.True(t, ok)
	require.Equal(t, 1, r.level)
	require.Contains(t, r.detail, "2027-01-18 10:18:29")
}

func TestHKLighthouseCycle(t *testing.T) {
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, used := range []int{0, 84, 85, 94, 95, 100} {
		data := strings.Replace(hkPackage, ":85,", fmt.Sprintf(":%d,", used), 1)
		data = strings.Replace(data, ":15,", fmt.Sprintf(":%d,", 100-used), 1)
		r, ok := hkQuotaReading([]byte(data), "lhins-test", now)
		require.True(t, ok)
		require.Equal(t, used >= 85, r.level >= 1)
		require.Equal(t, used >= 95, r.level == 2)
	}
	for _, bad := range []string{"{", `{"Response":{}}`, strings.ReplaceAll(hkPackage, "lhins-test", "lhins-other"), strings.ReplaceAll(hkPackage, ":85,", ":null,"), strings.ReplaceAll(hkPackage, ":100,", ":0,"), strings.ReplaceAll(hkPackage, "2027-01-18", "2026-12-30")} {
		_, ok := hkQuotaReading([]byte(bad), "lhins-test", now)
		require.False(t, ok)
	}
}

func TestHKPartialAuthNeverClearsQuota(t *testing.T) {
	svc, m, _ := newUserWatchTestService(t, "", "")
	cfg := hkCloudConfig{instance: "lhins-test"}
	require.True(t, cfg.enabled())
	m.ExpectQuery("INSERT INTO security_alert_state").WithArgs("sweep:hk_quota", 3580).WillReturnRows(sqlmock.NewRows([]string{"subject"}).AddRow("sweep:hk_quota"))
	got := svc.hkQuota(context.Background(), time.Now(), cfg, hkResult{ok: true, levels: map[string]int{"traffic": 2}})
	require.Len(t, got, 1)
	require.Equal(t, "meter", got[0].key)
	require.Equal(t, 2, got[0].level)
	require.Contains(t, got[0].detail, "非账单")
	require.NoError(t, m.ExpectationsWereMet())
}
