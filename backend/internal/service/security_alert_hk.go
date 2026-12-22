package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// The HK relay publishes only fixed severity codes. Never copy remote text into the outbox.
const hkKind = "hk_entry"
const hkLong = "api.birdbirdapi.com:30373"
const hkLong443 = "api.birdbirdapi.com"
const hkPulse = "hk.birdapi.ai/.well-known/hk-monitor-pulse"

var hkSites = []string{"api.birdapi.ai", "birdapi.ai", "hk.birdapi.ai", hkLong, hkLong443}
var hkRules = []struct{ key, title, warning, critical string }{
	{"bandwidth", "出站带宽", "持续 5 分钟达到套餐峰值的 80%，请检查大文件和客户延迟", ""},
	{"disk", "根分区使用率", "持续 15 分钟 ≥85%，请检查日志占用", ""},
	{"traffic", "网卡出站估算（滚动 31 天，非腾讯云账单）", "达到套餐月流量的 85%，请核对流量包", "达到套餐月流量的 95%，请立即核对流量包"},
	{"trend", "24 小时出站", "连续两次超出套餐月流量的日均预算", ""},
	{"renewal", "主机登记到期日", "剩余不超过 14 天，请核对续费和 HK_EXPIRY", "剩余不超过 3 天或已过期，请立即核对续费"},
}

type hkResult struct {
	expiry time.Time
	ok     bool
	levels map[string]int
}

type hkReading struct {
	key    string
	level  int
	detail string
}

func hkProbe(ctx context.Context, client *http.Client, target string, now time.Time) hkResult {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+target, nil)
	if err != nil {
		return hkResult{}
	}
	res, err := client.Do(req)
	if err != nil {
		return hkResult{}
	}
	defer func() { _ = res.Body.Close() }()
	if res.TLS == nil || len(res.TLS.PeerCertificates) == 0 {
		return hkResult{}
	}
	result := hkResult{expiry: res.TLS.PeerCertificates[0].NotAfter}
	if res.StatusCode != http.StatusOK {
		return result
	}
	var payload struct {
		Status  string          `json:"status"`
		Service string          `json:"service"`
		At      int64           `json:"at"`
		Levels  map[string]*int `json:"levels"`
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, 4097))
	if err != nil || len(data) > 4096 || json.Unmarshal(data, &payload) != nil {
		return result
	}
	if target != hkPulse {
		result.ok = payload.Status == "ok" && (target == hkLong+"/health" || target == hkLong443+"/health" || payload.Service == "coincoin-proxy")
		return result
	}
	age := now.Sub(time.Unix(payload.At, 0))
	if age > 10*time.Minute || age < -2*time.Minute || len(payload.Levels) != len(hkRules) {
		return result
	}
	levels := make(map[string]int, len(hkRules))
	for _, rule := range hkRules {
		level := payload.Levels[rule.key]
		if level == nil || *level < 0 || *level > 2 || (*level == 2 && rule.critical == "") {
			return result
		}
		levels[rule.key] = *level
	}
	result.ok = true
	result.levels = levels
	return result
}

func hkReadings(now time.Time, results []hkResult, useCloud bool) []hkReading {
	var readings []hkReading
	var failures []string
	for i, host := range hkSites {
		r := results[i]
		if !r.ok {
			failures = append(failures, host)
		}
		if r.expiry.IsZero() {
			continue
		}
		days := r.expiry.Sub(now).Hours() / 24
		level := 0
		if days <= 2 {
			level = 2
		} else if days <= 7 {
			level = 1
		}
		readings = append(readings, hkReading{"cert:" + host, level, fmt.Sprintf("%s 证书剩余 %.1f 天", host, days)})
	}
	pulse := results[len(hkSites)]
	if pulse.ok {
		for _, rule := range hkRules {
			if useCloud && rule.key == "traffic" {
				continue // Never use a rolling estimate to resolve a provider incident.
			}
			level := pulse.levels[rule.key]
			detail := rule.title + []string{"已恢复", rule.warning, rule.critical}[level]
			readings = append(readings, hkReading{rule.key, level, detail})
		}
	} else if len(failures) == 0 {
		failures = append(failures, "主机采样心跳缺失或过期")
	}
	entry := hkReading{key: "public", detail: "所有公网入口及心跳正常"}
	if len(failures) > 0 {
		entry.level = 2
		entry.detail = strings.Join(failures, "、") + "。请核对香港网络、转发服务和 Railway 源站"
	}
	return append(readings, entry)
}

// Value holds a pending public transition (+1 failure, -1 recovery). Two consecutive
// probes are required in either direction. The host already debounces resource readings.
func hkTransition(old balanceAlertState, r hkReading, now time.Time) (next balanceAlertState, notify bool) {
	next = balanceAlertState{Level: r.level}
	if old.Level == r.level {
		return next, r.key == "public" && r.level != 0 && old.Value == 0 && now.Sub(old.At) >= 30*time.Minute
	}
	if r.key == "public" {
		pending := float64(1)
		if r.level == 0 {
			pending = -1
		}
		if old.Value != pending || now.Sub(old.At) > 4*time.Minute {
			return balanceAlertState{Level: old.Level, Value: pending}, false
		}
	}
	return next, true
}

func (s *SecurityAlertService) recordHK(ctx context.Context, now time.Time, readings []hkReading) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	keys := make([]string, len(readings))
	for i, r := range readings {
		keys[i] = "hk:" + r.key
	}
	states, err := loadChannelBalanceStates(ctx, tx, keys)
	if err != nil {
		return err
	}
	for i, r := range readings {
		prev := states[keys[i]]
		next, notify := hkTransition(prev, r, now)
		if !notify && next.Level == prev.Level && next.Value == prev.Value && next.Value == 0 {
			continue
		}
		if err = saveAlertStateWith(ctx, tx, keys[i], next); err != nil {
			return err
		}
		if !notify {
			continue
		}
		title, severity := "香港入口告警", SecurityAlertWarning
		switch next.Level {
		case 0:
			title, severity = "香港入口已恢复", SecurityAlertInfo
		case 2:
			severity = SecurityAlertCritical
		}
		if err = emitSecurityAlert(ctx, tx, securityAlertDraft{Kind: hkKind, Title: title, Severity: severity, Lines: []string{r.detail, formatSecurityTime(now, s.loc)}}); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Called at the end of the existing leader tick, after delivering the pending queue.
func (s *SecurityAlertService) checkHK(ctx context.Context) {
	if os.Getenv("HK_ENTRY_MONITOR_ENABLED") != "1" {
		return
	}
	if until, ok := ctx.Deadline(); ok && time.Until(until) < 25*time.Second {
		return
	}
	claimed, err := s.claimSweep(ctx, "sweep:hk_entry", 80*time.Second)
	if err != nil {
		slog.Warn("[HK] could not claim sweep", "error", err)
		return
	}
	if !claimed {
		return
	}
	now := s.now()
	client := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	results := make([]hkResult, len(hkSites)+1)
	var wg sync.WaitGroup
	for i := range results {
		target := hkPulse
		if i < len(hkSites) {
			target = hkSites[i] + "/health"
		}
		wg.Go(func() { results[i] = hkProbe(ctx, client, target, now) })
	}
	wg.Wait()
	if ctx.Err() != nil {
		return
	}
	cloud := hkCloudConfigFromEnv()
	readings := hkReadings(now, results, cloud.enabled())
	if cloud.enabled() {
		readings = append(readings, s.hkQuota(ctx, now, cloud, results[len(hkSites)])...)
	}
	if err = s.recordHK(ctx, now, readings); err != nil {
		slog.Warn("[HK] record failed", "error", err)
	}
}
