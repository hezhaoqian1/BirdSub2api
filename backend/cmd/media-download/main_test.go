//go:build unit

package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/medialink"
	"github.com/stretchr/testify/require"
)

const secret = "test-secret-test-secret-test-secret!"

// start 起一个假上游和下载服务。链接里写公网域名，由 transport 代理到假上游。
func start(t *testing.T, mbps int, upstream http.HandlerFunc) (link func(expires time.Duration) string) {
	t.Helper()
	origin := httptest.NewServer(upstream)
	t.Cleanup(origin.Close)
	originURL, err := url.Parse(origin.URL)
	require.NoError(t, err)
	handler := newServer(secret, mbps, func(string) bool { return true })
	handler.client.Transport.(*http.Transport).Proxy = http.ProxyURL(originURL)
	front := httptest.NewServer(handler)
	t.Cleanup(front.Close)
	return func(expires time.Duration) string {
		signed, err := medialink.Build(front.URL, secret, "http://cdn.vendor.example/v.mp4?sig=1", "task_1.mp4", time.Now().Add(expires))
		require.NoError(t, err)
		return signed
	}
}

func get(t *testing.T, link string, header map[string]string) (*http.Response, string, error) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, link, nil)
	require.NoError(t, err)
	for key, value := range header {
		req.Header.Set(key, value)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	return resp, string(body), err
}

func TestDownloadForwardsRangeAndHidesUpstream(t *testing.T) {
	link := start(t, 100, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "bytes=0-2" || r.Header.Get("Authorization") != "" || r.URL.RawQuery != "sig=1" {
			w.WriteHeader(http.StatusTeapot)
			return
		}
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Content-Range", "bytes 0-2/9")
		w.Header().Set("Set-Cookie", "vendor=1")
		w.Header().Set("Server", "vendor")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = io.WriteString(w, "abc")
	})
	resp, body, err := get(t, link(time.Hour), map[string]string{"Range": "bytes=0-2", "Authorization": "Bearer sk"})
	require.NoError(t, err)
	require.Equal(t, http.StatusPartialContent, resp.StatusCode)
	require.Equal(t, "abc", body)
	require.Equal(t, "bytes 0-2/9", resp.Header.Get("Content-Range"))
	require.Equal(t, `inline; filename="task_1.mp4"`, resp.Header.Get("Content-Disposition"))
	require.Empty(t, resp.Header.Get("Set-Cookie"))
	require.Empty(t, resp.Header.Get("Server"))
}

func TestDownloadErrorsAreGeneric(t *testing.T) {
	status := http.StatusForbidden
	link := start(t, 100, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, "vendor.example says no")
	})
	for upstream, want := range map[int]int{403: 410, 404: 410, 500: 502} {
		status = upstream
		resp, body, err := get(t, link(time.Hour), nil)
		require.NoError(t, err)
		require.Equal(t, want, resp.StatusCode)
		require.NotContains(t, body, "vendor")
	}
	resp, _, _ := get(t, link(-time.Second), nil)
	require.Equal(t, http.StatusGone, resp.StatusCode)
}

func TestDownloadRejectsBadTokensAndPrivateAddresses(t *testing.T) {
	handler := newServer(secret, 100, func(string) bool { return false })
	front := httptest.NewServer(handler)
	t.Cleanup(front.Close)
	for _, path := range []string{"/", "/bad/x.mp4", "/favicon.ico"} {
		resp, _, _ := get(t, front.URL+path, nil)
		require.Equal(t, http.StatusNotFound, resp.StatusCode, path)
	}
	signed, err := medialink.Build(front.URL, secret, "http://1.1.1.1/v", "v.mp4", time.Now().Add(time.Hour))
	require.NoError(t, err)
	resp, _, _ := get(t, signed, nil)
	require.Equal(t, http.StatusBadGateway, resp.StatusCode)
}

func TestTruncatedUpstreamIsNotReportedAsComplete(t *testing.T) {
	link := start(t, 100, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "1000")
		_, _ = io.WriteString(w, "short")
	})
	resp, err := http.Get(link(time.Hour))
	if err == nil {
		_, err = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
	}
	require.Error(t, err)
}

func TestBandwidthLimit(t *testing.T) {
	data := bytes.Repeat([]byte("x"), 1_500_000)
	link := start(t, 10, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(data) })
	started := time.Now()
	_, body, err := get(t, link(time.Hour), nil)
	require.NoError(t, err)
	require.Len(t, body, len(data))
	// 10 Mbps = 1.25 MB/s，扣掉 256 KB 突发量后约 1 秒。
	require.Greater(t, time.Since(started), 700*time.Millisecond)
}
