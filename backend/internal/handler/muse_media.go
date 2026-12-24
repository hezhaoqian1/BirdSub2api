package handler

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/clientprivacy"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

const (
	museTextEndpointMessage = "该模型只能用于图片或视频接口：图片用 POST /v1/images/generations，视频用 POST /v1/videos " +
		"(this model only works on the images and videos endpoints)"
	museVideoNotFoundMessage = "视频任务不存在或已超过 24 小时 (video task not found or older than 24 hours)"
	museVideoNotReadyMessage = "视频还没有生成完成 (video is not ready yet)"
	museStatusFailedMessage  = "暂时查不到任务状态，请稍后重试 (task status is temporarily unavailable, please retry later)"
	museVideoFailedMessage   = "视频生成失败，本次不收费 (video generation failed, you were not charged)"
)

// museSettlementTiming 控制后台结算的查询节奏。
var museSettlementTiming = struct {
	first, interval, slowInterval, slowAfter, deadline time.Duration
	maxNotFound                                        int
}{
	first: 15 * time.Second, interval: 15 * time.Second, slowInterval: 30 * time.Second,
	slowAfter: 5 * time.Minute, deadline: 2 * time.Hour, maxNotFound: 10,
}

// serveMuseVideoLookup 处理 Muse 视频的状态查询和下载；不是 Muse 任务时返回 false，走原有流程。
//
// 不经过调度、并发和余额检查：任务创建时已经占过额度，渠道被暂停或余额用完后，
// 客户仍要能取回已经生成的视频。归属由创建时按 用户 + Key + 分组 写入的绑定保证。
func (h *OpenAIGatewayHandler) serveMuseVideoLookup(c *gin.Context, content bool) bool {
	apiKey, ok := middleware2.GetAPIKeyFromContext(c)
	if !ok || h.gatewayService == nil {
		return false
	}
	subject, ok := middleware2.GetAuthSubjectFromContext(c)
	taskID := strings.TrimSpace(c.Param("request_id"))
	if !ok || taskID == "" {
		return false
	}
	ctx := c.Request.Context()
	pending, _ := h.gatewayService.LoadGrokVideoPendingBilling(ctx, taskID, subject.UserID, apiKey.ID)
	if pending != nil && !service.IsMuseVideoModel(pending.Model) {
		return false
	}
	account, err := h.gatewayService.MuseVideoAccount(ctx, apiKey.GroupID, taskID, subject.UserID, apiKey.ID)
	if pending == nil && (err != nil || !service.AccountServesMuseMedia(account)) {
		return false
	}
	reqLog := requestLogger(c, "handler.openai_gateway.muse_media",
		zap.Int64("user_id", subject.UserID), zap.Int64("api_key_id", apiKey.ID),
		zap.Any("group_id", apiKey.GroupID), zap.String("request_id", taskID))
	if err != nil {
		reqLog.Info("muse_media.lookup_account_missing", zap.Error(err))
		h.errorResponse(c, http.StatusNotFound, "not_found_error", museVideoNotFoundMessage)
		return true
	}
	setOpsRequestContext(c, service.MuseVideoModel, false)
	setOpsEndpointContext(c, "", int16(service.RequestTypeSync))
	setOpsSelectedAccount(c, account.ID, account.Platform)
	setActualUpstreamEndpoint(c, EndpointVideos)

	status, err := h.gatewayService.FetchMuseVideoStatus(ctx, account, taskID)
	if err != nil {
		if ctx.Err() != nil {
			return true
		}
		reqLog.Warn("muse_media.status_failed", zap.Int64("account_id", account.ID), zap.Error(err))
		if errors.Is(err, service.ErrMuseVideoNotFound) {
			h.errorResponse(c, http.StatusNotFound, "not_found_error", museVideoNotFoundMessage)
			return true
		}
		service.SetOpsUpstreamError(c, http.StatusBadGateway, err.Error(), "")
		h.errorResponse(c, http.StatusBadGateway, "upstream_error", museStatusFailedMessage)
		return true
	}

	if status.Status == service.MuseVideoCompleted {
		subscription, _ := middleware2.GetSubscriptionFromContext(c)
		h.settleMuseVideo(ctx, c, reqLog, apiKey, subject, subscription, account, taskID, status)
	}
	if content {
		h.writeMuseVideoContent(c, reqLog, account, taskID, status)
		return true
	}
	c.JSON(http.StatusOK, h.museVideoStatusBody(c, taskID, pending, status))
	return true
}

func (h *OpenAIGatewayHandler) museVideoStatusBody(c *gin.Context, taskID string, pending *service.GrokVideoPendingBilling, status service.MuseVideoStatus) gin.H {
	body := gin.H{
		"id": taskID, "task_id": taskID, "object": "video", "model": service.MuseVideoModel,
		"status": status.Status, "progress": status.Progress,
	}
	seconds := status.Seconds
	if pending != nil {
		seconds = pending.VideoDurationSeconds
		if created, err := time.Parse(time.RFC3339Nano, pending.CreatedAt); err == nil {
			body["created_at"] = created.Unix()
		}
	}
	if seconds > 0 {
		body["seconds"] = strconv.Itoa(seconds)
	}
	if status.CompletedAt > 0 {
		body["completed_at"] = status.CompletedAt
	}
	switch status.Status {
	case service.MuseVideoCompleted:
		link := h.gatewayService.MuseVideoDownloadURL(taskID, status)
		if link == "" {
			link = museContentURL(c, taskID)
		}
		body["video_url"] = link
	case service.MuseVideoFailed:
		message := museVideoFailedMessage
		if reason := strings.TrimSpace(clientprivacy.Text(status.ErrorMessage)); reason != "" {
			message += ": " + reason
		}
		code := status.ErrorCode
		if code == "" {
			code = "generation_failed"
		}
		body["error"] = gin.H{"code": code, "message": message}
	}
	return body
}

// museContentURL 是经网关下载的地址，下载时要带 API Key。
func museContentURL(c *gin.Context, taskID string) string {
	path := "/v1/videos/" + url.PathEscape(taskID) + "/content"
	if c.Request.Host == "" {
		return path
	}
	scheme := "https"
	if c.Request.TLS == nil && strings.EqualFold(c.GetHeader("X-Forwarded-Proto"), "http") {
		scheme = "http"
	}
	return scheme + "://" + c.Request.Host + path
}

func (h *OpenAIGatewayHandler) writeMuseVideoContent(c *gin.Context, reqLog *zap.Logger, account *service.Account, taskID string, status service.MuseVideoStatus) {
	switch status.Status {
	case service.MuseVideoCompleted:
	case service.MuseVideoFailed:
		h.errorResponse(c, http.StatusNotFound, "not_found_error", museVideoFailedMessage)
		return
	default:
		h.errorResponse(c, http.StatusConflict, "invalid_request_error", museVideoNotReadyMessage)
		return
	}
	if link := h.gatewayService.MuseVideoDownloadURL(taskID, status); link != "" {
		c.Header("Cache-Control", "no-store")
		c.Redirect(http.StatusFound, link)
		return
	}
	if err := h.gatewayService.StreamMuseVideo(c.Request.Context(), c, account, taskID, status); err != nil {
		reqLog.Warn("muse_media.download_failed", zap.Int64("account_id", account.ID), zap.Error(err))
		if c.Request.Context().Err() == nil && !service.IsResponseCommitted(c) {
			service.SetOpsUpstreamError(c, http.StatusBadGateway, err.Error(), "")
			h.errorResponse(c, http.StatusBadGateway, "upstream_error", "视频下载失败，请稍后重试 (video download failed, please retry later)")
		}
	}
}

// settleMuseVideo 对完成的任务扣费一次。客户查询、下载和后台结算共用同一个认领键，不会重复扣。
func (h *OpenAIGatewayHandler) settleMuseVideo(
	ctx context.Context, c *gin.Context, reqLog *zap.Logger, apiKey *service.APIKey, subject middleware2.AuthSubject,
	subscription *service.UserSubscription, account *service.Account, taskID string, status service.MuseVideoStatus,
) {
	bill := prepareGrokVideoCompletionBilling(ctx, h, reqLog, apiKey, subject, taskID, &service.OpenAIForwardResult{
		ResponseID: taskID, Model: service.MuseVideoModel, BillingModel: service.MuseVideoModel,
		VideoCount: 1, VideoResolution: service.VideoBillingResolution720P, VideoDurationSeconds: status.Seconds,
	})
	if bill == nil {
		return
	}
	recordGrokMediaUsage(c, h, reqLog, apiKey, subject, subscription, account, bill, bill.Model, nil, taskID)
}

// startMuseVideoSettlement 在后台盯住一个已提交的视频任务直到出结果。
//
// 上游从提交起就计费，而客户可能提交后再也不来查询，所以不能只靠客户查询触发扣费。
// 任务期间一直占着提交时的余额预留，防止余额不够的客户连续提交。
// 进程重启会中断后台结算，那时仍由客户的查询或下载触发扣费。
func (h *OpenAIGatewayHandler) startMuseVideoSettlement(
	c *gin.Context, reqLog *zap.Logger, apiKey *service.APIKey, subject middleware2.AuthSubject,
	subscription *service.UserSubscription, account *service.Account, taskID string,
) {
	reservation := service.InflightReservationFromContext(c.Request.Context())
	release := reservation.Acquire()
	ctx := context.WithoutCancel(c.Request.Context())
	// 处理函数返回后 gin 会回收原 context；副本只留请求头等计费要用的信息，不留请求体。
	background := c.Copy()
	background.Request = c.Request.Clone(ctx)
	background.Request.Body = http.NoBody
	reqLog = reqLog.With(zap.String("request_id", taskID), zap.Int64("account_id", account.ID))

	timing := museSettlementTiming
	go func() {
		defer release()
		defer func() {
			if recovered := recover(); recovered != nil {
				reqLog.Error("muse_media.settlement_panic", zap.Any("panic", recovered))
			}
		}()
		started := time.Now()
		notFound := 0
		wait := timing.first
		for time.Since(started) < timing.deadline {
			time.Sleep(wait)
			if wait = timing.interval; time.Since(started) > timing.slowAfter {
				wait = timing.slowInterval
			}
			reservation.KeepAlive(ctx)
			status, err := h.gatewayService.FetchMuseVideoStatus(ctx, account, taskID)
			if err != nil {
				if errors.Is(err, service.ErrMuseVideoNotFound) {
					if notFound++; notFound >= timing.maxNotFound {
						reqLog.Warn("muse_media.settlement_task_missing")
						return
					}
				}
				reqLog.Debug("muse_media.settlement_poll_failed", zap.Error(err))
				continue
			}
			notFound = 0
			switch status.Status {
			case service.MuseVideoCompleted:
				h.settleMuseVideo(ctx, background, reqLog, apiKey, subject, subscription, account, taskID, status)
				return
			case service.MuseVideoFailed:
				reqLog.Info("muse_media.task_failed", zap.String("reason", status.ErrorMessage))
				return
			}
		}
		reqLog.Warn("muse_media.settlement_deadline_exceeded")
	}()
}

// normalizeMuseMediaRequest 校验并归一 Muse 请求；返回 nil 表示已经写回错误。
func (h *OpenAIGatewayHandler) normalizeMuseMediaRequest(c *gin.Context, endpoint service.GrokMediaEndpoint, contentType string, body []byte) *service.MuseMediaRequest {
	request, err := service.NormalizeMuseMediaRequest(endpoint, contentType, body)
	if err != nil {
		status := http.StatusBadRequest
		var tooLarge service.MuseMediaRequestTooLargeError
		if errors.As(err, &tooLarge) {
			status = http.StatusRequestEntityTooLarge
		}
		h.errorResponse(c, status, "invalid_request_error", err.Error())
		return nil
	}
	if request.Endpoint == service.GrokMediaEndpointVideosGenerations {
		setActualUpstreamEndpoint(c, EndpointVideos)
	} else {
		setActualUpstreamEndpoint(c, EndpointImagesGenerations)
	}
	return request
}
