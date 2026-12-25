package service

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

// 每台网关实例自己量出口丢包：读内核的 TCP 发送 / 重传计数，每分钟写一行到 gateway_egress_health。
// Railway 每次部署会重新分配固定出口 IP，有一次分到的 IP 重传约 4%（正常在 0.1%
// 以下），表现为所有上游一起变慢，光看请求数据分不清是上游的问题还是我们的。
// 只读 /proc，读不到（非 Linux）时不采样。

const (
	egressSampleEvery    = time.Minute
	egressIPRefreshEvery = 6 * time.Hour
	// egressMinSegments 一分钟发出的报文太少时，重传率没有意义，这一分钟不算好也不算坏。
	egressMinSegments = 2000
	egressSNMPPath    = "/proc/net/snmp"
	egressTraceURL    = "https://www.cloudflare.com/cdn-cgi/trace"
)

type tcpCounters struct{ sent, retransmitted uint64 }

// parseTCPCounters 从 /proc/net/snmp 取 OutSegs 和 RetransSegs。
func parseTCPCounters(raw string) (tcpCounters, bool) {
	var header []string
	for _, line := range strings.Split(raw, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != "Tcp:" {
			continue
		}
		if header == nil {
			header = fields
			continue
		}
		var out tcpCounters
		found := 0
		for i, name := range header {
			if i >= len(fields) || (name != "OutSegs" && name != "RetransSegs") {
				continue
			}
			v, err := strconv.ParseUint(fields[i], 10, 64)
			if err != nil {
				return out, false
			}
			if found++; name == "OutSegs" {
				out.sent = v
			} else {
				out.retransmitted = v
			}
		}
		return out, found == 2
	}
	return tcpCounters{}, false
}

// egressSampler 一个实例的采样状态。
type egressSampler struct {
	last       tcpCounters
	started    bool
	badMinutes int
	loss       float64
	segments   uint64
}

// observe 用两次计数的差算这一分钟的重传率。返回 false 表示这一分钟没有结论。
func (e *egressSampler) observe(now tcpCounters) bool {
	prev, started := e.last, e.started
	e.last, e.started = now, true
	if !started || now.sent < prev.sent || now.retransmitted < prev.retransmitted {
		return false
	}
	e.segments = now.sent - prev.sent
	if e.segments < egressMinSegments {
		return false
	}
	e.loss = float64(now.retransmitted-prev.retransmitted) * 100 / float64(e.segments)
	if e.loss >= incidentLossPercent {
		e.badMinutes++
	} else {
		e.badMinutes = 0
	}
	return true
}

func (s *SecurityAlertService) runEgressSampler() {
	if _, err := os.Stat(egressSNMPPath); err != nil {
		return
	}
	ticker := time.NewTicker(egressSampleEvery)
	defer ticker.Stop()
	var sampler egressSampler
	var ip string
	var ipAt time.Time
	for {
		if raw, err := os.ReadFile(egressSNMPPath); err == nil {
			if now, ok := parseTCPCounters(string(raw)); ok && sampler.observe(now) {
				if ip == "" || time.Since(ipAt) >= egressIPRefreshEvery {
					if got := lookupEgressIP(); got != "" {
						ip, ipAt = got, time.Now()
					}
				}
				s.saveEgressSample(ip, sampler)
			}
		}
		select {
		case <-s.stopCh:
			return
		case <-ticker.C:
		}
	}
}

func lookupEgressIP() string {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, egressTraceURL, nil)
	if err != nil {
		return ""
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return ""
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil || resp.StatusCode != http.StatusOK {
		return ""
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if value, ok := strings.CutPrefix(line, "ip="); ok {
			if ip := net.ParseIP(strings.TrimSpace(value)); ip != nil {
				return ip.String()
			}
		}
	}
	return ""
}

func (s *SecurityAlertService) saveEgressSample(ip string, e egressSampler) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := s.db.ExecContext(ctx, `INSERT INTO gateway_egress_health(instance_id, egress_ip, loss_percent, segments, bad_minutes, updated_at)
 VALUES ($1, $2, $3, $4, $5, NOW())
 ON CONFLICT (instance_id) DO UPDATE SET egress_ip = EXCLUDED.egress_ip, loss_percent = EXCLUDED.loss_percent,
  segments = EXCLUDED.segments, bad_minutes = EXCLUDED.bad_minutes, updated_at = NOW()`,
		s.instanceID, ip, e.loss, int64(e.segments), e.badMinutes); err != nil {
		slog.Warn("[SecurityAlert] failed to save egress health", "error", err)
	}
}

// loadEgressLosses 只看最近几分钟还在上报的实例；重新部署后旧实例的数据不再算数。
func (s *SecurityAlertService) loadEgressLosses(ctx context.Context, now time.Time) ([]egressLoss, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT instance_id, egress_ip, loss_percent, bad_minutes
 FROM gateway_egress_health WHERE updated_at >= $1 ORDER BY instance_id`, now.Add(-channelIncidentEgressFresh))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []egressLoss
	for rows.Next() {
		var l egressLoss
		if err := rows.Scan(&l.Instance, &l.IP, &l.LossPercent, &l.BadMinutes); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}
