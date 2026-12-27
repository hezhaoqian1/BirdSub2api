package routes

import (
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
)

// RegisterCryptoDepositRoutes registers the user side of on-chain USDT
// deposits. The admin side is registered with the other admin routes.
func RegisterCryptoDepositRoutes(
	v1 *gin.RouterGroup,
	h *handler.Handlers,
	jwtAuth middleware.JWTAuthMiddleware,
	settingService *service.SettingService,
	panelRateLimiter *middleware.PanelRateLimiter,
) {
	deposit := v1.Group("/crypto-deposit")
	deposit.Use(gin.HandlerFunc(jwtAuth))
	deposit.Use(middleware.BackendModeUserGuard(settingService))
	deposit.Use(panelRateLimiter.Global())
	{
		deposit.GET("/info", h.CryptoDeposit.Info)
		deposit.POST("/address", h.CryptoDeposit.EnsureAddress)
		deposit.GET("/deposits", h.CryptoDeposit.Deposits)
		deposit.POST("/lookup", h.CryptoDeposit.Lookup)
	}
}

func registerCryptoDepositAdminRoutes(admin *gin.RouterGroup, h *handler.Handlers, stepUpAuth middleware.StepUpAuthMiddleware) {
	deposit := admin.Group("/crypto-deposit")
	{
		deposit.GET("/status", h.Admin.CryptoDeposit.Status)
		deposit.GET("/config", h.Admin.CryptoDeposit.GetConfig)
		// The credit rate and the node list decide how much balance a
		// deposit buys and who is believed about it: same bar as settings.
		deposit.PUT("/config", gin.HandlerFunc(stepUpAuth), h.Admin.CryptoDeposit.UpdateConfig)
		deposit.GET("/deposits", h.Admin.CryptoDeposit.Deposits)
		deposit.GET("/sweeps", h.Admin.CryptoDeposit.Sweeps)
		deposit.GET("/addresses", h.Admin.CryptoDeposit.Addresses)
		deposit.POST("/sweep-now", h.Admin.CryptoDeposit.SweepNow)
		deposit.POST("/lookup", h.Admin.CryptoDeposit.Lookup)
		deposit.POST("/rescan", h.Admin.CryptoDeposit.Rescan)
		deposit.DELETE("/rescan", h.Admin.CryptoDeposit.CancelRescan)
		deposit.POST("/rpc-check", h.Admin.CryptoDeposit.ProbeRPC)
	}
}
