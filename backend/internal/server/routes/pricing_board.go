package routes

import (
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
)

// RegisterPricingBoardRoutes 注册价格看板路由（fork 专属的公开价目页）。
//
// 中间件链与模型广场一致：公开 IP 限流 + OptionalJWT（匿名可访问，带 token 识别用户
// 以展示专属分组与个人倍率）+ BackendModeUserGuard；开关由 handler fail-closed 判定。
func RegisterPricingBoardRoutes(
	v1 *gin.RouterGroup,
	h *handler.Handlers,
	optionalJWT middleware.OptionalJWTAuthMiddleware,
	settingService *service.SettingService,
	panelRateLimiter *middleware.PanelRateLimiter,
) {
	board := v1.Group("/pricing-board")
	board.Use(panelRateLimiter.PublicIP())
	board.Use(gin.HandlerFunc(optionalJWT))
	board.Use(middleware.BackendModeUserGuard(settingService))
	{
		board.GET("", h.PricingBoard.Get)
	}
}
