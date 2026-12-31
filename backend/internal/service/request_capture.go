package service

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

// 按用户临时开启的请求记录：管理员对某个用户打开后，网关把他发来的请求（请求头、请求体
// 快照）存下来，用来看清客户实际是怎么发的。默认对所有人关闭，到期自动停。
const (
	RequestCaptureMaxDays       = 30
	requestCaptureRetention     = 7 * 24 * time.Hour
	requestCaptureMaxPerUser    = 100000
	requestCaptureQueueSize     = 128
	requestCaptureRefreshPeriod = 15 * time.Second
	requestCaptureCleanupPeriod = time.Hour
	requestCaptureDBTimeout     = 10 * time.Second
)

var (
	ErrRequestCaptureUnavailable = infraerrors.ServiceUnavailable("REQUEST_CAPTURE_UNAVAILABLE", "request capture is not available")
	ErrRequestCaptureNotFound    = infraerrors.NotFound("REQUEST_CAPTURE_NOT_FOUND", "captured request not found")
	ErrRequestCaptureInvalidDays = infraerrors.BadRequest("REQUEST_CAPTURE_INVALID_DAYS", "days must be between 0 and 30")
)

// RequestCapture 是一条记录。列表接口不带 Headers / Snapshot。
type RequestCapture struct {
	ID              int64     `json:"id"`
	CreatedAt       time.Time `json:"created_at"`
	UserID          int64     `json:"user_id"`
	APIKeyID        int64     `json:"api_key_id"`
	APIKeyName      string    `json:"api_key_name"`
	GroupID         int64     `json:"group_id"`
	GroupName       string    `json:"group_name"`
	AccountID       int64     `json:"account_id"`
	AccountName     string    `json:"account_name"`
	ClientRequestID string    `json:"client_request_id"`
	Method          string    `json:"method"`
	Path            string    `json:"path"`
	Model           string    `json:"model"`
	StatusCode      int       `json:"status_code"`
	DurationMs      int64     `json:"duration_ms"`
	BodyBytes       int64     `json:"body_bytes"`
	Headers         string    `json:"headers,omitempty"`
	Snapshot        string    `json:"snapshot,omitempty"`
}

// RequestCaptureStatus 是某个用户的开关状态。
type RequestCaptureStatus struct {
	Enabled       bool       `json:"enabled"`
	ExpiresAt     *time.Time `json:"expires_at"`
	RetentionDays int        `json:"retention_days"`
	MaxRecords    int        `json:"max_records"`
}

// RequestCaptureService 保存开关并异步写记录。热路径只查一次内存表，写库失败或队列满时
// 丢弃记录，绝不影响请求本身。
type RequestCaptureService struct {
	db      *sql.DB
	now     func() time.Time
	users   atomic.Pointer[map[int64]time.Time]
	queue   chan *RequestCapture
	dropped atomic.Int64
}

func NewRequestCaptureService(db *sql.DB) *RequestCaptureService {
	return &RequestCaptureService{db: db, now: time.Now, queue: make(chan *RequestCapture, requestCaptureQueueSize)}
}

// Start 启动写库协程和「刷新开关 + 清理」协程，直到 ctx 结束。
func (s *RequestCaptureService) Start(ctx context.Context) {
	if s == nil || s.db == nil {
		return
	}
	go s.runWriter(ctx)
	go s.runMaintenance(ctx)
}

// Enabled 报告是否要记录该用户的请求。
func (s *RequestCaptureService) Enabled(userID int64) bool {
	if s == nil || userID <= 0 {
		return false
	}
	users := s.users.Load()
	if users == nil {
		return false
	}
	expiresAt, ok := (*users)[userID]
	return ok && s.now().Before(expiresAt)
}

// Submit 把记录放进写库队列；队列满时丢弃。
func (s *RequestCaptureService) Submit(record *RequestCapture) {
	if s == nil || record == nil {
		return
	}
	select {
	case s.queue <- record:
	default:
		s.dropped.Add(1)
	}
}

func (s *RequestCaptureService) runWriter(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case record := <-s.queue:
			if err := s.insert(ctx, record); err != nil {
				slog.Warn("request capture: insert failed", "user_id", record.UserID, "error", err)
			}
		}
	}
}

func (s *RequestCaptureService) runMaintenance(ctx context.Context) {
	ticker := time.NewTicker(requestCaptureRefreshPeriod)
	defer ticker.Stop()
	var lastCleanup time.Time
	for {
		if err := s.refresh(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("request capture: refresh failed", "error", err)
		}
		if dropped := s.dropped.Swap(0); dropped > 0 {
			slog.Warn("request capture: queue full, records dropped", "count", dropped)
		}
		if now := s.now(); now.Sub(lastCleanup) >= requestCaptureCleanupPeriod {
			lastCleanup = now
			if err := s.cleanup(ctx); err != nil && ctx.Err() == nil {
				slog.Warn("request capture: cleanup failed", "error", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// refresh 重新读取未过期的开关。查询失败时保留上一次的结果。
func (s *RequestCaptureService) refresh(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, requestCaptureDBTimeout)
	defer cancel()
	rows, err := s.db.QueryContext(ctx, `SELECT user_id, expires_at FROM request_capture_users WHERE expires_at > $1`, s.now())
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	users := map[int64]time.Time{}
	for rows.Next() {
		var id int64
		var expiresAt time.Time
		if err := rows.Scan(&id, &expiresAt); err != nil {
			return err
		}
		users[id] = expiresAt
	}
	if err := rows.Err(); err != nil {
		return err
	}
	s.users.Store(&users)
	return nil
}

func (s *RequestCaptureService) insert(ctx context.Context, r *RequestCapture) error {
	ctx, cancel := context.WithTimeout(ctx, requestCaptureDBTimeout)
	defer cancel()
	_, err := s.db.ExecContext(ctx, `
INSERT INTO request_captures (created_at, user_id, api_key_id, group_id, account_id, client_request_id, method, path, model, status_code, duration_ms, body_bytes, headers, snapshot)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)`,
		r.CreatedAt, r.UserID, r.APIKeyID, r.GroupID, r.AccountID,
		requestCaptureText(r.ClientRequestID, 64), requestCaptureText(r.Method, 10), requestCaptureText(r.Path, 255), requestCaptureText(r.Model, 255),
		r.StatusCode, r.DurationMs, r.BodyBytes, r.Headers, r.Snapshot)
	return err
}

// requestCaptureText 去掉 PostgreSQL TEXT 不接受的字节（非 UTF-8、NUL）并截断。
func requestCaptureText(value string, max int) string {
	return truncateString(strings.ReplaceAll(strings.ToValidUTF8(value, ""), "\x00", ""), max)
}

// cleanup 删除超过保留天数的记录，以及每个用户超出条数上限的旧记录。
func (s *RequestCaptureService) cleanup(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if _, err := s.db.ExecContext(ctx, `DELETE FROM request_captures WHERE created_at < $1`, s.now().Add(-requestCaptureRetention)); err != nil {
		return err
	}
	// MATERIALIZED 保证每个用户的界线只算一次；否则它可能被并进连接条件，对每一行重算而超时。
	_, err := s.db.ExecContext(ctx, `
WITH k AS MATERIALIZED (
    SELECT u.user_id, (
        SELECT id FROM request_captures WHERE user_id = u.user_id ORDER BY id DESC OFFSET $1 LIMIT 1
    ) AS cutoff_id
    FROM (SELECT DISTINCT user_id FROM request_captures) u
)
DELETE FROM request_captures c
USING k
WHERE c.user_id = k.user_id AND c.id <= k.cutoff_id`, requestCaptureMaxPerUser)
	return err
}

// Status 返回某个用户的开关状态（直接查库，不受各实例刷新延迟影响）。
func (s *RequestCaptureService) Status(ctx context.Context, userID int64) (*RequestCaptureStatus, error) {
	if s == nil || s.db == nil {
		return nil, ErrRequestCaptureUnavailable
	}
	status := &RequestCaptureStatus{
		RetentionDays: int(requestCaptureRetention / (24 * time.Hour)),
		MaxRecords:    requestCaptureMaxPerUser,
	}
	var expiresAt time.Time
	err := s.db.QueryRowContext(ctx, `SELECT expires_at FROM request_capture_users WHERE user_id = $1`, userID).Scan(&expiresAt)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return status, nil
	case err != nil:
		return nil, err
	}
	if s.now().Before(expiresAt) {
		status.Enabled = true
		status.ExpiresAt = &expiresAt
	}
	return status, nil
}

// SetUser 打开某个用户的记录 days 天（从现在算起）；days 为 0 时立即关闭，已有记录保留到期。
func (s *RequestCaptureService) SetUser(ctx context.Context, userID int64, days int, updatedBy int64) (*RequestCaptureStatus, error) {
	if s == nil || s.db == nil {
		return nil, ErrRequestCaptureUnavailable
	}
	if days < 0 || days > RequestCaptureMaxDays {
		return nil, ErrRequestCaptureInvalidDays
	}
	var err error
	if days == 0 {
		_, err = s.db.ExecContext(ctx, `DELETE FROM request_capture_users WHERE user_id = $1`, userID)
	} else {
		_, err = s.db.ExecContext(ctx, `
INSERT INTO request_capture_users (user_id, expires_at, updated_by, updated_at) VALUES ($1, $2, $3, $4)
ON CONFLICT (user_id) DO UPDATE SET expires_at = EXCLUDED.expires_at, updated_by = EXCLUDED.updated_by, updated_at = EXCLUDED.updated_at`,
			userID, s.now().AddDate(0, 0, days), updatedBy, s.now())
	}
	if err != nil {
		return nil, err
	}
	// 本实例立即生效；其他实例等下一次定时刷新。
	if err := s.refresh(ctx); err != nil {
		slog.Warn("request capture: refresh after update failed", "error", err)
	}
	return s.Status(ctx, userID)
}

const requestCaptureListColumns = `c.id, c.created_at, c.user_id, c.api_key_id, COALESCE(k.name, ''), c.group_id, COALESCE(g.name, ''),
c.account_id, COALESCE(a.name, ''), c.client_request_id, c.method, c.path, c.model, c.status_code, c.duration_ms, c.body_bytes`

const requestCaptureListFrom = ` FROM request_captures c
LEFT JOIN api_keys k ON k.id = c.api_key_id
LEFT JOIN groups g ON g.id = c.group_id
LEFT JOIN accounts a ON a.id = c.account_id`

func requestCaptureScanTargets(r *RequestCapture) []any {
	return []any{&r.ID, &r.CreatedAt, &r.UserID, &r.APIKeyID, &r.APIKeyName, &r.GroupID, &r.GroupName,
		&r.AccountID, &r.AccountName, &r.ClientRequestID, &r.Method, &r.Path, &r.Model, &r.StatusCode, &r.DurationMs, &r.BodyBytes}
}

// List 按时间倒序返回某个用户的记录，不含请求头和请求体。
func (s *RequestCaptureService) List(ctx context.Context, userID int64, page, pageSize int) ([]RequestCapture, int64, error) {
	if s == nil || s.db == nil {
		return nil, 0, ErrRequestCaptureUnavailable
	}
	var total int64
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM request_captures WHERE user_id = $1`, userID).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+requestCaptureListColumns+requestCaptureListFrom+`
WHERE c.user_id = $1 ORDER BY c.id DESC LIMIT $2 OFFSET $3`, userID, pageSize, (page-1)*pageSize)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	items := make([]RequestCapture, 0, pageSize)
	for rows.Next() {
		var r RequestCapture
		if err := rows.Scan(requestCaptureScanTargets(&r)...); err != nil {
			return nil, 0, err
		}
		items = append(items, r)
	}
	return items, total, rows.Err()
}

// Get 返回一条完整记录；记录不属于该用户时视为不存在。
func (s *RequestCaptureService) Get(ctx context.Context, userID, id int64) (*RequestCapture, error) {
	if s == nil || s.db == nil {
		return nil, ErrRequestCaptureUnavailable
	}
	var r RequestCapture
	err := s.db.QueryRowContext(ctx, `SELECT `+requestCaptureListColumns+`, c.headers, c.snapshot`+requestCaptureListFrom+`
WHERE c.user_id = $1 AND c.id = $2`, userID, id).Scan(append(requestCaptureScanTargets(&r), &r.Headers, &r.Snapshot)...)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrRequestCaptureNotFound
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// Clear 删除某个用户的全部记录，返回删除条数。开关状态不变。
func (s *RequestCaptureService) Clear(ctx context.Context, userID int64) (int64, error) {
	if s == nil || s.db == nil {
		return 0, ErrRequestCaptureUnavailable
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM request_captures WHERE user_id = $1`, userID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
