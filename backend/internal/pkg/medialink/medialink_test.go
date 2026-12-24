//go:build unit

package medialink

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const secret = "test-secret-test-secret-test-secret!"

func TestBuildAndOpen(t *testing.T) {
	const link = "https://cdn.vendor.example/a/b.mp4?sig=1&x=2"
	now := time.Now()
	signed, err := Build("https://dl.example.com/", secret, link, "task_1.mp4", now.Add(time.Hour))
	require.NoError(t, err)
	require.NotContains(t, signed, "vendor")
	parts := strings.Split(strings.TrimPrefix(signed, "https://dl.example.com/"), "/")
	require.Len(t, parts, 2)
	require.Equal(t, "task_1.mp4", parts[1])

	got, err := Open(secret, parts[0], now)
	require.NoError(t, err)
	require.Equal(t, link, got)

	_, err = Open(secret, parts[0], now.Add(2*time.Hour))
	require.ErrorIs(t, err, ErrExpired)
	_, err = Open("another-secret-another-secret-1234", parts[0], now)
	require.ErrorIs(t, err, ErrInvalid)
	for _, token := range []string{"", "x", "not base64!", parts[0][:len(parts[0])-2] + "AA"} {
		_, err = Open(secret, token, now)
		require.ErrorIs(t, err, ErrInvalid, token)
	}
}

func TestBuildRejectsNonPublicLinks(t *testing.T) {
	for _, link := range []string{"http://127.0.0.1/a", "ftp://cdn.example/a", "https://10.0.0.1/a", ""} {
		_, err := Build("https://dl.example.com", secret, link, "a.mp4", time.Now().Add(time.Hour))
		require.ErrorIs(t, err, ErrInvalid, link)
	}
}
