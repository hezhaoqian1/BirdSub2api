package service

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/util/urlvalidator"
)

// mediaDownloadLinkAAD 绑定密文用途；改格式时换版本号，deploy/media-download-worker 要同步改。
const mediaDownloadLinkAAD = "media-download-v1"

type mediaDownloadPayload struct {
	URL     string `json:"u"`
	Expires int64  `json:"e"`
}

func (s *OpenAIGatewayService) mediaDownloadActive() bool {
	return s != nil && s.cfg != nil && s.cfg.Gateway.MediaDownload.Active()
}

// signedMediaDownloadURL 把上游链接加密进独立下载域名的链接里：客户看不到上游地址，
// 文件也不经过网关。没有配置下载域名或加密失败时返回原链接。
func (s *OpenAIGatewayService) signedMediaDownloadURL(link, fileName string) string {
	if !s.mediaDownloadActive() {
		return link
	}
	signed, err := buildMediaDownloadURL(s.cfg.Gateway.MediaDownload, link, fileName, time.Now())
	if err != nil {
		return link
	}
	return signed
}

func buildMediaDownloadURL(cfg config.MediaDownloadConfig, link, fileName string, now time.Time) (string, error) {
	parsed, err := url.Parse(link)
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || urlvalidator.IsBlockedHost(parsed.Hostname()) {
		return "", fmt.Errorf("media link is not a public http(s) url")
	}
	payload, err := json.Marshal(mediaDownloadPayload{URL: link, Expires: now.Add(cfg.LinkTTL()).Unix()})
	if err != nil {
		return "", err
	}
	key := sha256.Sum256([]byte(cfg.Secret))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return "", err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	token := base64.RawURLEncoding.EncodeToString(aead.Seal(nonce, nonce, payload, []byte(mediaDownloadLinkAAD)))
	return strings.TrimRight(cfg.BaseURL, "/") + "/" + token + "/" + url.PathEscape(fileName), nil
}
