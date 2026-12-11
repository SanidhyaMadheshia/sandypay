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
			SELECT id, payment_id, merchant_id, amount_minor, reason, status, idempotency_key, created_at
			FROM refunds WHERE payment_id=$1 AND idempotency_key=$2`, paymentID, idempotencyKey).
			Scan(&refund.ID, &refund.PaymentID, &refund.MerchantID, &refund.AmountMinor, &refund.Reason,
				&refund.Status, &refund.IdempotencyKey, &refund.CreatedAt)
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
		AmountMinor: amountMinor, Reason: reason, Status: "processed",
		IdempotencyKey: idempotencyKey, CreatedAt: now,
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO refunds (id, payment_id, merchant_id, amount_minor, reason, status, idempotency_key, created_at)
		VALUES ($1,$2,$3,$4,$5,'processed',$6,$7)`,
		refund.ID, refund.PaymentID, refund.MerchantID, refund.AmountMinor, refund.Reason,
		refund.IdempotencyKey, refund.CreatedAt); err != nil {
		return payment.Refund{}, err
	}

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

	p.AmountRefunded += amountMinor
	p.RefundStatus = "partial"
	if p.AmountRefunded == p.AmountMinor {
		p.RefundStatus = "refunded"
	}
	if _, err := tx.Exec(ctx, `
		UPDATE payments SET amount_refunded=$2, refund_status=$3, updated_at=$4 WHERE id=$1`,
		p.ID, p.AmountRefunded, p.RefundStatus, now); err != nil {
		return payment.Refund{}, err
	}
	if p.Method == "upi" {
		if err := creditRefund(ctx, tx, p.VPA, refund.ID, amountMinor); err != nil {
			return payment.Refund{}, err
		}
	}
	return refund, insertEventWithData(ctx, tx, "refund.processed", p.ID, map[string]any{
		"refund_id": refund.ID, "payment_id": p.ID, "merchant_id": p.MerchantID,
		"amount_minor": refund.AmountMinor, "currency": p.Currency, "status": refund.Status,
		"reason": refund.Reason, "payment_amount_refunded": p.AmountRefunded,
		"refund_status": p.RefundStatus,
	}, now)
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
