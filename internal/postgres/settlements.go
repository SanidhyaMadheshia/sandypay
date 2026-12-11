package postgres

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"sandypay/internal/id"
)

type Settlement struct {
	ID          string    `json:"id"`
	MerchantID  string    `json:"merchant_id"`
	AmountMinor int64     `json:"amount_minor"`
	Currency    string    `json:"currency"`
	Cutoff      time.Time `json:"cutoff"`
	CreatedAt   time.Time `json:"created_at"`
}

type Report struct {
	MerchantID     string `json:"merchant_id"`
	CapturedMinor  int64  `json:"captured_minor"`
	RefundedMinor  int64  `json:"refunded_minor"`
	FeesMinor      int64  `json:"fees_minor"`
	SettledMinor   int64  `json:"settled_minor"`
	UnsettledMinor int64  `json:"unsettled_minor"`
	// Reconciled is captured - refunded - fees - settled == unsettled.
	Reconciled bool `json:"reconciled"`
	// LedgerBalanced is true when every ledger entry in the system sums to zero.
	LedgerBalanced bool `json:"ledger_balanced"`
}

// Settle pays each merchant what the ledger owes them for activity before cutoff.
// Earlier settlements always count, so each run pays only the new delta.
func (s *Store) Settle(ctx context.Context, cutoff time.Time) ([]Settlement, error) {
	rows, err := s.pool.Query(ctx, `SELECT id FROM merchants ORDER BY id`)
	if err != nil {
		return nil, err
	}
	var merchantIDs []string
	for rows.Next() {
		var mid string
		if err := rows.Scan(&mid); err != nil {
			rows.Close()
			return nil, err
		}
		merchantIDs = append(merchantIDs, mid)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	settlements := []Settlement{}
	for _, mid := range merchantIDs {
		st, ok, err := s.settleMerchant(ctx, mid, cutoff)
		if err != nil {
			return settlements, err
		}
		if ok {
			settlements = append(settlements, st)
		}
	}
	return settlements, nil
}

func (s *Store) settleMerchant(ctx context.Context, merchantID string, cutoff time.Time) (Settlement, bool, error) {
	var st Settlement
	settled := false
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// Lock the merchant so two settlement runs can't pay the same balance twice.
		if _, err := tx.Exec(ctx, `SELECT 1 FROM merchants WHERE id=$1 FOR UPDATE`, merchantID); err != nil {
			return err
		}
		account := "merchant:" + merchantID
		var balance int64
		if err := tx.QueryRow(ctx, `
			SELECT COALESCE(SUM(le.amount_minor),0)
			FROM ledger_entries le JOIN ledger_transactions lt ON lt.id=le.transaction_id
			WHERE le.account=$1 AND (lt.kind='settlement' OR le.created_at < $2)`, account, cutoff).Scan(&balance); err != nil {
			return err
		}
		if balance >= 0 {
			return nil // nothing owed (or refunds exceeded captures since the last payout)
		}
		amount := -balance
		txnID := id.New("ltxn_")
		if _, err := tx.Exec(ctx, `INSERT INTO ledger_transactions (id, kind) VALUES ($1,'settlement')`, txnID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO ledger_entries (transaction_id, account, amount_minor, currency)
			VALUES ($1,$2,$3,'INR'), ($1,$4,$5,'INR')`,
			txnID, account, amount, "payout:"+merchantID, -amount); err != nil {
			return err
		}
		st = Settlement{ID: id.New("setl_"), MerchantID: merchantID, AmountMinor: amount, Currency: "INR", Cutoff: cutoff}
		if err := tx.QueryRow(ctx, `
			INSERT INTO settlements (id, merchant_id, amount_minor, currency, ledger_transaction_id, cutoff)
			VALUES ($1,$2,$3,'INR',$4,$5) RETURNING created_at`,
			st.ID, merchantID, amount, txnID, cutoff).Scan(&st.CreatedAt); err != nil {
			return err
		}
		settled = true
		return insertEventWithData(ctx, tx, "settlement.processed", st.ID, map[string]any{
			"settlement_id": st.ID, "merchant_id": merchantID, "amount_minor": amount, "currency": "INR",
		}, st.CreatedAt)
	})
	return st, settled, err
}

func (s *Store) Settlements(ctx context.Context, merchantID string, limit int) ([]Settlement, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, merchant_id, amount_minor, currency, cutoff, created_at FROM settlements
		WHERE merchant_id=$1 ORDER BY created_at DESC LIMIT $2`, merchantID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Settlement{}
	for rows.Next() {
		var st Settlement
		if err := rows.Scan(&st.ID, &st.MerchantID, &st.AmountMinor, &st.Currency, &st.Cutoff, &st.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

func (s *Store) Report(ctx context.Context, merchantID string) (Report, error) {
	r := Report{MerchantID: merchantID}
	var feeEntries, merchantBalance, ledgerSum int64
	err := s.pool.QueryRow(ctx, `
		SELECT
		  (SELECT COALESCE(SUM(amount_minor),0) FROM payments WHERE merchant_id=$1 AND status='succeeded'),
		  (SELECT COALESCE(SUM(amount_refunded),0) FROM payments WHERE merchant_id=$1),
		  (SELECT COALESCE(SUM(le.amount_minor),0)
		     FROM ledger_entries le
		     JOIN ledger_transactions lt ON lt.id=le.transaction_id
		     JOIN payments p ON p.id=lt.payment_id
		    WHERE le.account='platform:fees' AND p.merchant_id=$1),
		  (SELECT COALESCE(SUM(amount_minor),0) FROM settlements WHERE merchant_id=$1),
		  (SELECT COALESCE(SUM(amount_minor),0) FROM ledger_entries WHERE account='merchant:'||$1),
		  (SELECT COALESCE(SUM(amount_minor),0) FROM ledger_entries)`,
		merchantID).Scan(&r.CapturedMinor, &r.RefundedMinor, &feeEntries, &r.SettledMinor, &merchantBalance, &ledgerSum)
	if err != nil {
		return Report{}, err
	}
	r.FeesMinor = -feeEntries // fee entries are credits (negative)
	r.UnsettledMinor = -merchantBalance
	r.Reconciled = r.CapturedMinor-r.RefundedMinor-r.FeesMinor-r.SettledMinor == r.UnsettledMinor
	r.LedgerBalanced = ledgerSum == 0
	return r, nil
}
