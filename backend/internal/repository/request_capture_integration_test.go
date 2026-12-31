//go:build integration

package repository

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestRequestCaptureServiceRoundTrip(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	const userID, otherID = int64(987001), int64(987002)
	clean := func() {
		_, _ = integrationDB.ExecContext(context.Background(), "DELETE FROM request_captures WHERE user_id IN ($1, $2)", userID, otherID)
		_, _ = integrationDB.ExecContext(context.Background(), "DELETE FROM request_capture_users WHERE user_id IN ($1, $2)", userID, otherID)
	}
	clean()
	t.Cleanup(func() { cancel(); clean() })
	svc := service.NewRequestCaptureService(integrationDB)

	_, err := svc.SetUser(ctx, userID, 31, 1)
	require.ErrorIs(t, err, service.ErrRequestCaptureInvalidDays)
	status, err := svc.Status(ctx, userID)
	require.NoError(t, err)
	require.False(t, status.Enabled)

	status, err = svc.SetUser(ctx, userID, 7, 1)
	require.NoError(t, err)
	require.True(t, status.Enabled)
	require.WithinDuration(t, time.Now().AddDate(0, 0, 7), *status.ExpiresAt, time.Minute)
	require.True(t, svc.Enabled(userID))
	require.False(t, svc.Enabled(otherID))

	// 过期 8 天的旧记录应在启动后的第一次清理里删掉，别的用户的新记录不受影响。
	_, err = integrationDB.ExecContext(ctx, `INSERT INTO request_captures (user_id, created_at, path) VALUES ($1, NOW() - INTERVAL '8 days', 'old'), ($2, NOW(), 'other')`, userID, otherID)
	require.NoError(t, err)
	svc.Start(ctx)
	body := []byte(`{"model":"m1","prompt_cache_key":"k1"}`)
	for _, path := range []string{"/v1/responses", "/v1/a\x00b\xff"} {
		svc.Submit(&service.RequestCapture{CreatedAt: time.Now(), UserID: userID, Method: "POST", Path: path, Model: "m1", StatusCode: 200,
			BodyBytes: int64(len(body)), Headers: "[]", Snapshot: service.BuildRequestCaptureSnapshot(body)})
	}
	var items []service.RequestCapture
	require.Eventually(t, func() bool {
		var total int64
		items, total, err = svc.List(ctx, userID, 1, 20)
		return err == nil && total == 2 && len(items) == 2
	}, 10*time.Second, 50*time.Millisecond)
	require.Equal(t, "/v1/ab", items[0].Path)
	require.Empty(t, items[0].Snapshot, "列表不带请求体")

	got, err := svc.Get(ctx, userID, items[1].ID)
	require.NoError(t, err)
	require.Contains(t, got.Snapshot, "k1")
	_, err = svc.Get(ctx, otherID, items[1].ID)
	require.ErrorIs(t, err, service.ErrRequestCaptureNotFound)

	status, err = svc.SetUser(ctx, userID, 0, 1)
	require.NoError(t, err)
	require.False(t, status.Enabled)
	require.False(t, svc.Enabled(userID))
	deleted, err := svc.Clear(ctx, userID)
	require.NoError(t, err)
	require.EqualValues(t, 2, deleted)
	_, total, err := svc.List(ctx, otherID, 1, 20)
	require.NoError(t, err)
	require.EqualValues(t, 1, total)
}
