// media-download 是图片 / 视频成片的下载服务，跑在网关以外的机器上。
//
// 网关把上游链接加密后交给客户，这里解密并把文件转给客户，流量不经过网关。
// 总带宽有上限，避免挤占同一台机器上的其他服务。部署见 deploy/media-download。
package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/medialink"
	"github.com/Wei-Shaw/sub2api/internal/util/urlvalidator"
	"golang.org/x/time/rate"
)

const (
	chunkBytes   = 32 << 10
	stallTimeout = 60 * time.Second
)

type server struct {
	secret  string
	client  *http.Client
	limiter *rate.Limiter
}

func newServer(secret string, maxMbps int, allowed func(host string) bool) *server {
	dialer := &net.Dialer{Timeout: 10 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		// 域名解析、跳转之后的真实 IP 在这里检查，防止被引到内网。
		host, _, err := net.SplitHostPort(address)
		if err != nil || !allowed(host) {
			return errors.New("address is not public")
		}
		return nil
	}}
	return &server{
		secret:  secret,
		limiter: rate.NewLimiter(rate.Limit(maxMbps*1_000_000/8), 8*chunkBytes),
		client: &http.Client{Transport: &http.Transport{
			DialContext: dialer.DialContext, TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 30 * time.Second,
			ForceAttemptHTTP2: true, MaxIdleConnsPerHost: 16, IdleConnTimeout: 90 * time.Second, DisableCompression: true,
		}},
	}
}

func fail(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"message": message}})
}

func safeFileName(name string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._-", r) {
			return r
		}
		return '_'
	}, name)
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/health" {
		_, _ = io.WriteString(w, "ok")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		fail(w, http.StatusMethodNotAllowed, "只支持 GET (method not allowed)")
		return
	}
	token, name, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	link, err := medialink.Open(s.secret, token, time.Now())
	if errors.Is(err, medialink.ErrExpired) {
		fail(w, http.StatusGone, "链接已过期，请重新查询任务获取新链接 (link expired, query the task again)")
		return
	}
	if err != nil {
		fail(w, http.StatusNotFound, "链接无效 (invalid link)")
		return
	}

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, r.Method, link, nil) //nolint:gosec // 地址由网关加密签发，连接时再拦内网 IP
	if err != nil {
		fail(w, http.StatusNotFound, "链接无效 (invalid link)")
		return
	}
	for _, key := range []string{"Range", "If-Range"} {
		if value := r.Header.Get(key); value != "" {
			req.Header.Set(key, value)
		}
	}
	resp, err := s.client.Do(req) //nolint:gosec // 同上
	if err != nil {
		if r.Context().Err() == nil {
			log.Printf("fetch failed file=%s err=%v", safeFileName(name), err)
			fail(w, http.StatusBadGateway, "下载失败，请稍后重试 (download failed, please retry later)")
		}
		return
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusOK, http.StatusPartialContent, http.StatusRequestedRangeNotSatisfiable:
	case http.StatusNotFound, http.StatusForbidden, http.StatusGone:
		log.Printf("file unavailable file=%s status=%d", safeFileName(name), resp.StatusCode)
		fail(w, http.StatusGone, "文件已过期 (file is no longer available)")
		return
	default:
		log.Printf("fetch failed file=%s status=%d", safeFileName(name), resp.StatusCode)
		fail(w, http.StatusBadGateway, "下载失败，请稍后重试 (download failed, please retry later)")
		return
	}

	header := w.Header()
	for _, key := range []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges", "Etag", "Last-Modified"} {
		if value := resp.Header.Get(key); value != "" {
			header.Set(key, value)
		}
	}
	header.Set("Content-Disposition", `inline; filename="`+safeFileName(name)+`"`)
	header.Set("Cache-Control", "private, max-age=3600")
	header.Set("Access-Control-Allow-Origin", "*")
	header.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(resp.StatusCode)
	if r.Method == http.MethodHead {
		return
	}
	if err := s.copy(ctx, cancel, w, resp.Body); err != nil {
		if r.Context().Err() == nil {
			log.Printf("transfer interrupted file=%s err=%v", safeFileName(name), err)
		}
		// 直接断开，让客户端知道文件不完整。
		panic(http.ErrAbortHandler)
	}
}

// copy 限速转发；上游或客户端任意一边停住超过 stallTimeout 就放弃。
func (s *server) copy(ctx context.Context, cancel context.CancelFunc, w http.ResponseWriter, body io.Reader) error {
	control := http.NewResponseController(w)
	stalled := time.AfterFunc(stallTimeout, cancel)
	defer stalled.Stop()
	buffer := make([]byte, chunkBytes)
	for {
		stalled.Reset(stallTimeout)
		n, readErr := body.Read(buffer)
		stalled.Stop()
		if n > 0 {
			if err := s.limiter.WaitN(ctx, n); err != nil {
				return err
			}
			_ = control.SetWriteDeadline(time.Now().Add(stallTimeout))
			if _, err := w.Write(buffer[:n]); err != nil {
				return err
			}
		}
		if errors.Is(readErr, io.EOF) {
			return nil
		}
		if readErr != nil {
			return readErr
		}
	}
}

func main() {
	secret := os.Getenv("MEDIA_DOWNLOAD_SECRET")
	if len(secret) < 32 {
		log.Fatal("MEDIA_DOWNLOAD_SECRET must be at least 32 characters")
	}
	listen := os.Getenv("MEDIA_DOWNLOAD_LISTEN")
	if listen == "" {
		listen = "127.0.0.1:18090"
	}
	maxMbps := 100
	if value := os.Getenv("MEDIA_DOWNLOAD_MAX_MBPS"); value != "" {
		parsed, err := strconv.Atoi(value)
		if err != nil || parsed <= 0 {
			log.Fatal("MEDIA_DOWNLOAD_MAX_MBPS must be a positive integer")
		}
		maxMbps = parsed
	}
	handler := newServer(secret, maxMbps, func(host string) bool { return !urlvalidator.IsBlockedHost(host) })
	log.Printf("listening on %s, max %d Mbps", listen, maxMbps)
	httpServer := &http.Server{Addr: listen, Handler: handler, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
	log.Fatal(httpServer.ListenAndServe())
}
