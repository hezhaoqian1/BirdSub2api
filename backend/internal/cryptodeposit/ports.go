package cryptodeposit

import (
	"context"
	"math/big"
	"time"

	"github.com/shopspring/decimal"
)

// The host application implements these small ports (see
// internal/service/crypto_deposit_host.go).

// SettingStore reads and writes rows of the settings table. GetValue returns
// an empty string for a key that does not exist.
type SettingStore interface {
	GetValue(ctx context.Context, key string) (string, error)
	Set(ctx context.Context, key, value string) error
}

// LeaderLock lets exactly one instance run the scanner and the sweeper. With
// several replicas, two sweepers would race on the operator's nonce.
type LeaderLock interface {
	// TryLead returns ok=true and a release function when this instance may
	// run now.
	TryLead(ctx context.Context, key string, ttl time.Duration) (release func(), ok bool)
}

// Alert is one operations message for the team's chat.
type Alert struct {
	Critical  bool
	DedupeKey string // the same key is delivered once
	Title     string
	Lines     []string
}

// Alerter delivers operations messages. It must not block for long.
type Alerter interface {
	Alert(ctx context.Context, a Alert)
}

// CreditRequest asks the host to add balance for one confirmed deposit.
type CreditRequest struct {
	UserID int64
	// OutTradeNo is derived from (chain, tx, log index), so retrying the same
	// deposit always names the same order. It is not a secret: everything it
	// is made of is public. The order's redeem code is therefore NOT part of
	// this request; the host generates a random one and keeps it on the order.
	OutTradeNo string
	// CreditAmount is the balance to add; PaidAmount is the stablecoin
	// received. Both are rounded to 2 decimals, like every other order.
	CreditAmount decimal.Decimal
	PaidAmount   decimal.Decimal
	TxHash       string
	PaidAt       time.Time
	// Snapshot is stored with the order for audits.
	Snapshot map[string]any
}

// OrderHost turns a deposit into a paid balance order and fulfils it through
// the same path as every other recharge. It must be idempotent on OutTradeNo:
// called twice, it credits once.
type OrderHost interface {
	CreditDeposit(ctx context.Context, req CreditRequest) (CreditResult, error)
}

// CreditResult reports the order that carries a deposit's credit.
// CreditAmount is what that order actually credited: when an earlier attempt
// already created the order, it is the earlier amount, not the requested one.
type CreditResult struct {
	OrderID      int64
	CreditAmount decimal.Decimal
}

// ---------------------------------------------------------------------------
// Persistence
// ---------------------------------------------------------------------------

// Deposit statuses.
const (
	// StatusConfirming: seen on-chain, waiting for enough confirmations.
	StatusConfirming = "confirming"
	// StatusCredited: balance added.
	StatusCredited = "credited"
	// StatusBelowMin: confirmed but smaller than the minimum deposit; not
	// credited. The money is still forwarded once the address holds enough.
	StatusBelowMin = "below_min"
	// StatusDropped: the transaction disappeared from the chain (reorg) or
	// failed. Nothing was credited.
	StatusDropped = "dropped"
)

// Sweep statuses.
const (
	SweepSent      = "sent"
	SweepConfirmed = "confirmed"
	SweepFailed    = "failed"
)

// AddressRow is one user's deposit address.
type AddressRow struct {
	ID           int64
	UserID       int64
	Index        uint64
	Address      Address
	Hub          Address
	InitCodeHash Hash
	CreatedAt    time.Time
}

// genuine reports whether the stored address is the one its own hub, code
// hash and index lead to. An edited row fails this: nobody can pick an
// address first and then find an index that yields it.
func (r AddressRow) genuine() bool {
	return r.Address == DepositAddress(r.Hub, r.InitCodeHash, r.Index)
}

// Deposit is one stablecoin transfer into a deposit address.
type Deposit struct {
	ID             int64
	Chain          string
	TxHash         Hash
	LogIndex       int
	BlockNumber    uint64
	BlockHash      Hash
	TokenSymbol    string
	TokenContract  Address
	From           Address
	To             Address
	UserID         int64
	AmountRaw      *big.Int
	Amount         decimal.Decimal
	Status         string
	CreditRate     decimal.NullDecimal
	CreditAmount   decimal.NullDecimal
	PaymentOrderID *int64
	Swept          bool
	SweepID        *int64
	FailCount      int
	LastError      string
	DetectedAt     time.Time
	CreditedAt     *time.Time
}

// Sweep is one forwarding transaction.
type Sweep struct {
	ID            int64
	Chain         string
	Address       Address
	Index         uint64
	TokenSymbol   string
	TokenContract Address
	Amount        decimal.Decimal
	Hub           Address
	Operator      Address
	Nonce         uint64
	GasLimit      uint64
	GasPrice      *big.Int
	TxHash        Hash
	RawTx         string
	Status        string
	FeeNative     decimal.NullDecimal
	Error         string
	CreatedAt     time.Time
	UpdatedAt     time.Time
	ConfirmedAt   *time.Time
}

// SweepCandidate is a deposit address that holds credited money not yet
// forwarded.
type SweepCandidate struct {
	Address       Address
	Index         uint64
	Hub           Address
	TokenSymbol   string
	TokenContract Address
	Pending       decimal.Decimal // sum of credited, unswept deposits
	BackingOff    bool            // the last attempt failed a short while ago: not yet
}

// ChainState is the scanner's shared view of one chain. It lives in the
// database so that every instance, not only the leader, can show progress.
type ChainState struct {
	Chain  string
	Cursor uint64 // last block scanned
	Head   uint64 // chain head at the last scan
	Second uint64 // last block read a second time (see secondLook)
	// RescanFrom..RescanTo is the block range an admin asked to be read
	// again, as far as it is still to do. RescanTo is zero when there is none.
	RescanFrom      uint64
	RescanTo        uint64
	HubStatus       string // JSON of HubStatus
	OperatorBalance decimal.NullDecimal
	HeadMovedAt     time.Time // last time a scan saw a higher head than before
	UpdatedAt       time.Time
}

// DepositFilter narrows the admin deposit list.
type DepositFilter struct {
	Status string
	Chain  string
	UserID int64
	Search string // tx hash, address or user email fragment
}

// AdminDeposit is a deposit row joined with its user for the admin list.
type AdminDeposit struct {
	Deposit
	UserEmail string
}

// AdminAddress is an address row joined with its user and totals.
type AdminAddress struct {
	AddressRow
	UserEmail     string
	DepositCount  int
	TotalCredited decimal.Decimal
	Unswept       decimal.Decimal
}

// Stats are the totals shown on the admin page.
type Stats struct {
	AddressCount    int
	DepositCount    int
	TotalAmount     decimal.Decimal // stablecoin received and credited
	TotalCredit     decimal.Decimal // balance credited
	TodayAmount     decimal.Decimal
	TodayCount      int
	ConfirmingCount int
	UnsweptAmount   decimal.Decimal
	SweptAmount     decimal.Decimal
	SweepFees       decimal.Decimal
}

// Store is the persistence port. PGStore is the production implementation.
type Store interface {
	// Addresses
	AddressOfUser(ctx context.Context, userID int64, hub Address) (*AddressRow, error)
	AllocateAddress(ctx context.Context, userID int64, hub Address, initCodeHash Hash, derive func(index uint64) Address) (*AddressRow, error)
	AddressesAfter(ctx context.Context, afterID int64, limit int) ([]AddressRow, error)
	CountAddressesSince(ctx context.Context, since time.Time) (int, error)
	FindAddress(ctx context.Context, addr Address) (*AddressRow, error)
	PageAddresses(ctx context.Context, search string, page, pageSize int) ([]AdminAddress, int, error)

	// Deposits
	UpsertDeposit(ctx context.Context, d Deposit) (inserted bool, err error)
	// DepositsToConfirm lists confirming deposits in blocks up to upToBlock in
	// the order they are to be checked. Users take turns, and what has failed
	// before comes after what has not, so nobody can hold up the others with
	// many deposits or with ones that can never be confirmed.
	DepositsToConfirm(ctx context.Context, chain string, upToBlock uint64, limit int) ([]Deposit, error)
	// MarkDepositCredited closes the row of d, if it still describes the
	// transfer that was verified and paid.
	MarkDepositCredited(ctx context.Context, d Deposit, orderID int64, rate, creditAmount decimal.Decimal) error
	// MarkDepositStatus closes the row of d without crediting it, if it still
	// describes the transfer that was checked.
	MarkDepositStatus(ctx context.Context, d Deposit, status, note string) error
	NoteDepositFailure(ctx context.Context, id int64, note string) error
	// CloseBelowMinimum marks every confirming deposit smaller than min, in
	// blocks up to upToBlock, as below the minimum.
	CloseBelowMinimum(ctx context.Context, chain string, min decimal.Decimal, upToBlock uint64, note string) (int, error)
	// CreditedInAnotherBlock reports whether a transfer of this transaction
	// was credited from a block other than the given one.
	CreditedInAnotherBlock(ctx context.Context, chain string, txHash, blockHash Hash) (bool, error)
	UserDeposits(ctx context.Context, userID int64, limit int) ([]Deposit, error)
	PageDeposits(ctx context.Context, f DepositFilter, page, pageSize int) ([]AdminDeposit, int, error)
	Stats(ctx context.Context, dayStart time.Time) (Stats, error)

	// Sweeps
	InflightSweep(ctx context.Context, chain string) (*Sweep, error)
	InsertSweep(ctx context.Context, s Sweep) (int64, error)
	FinishSweep(ctx context.Context, id int64, status string, amount decimal.Decimal, fee decimal.NullDecimal, note string) error
	TouchSweep(ctx context.Context, id int64, note string) error
	// SweepCandidates lists addresses holding credited deposits, the largest
	// first and those that are backing off last. An address backs off after a
	// failure later than failedSince, or after a broadcast that every node
	// refused (note starts with sweepRefusedNote) later than refusedSince.
	SweepCandidates(ctx context.Context, chain string, hub Address, failedSince, refusedSince time.Time, limit int) ([]SweepCandidate, error)
	// MarkDepositsSwept marks the deposits mined before beforeBlock as
	// forwarded. One in that very block may have come after the sweep.
	MarkDepositsSwept(ctx context.Context, chain string, addr, token Address, beforeBlock uint64, sweepID int64) error
	CountSweepsSince(ctx context.Context, chain string, since time.Time) (int, error)
	PageSweeps(ctx context.Context, page, pageSize int) ([]Sweep, int, error)

	// Chain state
	ChainState(ctx context.Context, chain string) (*ChainState, error)
	SaveScanProgress(ctx context.Context, chain string, cursor, head uint64) error
	// SaveSecondLook moves the position of the second look, provided it is
	// still where the caller found it.
	SaveSecondLook(ctx context.Context, chain string, from, to uint64) error
	SaveHubStatus(ctx context.Context, chain, hubStatusJSON string, operatorBalance decimal.NullDecimal) error
	// RequestRescan queues blocks [from, to] to be read again, merging with a
	// range that is still to do. AdvanceRescan records that everything below
	// `next` is done, provided the range still starts at `from`; it reports
	// false when someone changed the range in between. ClearRescan drops it.
	RequestRescan(ctx context.Context, chain string, from, to uint64) error
	AdvanceRescan(ctx context.Context, chain string, from, next uint64) (moved bool, err error)
	ClearRescan(ctx context.Context, chain string) error
}
