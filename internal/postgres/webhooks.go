package postgres

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"sandypay/internal/id"
	"sandypay/internal/webhook"
)

func (s *Store) CreateEndpoint(ctx context.Context, merchantID, url, secret string) (webhook.Endpoint, error) {
	endpoint := webhook.Endpoint{
		ID: id.New("we_"), MerchantID: merchantID, URL: url, Secret: secret,
	}
	err := s.pool.QueryRow(ctx, `
		INSERT INTO webhook_endpoints (id, merchant_id, url, secret) VALUES ($1,$2,$3,$4)
		RETURNING created_at`, endpoint.ID, merchantID, url, secret).Scan(&endpoint.CreatedAt)
	return endpoint, err
}

func (s *Store) Endpoints(ctx context.Context, merchantID string) ([]webhook.Endpoint, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, merchant_id, url, secret, created_at FROM webhook_endpoints
		WHERE merchant_id=$1 AND active ORDER BY created_at`, merchantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var endpoints []webhook.Endpoint
	for rows.Next() {
		var endpoint webhook.Endpoint
		if err := rows.Scan(&endpoint.ID, &endpoint.MerchantID, &endpoint.URL, &endpoint.Secret, &endpoint.CreatedAt); err != nil {
			return nil, err
		}
		endpoints = append(endpoints, endpoint)
	}
	return endpoints, rows.Err()
}

func (s *Store) InsertDeliveries(ctx context.Context, eventID, eventType, merchantID string, payload []byte) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id FROM webhook_endpoints WHERE merchant_id=$1 AND active`, merchantID)
		if err != nil {
			return err
		}
		var endpointIDs []string
		for rows.Next() {
			var endpointID string
			if err := rows.Scan(&endpointID); err != nil {
				rows.Close()
				return err
			}
			endpointIDs = append(endpointIDs, endpointID)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, endpointID := range endpointIDs {
			if _, err := tx.Exec(ctx, `
				INSERT INTO webhook_deliveries (id, endpoint_id, merchant_id, event_id, event_type, payload, status)
				VALUES ($1,$2,$3,$4,$5,$6,'pending') ON CONFLICT (event_id, endpoint_id) DO NOTHING`,
				id.New("wd_"), endpointID, merchantID, eventID, eventType, payload); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) DueDeliveries(ctx context.Context, limit int) ([]webhook.Delivery, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT d.id, d.endpoint_id, d.merchant_id, d.event_id, d.event_type, d.payload,
		       d.status, d.attempts, d.last_error, d.created_at, e.url, e.secret
		FROM webhook_deliveries d JOIN webhook_endpoints e ON e.id=d.endpoint_id
		WHERE d.status='pending' AND d.next_attempt_at <= now() AND e.active
		ORDER BY d.next_attempt_at LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanDeliveries(rows, true)
}

func (s *Store) DeliveriesForMerchant(ctx context.Context, merchantID string, limit int) ([]webhook.Delivery, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, endpoint_id, merchant_id, event_id, event_type, payload, status, attempts,
		       last_error, created_at, '', ''
		FROM webhook_deliveries WHERE merchant_id=$1 ORDER BY created_at DESC LIMIT $2`, merchantID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanDeliveries(rows, false)
}

type rowScanner interface {
	Next() bool
	Scan(dest ...any) error
	Err() error
}

func scanDeliveries(rows rowScanner, withEndpoint bool) ([]webhook.Delivery, error) {
	var deliveries []webhook.Delivery
	for rows.Next() {
		var delivery webhook.Delivery
		dest := []any{&delivery.ID, &delivery.EndpointID, &delivery.MerchantID, &delivery.EventID,
			&delivery.EventType, &delivery.Payload, &delivery.Status, &delivery.Attempts,
			&delivery.LastError, &delivery.CreatedAt, &delivery.URL, &delivery.Secret}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		deliveries = append(deliveries, delivery)
	}
	return deliveries, rows.Err()
}

func (s *Store) MarkDelivered(ctx context.Context, id string, attempts int) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE webhook_deliveries SET status='delivered', attempts=$2, delivered_at=now(), last_error=''
		WHERE id=$1 AND status='pending'`, id, attempts)
	return err
}

func (s *Store) MarkRetry(ctx context.Context, id string, attempts int, next time.Time, lastErr string, failed bool) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE webhook_deliveries
		SET attempts=$2, last_error=$3, next_attempt_at=$4,
		    status=CASE WHEN $5 THEN 'failed' ELSE 'pending' END
		WHERE id=$1 AND status='pending'`, id, attempts, lastErr, next, failed)
	return err
}

// RetryDelivery requeues a delivery for its merchant with a fresh attempt budget.
func (s *Store) RetryDelivery(ctx context.Context, merchantID, deliveryID string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE webhook_deliveries SET status='pending', attempts=0, next_attempt_at=now(), last_error=''
		WHERE id=$1 AND merchant_id=$2`, deliveryID, merchantID)
	return tag.RowsAffected() == 1, err
}

// DisableEndpoint stops future deliveries; pending ones to it are no longer picked up.
func (s *Store) DisableEndpoint(ctx context.Context, merchantID, endpointID string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE webhook_endpoints SET active=false WHERE id=$1 AND merchant_id=$2`, endpointID, merchantID)
	return tag.RowsAffected() == 1, err
}

// RotateSecret replaces an endpoint's signing secret; the old one stops working immediately.
func (s *Store) RotateSecret(ctx context.Context, merchantID, endpointID, secret string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE webhook_endpoints SET secret=$3 WHERE id=$1 AND merchant_id=$2 AND active`, endpointID, merchantID, secret)
	return tag.RowsAffected() == 1, err
}
