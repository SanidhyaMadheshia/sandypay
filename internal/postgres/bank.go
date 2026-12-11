package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/crypto/bcrypt"
)

var (
	ErrAccountExists = errors.New("bank account already exists")
	ErrBadPIN        = errors.New("invalid vpa or pin")
	ErrLocked        = errors.New("too many wrong PINs; account locked for 15 minutes")
)

type BankAccount struct {
	VPA          string            `json:"vpa"`
	HolderName   string            `json:"holder_name"`
	BalanceMinor int64             `json:"balance_minor"`
	CreatedAt    time.Time         `json:"created_at"`
	Transactions []BankTransaction `json:"transactions,omitempty"`
}

type BankTransaction struct {
	Reference   string    `json:"reference"`
	Kind        string    `json:"kind"`
	AmountMinor int64     `json:"amount_minor"`
	CreatedAt   time.Time `json:"created_at"`
}

func (s *Store) CreateBankAccount(ctx context.Context, vpa, holder, pin string, balanceMinor int64) (BankAccount, error) {
	hash, err := bcrypt.GenerateFromPassword([]byte(pin), bcrypt.DefaultCost)
	if err != nil {
		return BankAccount{}, err
	}
	a := BankAccount{VPA: vpa, HolderName: holder, BalanceMinor: balanceMinor}
	err = s.pool.QueryRow(ctx, `
		INSERT INTO bank_accounts (vpa, holder_name, pin_hash, balance_minor) VALUES ($1,$2,$3,$4)
		RETURNING created_at`, vpa, holder, string(hash), balanceMinor).Scan(&a.CreatedAt)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return BankAccount{}, ErrAccountExists
	}
	return a, err
}

// BankAccount returns the balance and recent activity only to someone who knows the PIN.
func (s *Store) BankAccount(ctx context.Context, vpa, pin string) (BankAccount, error) {
	var a BankAccount
	switch reason, err := s.checkPIN(ctx, vpa, pin); {
	case err != nil:
		return BankAccount{}, err
	case reason == "account_locked":
		return BankAccount{}, ErrLocked
	case reason != "":
		return BankAccount{}, ErrBadPIN // same error for unknown VPA and wrong PIN: don't reveal which VPAs exist
	}
	if err := s.pool.QueryRow(ctx, `SELECT vpa, holder_name, balance_minor, created_at FROM bank_accounts WHERE vpa=$1`, vpa).
		Scan(&a.VPA, &a.HolderName, &a.BalanceMinor, &a.CreatedAt); err != nil {
		return BankAccount{}, err
	}
	rows, err := s.pool.Query(ctx, `
		SELECT reference, kind, amount_minor, created_at FROM bank_transactions
		WHERE vpa=$1 ORDER BY id DESC LIMIT 20`, vpa)
	if err != nil {
		return BankAccount{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var t BankTransaction
		if err := rows.Scan(&t.Reference, &t.Kind, &t.AmountMinor, &t.CreatedAt); err != nil {
			return BankAccount{}, err
		}
		a.Transactions = append(a.Transactions, t)
	}
	return a, rows.Err()
}

// Wrong-PIN policy, like a real bank: 5 wrong PINs lock the account for 15 minutes.
const (
	maxPINAttempts = 5
	pinLockout     = 15 * time.Minute
)

// checkPIN returns "" on success, or "unknown_vpa", "invalid_pin" or "account_locked".
func (s *Store) checkPIN(ctx context.Context, vpa, pin string) (string, error) {
	var hash string
	var lockedUntil *time.Time
	err := s.pool.QueryRow(ctx, `SELECT pin_hash, locked_until FROM bank_accounts WHERE vpa=$1`, vpa).Scan(&hash, &lockedUntil)
	if errors.Is(err, pgx.ErrNoRows) {
		return "unknown_vpa", nil
	}
	if err != nil {
		return "", err
	}
	if lockedUntil != nil && time.Now().Before(*lockedUntil) {
		return "account_locked", nil // checked before bcrypt so a locked account can't be brute-forced
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(pin)) != nil {
		_, err := s.pool.Exec(ctx, `
			UPDATE bank_accounts SET
			  failed_pin_attempts = CASE WHEN failed_pin_attempts+1 >= $2 THEN 0 ELSE failed_pin_attempts+1 END,
			  locked_until        = CASE WHEN failed_pin_attempts+1 >= $2 THEN now() + make_interval(mins => $3) ELSE locked_until END
			WHERE vpa=$1`, vpa, maxPINAttempts, int(pinLockout/time.Minute))
		return "invalid_pin", err
	}
	_, err = s.pool.Exec(ctx, `UPDATE bank_accounts SET failed_pin_attempts=0, locked_until=NULL WHERE vpa=$1 AND failed_pin_attempts>0`, vpa)
	return "", err
}

// Debit implements fakebank.Accounts. It is idempotent per reference (the payment ID).
func (s *Store) Debit(ctx context.Context, vpa, pin string, amountMinor int64, reference string) (string, error) {
	// bcrypt runs before taking the row lock so a slow hash never blocks other debits.
	if reason, err := s.checkPIN(ctx, vpa, pin); err != nil || reason != "" {
		return reason, err
	}
	reason := ""
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var balance int64
		if err := tx.QueryRow(ctx, `SELECT balance_minor FROM bank_accounts WHERE vpa=$1 FOR UPDATE`, vpa).Scan(&balance); err != nil {
			return err
		}
		var done bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM bank_transactions WHERE reference=$1 AND kind='debit')`, reference).Scan(&done); err != nil {
			return err
		}
		if done {
			return nil
		}
		if balance < amountMinor {
			reason = "insufficient_funds"
			return nil
		}
		if _, err := tx.Exec(ctx, `UPDATE bank_accounts SET balance_minor=balance_minor-$2 WHERE vpa=$1`, vpa, amountMinor); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO bank_transactions (vpa, reference, kind, amount_minor) VALUES ($1,$2,'debit',$3)`, vpa, reference, amountMinor)
		return err
	})
	return reason, err
}

func (s *Store) Debited(ctx context.Context, reference string) (bool, error) {
	var done bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM bank_transactions WHERE reference=$1 AND kind='debit')`, reference).Scan(&done)
	return done, err
}

// creditRefund returns refunded money to the customer's bank account, if the payment came from one.
// shortcut: runs inside the gateway's refund transaction; move to an async bank call when the bank is split out.
func creditRefund(ctx context.Context, tx pgx.Tx, vpa, refundID string, amountMinor int64) error {
	tag, err := tx.Exec(ctx, `UPDATE bank_accounts SET balance_minor=balance_minor+$2 WHERE vpa=$1`, vpa, amountMinor)
	if err != nil || tag.RowsAffected() == 0 {
		return err // magic test VPAs have no account; nothing to credit
	}
	_, err = tx.Exec(ctx, `INSERT INTO bank_transactions (vpa, reference, kind, amount_minor) VALUES ($1,$2,'credit',$3)`, vpa, refundID, amountMinor)
	return err
}

// CheckPIN and Exists implement fakebank.Accounts.
func (s *Store) CheckPIN(ctx context.Context, vpa, pin string) (string, error) {
	return s.checkPIN(ctx, vpa, pin)
}

func (s *Store) Exists(ctx context.Context, vpa string) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM bank_accounts WHERE vpa=$1)`, vpa).Scan(&ok)
	return ok, err
}

type CollectRequest struct {
	PaymentID   string    `json:"payment_id"`
	Merchant    string    `json:"merchant"`
	AmountMinor int64     `json:"amount_minor"`
	Currency    string    `json:"currency"`
	Receipt     string    `json:"receipt"`
	CreatedAt   time.Time `json:"created_at"`
	ExpiresAt   time.Time `json:"expires_at"`
}

// CollectRequests lists open collect requests for a VPA, only to someone who knows its PIN.
func (s *Store) CollectRequests(ctx context.Context, vpa, pin string) ([]CollectRequest, error) {
	switch reason, err := s.checkPIN(ctx, vpa, pin); {
	case err != nil:
		return nil, err
	case reason == "account_locked":
		return nil, ErrLocked
	case reason != "":
		return nil, ErrBadPIN
	}
	rows, err := s.pool.Query(ctx, `
		SELECT p.id, m.name, p.amount_minor, p.currency, o.receipt, p.created_at, COALESCE(p.next_check_at, p.created_at)
		FROM payments p JOIN merchants m ON m.id=p.merchant_id JOIN orders o ON o.id=p.order_id
		WHERE p.vpa=$1 AND p.flow='collect' AND p.status='pending'
		ORDER BY p.created_at DESC LIMIT 20`, vpa)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CollectRequest{}
	for rows.Next() {
		var c CollectRequest
		if err := rows.Scan(&c.PaymentID, &c.Merchant, &c.AmountMinor, &c.Currency, &c.Receipt, &c.CreatedAt, &c.ExpiresAt); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
