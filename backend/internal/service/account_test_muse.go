package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

func (s *AccountTestService) testMuseMediaConnection(c *gin.Context, ctx context.Context, account *Account, authToken string) error {
	videosURL, err := buildGrokMediaURL(account, s.cfg, GrokMediaEndpointVideosGenerations, "")
	if err != nil {
		return s.sendErrorAndEnd(c, err.Error())
	}
	target := strings.TrimSuffix(videosURL, "/videos/generations") + "/models"

	c.Writer.Header().Set("Content-Type", "text/event-stream")
	c.Writer.Header().Set("Cache-Control", "no-cache")
	c.Writer.Header().Set("Connection", "keep-alive")
	c.Writer.Header().Set("X-Accel-Buffering", "no")
	c.Writer.Flush()
	s.sendEvent(c, TestEvent{Type: "test_start", Model: MuseVideoModel})

	req, err := http.NewRequestWithContext(WithHTTPUpstreamRedirectsDisabled(ctx), http.MethodGet, target, nil)
	if err != nil {
		return s.sendErrorAndEnd(c, "Failed to create request")
	}
	req.Header.Set("Authorization", "Bearer "+authToken)
	req.Header.Set("Accept", "application/json")
	account.ApplyHeaderOverrides(req.Context(), req.Header)
	resp, err := s.httpUpstream.Do(req, museProxyURL(account), account.ID, account.Concurrency)
	if err != nil {
		return s.sendErrorAndEnd(c, fmt.Sprintf("Request failed: %s", err.Error()))
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return s.sendErrorAndEnd(c, errors.Join(errors.New("failed to read response"), err).Error())
	}
	if resp.StatusCode != http.StatusOK {
		return s.sendErrorAndEnd(c, fmt.Sprintf("API returned %d: %s", resp.StatusCode, truncateString(string(body), 512)))
	}
	var available []string
	for _, item := range gjson.GetBytes(body, "data.#.id").Array() {
		if IsMuseMediaModel(item.String()) {
			available = append(available, item.String())
		}
	}
	if len(available) == 0 {
		return s.sendErrorAndEnd(c, "Key 有效，但上游没有开通 "+MuseImageModel+" 或 "+MuseVideoModel)
	}
	s.sendEvent(c, TestEvent{Type: "content", Text: "Key 有效，可用模型: " + strings.Join(available, ", ") + "（只查模型列表，没有实际生成）"})
	s.sendEvent(c, TestEvent{Type: "test_complete", Success: true})
	return nil
}
