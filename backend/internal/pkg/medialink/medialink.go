// Package medialink 生成和解析独立下载域名上的加密链接：<域名>/<token>/<文件名>。
// 网关负责生成，cmd/media-download 负责解析，客户看不到上游地址。
package medialink

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/util/urlvalidator"
)

// aad 绑定密文用途；改格式时换版本号，网关和下载程序要一起更新。
const aad = "media-download-v1"

var (
	ErrInvalid = errors.New("invalid media link")
	ErrExpired = errors.New("media link expired")
)

type payload struct {
	URL     string `json:"u"`
	Expires int64  `json:"e"`
}

func newAEAD(secret string) (cipher.AEAD, error) {
	key := sha256.Sum256([]byte(secret))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func isPublicURL(link string) bool {
	parsed, err := url.Parse(link)
	return err == nil && (parsed.Scheme == "https" || parsed.Scheme == "http") && !urlvalidator.IsBlockedHost(parsed.Hostname())
}

// Build 返回客户可用的下载链接。
func Build(baseURL, secret, link, fileName string, expires time.Time) (string, error) {
	if !isPublicURL(link) {
		return "", ErrInvalid
	}
	plain, err := json.Marshal(payload{URL: link, Expires: expires.Unix()})
	if err != nil {
		return "", err
	}
	aead, err := newAEAD(secret)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	token := base64.RawURLEncoding.EncodeToString(aead.Seal(nonce, nonce, plain, []byte(aad)))
	return strings.TrimRight(baseURL, "/") + "/" + token + "/" + url.PathEscape(fileName), nil
}

// Open 解出 token 里的上游地址。
func Open(secret, token string, now time.Time) (string, error) {
	sealed, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return "", ErrInvalid
	}
	aead, err := newAEAD(secret)
	if err != nil {
		return "", err
	}
	if len(sealed) < aead.NonceSize() {
		return "", ErrInvalid
	}
	plain, err := aead.Open(nil, sealed[:aead.NonceSize()], sealed[aead.NonceSize():], []byte(aad))
	if err != nil {
		return "", ErrInvalid
	}
	var data payload
	if err := json.Unmarshal(plain, &data); err != nil || !isPublicURL(data.URL) {
		return "", ErrInvalid
	}
	if now.Unix() >= data.Expires {
		return "", ErrExpired
	}
	return data.URL, nil
}
