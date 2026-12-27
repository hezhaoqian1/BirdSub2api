package admin

import (
	"strconv"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/cryptodeposit"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"

	"github.com/gin-gonic/gin"
)

// CryptoDepositHandler is the admin side of on-chain USDT deposits.
type CryptoDepositHandler struct {
	service *cryptodeposit.Service
	mapErr  func(error) error
}

// NewCryptoDepositHandler creates the handler. mapErr translates engine
// errors into API errors (shared with the user-side handler).
func NewCryptoDepositHandler(svc *cryptodeposit.Service, mapErr func(error) error) *CryptoDepositHandler {
	return &CryptoDepositHandler{service: svc, mapErr: mapErr}
}

func (h *CryptoDepositHandler) fail(c *gin.Context, err error) {
	response.ErrorFrom(c, h.mapErr(err))
}

// Status reports contract verification, scanner progress, gas wallet and totals.
// GET /api/v1/admin/crypto-deposit/status
func (h *CryptoDepositHandler) Status(c *gin.Context) {
	status, err := h.service.Status(c.Request.Context())
	if err != nil {
		h.fail(c, err)
		return
	}
	response.Success(c, status)
}

// GetConfig returns the stored settings and the options they can take.
// GET /api/v1/admin/crypto-deposit/config
func (h *CryptoDepositHandler) GetConfig(c *gin.Context) {
	view, err := h.service.GetConfig(c.Request.Context())
	if err != nil {
		h.fail(c, err)
		return
	}
	response.Success(c, view)
}

// UpdateConfig validates and stores new settings. A rejected value is
// reported as is: these are money settings and the admin must see why.
// PUT /api/v1/admin/crypto-deposit/config
func (h *CryptoDepositHandler) UpdateConfig(c *gin.Context) {
	var req cryptodeposit.Config
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	cfg, err := h.service.UpdateConfig(c.Request.Context(), req)
	if err != nil {
		response.ErrorFrom(c, infraerrors.BadRequest("CRYPTO_DEPOSIT_INVALID_CONFIG", err.Error()))
		return
	}
	response.Success(c, cfg)
}

// Deposits pages through every deposit.
// GET /api/v1/admin/crypto-deposit/deposits?status=&chain=&user_id=&search=
func (h *CryptoDepositHandler) Deposits(c *gin.Context) {
	page, pageSize := response.ParsePagination(c)
	filter := cryptodeposit.DepositFilter{
		Status: strings.TrimSpace(c.Query("status")),
		Chain:  strings.TrimSpace(c.Query("chain")),
		Search: strings.TrimSpace(c.Query("search")),
	}
	if raw := strings.TrimSpace(c.Query("user_id")); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id <= 0 {
			response.BadRequest(c, "Invalid user_id")
			return
		}
		filter.UserID = id
	}
	items, total, err := h.service.AdminDeposits(c.Request.Context(), filter, page, pageSize)
	if err != nil {
		h.fail(c, err)
		return
	}
	response.Paginated(c, items, int64(total), page, pageSize)
}

// Sweeps pages through forwarding transactions.
// GET /api/v1/admin/crypto-deposit/sweeps
func (h *CryptoDepositHandler) Sweeps(c *gin.Context) {
	page, pageSize := response.ParsePagination(c)
	items, total, err := h.service.AdminSweeps(c.Request.Context(), page, pageSize)
	if err != nil {
		h.fail(c, err)
		return
	}
	response.Paginated(c, items, int64(total), page, pageSize)
}

// Addresses pages through issued deposit addresses.
// GET /api/v1/admin/crypto-deposit/addresses?search=
func (h *CryptoDepositHandler) Addresses(c *gin.Context) {
	page, pageSize := response.ParsePagination(c)
	items, total, err := h.service.AdminAddresses(c.Request.Context(), strings.TrimSpace(c.Query("search")), page, pageSize)
	if err != nil {
		h.fail(c, err)
		return
	}
	response.Paginated(c, items, int64(total), page, pageSize)
}

// SweepNow asks the background worker to forward eligible deposits on its
// next pass, also when automatic forwarding is off.
// POST /api/v1/admin/crypto-deposit/sweep-now
func (h *CryptoDepositHandler) SweepNow(c *gin.Context) {
	if err := h.service.RequestSweep(c.Request.Context()); err != nil {
		response.ErrorFrom(c, infraerrors.BadRequest("CRYPTO_DEPOSIT_SWEEP_UNAVAILABLE", err.Error()))
		return
	}
	response.Success(c, gin.H{"requested": true})
}

type cryptoDepositLookupRequest struct {
	TxHash string `json:"tx_hash"`
}

// Lookup records the deposits of a transaction for whoever owns the
// receiving address. It never credits by itself.
// POST /api/v1/admin/crypto-deposit/lookup
func (h *CryptoDepositHandler) Lookup(c *gin.Context) {
	var req cryptoDepositLookupRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		h.fail(c, cryptodeposit.ErrBadTxHash)
		return
	}
	result, err := h.service.AdminLookupTx(c.Request.Context(), req.TxHash)
	if err != nil {
		h.fail(c, err)
		return
	}
	response.Success(c, result)
}

type cryptoDepositRescanRequest struct {
	Chain  string `json:"chain"`
	Blocks uint64 `json:"blocks"`
}

// Rescan makes the scanner go over recent blocks again.
// POST /api/v1/admin/crypto-deposit/rescan
func (h *CryptoDepositHandler) Rescan(c *gin.Context) {
	var req cryptoDepositRescanRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	from, err := h.service.Rescan(c.Request.Context(), strings.TrimSpace(req.Chain), req.Blocks)
	if err != nil {
		response.ErrorFrom(c, infraerrors.BadRequest("CRYPTO_DEPOSIT_RESCAN_REFUSED", err.Error()))
		return
	}
	response.Success(c, gin.H{"from_block": from})
}

// CancelRescan drops whatever is left of a rescan.
// DELETE /api/v1/admin/crypto-deposit/rescan?chain=bsc
func (h *CryptoDepositHandler) CancelRescan(c *gin.Context) {
	if err := h.service.CancelRescan(c.Request.Context(), strings.TrimSpace(c.Query("chain"))); err != nil {
		h.fail(c, err)
		return
	}
	response.Success(c, gin.H{"cancelled": true})
}

type cryptoDepositProbeRequest struct {
	Chain string   `json:"chain"`
	RPC   []string `json:"rpc"`
}

// ProbeRPC tests RPC endpoints (the configured ones when none are given).
// POST /api/v1/admin/crypto-deposit/rpc-check
func (h *CryptoDepositHandler) ProbeRPC(c *gin.Context) {
	var req cryptoDepositProbeRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	probes, err := h.service.ProbeEndpoints(c.Request.Context(), strings.TrimSpace(req.Chain), req.RPC)
	if err != nil {
		response.ErrorFrom(c, infraerrors.BadRequest("CRYPTO_DEPOSIT_INVALID_RPC", err.Error()))
		return
	}
	response.Success(c, gin.H{"items": probes})
}
