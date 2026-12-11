package postgres

import (
	"context"
	"fmt"
)

// Gauges are the numbers an on-call engineer would alert on.
func (s *Store) Gauges(ctx context.Context) (map[string]float64, error) {
	g := map[string]float64{}
	var outboxDepth, outboxLag, pendingPayments, oldestPending, pendingRefunds, failedWebhooks, pendingWebhooks, ledgerSum float64
	err := s.pool.QueryRow(ctx, `
		SELECT
		  (SELECT count(*) FROM outbox_events WHERE sent_at IS NULL),
		  (SELECT COALESCE(EXTRACT(EPOCH FROM now()-min(created_at)),0) FROM outbox_events WHERE sent_at IS NULL),
		  (SELECT count(*) FROM payments WHERE status IN ('processing','pending','requires_action')),
		  (SELECT COALESCE(EXTRACT(EPOCH FROM now()-min(created_at)),0) FROM payments WHERE status IN ('processing','pending','requires_action')),
		  (SELECT count(*) FROM refunds WHERE status='pending'),
		  (SELECT count(*) FROM webhook_deliveries WHERE status='failed'),
		  (SELECT count(*) FROM webhook_deliveries WHERE status='pending'),
		  (SELECT COALESCE(SUM(amount_minor),0) FROM ledger_entries)`).
		Scan(&outboxDepth, &outboxLag, &pendingPayments, &oldestPending, &pendingRefunds, &failedWebhooks, &pendingWebhooks, &ledgerSum)
	if err != nil {
		return nil, err
	}
	g["sandypay_outbox_unpublished"] = outboxDepth
	g["sandypay_outbox_oldest_unpublished_seconds"] = outboxLag
	g["sandypay_payments_in_flight"] = pendingPayments
	g["sandypay_payments_oldest_in_flight_seconds"] = oldestPending
	g["sandypay_refunds_pending"] = pendingRefunds
	g["sandypay_webhook_deliveries_failed"] = failedWebhooks
	g["sandypay_webhook_deliveries_pending"] = pendingWebhooks
	g["sandypay_ledger_imbalance_minor"] = ledgerSum // must always be 0

	rows, err := s.pool.Query(ctx, `SELECT status, count(*) FROM payments GROUP BY status`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var status string
		var n float64
		if err := rows.Scan(&status, &n); err != nil {
			return nil, err
		}
		g[fmt.Sprintf("sandypay_payments{status=%q}", status)] = n
	}
	return g, rows.Err()
}
