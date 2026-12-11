package postgres

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"sandypay/internal/id"
	"sandypay/internal/payment"
)

type Store struct {
	pool *pgxpool.Pool
}

func New(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

func (s *Store) CreateOrder(ctx context.Context, merchantID, idempotencyKey string, req payment.OrderRequest, expiresAt time.Time) (payment.Order, error) {
	o := payment.Order{
		ID: id.New("order_"), MerchantID: merchantID, AmountMinor: req.AmountMinor,
		Currency: req.Currency, Receipt: req.Receipt, Status: payment.OrderCreated,
		IdempotencyKey: idempotencyKey, ExpiresAt: expiresAt,
	}
	err := s.pool.QueryRow(ctx, `
		INSERT INTO orders (id, merchant_id, amount_minor, currency, receipt, status, idempotency_key, expires_at)
		VALUES ($1,$2,$3,$4,$5,'created',$6,$7)
		ON CONFLICT (merchant_id, idempotency_key) DO NOTHING
		RETURNING created_at`,
		o.ID, o.MerchantID, o.AmountMinor, o.Currency, o.Receipt, o.IdempotencyKey, o.ExpiresAt,
	).Scan(&o.CreatedAt)
	if err == nil {
		return o, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return payment.Order{}, err
	}

	existing, err := s.orderByIdempotencyKey(ctx, merchantID, idempotencyKey)
	if err != nil {
		return payment.Order{}, err
	}
	if existing.AmountMinor != req.AmountMinor || existing.Currency != req.Currency || existing.Receipt != req.Receipt {
		return payment.Order{}, payment.ErrIdempotencyConflict
	}
	return existing, nil
}

func (s *Store) orderByIdempotencyKey(ctx context.Context, merchantID, key string) (payment.Order, error) {
	var o payment.Order
	err := s.pool.QueryRow(ctx, `
		SELECT id, merchant_id, amount_minor, currency, receipt, status, idempotency_key, expires_at, created_at
		FROM orders WHERE merchant_id=$1 AND idempotency_key=$2`, merchantID, key).
		Scan(&o.ID, &o.MerchantID, &o.AmountMinor, &o.Currency, &o.Receipt, &o.Status, &o.IdempotencyKey, &o.ExpiresAt, &o.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return payment.Order{}, payment.ErrNotFound
	}
	return o, err
}

func (s *Store) GetPayment(ctx context.Context, merchantID, paymentID string) (payment.Payment, error) {
	p, err := scanPayment(s.pool.QueryRow(ctx, `
		SELECT `+paymentColumns+` FROM payments WHERE id=$1 AND merchant_id=$2`, paymentID, merchantID))
	if errors.Is(err, pgx.ErrNoRows) {
		return payment.Payment{}, payment.ErrNotFound
	}
	return p, err
}

type scanner interface {
	Scan(dest ...any) error
}

func (s *Store) GetPaymentByID(ctx context.Context, paymentID string) (payment.Payment, error) {
	p, err := scanPayment(s.pool.QueryRow(ctx, `SELECT `+paymentColumns+` FROM payments WHERE id=$1`, paymentID))
	if errors.Is(err, pgx.ErrNoRows) {
		return payment.Payment{}, payment.ErrNotFound
	}
	return p, err
}

func (s *Store) ListPayments(ctx context.Context, merchantID string, limit int) ([]payment.Payment, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+paymentColumns+` FROM payments WHERE merchant_id=$1 ORDER BY created_at DESC LIMIT $2`, merchantID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	payments := []payment.Payment{}
	for rows.Next() {
		p, err := scanPayment(rows)
		if err != nil {
			return nil, err
		}
		payments = append(payments, p)
	}
	return payments, rows.Err()
}

const paymentColumns = `id, order_id, merchant_id, amount_minor, currency, method, vpa, instrument, flow, status,
	COALESCE(bank_reference,''), failure_reason, amount_refunded, refund_status, idempotency_key, created_at, updated_at`

func scanPayment(row scanner) (payment.Payment, error) {
	var p payment.Payment
	err := row.Scan(&p.ID, &p.OrderID, &p.MerchantID, &p.AmountMinor, &p.Currency, &p.Method, &p.VPA, &p.Instrument, &p.Flow,
		&p.Status, &p.BankReference, &p.FailureReason, &p.AmountRefunded, &p.RefundStatus,
		&p.IdempotencyKey, &p.CreatedAt, &p.UpdatedAt)
	return p, err
}

func (s *Store) MerchantForAPIKey(ctx context.Context, plaintext string) (string, error) {
	sum := sha256.Sum256([]byte(plaintext))
	var merchantID string
	err := s.pool.QueryRow(ctx, `
		SELECT m.id FROM merchants m JOIN api_keys k ON k.merchant_id=m.id
		WHERE k.key_hash=$1 AND k.revoked_at IS NULL`, hex.EncodeToString(sum[:])).
		Scan(&merchantID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", payment.ErrUnauthenticated
	}
	return merchantID, err
}

func (s *Store) Seed(ctx context.Context, merchantID, name, plaintextKey string) error {
	sum := sha256.Sum256([]byte(plaintextKey))
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO merchants (id, name) VALUES ($1,$2) ON CONFLICT (id) DO NOTHING`, merchantID, name); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO api_keys (id, merchant_id, key_hash, prefix) VALUES ($1,$2,$3,$4)
			ON CONFLICT (key_hash) DO NOTHING`,
			id.New("key_"), merchantID, hex.EncodeToString(sum[:]), plaintextKey[:min(12, len(plaintextKey))])
		return err
	})
}

type eventEnvelope struct {
	ID         string         `json:"id"`
	Type       string         `json:"type"`
	OccurredAt time.Time      `json:"occurred_at"`
	Data       map[string]any `json:"data"`
}

func insertEvent(ctx context.Context, tx pgx.Tx, eventType string, p payment.Payment, at time.Time) error {
	return insertEventWithData(ctx, tx, eventType, p.ID, map[string]any{
		"payment_id": p.ID, "order_id": p.OrderID, "merchant_id": p.MerchantID,
		"amount_minor": p.AmountMinor, "currency": p.Currency, "method": p.Method,
		"instrument": p.Instrument, "status": p.Status, "failure_reason": p.FailureReason,
		"amount_refunded": p.AmountRefunded, "refund_status": p.RefundStatus,
	}, at)
}

func insertEventWithData(ctx context.Context, tx pgx.Tx, eventType, aggregateID string, data map[string]any, at time.Time) error {
	eventID := id.UUID()
	payload, err := json.Marshal(eventEnvelope{
		ID: eventID, Type: eventType, OccurredAt: at.UTC(), Data: data,
	})
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO outbox_events (id, aggregate_id, event_type, payload) VALUES ($1,$2,$3,$4)`,
		eventID, aggregateID, eventType, payload)
	if err != nil {
		return fmt.Errorf("insert outbox: %w", err)
	}
	return nil
}
