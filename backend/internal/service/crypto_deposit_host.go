package service

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/paymentorder"
	"github.com/Wei-Shaw/sub2api/internal/cryptodeposit"
	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// On-chain stablecoin deposits (internal/cryptodeposit, docs/crypto-deposit.md).
// This file is the only place where that engine touches the rest of the
// application: settings, the leader lock, the alert outbox and — the part
// that matters — turning a confirmed deposit into a balance order that goes
// through the same fulfilment path as every other recharge.

// cryptoDepositAllowPrivateRPCEnv is a development switch, see ProvideCryptoDepositService.
const cryptoDepositAllowPrivateRPCEnv = "CRYPTO_DEPOSIT_ALLOW_PRIVATE_RPC"

const (
	// CryptoDepositPaymentType is payment_orders.payment_type for a deposit.
	CryptoDepositPaymentType = "usdt"
	cryptoDepositSrcHost     = "crypto-deposit"
	securityAlertKindCrypto  = "crypto_deposit"
)

type cryptoDepositSettings struct{ repo SettingRepository }

func (a cryptoDepositSettings) GetValue(ctx context.Context, key string) (string, error) {
	v, err := a.repo.GetValue(ctx, key)
	if errors.Is(err, ErrSettingNotFound) {
		return "", nil
	}
	return v, err
}

func (a cryptoDepositSettings) Set(ctx context.Context, key, value string) error {
	return a.repo.Set(ctx, key, value)
}

type cryptoDepositLeader struct {
	cache LeaderLockCache
	db    *sql.DB
	owner string
}

func (l cryptoDepositLeader) TryLead(ctx context.Context, key string, ttl time.Duration) (func(), bool) {
	return tryAcquireSingletonLeaderLock(ctx, l.cache, l.db, key, l.owner, ttl)
}

// cryptoDepositAlerter writes to the security alert outbox, so deposit alerts
// reach the same chat as every other operations alert.
type cryptoDepositAlerter struct{ db *sql.DB }

func (a cryptoDepositAlerter) Alert(ctx context.Context, alert cryptodeposit.Alert) {
	if a.db == nil {
		return
	}
	severity := SecurityAlertWarning
	if alert.Critical {
		severity = SecurityAlertCritical
	}
	_ = emitSecurityAlert(ctx, a.db, securityAlertDraft{
		DedupeKey: alert.DedupeKey, Kind: securityAlertKindCrypto, Severity: severity,
		Title: alert.Title, Lines: alert.Lines,
	})
}

const cryptoDepositCodePrefix = "CD-"

// newCryptoDepositRechargeCode returns the redeem code of a deposit order.
//
// Fulfilment creates this code as an ordinary unused balance code and redeems
// it a moment later, and the public redeem endpoint accepts any unused code.
// So the code must be impossible to guess: it is 112 random bits, never
// anything computed from the transaction, which the whole world can see.
// It fits redeem_codes.code (32 characters).
func newCryptoDepositRechargeCode() (string, error) {
	var b [14]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate redeem code: %w", err)
	}
	return cryptoDepositCodePrefix + hex.EncodeToString(b[:]), nil
}

func validCryptoDepositRechargeCode(code string) bool {
	if len(code) != len(cryptoDepositCodePrefix)+28 || !strings.HasPrefix(code, cryptoDepositCodePrefix) {
		return false
	}
	for _, c := range code[len(cryptoDepositCodePrefix):] {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// cryptoDepositOrders implements cryptodeposit.OrderHost.
type cryptoDepositOrders struct {
	ent      *dbent.Client
	payments *PaymentService
}

// CreditDeposit creates (or finds) the PAID balance order named by
// req.OutTradeNo and fulfils it. Both steps are idempotent: the order is
// unique on out_trade_no and fulfilment is guarded by the order's lease and
// its redeem code, so calling this any number of times credits exactly once.
// The redeem code is random and lives on the order; a retry reads it back.
func (h cryptoDepositOrders) CreditDeposit(ctx context.Context, req cryptodeposit.CreditRequest) (cryptodeposit.CreditResult, error) {
	var none cryptodeposit.CreditResult
	if h.ent == nil || h.payments == nil {
		return none, errors.New("payment service unavailable")
	}
	if req.UserID <= 0 || req.OutTradeNo == "" || req.TxHash == "" {
		return none, errors.New("incomplete credit request")
	}
	credit := req.CreditAmount.Round(2)
	paid := req.PaidAmount.Round(2)
	if credit.Sign() <= 0 || paid.Sign() <= 0 {
		return none, errors.New("credit and paid amounts must be positive")
	}

	order, err := h.find(ctx, req.OutTradeNo)
	if err != nil {
		return none, err
	}
	if order == nil {
		user, err := h.ent.User.Get(ctx, req.UserID)
		if err != nil {
			return none, fmt.Errorf("load user %d: %w", req.UserID, err)
		}
		paidAt := req.PaidAt
		if paidAt.IsZero() {
			paidAt = time.Now()
		}
		code, err := newCryptoDepositRechargeCode()
		if err != nil {
			return none, err
		}
		order, err = h.ent.PaymentOrder.Create().
			SetUserID(user.ID).
			SetUserEmail(truncateRunes(user.Email, 255)).
			SetUserName(truncateRunes(user.Username, 100)).
			SetAmount(credit.InexactFloat64()).
			SetPayAmount(paid.InexactFloat64()).
			SetFeeRate(0).
			SetBonusAmount(0).
			SetRechargeCode(code).
			SetOutTradeNo(req.OutTradeNo).
			SetPaymentType(CryptoDepositPaymentType).
			SetPaymentTradeNo(req.TxHash).
			SetOrderType(payment.OrderTypeBalance).
			SetProviderKey(CryptoDepositPaymentType).
			SetProviderSnapshot(req.Snapshot).
			SetStatus(OrderStatusPaid).
			SetPaidAt(paidAt).
			SetExpiresAt(paidAt).
			SetClientIP("").
			SetSrcHost(cryptoDepositSrcHost).
			Save(ctx)
		if err != nil {
			if !dbent.IsConstraintError(err) {
				return none, fmt.Errorf("create deposit order: %w", err)
			}
			// Another attempt created it in the meantime.
			if order, err = h.find(ctx, req.OutTradeNo); err != nil {
				return none, err
			}
			if order == nil {
				return none, errors.New("deposit order vanished after a constraint error")
			}
		} else {
			h.payments.writeAuditLog(ctx, order.ID, "CRYPTO_DEPOSIT_CONFIRMED", "system", map[string]any{
				"tx": req.TxHash, "paid": paid.String(), "credit": credit.String(),
			})
		}
	}
	// The order number is derived from the transaction, so a row that carries
	// it but belongs to someone else, or is not a deposit order with a proper
	// random code, means something is badly wrong. Refuse.
	if order.UserID != req.UserID || order.PaymentType != CryptoDepositPaymentType ||
		order.OrderType != payment.OrderTypeBalance || !validCryptoDepositRechargeCode(order.RechargeCode) {
		return none, fmt.Errorf("order %d does not match deposit %s", order.ID, req.OutTradeNo)
	}

	if err := h.payments.ExecuteBalanceFulfillment(ctx, order.ID); err != nil {
		return none, fmt.Errorf("fulfil order %d: %w", order.ID, err)
	}
	// ExecuteBalanceFulfillment also returns nil when another worker holds
	// the lease. Only a COMPLETED order means the balance is really in.
	final, err := h.ent.PaymentOrder.Get(ctx, order.ID)
	if err != nil {
		return none, fmt.Errorf("reload order %d: %w", order.ID, err)
	}
	if final.Status != OrderStatusCompleted {
		return none, fmt.Errorf("order %d is %s, not completed yet", final.ID, final.Status)
	}
	return cryptodeposit.CreditResult{OrderID: final.ID, CreditAmount: decimal.NewFromFloat(final.Amount).Round(2)}, nil
}

func (h cryptoDepositOrders) find(ctx context.Context, outTradeNo string) (*dbent.PaymentOrder, error) {
	order, err := h.ent.PaymentOrder.Query().Where(paymentorder.OutTradeNoEQ(outTradeNo)).Only(ctx)
	if dbent.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find deposit order: %w", err)
	}
	return order, nil
}

// ProvideCryptoDepositService builds the deposit engine and starts its
// background loop. Without the CRYPTO_DEPOSIT_* environment variables the
// service is inert: no loop, no outbound request, every API reports
// "not configured".
func ProvideCryptoDepositService(db *sql.DB, entClient *dbent.Client, settingRepo SettingRepository, lockCache LeaderLockCache, paymentService *PaymentService) *cryptodeposit.Service {
	pins, err := cryptodeposit.LoadPinsFromEnv()
	// Development only: lets the node list point at a local test chain. It
	// also makes every host:port count as its own provider, which weakens
	// the two-provider rule, so it must stay unset in production.
	allowPrivateRPC := strings.EqualFold(strings.TrimSpace(os.Getenv(cryptoDepositAllowPrivateRPCEnv)), "true")
	if allowPrivateRPC {
		slog.Warn("[CryptoDeposit] " + cryptoDepositAllowPrivateRPCEnv + " is on: private RPC addresses are accepted. Never use this in production.")
	}
	svc := cryptodeposit.New(cryptodeposit.Options{
		Store:           cryptodeposit.NewPGStore(db),
		Settings:        cryptoDepositSettings{repo: settingRepo},
		Leader:          cryptoDepositLeader{cache: lockCache, db: db, owner: uuid.NewString()},
		Alerter:         cryptoDepositAlerter{db: db},
		Orders:          cryptoDepositOrders{ent: entClient, payments: paymentService},
		Pins:            pins,
		PinsErr:         err,
		Location:        timezone.Location(),
		AllowPrivateRPC: allowPrivateRPC,
	})
	svc.Start()
	return svc
}
