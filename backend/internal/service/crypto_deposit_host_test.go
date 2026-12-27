//go:build unit

package service

import (
	"context"
	"strings"
	"testing"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/paymentorder"
	"github.com/Wei-Shaw/sub2api/internal/cryptodeposit"
	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

// The order number of a deposit is computed from the transaction, which the
// whole world can read. These tests pin down that nothing a stranger can
// compute is ever accepted as the order's redeem code: fulfilment creates
// that code as an ordinary unused balance code, and the public redeem
// endpoint would hand it to whoever sends it first.

type cryptoDepositHostFixture struct {
	host     cryptoDepositOrders
	client   *dbent.Client
	redeem   *paymentFulfillmentRedeemRepo
	userID   int64
	credited *float64
}

func newCryptoDepositHostFixture(t *testing.T) cryptoDepositHostFixture {
	t.Helper()
	ctx := context.Background()
	client := newPaymentConfigServiceTestClient(t)
	ensurePaymentAuditOrderActionUniqueIndex(t, ctx, client)
	user, err := client.User.Create().
		SetEmail("usdt-host@example.com").
		SetPasswordHash("hash").
		SetUsername("usdt-host-user").
		Save(ctx)
	require.NoError(t, err)

	credited := new(float64)
	userRepo := &mockUserRepo{getByIDUser: &User{ID: user.ID, Balance: 0}}
	userRepo.updateBalanceFn = func(_ context.Context, id int64, amount float64) error {
		require.Equal(t, user.ID, id)
		*credited += amount
		return nil
	}
	redeemRepo := &paymentFulfillmentRedeemRepo{}
	redeemService := NewRedeemService(redeemRepo, userRepo, nil, &paymentFulfillmentRedeemCacheStub{}, nil, client, nil, nil)
	payments := &PaymentService{entClient: client, redeemService: redeemService, userRepo: userRepo}
	return cryptoDepositHostFixture{
		host:   cryptoDepositOrders{ent: client, payments: payments},
		client: client, redeem: redeemRepo, userID: user.ID, credited: credited,
	}
}

func cryptoDepositTestRequest(userID int64, outTradeNo string) cryptodeposit.CreditRequest {
	return cryptodeposit.CreditRequest{
		UserID: userID, OutTradeNo: outTradeNo,
		CreditAmount: decimal.RequireFromString("66.5"), PaidAmount: decimal.RequireFromString("10"),
		TxHash: "0x60ebbba400bd7677a02f40db2f664f5f995fecaf0b43680755a25df84cd6e35d",
		PaidAt: time.Now(), Snapshot: map[string]any{"currency": "USD"},
	}
}

func TestCreditDepositUsesARandomRedeemCodeAndCreditsOnce(t *testing.T) {
	ctx := context.Background()
	f := newCryptoDepositHostFixture(t)
	const first = "CD0123456789abcdef0123456789abcdef012345"
	const second = "CDfedcba9876543210fedcba9876543210fedcba"

	res, err := f.host.CreditDeposit(ctx, cryptoDepositTestRequest(f.userID, first))
	require.NoError(t, err)
	require.Equal(t, "66.5", res.CreditAmount.String())
	require.InDelta(t, 66.5, *f.credited, 1e-9)

	order, err := f.client.PaymentOrder.Get(ctx, res.OrderID)
	require.NoError(t, err)
	require.Equal(t, OrderStatusCompleted, order.Status)
	require.Equal(t, CryptoDepositPaymentType, order.PaymentType)
	require.True(t, validCryptoDepositRechargeCode(order.RechargeCode), "code %q", order.RechargeCode)
	require.LessOrEqual(t, len(order.RechargeCode), 32, "must fit redeem_codes.code")
	// Nothing of the public order number may show up in the code.
	require.NotContains(t, order.RechargeCode, first[2:14])
	used := f.redeem.codesByCode[order.RechargeCode]
	require.NotNil(t, used, "fulfilment must have redeemed the order's own code")
	require.Equal(t, StatusUsed, used.Status)
	require.Equal(t, f.userID, *used.UsedBy)

	// A retry of the same deposit finds the same order and adds nothing.
	again, err := f.host.CreditDeposit(ctx, cryptoDepositTestRequest(f.userID, first))
	require.NoError(t, err)
	require.Equal(t, res.OrderID, again.OrderID)
	require.InDelta(t, 66.5, *f.credited, 1e-9)
	require.Equal(t, 1, f.redeem.createCalls)

	// Another deposit gets another code.
	other, err := f.host.CreditDeposit(ctx, cryptoDepositTestRequest(f.userID, second))
	require.NoError(t, err)
	otherOrder, err := f.client.PaymentOrder.Get(ctx, other.OrderID)
	require.NoError(t, err)
	require.NotEqual(t, order.RechargeCode, otherOrder.RechargeCode)
	require.InDelta(t, 133.0, *f.credited, 1e-9)
}

func TestCreditDepositRefusesAnOrderWhoseCodeCouldBeGuessed(t *testing.T) {
	ctx := context.Background()
	f := newCryptoDepositHostFixture(t)
	const outTradeNo = "CD0123456789abcdef0123456789abcdef012345"

	for name, code := range map[string]string{
		"derived from the order number": "CD-" + outTradeNo[2:26],
		"empty":                         "",
		"another flow's code":           "PAY-17-4242",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := f.client.PaymentOrder.Delete().Where(paymentorder.OutTradeNoEQ(outTradeNo)).Exec(ctx)
			require.NoError(t, err)
			_, err = f.client.PaymentOrder.Create().
				SetUserID(f.userID).SetUserEmail("usdt-host@example.com").SetUserName("usdt-host-user").
				SetAmount(66.5).SetPayAmount(10).SetFeeRate(0).
				SetRechargeCode(code).SetOutTradeNo(outTradeNo).
				SetPaymentType(CryptoDepositPaymentType).SetPaymentTradeNo("0xabc").
				SetOrderType(payment.OrderTypeBalance).SetStatus(OrderStatusPaid).
				SetPaidAt(time.Now()).SetExpiresAt(time.Now()).SetClientIP("").SetSrcHost(cryptoDepositSrcHost).
				Save(ctx)
			require.NoError(t, err)

			_, err = f.host.CreditDeposit(ctx, cryptoDepositTestRequest(f.userID, outTradeNo))
			require.Error(t, err)
			require.Contains(t, err.Error(), "does not match deposit")
			require.Zero(t, *f.credited)
			require.Zero(t, f.redeem.createCalls, "no redeem code may be created for such an order")
		})
	}
}

// Even if such a code became known, the public redeem endpoint must act as
// if it did not exist: it belongs to one user's deposit.
func TestPublicRedeemRefusesDepositCodes(t *testing.T) {
	ctx := context.Background()
	f := newCryptoDepositHostFixture(t)
	code, err := newCryptoDepositRechargeCode()
	require.NoError(t, err)
	f.redeem.codesByCode = map[string]*RedeemCode{
		code: {ID: 9, Code: code, Type: RedeemTypeBalance, Value: 66.5, Status: StatusUnused},
	}
	redeem := f.host.payments.redeemService

	for _, input := range []string{code, " " + code + " "} {
		_, err := redeem.Redeem(ctx, f.userID, input)
		require.ErrorIs(t, err, ErrRedeemCodeNotFound, "input %q", input)
	}
	require.Equal(t, StatusUnused, f.redeem.codesByCode[code].Status)
	require.Zero(t, *f.credited)

	// Fulfilment, which owns the code, can still use it.
	_, err = redeem.redeemForPaymentFulfillment(ctx, f.userID, code)
	require.NoError(t, err)
	require.InDelta(t, 66.5, *f.credited, 1e-9)

	// Codes that only look similar are ordinary codes.
	for _, other := range []string{"CD-SUMMER-2026", "CD-" + strings.Repeat("A", 28), "cd-" + code[3:]} {
		require.False(t, validCryptoDepositRechargeCode(other), other)
	}
}

func TestCryptoDepositRechargeCodesDoNotRepeat(t *testing.T) {
	seen := map[string]bool{}
	for range 2000 {
		code, err := newCryptoDepositRechargeCode()
		require.NoError(t, err)
		require.True(t, validCryptoDepositRechargeCode(code))
		require.True(t, strings.HasPrefix(code, "CD-"))
		require.False(t, seen[code], "repeated code %s", code)
		seen[code] = true
	}
}
