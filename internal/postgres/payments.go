package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"sandypay/internal/id"
	"sandypay/internal/payment"
)

func (s *Store) BeginPayment(ctx context.Context, merchantID, orderID, idempotencyKey string, req payment.PaymentRequest, now time.Time) (payment.Payment, bool, error) {
	if req.Flow == "" {
		req.Flow = "intent"
	}
	var p payment.Payment
	created := false
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var o payment.Order
		err := tx.QueryRow(ctx, `
			SELECT id, merchant_id, amount_minor, currency, receipt, status, idempotency_key, expires_at, created_at
			FROM orders WHERE id=$1 AND merchant_id=$2 FOR UPDATE`, orderID, merchantID).
			Scan(&o.ID, &o.MerchantID, &o.AmountMinor, &o.Currency, &o.Receipt, &o.Status, &o.IdempotencyKey, &o.ExpiresAt, &o.CreatedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return payment.ErrNotFound
		}
		if err != nil {
			return err
		}

		existing, err := scanPayment(tx.QueryRow(ctx, `
			SELECT `+paymentColumns+` FROM payments WHERE order_id=$1 AND idempotency_key=$2`, orderID, idempotencyKey))
		if err == nil {
			if existing.Method != req.Method || existing.VPA != req.VPA || existing.Instrument != req.Instrument || existing.Flow != req.Flow {
				return payment.ErrIdempotencyConflict
			}
			p = existing
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}

		if o.Status == payment.OrderPaid {
			return payment.ErrOrderPaid
		}
		if o.Status == payment.OrderExpired || !now.Before(o.ExpiresAt) {
			return payment.ErrOrderExpired
		}

		var active bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS(SELECT 1 FROM payments WHERE order_id=$1 AND status IN ('processing','pending','succeeded'))`,
			orderID).Scan(&active); err != nil {
			return err
		}
		if active {
			return payment.ErrPaymentInProgress
		}

		if _, err := tx.Exec(ctx, `
			UPDATE orders SET status=CASE WHEN status='created' THEN 'attempted' ELSE status END, updated_at=$2
			WHERE id=$1`, orderID, now); err != nil {
			return err
		}

		p = payment.Payment{
			ID: id.New("pay_"), OrderID: orderID, MerchantID: merchantID,
			AmountMinor: o.AmountMinor, Currency: o.Currency, Method: req.Method, VPA: req.VPA,
			Instrument: req.Instrument, Flow: req.Flow, Status: payment.PaymentProcessing, IdempotencyKey: idempotencyKey,
			CreatedAt: now, UpdatedAt: now,
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO payments (id, order_id, merchant_id, amount_minor, currency, method, vpa, instrument, flow,
			                      status, idempotency_key, created_at, updated_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,'processing',$10,$11,$11)`,
			p.ID, p.OrderID, p.MerchantID, p.AmountMinor, p.Currency, p.Method, p.VPA, p.Instrument, p.Flow,
			p.IdempotencyKey, now); err != nil {
			return err
		}
		if err := insertEvent(ctx, tx, "payment.processing", p, now); err != nil {
			return err
		}
		created = true
		return nil
	})
	return p, created, err
}

func (s *Store) FinalizePayment(ctx context.Context, merchantID, paymentID string, result payment.AuthorizationResult) (payment.Payment, error) {
	var p payment.Payment
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		p, err = scanPayment(tx.QueryRow(ctx, `
			SELECT `+paymentColumns+` FROM payments WHERE id=$1 AND merchant_id=$2 FOR UPDATE`, paymentID, merchantID))
		if errors.Is(err, pgx.ErrNoRows) {
			return payment.ErrNotFound
		}
		if err != nil {
			return err
		}

		if p.Status == result.Status && p.BankReference == result.BankReference && p.FailureReason == result.Reason {
			return nil // idempotent replay of finalization
		}
		if !payment.CanTransition(p.Status, result.Status) {
			return payment.ErrInvalidTransition
		}
		now := time.Now().UTC()
		p.Status = result.Status
		p.BankReference = result.BankReference
		p.FailureReason = result.Reason
		p.UpdatedAt = now

		var bankRef any
		if p.BankReference != "" {
			bankRef = p.BankReference
		}
		var nextCheck any
		if p.Status == payment.PaymentPending {
			after := result.ResolveAfter
			if after <= 0 {
				after = 30 * time.Second
			}
			nextCheck = now.Add(after)
		}
		if _, err := tx.Exec(ctx, `
			UPDATE payments SET status=$2, bank_reference=$3, failure_reason=$4, updated_at=$5, next_check_at=$6 WHERE id=$1`,
			p.ID, p.Status, bankRef, p.FailureReason, p.UpdatedAt, nextCheck); err != nil {
			return err
		}

		if p.Status == payment.PaymentSucceeded {
			expired, err := s.capture(ctx, tx, p)
			if err != nil {
				return err
			}
			if err := insertEvent(ctx, tx, "payment.succeeded", p, now); err != nil {
				return err
			}
			if expired {
				// Late success on an expired order: return the money in the same transaction.
				_, err := refundTx(ctx, tx, &p, "auto:order_expired", p.AmountMinor, "order_expired", now)
				return err
			}
			return nil
		}
		return insertEvent(ctx, tx, "payment."+string(p.Status), p, now)
	})
	return p, err
}

func (s *Store) capture(ctx context.Context, tx pgx.Tx, p payment.Payment) (expired bool, err error) {
	var status payment.OrderStatus
	var expiresAt time.Time
	if err := tx.QueryRow(ctx, `SELECT status, expires_at FROM orders WHERE id=$1 FOR UPDATE`, p.OrderID).Scan(&status, &expiresAt); err != nil {
		return false, err
	}
	if status == payment.OrderPaid {
		return false, payment.ErrOrderPaid
	}
	now := time.Now().UTC()
	if status == payment.OrderExpired || !now.Before(expiresAt) {
		// The bank has the money but the order can't be fulfilled; FinalizePayment refunds it.
		expired = true
		if _, err := tx.Exec(ctx, `UPDATE orders SET status='expired', updated_at=$2 WHERE id=$1`, p.OrderID, now); err != nil {
			return false, err
		}
	} else {
		tag, err := tx.Exec(ctx, `UPDATE orders SET status='paid', updated_at=$2 WHERE id=$1 AND status IN ('created','attempted')`, p.OrderID, now)
		if err != nil {
			return false, err
		}
		if tag.RowsAffected() != 1 {
			return false, payment.ErrOrderMismatch
		}
	}

	fee := payment.FeeFor(p.AmountMinor)
	net := p.AmountMinor - fee
	entries := []struct {
		account string
		amount  int64
	}{
		{"bank:customer", p.AmountMinor},
		{"merchant:" + p.MerchantID, -net},
	}
	if fee > 0 {
		entries = append(entries, struct {
			account string
			amount  int64
		}{"platform:fees", -fee})
	}
	var sum int64
	for _, e := range entries {
		sum += e.amount
	}
	if sum != 0 {
		return false, fmt.Errorf("unbalanced capture for %s: sum=%d", p.ID, sum)
	}

	txnID := id.New("ltxn_")
	if _, err := tx.Exec(ctx, `INSERT INTO ledger_transactions (id, payment_id, kind) VALUES ($1,$2,'capture')`, txnID, p.ID); err != nil {
		return false, err
	}
	for _, e := range entries {
		if _, err := tx.Exec(ctx, `
			INSERT INTO ledger_entries (transaction_id, account, amount_minor, currency) VALUES ($1,$2,$3,$4)`,
			txnID, e.account, e.amount, p.Currency); err != nil {
			return false, err
		}
	}
	return expired, nil
}
