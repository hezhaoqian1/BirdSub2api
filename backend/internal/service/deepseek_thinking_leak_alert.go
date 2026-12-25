package service

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"time"
)

// DeepSeek 关思考被动检测的判定（安全告警 leader 每个 tick 一次）：汇总最近
// ThinkingOffWindowMinutes 分钟的 deepseek_thinking_off_stats，可调度账号「客户要求关思考、
// 上游照样思考」达到阈值时推送企业微信。只告警，不自动暂停账号。
//
// 阈值按整个账号判断，也按单个（模型, 用户）判断：某个客户的写法完全失效时，
// 不会被其他客户的大流量稀释掉。
//
// security_alert_state 的 thinkoff:<账号>：value 是上次推送时间，updated_at 是最近一次
// 看到异常的时间。持续异常每 6 小时再提醒一次；连续 30 分钟正常且有足够流量才推送恢复。

const (
	thinkingOffSubjectPrefix        = "thinkoff:"
	thinkingOffMinLeaked            = 3
	thinkingOffRealertEvery         = 6 * time.Hour
	thinkingOffRecoverAfter         = 30 * time.Minute
	thinkingOffRecoverMinResponses  = 20
	thinkingOffStateTTL             = 24 * time.Hour
	thinkingOffAlertMaxUsers        = 5
	thinkingOffStatusWindow         = 24 * time.Hour
	securityAlertKindThinkingOff    = "deepseek_thinking_off"
	thinkingOffDefaultWindowMinutes = 10
	thinkingOffDefaultThreshold     = 5
)

// thinkingOffRow 一个（账号, 上游模型, 用户）在窗口内的计数。
type thinkingOffRow struct {
	accountID int64
	model     string
	userID    int64
	email     string
	counts    thinkingOffCounts
}

func (c *thinkingOffCounts) add(o thinkingOffCounts) {
	c.Responses += o.Responses
	c.Leaked += o.Leaked
}

// thinkingOffExceeded 是否达到告警阈值。
func thinkingOffExceeded(c thinkingOffCounts, thresholdPercent int) bool {
	return c.Leaked >= thinkingOffMinLeaked && c.Leaked*100 >= int64(thresholdPercent)*c.Responses
}

func (s *SecurityAlertService) loadThinkingOffRows(ctx context.Context, since time.Time) ([]thinkingOffRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT t.account_id, t.model, t.user_id, COALESCE(u.email, ''), t.responses, t.leaked
 FROM (SELECT account_id, model, user_id, SUM(responses) AS responses, SUM(leaked) AS leaked
 FROM deepseek_thinking_off_stats WHERE bucket_start >= $1 GROUP BY 1, 2, 3) t
 LEFT JOIN users u ON u.id = t.user_id
 ORDER BY t.account_id, t.model, t.responses DESC, t.user_id`, since)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []thinkingOffRow
	for rows.Next() {
		var r thinkingOffRow
		if err := rows.Scan(&r.accountID, &r.model, &r.userID, &r.email, &r.counts.Responses, &r.counts.Leaked); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

type thinkingOffState struct {
	alertedAt time.Time
	lastSeen  time.Time
}

func (s *SecurityAlertService) loadThinkingOffStates(ctx context.Context) (map[int64]thinkingOffState, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT subject, value, updated_at FROM security_alert_state WHERE subject LIKE 'thinkoff:%'`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[int64]thinkingOffState{}
	for rows.Next() {
		var subject string
		var value float64
		var updated time.Time
		if err := rows.Scan(&subject, &value, &updated); err != nil {
			return nil, err
		}
		if id, err := strconv.ParseInt(strings.TrimPrefix(subject, thinkingOffSubjectPrefix), 10, 64); err == nil {
			out[id] = thinkingOffState{alertedAt: time.Unix(int64(value), 0), lastSeen: updated}
		}
	}
	return out, rows.Err()
}

func thinkingOffSubject(accountID int64) string {
	return thinkingOffSubjectPrefix + strconv.FormatInt(accountID, 10)
}

// checkThinkingOffLeaks leader 每个 tick 调用一次。
func (s *SecurityAlertService) checkThinkingOffLeaks(ctx context.Context) {
	if s.fidelity == nil || s.fidelity.accounts == nil || s.db == nil {
		return
	}
	cfg, err := s.loadFidelityConfig(ctx)
	if err != nil || !cfg.ThinkingOffEnabled {
		return
	}
	now := s.now()
	rows, err := s.loadThinkingOffRows(ctx, now.Add(-time.Duration(cfg.ThinkingOffWindowMinutes)*time.Minute).Truncate(thinkingOffBucket))
	if err != nil {
		slog.Warn("[ThinkingOff] failed to load stats", "error", err)
		return
	}
	states, err := s.loadThinkingOffStates(ctx)
	if err != nil {
		slog.Warn("[ThinkingOff] failed to load states", "error", err)
		return
	}
	if len(rows) == 0 && len(states) == 0 {
		return
	}
	accounts, err := s.fidelity.accounts.ListByPlatform(ctx, PlatformDeepseek)
	if err != nil {
		slog.Warn("[ThinkingOff] failed to list accounts", "error", err)
		return
	}
	notify := s.fidelityNotifyEnabled(ctx)
	for i := range accounts {
		a := &accounts[i]
		var total thinkingOffCounts
		var own []thinkingOffRow
		exceeded := false
		for _, r := range rows {
			if r.accountID != a.ID {
				continue
			}
			own = append(own, r)
			total.add(r.counts)
			exceeded = exceeded || thinkingOffExceeded(r.counts, cfg.ThinkingOffThresholdPercent)
		}
		exceeded = exceeded || thinkingOffExceeded(total, cfg.ThinkingOffThresholdPercent)
		state, hasState := states[a.ID]
		switch {
		case exceeded && a.Schedulable && notify:
			if hasState && now.Sub(state.alertedAt) < thinkingOffRealertEvery {
				s.touchThinkingOffState(ctx, a.ID, now)
				continue
			}
			s.saveThinkingOffEvent(ctx, a.ID, now, thinkingOffAlertDraft(a, own, total, cfg))
		case !exceeded && hasState && now.Sub(state.lastSeen) >= thinkingOffRecoverAfter && total.Responses >= thinkingOffRecoverMinResponses:
			if !notify {
				s.clearThinkingOffState(ctx, a.ID)
				continue
			}
			s.saveThinkingOffEvent(ctx, a.ID, time.Time{}, thinkingOffRecoveredDraft(a, total, state, cfg, now, s.loc))
		case hasState && now.Sub(state.lastSeen) >= thinkingOffStateTTL:
			// 一直没有足够流量证明恢复（通常是账号已停用）：不再占着这轮告警，之后再出现照常推送。
			s.clearThinkingOffState(ctx, a.ID)
		}
	}
}

func (s *SecurityAlertService) touchThinkingOffState(ctx context.Context, accountID int64, now time.Time) {
	if _, err := s.db.ExecContext(ctx, `UPDATE security_alert_state SET updated_at = $2 WHERE subject = $1`,
		thinkingOffSubject(accountID), now); err != nil {
		slog.Warn("[ThinkingOff] failed to touch state", "account_id", accountID, "error", err)
	}
}

func (s *SecurityAlertService) clearThinkingOffState(ctx context.Context, accountID int64) {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM security_alert_state WHERE subject = $1`, thinkingOffSubject(accountID)); err != nil {
		slog.Warn("[ThinkingOff] failed to clear state", "account_id", accountID, "error", err)
	}
}

// saveThinkingOffEvent 在一个事务里更新状态并写入告警；alertedAt 为零值表示恢复（删除状态）。
func (s *SecurityAlertService) saveThinkingOffEvent(ctx context.Context, accountID int64, alertedAt time.Time, draft securityAlertDraft) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), fidelityStateTimeout)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		slog.Warn("[ThinkingOff] failed to begin alert tx", "error", err)
		return
	}
	defer func() { _ = tx.Rollback() }()
	if alertedAt.IsZero() {
		_, err = tx.ExecContext(ctx, `DELETE FROM security_alert_state WHERE subject = $1`, thinkingOffSubject(accountID))
	} else {
		_, err = tx.ExecContext(ctx, `INSERT INTO security_alert_state(subject, level, value, updated_at) VALUES ($1, 1, $2, $3)
 ON CONFLICT (subject) DO UPDATE SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at`,
			thinkingOffSubject(accountID), float64(alertedAt.Unix()), alertedAt)
	}
	if err != nil {
		slog.Warn("[ThinkingOff] failed to save state", "account_id", accountID, "error", err)
		return
	}
	if err := emitSecurityAlert(ctx, tx, draft); err != nil {
		slog.Warn("[ThinkingOff] failed to record alert", "account_id", accountID, "error", err)
		return
	}
	if err := tx.Commit(); err != nil {
		slog.Warn("[ThinkingOff] failed to commit alert", "account_id", accountID, "error", err)
	}
}

func thinkingOffPercent(c thinkingOffCounts) string {
	if c.Responses <= 0 {
		return "0%"
	}
	return strconv.FormatFloat(float64(c.Leaked)*100/float64(c.Responses), 'f', 1, 64) + "%"
}

func thinkingOffAlertDraft(a *Account, rows []thinkingOffRow, total thinkingOffCounts, cfg ChannelFidelityConfig) securityAlertDraft {
	perModel := map[string]thinkingOffCounts{}
	perUser := map[int64]thinkingOffCounts{}
	emails := map[int64]string{}
	for _, r := range rows {
		m := perModel[r.model]
		m.add(r.counts)
		perModel[r.model] = m
		u := perUser[r.userID]
		u.add(r.counts)
		perUser[r.userID] = u
		emails[r.userID] = r.email
	}
	models := make([]string, 0, len(perModel))
	for m := range perModel {
		models = append(models, m)
	}
	sort.Strings(models)
	modelParts := make([]string, 0, len(models))
	for _, m := range models {
		modelParts = append(modelParts, fmt.Sprintf("%s %d/%d", sanitizeSecurityText(m, 60), perModel[m].Leaked, perModel[m].Responses))
	}
	users := make([]int64, 0, len(perUser))
	for id, c := range perUser {
		if c.Leaked > 0 {
			users = append(users, id)
		}
	}
	sort.Slice(users, func(i, j int) bool {
		if perUser[users[i]].Leaked != perUser[users[j]].Leaked {
			return perUser[users[i]].Leaked > perUser[users[j]].Leaked
		}
		return users[i] < users[j]
	})
	more := ""
	if len(users) > thinkingOffAlertMaxUsers {
		more = fmt.Sprintf(" 等 %d 个客户", len(users))
		users = users[:thinkingOffAlertMaxUsers]
	}
	userParts := make([]string, 0, len(users))
	for _, id := range users {
		userParts = append(userParts, fmt.Sprintf("#%d %s %d/%d", id, sanitizeSecurityText(emails[id], 40), perUser[id].Leaked, perUser[id].Responses))
	}
	action := "处理：先在账号编辑里打开「关闭思考改用 reasoning_effort=none」，仍无效再把流量切到其他渠道。"
	if a.IsDeepSeekThinkingOffViaEffortEnabled() {
		action = "处理：该账号已经打开「关闭思考改用 reasoning_effort=none」，说明上游线路在强制思考，请把流量切到其他渠道并找上游核实。"
	}
	return securityAlertDraft{
		Kind:     securityAlertKindThinkingOff,
		Severity: SecurityAlertCritical,
		Title:    "DeepSeek 关不掉思考（真实流量）",
		Lines: []string{
			"账号：" + channelMonitorLabel(a.ID, a.Name),
			fmt.Sprintf("最近约 %d 分钟：客户要求关思考 %d 次，上游仍然思考 %d 次（%s）",
				cfg.ThinkingOffWindowMinutes, total.Responses, total.Leaked, thinkingOffPercent(total)),
			"按模型（仍思考/总数）：" + strings.Join(modelParts, "，"),
			"受影响客户（仍思考/总数）：" + strings.Join(userParts, "，") + more,
			"影响：客户会多付思考 token 的钱，回复也会变慢。",
			action,
		},
	}
}

func thinkingOffRecoveredDraft(a *Account, total thinkingOffCounts, state thinkingOffState, cfg ChannelFidelityConfig, now time.Time, loc *time.Location) securityAlertDraft {
	return securityAlertDraft{
		Kind:     securityAlertKindThinkingOff,
		Severity: SecurityAlertInfo,
		Title:    "DeepSeek 关思考已恢复（真实流量）",
		Lines: []string{
			"账号：" + channelMonitorLabel(a.ID, a.Name),
			fmt.Sprintf("最近约 %d 分钟：客户要求关思考 %d 次，上游仍然思考 %d 次（%s）",
				cfg.ThinkingOffWindowMinutes, total.Responses, total.Leaked, thinkingOffPercent(total)),
			"上次告警：" + formatSecurityTime(state.alertedAt, loc) + "，距今约 " + formatAlertDuration(now.Sub(state.alertedAt)),
		},
	}
}

// ---- 管理端视图 ----

// ThinkingOffUsage 一个（账号, 上游模型, 用户）近 24 小时要求关思考的真实请求。
type ThinkingOffUsage struct {
	AccountID   int64  `json:"account_id"`
	AccountName string `json:"account_name"`
	Model       string `json:"model"`
	UserID      int64  `json:"user_id"`
	UserEmail   string `json:"user_email"`
	Responses   int64  `json:"responses"`
	Leaked      int64  `json:"leaked"`
	// Alerting 该账号正在告警（按账号，不分模型和用户）。
	Alerting bool `json:"alerting"`
}

func (s *SecurityAlertService) loadThinkingOffUsage(ctx context.Context) []ThinkingOffUsage {
	out := []ThinkingOffUsage{}
	if s.db == nil || s.fidelity == nil || s.fidelity.accounts == nil {
		return out
	}
	rows, err := s.loadThinkingOffRows(ctx, s.now().Add(-thinkingOffStatusWindow).Truncate(thinkingOffBucket))
	if err != nil {
		slog.Warn("[ThinkingOff] failed to load stats for status", "error", err)
		return out
	}
	if len(rows) == 0 {
		return out
	}
	states, err := s.loadThinkingOffStates(ctx)
	if err != nil {
		slog.Warn("[ThinkingOff] failed to load states for status", "error", err)
	}
	names := map[int64]string{}
	if accounts, err := s.fidelity.accounts.ListByPlatform(ctx, PlatformDeepseek); err == nil {
		for i := range accounts {
			names[accounts[i].ID] = accounts[i].Name
		}
	}
	for _, r := range rows {
		_, alerting := states[r.accountID]
		out = append(out, ThinkingOffUsage{
			AccountID: r.accountID, AccountName: names[r.accountID], Model: r.model,
			UserID: r.userID, UserEmail: r.email,
			Responses: r.counts.Responses, Leaked: r.counts.Leaked, Alerting: alerting,
		})
	}
	return out
}

// cleanupThinkingOffStats 删除 7 天前的计数。
func (s *SecurityAlertService) cleanupThinkingOffStats(ctx context.Context) {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM deepseek_thinking_off_stats WHERE bucket_start < $1`,
		s.now().Add(-thinkingOffRetention)); err != nil {
		slog.Warn("[ThinkingOff] cleanup failed", "error", err)
	}
}

// SetThinkingOffRecorder 注入被动检测记录器（网关各实例都会写入，只有 leader 判定）。
func (s *SecurityAlertService) SetThinkingOffRecorder(r *thinkingOffRecorder) {
	if s == nil || r == nil {
		return
	}
	s.thinkingOff = r
	thinkingOffStats.Store(r)
}
