package service

import (
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/medialink"
)

func (s *OpenAIGatewayService) mediaDownloadActive() bool {
	return s != nil && s.cfg != nil && s.cfg.Gateway.MediaDownload.Active()
}

// signedMediaDownloadURL 把上游链接加密进独立下载域名的链接里：客户看不到上游地址，
// 文件也不经过网关。没有配置下载域名或加密失败时返回原链接。
func (s *OpenAIGatewayService) signedMediaDownloadURL(link, fileName string) string {
	if !s.mediaDownloadActive() {
		return link
	}
	cfg := s.cfg.Gateway.MediaDownload
	signed, err := medialink.Build(cfg.BaseURL, cfg.Secret, link, fileName, time.Now().Add(cfg.LinkTTL()))
	if err != nil {
		return link
	}
	return signed
}
