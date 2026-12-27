package cryptodeposit

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"time"

	"github.com/shopspring/decimal"
)

// PGStore implements Store on PostgreSQL (migration 263_crypto_deposit.sql).
type PGStore struct {
	db *sql.DB
}

// NewPGStore wraps a database handle.
func NewPGStore(db *sql.DB) *PGStore { return &PGStore{db: db} }

var _ Store = (*PGStore)(nil)

// ---------------------------------------------------------------------------
// Addresses
// ---------------------------------------------------------------------------

const addressColumns = `id, user_id, derivation_index, address, hub, init_code_hash, created_at`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanAddress(row rowScanner) (*AddressRow, error) {
	var (
		a                       AddressRow
		index                   int64
		addr, hub, initCodeHash string
	)
	if err := row.Scan(&a.ID, &a.UserID, &index, &addr, &hub, &initCodeHash, &a.CreatedAt); err != nil {
		return nil, err
	}
	var err error
	if index < 0 {
		return nil, fmt.Errorf("negative derivation index %d", index)
	}
	a.Index = uint64(index)
	if a.Address, err = ParseAddress(addr); err != nil {
		return nil, err
	}
	if a.Hub, err = ParseAddress(hub); err != nil {
		return nil, err
	}
	if a.InitCodeHash, err = ParseHash(initCodeHash); err != nil {
		return nil, err
	}
	return &a, nil
}

// AddressOfUser returns the user's address under one hub, or nil.
func (s *PGStore) AddressOfUser(ctx context.Context, userID int64, hub Address) (*AddressRow, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+addressColumns+` FROM crypto_deposit_addresses WHERE user_id = $1 AND hub = $2`,
		userID, hub.Lower())
	a, err := scanAddress(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return a, err
}

// AllocateAddress returns the user's address under the hub, creating it from
// the next derivation index when there is none. Concurrent calls for the same
// user converge on one row.
func (s *PGStore) AllocateAddress(ctx context.Context, userID int64, hub Address, initCodeHash Hash, derive func(uint64) Address) (*AddressRow, error) {
	if existing, err := s.AddressOfUser(ctx, userID, hub); err != nil || existing != nil {
		return existing, err
	}
	var index int64
	if err := s.db.QueryRowContext(ctx, `SELECT nextval('crypto_deposit_index_seq')`).Scan(&index); err != nil {
		return nil, fmt.Errorf("next deposit index: %w", err)
	}
	if index <= 0 {
		return nil, fmt.Errorf("unexpected deposit index %d", index)
	}
	addr := derive(uint64(index))
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO crypto_deposit_addresses (user_id, derivation_index, address, hub, init_code_hash)
		 VALUES ($1, $2, $3, $4, $5) ON CONFLICT (user_id, hub) DO NOTHING`,
		userID, index, addr.Lower(), hub.Lower(), initCodeHash.Hex())
	if err != nil {
		return nil, fmt.Errorf("insert deposit address: %w", err)
	}
	row, err := s.AddressOfUser(ctx, userID, hub)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, errors.New("deposit address was not created")
	}
	return row, nil
}

// CountAddressesSince counts the addresses issued since a point in time.
func (s *PGStore) CountAddressesSince(ctx context.Context, since time.Time) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM crypto_deposit_addresses WHERE created_at >= $1`, since).Scan(&n)
	return n, err
}

// AddressesAfter pages through every address in id order (the scanner's
// watch list).
func (s *PGStore) AddressesAfter(ctx context.Context, afterID int64, limit int) ([]AddressRow, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+addressColumns+` FROM crypto_deposit_addresses WHERE id > $1 ORDER BY id LIMIT $2`,
		afterID, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []AddressRow
	for rows.Next() {
		a, err := scanAddress(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *a)
	}
	return out, rows.Err()
}

// FindAddress looks a deposit address up, or returns nil.
func (s *PGStore) FindAddress(ctx context.Context, addr Address) (*AddressRow, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+addressColumns+` FROM crypto_deposit_addresses WHERE address = $1`, addr.Lower())
	a, err := scanAddress(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return a, err
}

func likePattern(s string) string {
	s = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(strings.ToLower(strings.TrimSpace(s)))
	return "%" + s + "%"
}

func pageBounds(page, pageSize int) (limit, offset int) {
	if pageSize <= 0 || pageSize > 200 {
		pageSize = 20
	}
	if page <= 0 {
		page = 1
	}
	return pageSize, (page - 1) * pageSize
}

// PageAddresses lists addresses with their owner and totals for the admin page.
func (s *PGStore) PageAddresses(ctx context.Context, search string, page, pageSize int) ([]AdminAddress, int, error) {
	limit, offset := pageBounds(page, pageSize)
	where, args := "", []any{}
	if term := strings.TrimSpace(search); term != "" {
		// A short number is a user id; anything else is a piece of an
		// address or of an e-mail.
		if id, err := strconv.ParseInt(term, 10, 64); err == nil && id > 0 && len(term) <= 12 {
			args = append(args, id)
			where = ` WHERE a.user_id = $1`
		} else {
			args = append(args, likePattern(term))
			where = ` WHERE a.address LIKE $1 OR LOWER(COALESCE(u.email, '')) LIKE $1`
		}
	}
	var total int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM crypto_deposit_addresses a LEFT JOIN users u ON u.id = a.user_id`+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	args = append(args, limit, offset)
	rows, err := s.db.QueryContext(ctx, `
		SELECT a.id, a.user_id, a.derivation_index, a.address, a.hub, a.init_code_hash, a.created_at,
		       COALESCE(u.email, ''),
		       COALESCE(d.cnt, 0), COALESCE(d.credited, 0), COALESCE(d.unswept, 0)
		  FROM crypto_deposit_addresses a
		  LEFT JOIN users u ON u.id = a.user_id
		  LEFT JOIN (
		        SELECT to_address,
		               COUNT(*) FILTER (WHERE status = 'credited') AS cnt,
		               SUM(amount) FILTER (WHERE status = 'credited') AS credited,
		               SUM(amount) FILTER (WHERE status IN ('credited', 'below_min') AND NOT swept) AS unswept
		          FROM crypto_deposits GROUP BY to_address
		  ) d ON d.to_address = a.address`+where+`
		 ORDER BY a.id DESC LIMIT $`+strconv.Itoa(len(args)-1)+` OFFSET $`+strconv.Itoa(len(args)), args...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	var out []AdminAddress
	for rows.Next() {
		var (
			item                    AdminAddress
			index                   int64
			addr, hub, initCodeHash string
			credited, unswept       string
		)
		if err := rows.Scan(&item.ID, &item.UserID, &index, &addr, &hub, &initCodeHash, &item.CreatedAt,
			&item.UserEmail, &item.DepositCount, &credited, &unswept); err != nil {
			return nil, 0, err
		}
		item.Index = uint64(index)
		if item.Address, err = ParseAddress(addr); err != nil {
			return nil, 0, err
		}
		if item.Hub, err = ParseAddress(hub); err != nil {
			return nil, 0, err
		}
		if item.InitCodeHash, err = ParseHash(initCodeHash); err != nil {
			return nil, 0, err
		}
		if item.TotalCredited, err = decimal.NewFromString(credited); err != nil {
			return nil, 0, err
		}
		if item.Unswept, err = decimal.NewFromString(unswept); err != nil {
			return nil, 0, err
		}
		out = append(out, item)
	}
	return out, total, rows.Err()
}

// ---------------------------------------------------------------------------
// Deposits
// ---------------------------------------------------------------------------

const depositColumns = `d.id, d.chain, d.tx_hash, d.log_index, d.block_number, d.block_hash, d.token_symbol,
	d.token_contract, d.from_address, d.to_address, d.user_id, d.amount_raw::text, d.amount::text, d.status,
	d.credit_rate::text, d.credit_amount::text, d.payment_order_id, d.swept, d.sweep_id, d.fail_count,
	d.last_error, d.detected_at, d.credited_at`

func scanDeposit(row rowScanner, extra ...any) (*Deposit, error) {
	var (
		d                                  Deposit
		txHash, blockHash, token, from, to string
		amountRaw, amount                  string
		rate, credit                       sql.NullString
		orderID, sweepID                   sql.NullInt64
		blockNumber                        int64
		creditedAt                         sql.NullTime
	)
	dest := []any{&d.ID, &d.Chain, &txHash, &d.LogIndex, &blockNumber, &blockHash, &d.TokenSymbol,
		&token, &from, &to, &d.UserID, &amountRaw, &amount, &d.Status,
		&rate, &credit, &orderID, &d.Swept, &sweepID, &d.FailCount,
		&d.LastError, &d.DetectedAt, &creditedAt}
	if err := row.Scan(append(dest, extra...)...); err != nil {
		return nil, err
	}
	var err error
	if d.TxHash, err = ParseHash(txHash); err != nil {
		return nil, err
	}
	if d.BlockHash, err = ParseHash(blockHash); err != nil {
		return nil, err
	}
	if d.TokenContract, err = ParseAddress(token); err != nil {
		return nil, err
	}
	if d.From, err = ParseAddress(from); err != nil {
		return nil, err
	}
	if d.To, err = ParseAddress(to); err != nil {
		return nil, err
	}
	if blockNumber < 0 {
		return nil, errors.New("negative block number")
	}
	d.BlockNumber = uint64(blockNumber)
	raw, ok := new(big.Int).SetString(amountRaw, 10)
	if !ok {
		return nil, fmt.Errorf("bad amount_raw %q", amountRaw)
	}
	d.AmountRaw = raw
	if d.Amount, err = decimal.NewFromString(amount); err != nil {
		return nil, err
	}
	if rate.Valid {
		v, err := decimal.NewFromString(rate.String)
		if err != nil {
			return nil, err
		}
		d.CreditRate = decimal.NullDecimal{Decimal: v, Valid: true}
	}
	if credit.Valid {
		v, err := decimal.NewFromString(credit.String)
		if err != nil {
			return nil, err
		}
		d.CreditAmount = decimal.NullDecimal{Decimal: v, Valid: true}
	}
	if orderID.Valid {
		d.PaymentOrderID = &orderID.Int64
	}
	if sweepID.Valid {
		d.SweepID = &sweepID.Int64
	}
	if creditedAt.Valid {
		d.CreditedAt = &creditedAt.Time
	}
	return &d, nil
}

// UpsertDeposit records a transfer the first time it is seen. Seeing it again
// refreshes the row, and brings one that had been dropped by a reorg back to
// 'confirming'. A row may also turn out to describe the transfer wrongly,
// because the node that reported it first did: the later report replaces it,
// and starts its confirmation afresh. A credited row is never touched.
func (s *PGStore) UpsertDeposit(ctx context.Context, d Deposit) (bool, error) {
	if d.AmountRaw == nil || d.AmountRaw.Sign() <= 0 {
		return false, errors.New("deposit amount must be positive")
	}
	var inserted bool
	err := s.db.QueryRowContext(ctx, `
		INSERT INTO crypto_deposits (chain, tx_hash, log_index, block_number, block_hash, token_symbol,
		        token_contract, from_address, to_address, user_id, amount_raw, amount, status)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, 'confirming')
		ON CONFLICT (chain, tx_hash, log_index) DO UPDATE
		   SET block_number   = EXCLUDED.block_number,
		       block_hash     = EXCLUDED.block_hash,
		       token_symbol   = EXCLUDED.token_symbol,
		       token_contract = EXCLUDED.token_contract,
		       from_address   = EXCLUDED.from_address,
		       to_address     = EXCLUDED.to_address,
		       user_id        = EXCLUDED.user_id,
		       amount_raw     = EXCLUDED.amount_raw,
		       amount         = EXCLUDED.amount,
		       status         = 'confirming',
		       fail_count     = CASE WHEN `+sameDeposit+` THEN crypto_deposits.fail_count ELSE 0 END,
		       detected_at    = CASE WHEN `+sameDeposit+` THEN crypto_deposits.detected_at ELSE NOW() END,
		       last_error     = '',
		       updated_at     = NOW()
		 WHERE crypto_deposits.status IN ('confirming', 'dropped')
		    OR (crypto_deposits.status = 'below_min' AND crypto_deposits.amount_raw <> EXCLUDED.amount_raw)
		RETURNING (xmax = 0)`,
		d.Chain, d.TxHash.Hex(), d.LogIndex, int64(d.BlockNumber), d.BlockHash.Hex(), d.TokenSymbol,
		d.TokenContract.Lower(), d.From.Lower(), d.To.Lower(), d.UserID, d.AmountRaw.String(), d.Amount.String(),
	).Scan(&inserted)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil // already final; nothing to do
	}
	return inserted, err
}

// sameDeposit is true for a confirming row that describes the transfer the way
// the new report does.
const sameDeposit = `crypto_deposits.status = 'confirming'
		            AND crypto_deposits.token_contract = EXCLUDED.token_contract
		            AND crypto_deposits.from_address = EXCLUDED.from_address
		            AND crypto_deposits.to_address = EXCLUDED.to_address
		            AND crypto_deposits.amount_raw = EXCLUDED.amount_raw`

// CloseBelowMinimum closes confirming deposits that are too small to credit.
func (s *PGStore) CloseBelowMinimum(ctx context.Context, chain string, min decimal.Decimal, upToBlock uint64, note string) (int, error) {
	res, err := s.db.ExecContext(ctx, `
		UPDATE crypto_deposits SET status = 'below_min', last_error = $4, updated_at = NOW()
		 WHERE chain = $1 AND status = 'confirming' AND amount < $2 AND block_number <= $3`,
		chain, min.String(), int64(upToBlock), note)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// CreditedInAnotherBlock reports whether a transfer of this transaction was
// credited from a block other than the given one.
func (s *PGStore) CreditedInAnotherBlock(ctx context.Context, chain string, txHash, blockHash Hash) (bool, error) {
	var found bool
	err := s.db.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM crypto_deposits
		                WHERE chain = $1 AND tx_hash = $2 AND status = 'credited' AND block_hash <> $3)`,
		chain, txHash.Hex(), blockHash.Hex()).Scan(&found)
	return found, err
}

// DepositsToConfirm lists the confirming deposits that are deep enough, in the
// order they are to be checked: see Store.
func (s *PGStore) DepositsToConfirm(ctx context.Context, chain string, upToBlock uint64, limit int) ([]Deposit, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+depositColumns+` FROM crypto_deposits d
		 WHERE d.chain = $1 AND d.status = 'confirming' AND d.block_number <= $2
		   AND (d.fail_count < $3 OR d.updated_at < NOW() - $4 * INTERVAL '1 second')
		 ORDER BY ROW_NUMBER() OVER (PARTITION BY d.user_id ORDER BY d.fail_count, d.id), d.fail_count, d.id
		 LIMIT $5`,
		chain, int64(upToBlock), confirmTries, int(confirmPause.Seconds()), limit)
	if err != nil {
		return nil, err
	}
	return collectDeposits(rows)
}

func collectDeposits(rows *sql.Rows) ([]Deposit, error) {
	defer func() { _ = rows.Close() }()
	var out []Deposit
	for rows.Next() {
		d, err := scanDeposit(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *d)
	}
	return out, rows.Err()
}

// MarkDepositCredited closes a deposit after the balance was added.
func (s *PGStore) MarkDepositCredited(ctx context.Context, d Deposit, orderID int64, rate, creditAmount decimal.Decimal) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE crypto_deposits
		   SET status = 'credited', payment_order_id = $2, credit_rate = $3, credit_amount = $4,
		       credited_at = COALESCE(credited_at, NOW()), last_error = '', updated_at = NOW()
		 WHERE id = $1 AND status IN ('confirming', 'credited')
		   AND token_contract = $5 AND to_address = $6 AND amount_raw = $7`,
		d.ID, orderID, rate.String(), creditAmount.String(), d.TokenContract.Lower(), d.To.Lower(), d.AmountRaw.String())
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return errors.Join(errDepositChanged, err)
	}
	return nil
}

// MarkDepositStatus moves a confirming deposit to below_min or dropped.
func (s *PGStore) MarkDepositStatus(ctx context.Context, d Deposit, status, note string) error {
	if status != StatusBelowMin && status != StatusDropped {
		return fmt.Errorf("refusing to set deposit status %q", status)
	}
	_, err := s.db.ExecContext(ctx, `
		UPDATE crypto_deposits SET status = $2, last_error = $3, updated_at = NOW()
		 WHERE id = $1 AND status = 'confirming'
		   AND token_contract = $4 AND to_address = $5 AND amount_raw = $6 AND block_hash = $7`,
		d.ID, status, truncate(note, 500), d.TokenContract.Lower(), d.To.Lower(), d.AmountRaw.String(), d.BlockHash.Hex())
	return err
}

// NoteDepositFailure records why a deposit could not be confirmed yet.
func (s *PGStore) NoteDepositFailure(ctx context.Context, id int64, note string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE crypto_deposits SET fail_count = fail_count + 1, last_error = $2, updated_at = NOW()
		 WHERE id = $1 AND status = 'confirming'`, id, truncate(note, 500))
	return err
}

// UserDeposits lists a user's most recent deposits.
func (s *PGStore) UserDeposits(ctx context.Context, userID int64, limit int) ([]Deposit, error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+depositColumns+` FROM crypto_deposits d WHERE d.user_id = $1 ORDER BY d.id DESC LIMIT $2`,
		userID, limit)
	if err != nil {
		return nil, err
	}
	return collectDeposits(rows)
}

// PageDeposits lists deposits for the admin page.
func (s *PGStore) PageDeposits(ctx context.Context, f DepositFilter, page, pageSize int) ([]AdminDeposit, int, error) {
	limit, offset := pageBounds(page, pageSize)
	var (
		conds []string
		args  []any
	)
	add := func(cond string, v any) {
		args = append(args, v)
		conds = append(conds, strings.ReplaceAll(cond, "?", "$"+strconv.Itoa(len(args))))
	}
	if f.Status != "" {
		add("d.status = ?", f.Status)
	}
	if f.Chain != "" {
		add("d.chain = ?", f.Chain)
	}
	if f.UserID > 0 {
		add("d.user_id = ?", f.UserID)
	}
	if strings.TrimSpace(f.Search) != "" {
		add("(d.tx_hash LIKE ? OR d.to_address LIKE ? OR d.from_address LIKE ? OR LOWER(COALESCE(u.email, '')) LIKE ?)", likePattern(f.Search))
	}
	where := ""
	if len(conds) > 0 {
		where = " WHERE " + strings.Join(conds, " AND ")
	}
	from := ` FROM crypto_deposits d LEFT JOIN users u ON u.id = d.user_id`
	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*)`+from+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	args = append(args, limit, offset)
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+depositColumns+`, COALESCE(u.email, '')`+from+where+
			` ORDER BY d.id DESC LIMIT $`+strconv.Itoa(len(args)-1)+` OFFSET $`+strconv.Itoa(len(args)), args...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	var out []AdminDeposit
	for rows.Next() {
		var email string
		d, err := scanDeposit(rows, &email)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, AdminDeposit{Deposit: *d, UserEmail: email})
	}
	return out, total, rows.Err()
}

// Stats returns the totals for the admin page. dayStart is the start of
// "today" in the operator's time zone.
func (s *PGStore) Stats(ctx context.Context, dayStart time.Time) (Stats, error) {
	var (
		st                                         Stats
		total, credit, today, unswept, swept, fees string
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT (SELECT COUNT(*) FROM crypto_deposit_addresses),
		       COUNT(*) FILTER (WHERE status = 'credited'),
		       COALESCE(SUM(amount) FILTER (WHERE status = 'credited'), 0)::text,
		       COALESCE(SUM(credit_amount) FILTER (WHERE status = 'credited'), 0)::text,
		       COALESCE(SUM(amount) FILTER (WHERE status = 'credited' AND credited_at >= $1), 0)::text,
		       COUNT(*) FILTER (WHERE status = 'credited' AND credited_at >= $1),
		       COUNT(*) FILTER (WHERE status = 'confirming'),
		       COALESCE(SUM(amount) FILTER (WHERE status IN ('credited', 'below_min') AND NOT swept), 0)::text,
		       COALESCE(SUM(amount) FILTER (WHERE status IN ('credited', 'below_min') AND swept), 0)::text,
		       (SELECT COALESCE(SUM(fee_native), 0)::text FROM crypto_sweeps WHERE status IN ('confirmed', 'failed'))
		  FROM crypto_deposits`, dayStart).Scan(
		&st.AddressCount, &st.DepositCount, &total, &credit, &today, &st.TodayCount,
		&st.ConfirmingCount, &unswept, &swept, &fees)
	if err != nil {
		return st, err
	}
	for _, pair := range []struct {
		dst *decimal.Decimal
		src string
	}{{&st.TotalAmount, total}, {&st.TotalCredit, credit}, {&st.TodayAmount, today},
		{&st.UnsweptAmount, unswept}, {&st.SweptAmount, swept}, {&st.SweepFees, fees}} {
		v, err := decimal.NewFromString(pair.src)
		if err != nil {
			return st, err
		}
		*pair.dst = v
	}
	return st, nil
}

// ---------------------------------------------------------------------------
// Sweeps
// ---------------------------------------------------------------------------

const sweepColumns = `id, chain, address, derivation_index, token_symbol, token_contract, amount::text, hub,
	operator, nonce, gas_limit, gas_price::text, tx_hash, raw_tx, status, fee_native::text, error,
	created_at, updated_at, confirmed_at`

func scanSweep(row rowScanner) (*Sweep, error) {
	var (
		sw                               Sweep
		addr, token, hub, operator, hash string
		amount, gasPrice                 string
		fee                              sql.NullString
		index, nonce, gasLimit           int64
		confirmedAt                      sql.NullTime
	)
	if err := row.Scan(&sw.ID, &sw.Chain, &addr, &index, &sw.TokenSymbol, &token, &amount, &hub,
		&operator, &nonce, &gasLimit, &gasPrice, &hash, &sw.RawTx, &sw.Status, &fee, &sw.Error,
		&sw.CreatedAt, &sw.UpdatedAt, &confirmedAt); err != nil {
		return nil, err
	}
	var err error
	if sw.Address, err = ParseAddress(addr); err != nil {
		return nil, err
	}
	if sw.TokenContract, err = ParseAddress(token); err != nil {
		return nil, err
	}
	if sw.Hub, err = ParseAddress(hub); err != nil {
		return nil, err
	}
	if sw.Operator, err = ParseAddress(operator); err != nil {
		return nil, err
	}
	if sw.TxHash, err = ParseHash(hash); err != nil {
		return nil, err
	}
	if index < 0 || nonce < 0 || gasLimit < 0 {
		return nil, errors.New("negative sweep counter")
	}
	sw.Index, sw.Nonce, sw.GasLimit = uint64(index), uint64(nonce), uint64(gasLimit)
	if sw.Amount, err = decimal.NewFromString(amount); err != nil {
		return nil, err
	}
	gp, ok := new(big.Int).SetString(gasPrice, 10)
	if !ok {
		return nil, fmt.Errorf("bad gas_price %q", gasPrice)
	}
	sw.GasPrice = gp
	if fee.Valid {
		v, err := decimal.NewFromString(fee.String)
		if err != nil {
			return nil, err
		}
		sw.FeeNative = decimal.NullDecimal{Decimal: v, Valid: true}
	}
	if confirmedAt.Valid {
		sw.ConfirmedAt = &confirmedAt.Time
	}
	return &sw, nil
}

// InflightSweep returns the chain's one unconfirmed forwarding transaction,
// or nil.
func (s *PGStore) InflightSweep(ctx context.Context, chain string) (*Sweep, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+sweepColumns+` FROM crypto_sweeps WHERE chain = $1 AND status = 'sent' ORDER BY id LIMIT 1`, chain)
	sw, err := scanSweep(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return sw, err
}

// InsertSweep records a signed forwarding transaction before it is broadcast.
// The partial unique index makes a second in-flight row for the chain fail.
func (s *PGStore) InsertSweep(ctx context.Context, sw Sweep) (int64, error) {
	var id int64
	err := s.db.QueryRowContext(ctx, `
		INSERT INTO crypto_sweeps (chain, address, derivation_index, token_symbol, token_contract, amount, hub,
		        operator, nonce, gas_limit, gas_price, tx_hash, raw_tx, status)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, 'sent') RETURNING id`,
		sw.Chain, sw.Address.Lower(), int64(sw.Index), sw.TokenSymbol, sw.TokenContract.Lower(), sw.Amount.String(),
		sw.Hub.Lower(), sw.Operator.Lower(), int64(sw.Nonce), int64(sw.GasLimit), sw.GasPrice.String(),
		sw.TxHash.Hex(), sw.RawTx).Scan(&id)
	return id, err
}

// FinishSweep closes an in-flight forwarding transaction.
func (s *PGStore) FinishSweep(ctx context.Context, id int64, status string, amount decimal.Decimal, fee decimal.NullDecimal, note string) error {
	if status != SweepConfirmed && status != SweepFailed {
		return fmt.Errorf("refusing to set sweep status %q", status)
	}
	var feeArg any
	if fee.Valid {
		feeArg = fee.Decimal.String()
	}
	_, err := s.db.ExecContext(ctx, `
		UPDATE crypto_sweeps
		   SET status = $2, amount = $3, fee_native = $4, error = $5, updated_at = NOW(),
		       confirmed_at = CASE WHEN $6 THEN NOW() ELSE confirmed_at END
		 WHERE id = $1 AND status = 'sent'`,
		id, status, amount.String(), feeArg, truncate(note, 500), status == SweepConfirmed)
	return err
}

// TouchSweep records a note on an in-flight transaction (for example a
// re-broadcast) and refreshes updated_at.
func (s *PGStore) TouchSweep(ctx context.Context, id int64, note string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE crypto_sweeps SET error = $2, updated_at = NOW() WHERE id = $1 AND status = 'sent'`,
		id, truncate(note, 500))
	return err
}

// SweepCandidates lists deposit addresses under the given hub that hold
// confirmed money not yet forwarded, largest first. Addresses whose last
// attempt failed after failedSince are skipped, which is the retry back-off.
func (s *PGStore) SweepCandidates(ctx context.Context, chain string, hub Address, failedSince, refusedSince time.Time, limit int) ([]SweepCandidate, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT c.address, c.derivation_index, c.hub, c.token_symbol, c.token_contract, c.pending::text,
		       EXISTS (
		        SELECT 1 FROM crypto_sweeps f
		         WHERE f.chain = $1 AND f.address = c.address AND f.token_contract = c.token_contract AND f.status = 'failed'
		           AND f.updated_at > CASE WHEN starts_with(f.error, $5) THEN $4::timestamptz ELSE $3::timestamptz END
		       ) AS backing_off
		  FROM (
		        SELECT a.address, a.derivation_index, a.hub, d.token_symbol, d.token_contract, SUM(d.amount) AS pending
		          FROM crypto_deposits d
		          JOIN crypto_deposit_addresses a ON a.address = d.to_address
		         WHERE d.chain = $1 AND NOT d.swept AND d.status IN ('credited', 'below_min') AND a.hub = $2
		         GROUP BY a.address, a.derivation_index, a.hub, d.token_symbol, d.token_contract
		       ) c
		 ORDER BY backing_off, c.pending DESC
		 LIMIT $6`, chain, hub.Lower(), failedSince, refusedSince, sweepRefusedNote, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []SweepCandidate
	for rows.Next() {
		var (
			c              SweepCandidate
			addr, h, token string
			index          int64
			pending        string
		)
		if err := rows.Scan(&addr, &index, &h, &c.TokenSymbol, &token, &pending, &c.BackingOff); err != nil {
			return nil, err
		}
		if c.Address, err = ParseAddress(addr); err != nil {
			return nil, err
		}
		if c.Hub, err = ParseAddress(h); err != nil {
			return nil, err
		}
		if c.TokenContract, err = ParseAddress(token); err != nil {
			return nil, err
		}
		if index < 0 {
			return nil, errors.New("negative derivation index")
		}
		c.Index = uint64(index)
		if c.Pending, err = decimal.NewFromString(pending); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// MarkDepositsSwept flags every confirmed deposit into an address up to a
// block as forwarded. Deposits that arrive after the forwarding transaction
// stay unswept and are picked up by the next one.
func (s *PGStore) MarkDepositsSwept(ctx context.Context, chain string, addr, token Address, beforeBlock uint64, sweepID int64) error {
	var sweepArg any
	if sweepID > 0 {
		sweepArg = sweepID
	}
	_, err := s.db.ExecContext(ctx, `
		UPDATE crypto_deposits SET swept = TRUE, sweep_id = $5, updated_at = NOW()
		 WHERE chain = $1 AND to_address = $2 AND token_contract = $3 AND NOT swept
		   AND status IN ('credited', 'below_min') AND block_number < $4`,
		chain, addr.Lower(), token.Lower(), int64(beforeBlock), sweepArg)
	return err
}

// CountSweepsSince counts forwarding transactions signed since a time. Rows
// that record an attempt refused before signing (empty raw_tx) cost no gas
// and do not count.
func (s *PGStore) CountSweepsSince(ctx context.Context, chain string, since time.Time) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM crypto_sweeps WHERE chain = $1 AND created_at > $2 AND raw_tx <> ''`, chain, since).Scan(&n)
	return n, err
}

// PageSweeps lists forwarding transactions for the admin page.
func (s *PGStore) PageSweeps(ctx context.Context, page, pageSize int) ([]Sweep, int, error) {
	limit, offset := pageBounds(page, pageSize)
	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM crypto_sweeps`).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+sweepColumns+` FROM crypto_sweeps ORDER BY id DESC LIMIT $1 OFFSET $2`, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	var out []Sweep
	for rows.Next() {
		sw, err := scanSweep(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, *sw)
	}
	return out, total, rows.Err()
}

// ---------------------------------------------------------------------------
// Chain state
// ---------------------------------------------------------------------------

// ChainState returns the shared scanner state of a chain, or nil before the
// first scan.
func (s *PGStore) ChainState(ctx context.Context, chain string) (*ChainState, error) {
	var (
		st                   ChainState
		cursor, head, second int64
		rescanFrom, rescanTo int64
		balance              sql.NullString
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT chain, cursor_block, head_block, second_block, rescan_from, rescan_to, hub_status::text, operator_balance::text,
		       head_moved_at, updated_at
		  FROM crypto_chain_state WHERE chain = $1`, chain).Scan(
		&st.Chain, &cursor, &head, &second, &rescanFrom, &rescanTo, &st.HubStatus, &balance,
		&st.HeadMovedAt, &st.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if cursor < 0 || head < 0 || second < 0 || rescanFrom < 0 || rescanTo < 0 {
		return nil, errors.New("negative block number in chain state")
	}
	st.Cursor, st.Head, st.Second = uint64(cursor), uint64(head), uint64(second)
	st.RescanFrom, st.RescanTo = uint64(rescanFrom), uint64(rescanTo)
	if balance.Valid {
		v, err := decimal.NewFromString(balance.String)
		if err != nil {
			return nil, err
		}
		st.OperatorBalance = decimal.NullDecimal{Decimal: v, Valid: true}
	}
	return &st, nil
}

// SaveScanProgress stores how far the scanner got. Nothing else writes the
// cursor: a rescan has its own columns, so it cannot be undone by a scan pass
// that was already running when it was requested.
func (s *PGStore) SaveScanProgress(ctx context.Context, chain string, cursor, head uint64) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO crypto_chain_state (chain, cursor_block, head_block) VALUES ($1, $2, $3)
		ON CONFLICT (chain) DO UPDATE
		   SET cursor_block = EXCLUDED.cursor_block, head_block = EXCLUDED.head_block, updated_at = NOW(),
		       head_moved_at = CASE WHEN EXCLUDED.head_block > crypto_chain_state.head_block
		                            THEN NOW() ELSE crypto_chain_state.head_moved_at END`,
		chain, int64(cursor), int64(head))
	return err
}

// SaveSecondLook moves the position of the second look from `from` to `to`.
func (s *PGStore) SaveSecondLook(ctx context.Context, chain string, from, to uint64) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE crypto_chain_state SET second_block = $3 WHERE chain = $1 AND second_block = $2`,
		chain, int64(from), int64(to))
	return err
}

// SaveHubStatus stores the result of the periodic hub self-check.
func (s *PGStore) SaveHubStatus(ctx context.Context, chain, hubStatusJSON string, operatorBalance decimal.NullDecimal) error {
	var balance any
	if operatorBalance.Valid {
		balance = operatorBalance.Decimal.String()
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO crypto_chain_state (chain, hub_status, operator_balance) VALUES ($1, $2::jsonb, $3)
		ON CONFLICT (chain) DO UPDATE
		   SET hub_status = EXCLUDED.hub_status, operator_balance = EXCLUDED.operator_balance`,
		chain, hubStatusJSON, balance)
	return err
}

// RequestRescan queues blocks [from, to] to be read again. A range that is
// still to do is widened to cover both.
func (s *PGStore) RequestRescan(ctx context.Context, chain string, from, to uint64) error {
	if from == 0 || to < from {
		return errors.New("invalid rescan range")
	}
	_, err := s.db.ExecContext(ctx, `
		UPDATE crypto_chain_state
		   SET rescan_from = CASE WHEN rescan_to = 0 THEN $2 ELSE LEAST(rescan_from, $2) END,
		       rescan_to   = GREATEST(rescan_to, $3)
		 WHERE chain = $1`, chain, int64(from), int64(to))
	return err
}

// AdvanceRescan records that the rescan is done below block `next`, and
// clears the range when that was all of it. It does nothing, and says so,
// when the range no longer starts at `from`.
func (s *PGStore) AdvanceRescan(ctx context.Context, chain string, from, next uint64) (bool, error) {
	res, err := s.db.ExecContext(ctx, `
		UPDATE crypto_chain_state
		   SET rescan_from = CASE WHEN $3 > rescan_to THEN 0 ELSE $3 END,
		       rescan_to   = CASE WHEN $3 > rescan_to THEN 0 ELSE rescan_to END
		 WHERE chain = $1 AND rescan_from = $2 AND rescan_to > 0`, chain, int64(from), int64(next))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// ClearRescan drops whatever is left of a rescan.
func (s *PGStore) ClearRescan(ctx context.Context, chain string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE crypto_chain_state SET rescan_from = 0, rescan_to = 0 WHERE chain = $1`, chain)
	return err
}
