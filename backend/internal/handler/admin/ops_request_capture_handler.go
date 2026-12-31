package admin

import (
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/gin-gonic/gin"
)

const requestCaptureMaxPageSize = 100

// GetRequestCaptureStatus 返回某个用户的请求记录开关。
// GET /api/v1/admin/users/:id/request-capture
func (h *OpsHandler) GetRequestCaptureStatus(c *gin.Context) {
	userID, ok := parsePositiveIDParam(c, "id")
	if !ok {
		return
	}
	status, err := h.opsService.RequestCapture().Status(c.Request.Context(), userID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, status)
}

type updateRequestCaptureRequest struct {
	// Days 是从现在起记录的天数；0 表示立即关闭。
	Days *int `json:"days" binding:"required"`
}

// UpdateRequestCapture 打开（days > 0）或关闭（days = 0）某个用户的请求记录。
// PUT /api/v1/admin/users/:id/request-capture
func (h *OpsHandler) UpdateRequestCapture(c *gin.Context) {
	userID, ok := parsePositiveIDParam(c, "id")
	if !ok {
		return
	}
	var req updateRequestCaptureRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	var actorID int64
	if subject, ok := middleware.GetAuthSubjectFromContext(c); ok {
		actorID = subject.UserID
	}
	status, err := h.opsService.RequestCapture().SetUser(c.Request.Context(), userID, *req.Days, actorID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, status)
}

// ListRequestCaptures 按时间倒序列出某个用户的请求记录（不含请求头和请求体）。
// GET /api/v1/admin/users/:id/request-captures
func (h *OpsHandler) ListRequestCaptures(c *gin.Context) {
	userID, ok := parsePositiveIDParam(c, "id")
	if !ok {
		return
	}
	page, pageSize := response.ParsePagination(c)
	pageSize = min(pageSize, requestCaptureMaxPageSize)
	items, total, err := h.opsService.RequestCapture().List(c.Request.Context(), userID, page, pageSize)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Paginated(c, items, total, page, pageSize)
}

// GetRequestCapture 返回一条完整记录。
// GET /api/v1/admin/users/:id/request-captures/:capture_id
func (h *OpsHandler) GetRequestCapture(c *gin.Context) {
	userID, ok := parsePositiveIDParam(c, "id")
	if !ok {
		return
	}
	captureID, ok := parsePositiveIDParam(c, "capture_id")
	if !ok {
		return
	}
	record, err := h.opsService.RequestCapture().Get(c.Request.Context(), userID, captureID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, record)
}

// ClearRequestCaptures 删除某个用户的全部请求记录，不影响开关。
// DELETE /api/v1/admin/users/:id/request-captures
func (h *OpsHandler) ClearRequestCaptures(c *gin.Context) {
	userID, ok := parsePositiveIDParam(c, "id")
	if !ok {
		return
	}
	deleted, err := h.opsService.RequestCapture().Clear(c.Request.Context(), userID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{"deleted": deleted})
}
