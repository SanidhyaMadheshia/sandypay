package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"sandypay/internal/checkout"
	"sandypay/internal/id"
	"sandypay/internal/payment"
)

func (s *Store) CreateCheckoutSession(ctx context.Context, merchantID, orderID, returnURL string, expiresAt time.Time) (checkout.Session, error) {
	var session checkout.Session
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
			SELECT cs.id, cs.merchant_id, cs.order_id, cs.return_url, cs.expires_at, cs.created_at
			FROM checkout_sessions cs WHERE cs.order_id=$1 AND cs.merchant_id=$2`, orderID, merchantID).
			Scan(&session.ID, &session.MerchantID, &session.OrderID, &session.ReturnURL, &session.ExpiresAt, &session.CreatedAt)
		if err == nil {
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}

		session = checkout.Session{
			ID: id.New("cs_"), MerchantID: merchantID, OrderID: orderID,
			ReturnURL: returnURL, ExpiresAt: expiresAt,
		}
		err = tx.QueryRow(ctx, `
			INSERT INTO checkout_sessions (id, merchant_id, order_id, return_url, expires_at)
			SELECT $1, $2, o.id, $4, $5 FROM orders o WHERE o.id=$3 AND o.merchant_id=$2
			RETURNING created_at`,
			session.ID, merchantID, orderID, returnURL, expiresAt).Scan(&session.CreatedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return payment.ErrNotFound
		}
		return err
	})
	if err != nil {
		return checkout.Session{}, err
	}
	return s.GetCheckoutSession(ctx, session.ID)
}

func (s *Store) GetCheckoutSession(ctx context.Context, sessionID string) (checkout.Session, error) {
	var session checkout.Session
	var orderStatus payment.OrderStatus
	var paymentID, paymentStatus string
	err := s.pool.QueryRow(ctx, `
		SELECT cs.id, cs.merchant_id, cs.order_id, o.amount_minor, o.currency, o.receipt,
		       cs.return_url, cs.expires_at, cs.created_at, o.status,
		       COALESCE(p.id,''), COALESCE(p.status,''), COALESCE(p.failure_reason,'')
		FROM checkout_sessions cs
		JOIN orders o ON o.id=cs.order_id
		LEFT JOIN LATERAL (
			SELECT id, status, failure_reason FROM payments WHERE order_id=o.id ORDER BY created_at DESC, id DESC LIMIT 1
		) p ON true
		WHERE cs.id=$1`, sessionID).
		Scan(&session.ID, &session.MerchantID, &session.OrderID, &session.AmountMinor, &session.Currency,
			&session.Receipt, &session.ReturnURL, &session.ExpiresAt, &session.CreatedAt, &orderStatus,
			&paymentID, &paymentStatus, &session.FailureReason)
	if errors.Is(err, pgx.ErrNoRows) {
		return checkout.Session{}, payment.ErrNotFound
	}
	if err != nil {
		return checkout.Session{}, err
	}
	session.PaymentID = paymentID
	session.PaymentStatus = payment.PaymentStatus(paymentStatus)
	session.Status = "open"
	switch {
	case orderStatus == payment.OrderPaid || session.PaymentStatus == payment.PaymentSucceeded:
		session.Status = "completed"
	case orderStatus == payment.OrderExpired || time.Now().After(session.ExpiresAt):
		session.Status = "expired"
	}
	return session, nil
}
