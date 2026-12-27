package handler

import (
	"errors"

	"github.com/Wei-Shaw/sub2api/internal/cryptodeposit"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"

	"github.com/gin-gonic/gin"
)

// CryptoDepositHandler serves the user side of on-chain USDT deposits: every
// user has one fixed deposit address and whatever arrives there is credited.
type CryptoDepositHandler struct {
	service *cryptodeposit.Service
}

// NewCryptoDepositHandler creates the handler.
func NewCryptoDepositHandler(svc *cryptodeposit.Service) *CryptoDepositHandler {
	return &CryptoDepositHandler{service: svc}
}

// CryptoDepositError turns the engine's errors into API errors whose reason
// the frontend translates. Anything else is an internal error and is not
// shown to the user verbatim.
func CryptoDepositError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, cryptodeposit.ErrNotConfigured), errors.Is(err, cryptodeposit.ErrDisabled):
		return infraerrors.ServiceUnavailable("CRYPTO_DEPOSIT_DISABLED", "USDT deposits are not available")
	case errors.Is(err, cryptodeposit.ErrUnavailable):
		return infraerrors.ServiceUnavailable("CRYPTO_DEPOSIT_UNAVAILABLE", "USDT deposits are under maintenance, please try again later")
	case errors.Is(err, cryptodeposit.ErrAddressLimit):
		return infraerrors.ServiceUnavailable("CRYPTO_DEPOSIT_ADDRESS_LIMIT", "no new deposit addresses can be issued right now, please try again tomorrow or contact support")
	case errors.Is(err, cryptodeposit.ErrRateLimited):
		return infraerrors.TooManyRequests("CRYPTO_DEPOSIT_RATE_LIMITED", "too many lookups, please try again in a minute")
	case errors.Is(err, cryptodeposit.ErrBadTxHash):
		return infraerrors.BadRequest("CRYPTO_DEPOSIT_BAD_TX_HASH", "that is not a transaction hash")
	case errors.Is(err, cryptodeposit.ErrUnknownChain):
		return infraerrors.BadRequest("CRYPTO_DEPOSIT_UNKNOWN_CHAIN", "unknown network")
	case errors.Is(err, cryptodeposit.ErrNodesBusy):
		return infraerrors.ServiceUnavailable("CRYPTO_DEPOSIT_NODES_BUSY", "the chain nodes did not answer, please try again shortly").WithCause(err)
	}
	return infraerrors.InternalServer("CRYPTO_DEPOSIT_ERROR", "USDT deposit service error").WithCause(err)
}

// Info returns the deposit page data: availability, rate, network and the
// caller's address if one was already issued.
// GET /api/v1/crypto-deposit/info
func (h *CryptoDepositHandler) Info(c *gin.Context) {
	subject, ok := requireAuth(c)
	if !ok {
		return
	}
	info, err := h.service.Info(c.Request.Context(), subject.UserID)
	if err != nil {
		response.ErrorFrom(c, CryptoDepositError(err))
		return
	}
	response.Success(c, info)
}

// EnsureAddress returns the caller's deposit address, issuing it on first use.
// POST /api/v1/crypto-deposit/address
func (h *CryptoDepositHandler) EnsureAddress(c *gin.Context) {
	subject, ok := requireAuth(c)
	if !ok {
		return
	}
	address, err := h.service.EnsureAddress(c.Request.Context(), subject.UserID)
	if err != nil {
		response.ErrorFrom(c, CryptoDepositError(err))
		return
	}
	response.Success(c, gin.H{"address": address})
}

// Deposits lists the caller's recent deposits with confirmation progress.
// GET /api/v1/crypto-deposit/deposits
func (h *CryptoDepositHandler) Deposits(c *gin.Context) {
	subject, ok := requireAuth(c)
	if !ok {
		return
	}
	items, err := h.service.Deposits(c.Request.Context(), subject.UserID, 30)
	if err != nil {
		response.ErrorFrom(c, CryptoDepositError(err))
		return
	}
	response.Success(c, gin.H{"items": items})
}

type cryptoDepositLookupRequest struct {
	TxHash string `json:"tx_hash"`
}

// Lookup lets a user report a transaction that has not shown up yet. Only a
// transfer into the caller's own address is recorded, and it is credited by
// the same confirmation rules as any other deposit.
// POST /api/v1/crypto-deposit/lookup
func (h *CryptoDepositHandler) Lookup(c *gin.Context) {
	subject, ok := requireAuth(c)
	if !ok {
		return
	}
	var req cryptoDepositLookupRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.ErrorFrom(c, CryptoDepositError(cryptodeposit.ErrBadTxHash))
		return
	}
	result, err := h.service.LookupTx(c.Request.Context(), subject.UserID, req.TxHash)
	if err != nil {
		response.ErrorFrom(c, CryptoDepositError(err))
		return
	}
	response.Success(c, result)
}
