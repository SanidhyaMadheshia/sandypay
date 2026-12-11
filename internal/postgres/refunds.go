package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"sandypay/internal/id"
	"sandypay/internal/payment"
)

func (s *Store) Refund(ctx context.Context, merchantID, paymentID, idempotencyKey string, amountMinor int64, reason string) (payment.Refund, error) {
	var refund payment.Refund
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		p, err := scanPayment(tx.QueryRow(ctx, `
			SELECT `+paymentColumns+` FROM payments WHERE id=$1 AND merchant_id=$2 FOR UPDATE`, paymentID, merchantID))
		if errors.Is(err, pgx.ErrNoRows) {
			return payment.ErrNotFound
		}
		if err != nil {
			return err
		}

		err = tx.QueryRow(ctx, `
			SELECT id, payment_id, merchant_id, amount_minor, reason, status, failure_reason, idempotency_key, created_at
			FROM refunds WHERE payment_id=$1 AND idempotency_key=$2`, paymentID, idempotencyKey).
			Scan(&refund.ID, &refund.PaymentID, &refund.MerchantID, &refund.AmountMinor, &refund.Reason,
				&refund.Status, &refund.FailureReason, &refund.IdempotencyKey, &refund.CreatedAt)
		if err == nil {
			if refund.AmountMinor != amountMinor || refund.Reason != reason {
				return payment.ErrIdempotencyConflict
			}
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		refund, err = refundTx(ctx, tx, &p, idempotencyKey, amountMinor, reason, time.Now().UTC())
		return err
	})
	return refund, err
}

// refundTx writes one refund for a payment row the caller has already locked FOR UPDATE.
// It updates p's refund fields in place.
func refundTx(ctx context.Context, tx pgx.Tx, p *payment.Payment, idempotencyKey string, amountMinor int64, reason string, now time.Time) (payment.Refund, error) {
	if p.Status != payment.PaymentSucceeded {
		return payment.Refund{}, payment.ErrPaymentNotRefundable
	}
	if amountMinor > p.AmountMinor-p.AmountRefunded {
		return payment.Refund{}, payment.ErrRefundExceedsPayment
	}

	feeTotal := payment.FeeFor(p.AmountMinor)
	feeBefore := feeTotal * p.AmountRefunded / p.AmountMinor
	feeAfter := feeTotal * (p.AmountRefunded + amountMinor) / p.AmountMinor
	feeRefund := feeAfter - feeBefore
	net := amountMinor - feeRefund

	entries := []struct {
		account string
		amount  int64
	}{
		{"merchant:" + p.MerchantID, net},
		{"bank:customer", -amountMinor},
	}
	if feeRefund > 0 {
		entries = append(entries, struct {
			account string
			amount  int64
		}{"platform:fees", feeRefund})
	}
	var sum int64
	for _, e := range entries {
		sum += e.amount
	}
	if sum != 0 {
		return payment.Refund{}, errors.New("unbalanced refund")
	}

	refund := payment.Refund{
		ID: id.New("rfnd_"), PaymentID: p.ID, MerchantID: p.MerchantID,
		AmountMinor: amountMinor, Reason: reason, Status: "pending",
		IdempotencyKey: idempotencyKey, CreatedAt: now,
	}
	// The merchant's balance is debited now (like Razorpay); the bank credits the customer later.
	txnID := id.New("ltxn_")
	if _, err := tx.Exec(ctx, `INSERT INTO ledger_transactions (id, payment_id, kind) VALUES ($1,$2,'refund')`, txnID, p.ID); err != nil {
		return payment.Refund{}, err
	}
	for _, e := range entries {
		if _, err := tx.Exec(ctx, `
			INSERT INTO ledger_entries (transaction_id, account, amount_minor, currency) VALUES ($1,$2,$3,$4)`,
			txnID, e.account, e.amount, p.Currency); err != nil {
			return payment.Refund{}, err
		}
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO refunds (id, payment_id, merchant_id, amount_minor, reason, status, idempotency_key, created_at, ledger_transaction_id)
		VALUES ($1,$2,$3,$4,$5,'pending',$6,$7,$8)`,
		refund.ID, refund.PaymentID, refund.MerchantID, refund.AmountMinor, refund.Reason,
		refund.IdempotencyKey, refund.CreatedAt, txnID); err != nil {
		return payment.Refund{}, err
	}

	p.AmountRefunded += amountMinor
	p.RefundStatus = refundStatus(p.AmountRefunded, p.AmountMinor)
	if _, err := tx.Exec(ctx, `
		UPDATE payments SET amount_refunded=$2, refund_status=$3, updated_at=$4 WHERE id=$1`,
		p.ID, p.AmountRefunded, p.RefundStatus, now); err != nil {
		return payment.Refund{}, err
	}
	return refund, insertRefundEvent(ctx, tx, "refund.created", refund, *p, now)
}

func refundStatus(refunded, amount int64) string {
	switch {
	case refunded == 0:
		return "none"
	case refunded == amount:
		return "refunded"
	default:
		return "partial"
	}
}

func insertRefundEvent(ctx context.Context, tx pgx.Tx, eventType string, r payment.Refund, p payment.Payment, now time.Time) error {
	return insertEventWithData(ctx, tx, eventType, p.ID, map[string]any{
		"refund_id": r.ID, "payment_id": p.ID, "merchant_id": p.MerchantID,
		"amount_minor": r.AmountMinor, "currency": p.Currency, "status": r.Status,
		"reason": r.Reason, "failure_reason": r.FailureReason,
		"payment_amount_refunded": p.AmountRefunded, "refund_status": p.RefundStatus,
	}, now)
}

// PendingRefunds lists refunds waiting for the bank, with the instrument the money goes back to.
func (s *Store) PendingRefunds(ctx context.Context, limit int) ([]payment.Refund, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT r.id, r.payment_id, r.merchant_id, r.amount_minor, r.reason, r.status, r.created_at,
		       CASE WHEN p.method='upi' THEN p.vpa ELSE p.instrument END
		FROM refunds r JOIN payments p ON p.id=r.payment_id
		WHERE r.status='pending' ORDER BY r.created_at LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []payment.Refund
	for rows.Next() {
		var r payment.Refund
		if err := rows.Scan(&r.ID, &r.PaymentID, &r.MerchantID, &r.AmountMinor, &r.Reason, &r.Status, &r.CreatedAt, &r.Instrument); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// CompleteRefund records the bank's answer. A failure reverses the refund's ledger entries
// and gives the amount back to the payment's refundable balance. Repeat calls are no-ops.
func (s *Store) CompleteRefund(ctx context.Context, refundID, failureReason string) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var r payment.Refund
		var ledgerTxn string
		err := tx.QueryRow(ctx, `
			SELECT id, payment_id, merchant_id, amount_minor, reason, status, created_at, ledger_transaction_id
			FROM refunds WHERE id=$1 FOR UPDATE`, refundID).
			Scan(&r.ID, &r.PaymentID, &r.MerchantID, &r.AmountMinor, &r.Reason, &r.Status, &r.CreatedAt, &ledgerTxn)
		if errors.Is(err, pgx.ErrNoRows) {
			return payment.ErrNotFound
		}
		if err != nil || r.Status != "pending" {
			return err
		}
		p, err := scanPayment(tx.QueryRow(ctx, `SELECT `+paymentColumns+` FROM payments WHERE id=$1 FOR UPDATE`, r.PaymentID))
		if err != nil {
			return err
		}
		now := time.Now().UTC()

		if failureReason == "" {
			r.Status = "processed"
			if _, err := tx.Exec(ctx, `UPDATE refunds SET status='processed', completed_at=$2 WHERE id=$1`, r.ID, now); err != nil {
				return err
			}
			if p.Method == "upi" {
				if err := creditRefund(ctx, tx, p.VPA, r.ID, r.AmountMinor); err != nil {
					return err
				}
			}
			return insertRefundEvent(ctx, tx, "refund.processed", r, p, now)
		}

		r.Status, r.FailureReason = "failed", failureReason
		if _, err := tx.Exec(ctx, `UPDATE refunds SET status='failed', failure_reason=$2, completed_at=$3 WHERE id=$1`, r.ID, failureReason, now); err != nil {
			return err
		}
		reversal := id.New("ltxn_")
		if _, err := tx.Exec(ctx, `INSERT INTO ledger_transactions (id, payment_id, kind) VALUES ($1,$2,'refund_reversal')`, reversal, p.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO ledger_entries (transaction_id, account, amount_minor, currency)
			SELECT $1, account, -amount_minor, currency FROM ledger_entries WHERE transaction_id=$2`, reversal, ledgerTxn); err != nil {
			return err
		}
		p.AmountRefunded -= r.AmountMinor
		p.RefundStatus = refundStatus(p.AmountRefunded, p.AmountMinor)
		if _, err := tx.Exec(ctx, `UPDATE payments SET amount_refunded=$2, refund_status=$3, updated_at=$4 WHERE id=$1`,
			p.ID, p.AmountRefunded, p.RefundStatus, now); err != nil {
			return err
		}
		return insertRefundEvent(ctx, tx, "refund.failed", r, p, now)
	})
}

// RecordOTPFailure counts a wrong 3DS OTP while the payment still awaits authentication.
func (s *Store) RecordOTPFailure(ctx context.Context, paymentID string) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `
		UPDATE payments SET otp_attempts=otp_attempts+1 WHERE id=$1 AND status='requires_action'
		RETURNING otp_attempts`, paymentID).Scan(&n)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, payment.ErrInvalidTransition
	}
	return n, err
}

func (s *Store) PaymentsNeedingResolution(ctx context.Context, limit int) ([]payment.Payment, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+paymentColumns+` FROM payments
		WHERE (status='pending' AND next_check_at IS NOT NULL AND next_check_at <= now())
		   OR (status='processing' AND updated_at < now() - interval '30 seconds')
		   OR (status='requires_action' AND updated_at < now() - interval '5 minutes')
		ORDER BY updated_at LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var payments []payment.Payment
	for rows.Next() {
		p, err := scanPayment(rows)
		if err != nil {
			return nil, err
		}
		payments = append(payments, p)
	}
	return payments, rows.Err()
}

func (s *Store) ReschedulePending(ctx context.Context, paymentID string, next time.Time) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE payments SET next_check_at=$2, updated_at=now() WHERE id=$1 AND status='pending'`, paymentID, next)
	return err
}
