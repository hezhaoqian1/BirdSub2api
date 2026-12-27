//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/payment"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

// An on-chain deposit was never paid through a payment provider, so there is
// nothing to refund through one. The admin must get a clear refusal, not a
// provider lookup failure, and the order must stay as it is.
func TestPrepareRefundRefusesOnChainUSDTDeposits(t *testing.T) {
	ctx := context.Background()
	client := newPaymentConfigServiceTestClient(t)

	user, err := client.User.Create().
		SetEmail("usdt-refund@example.com").
		SetPasswordHash("hash").
		SetUsername("usdt-refund-user").
		SetBalance(66.5).
		Save(ctx)
	require.NoError(t, err)

	order, err := client.PaymentOrder.Create().
		SetUserID(user.ID).
		SetUserEmail(user.Email).
		SetUserName(user.Username).
		SetAmount(66.5).
		SetPayAmount(10).
		SetFeeRate(0).
		SetRechargeCode("CD-0123456789abcdef01234567").
		SetOutTradeNo("CD0123456789abcdef0123456789abcdef012345").
		SetPaymentType(CryptoDepositPaymentType).
		SetPaymentTradeNo("0x60ebbba400bd7677a02f40db2f664f5f995fecaf0b43680755a25df84cd6e35d").
		SetOrderType(payment.OrderTypeBalance).
		SetStatus(OrderStatusCompleted).
		SetExpiresAt(time.Now().Add(time.Hour)).
		SetPaidAt(time.Now()).
		SetClientIP("").
		SetSrcHost("").
		Save(ctx)
	require.NoError(t, err)

	svc := &PaymentService{entClient: client}

	for _, force := range []bool{false, true} {
		plan, result, err := svc.PrepareRefund(ctx, order.ID, 0, "", force, true)
		require.Nil(t, plan)
		require.Nil(t, result)
		require.Error(t, err)
		require.Equal(t, "REFUND_DISABLED", infraerrors.Reason(err))
		require.Contains(t, infraerrors.Message(err), "cold wallet")
	}

	_, err = svc.validateRefundRequest(ctx, order.ID, user.ID)
	require.Error(t, err)
	require.Equal(t, "USER_REFUND_DISABLED", infraerrors.Reason(err))

	after, err := client.PaymentOrder.Get(ctx, order.ID)
	require.NoError(t, err)
	require.Equal(t, OrderStatusCompleted, after.Status)
	holder, err := client.User.Get(ctx, user.ID)
	require.NoError(t, err)
	require.InDelta(t, 66.5, holder.Balance, 1e-9)
}
