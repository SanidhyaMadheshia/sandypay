package postgres

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// ExpireOrders marks unpaid orders past expires_at as expired and emits order.expired.
// A payment still pending at that point may succeed later; FinalizePayment auto-refunds it.
func (s *Store) ExpireOrders(ctx context.Context, now time.Time) (int, error) {
	n := 0
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			UPDATE orders SET status='expired', updated_at=$1
			WHERE id IN (
				SELECT id FROM orders WHERE status IN ('created','attempted') AND expires_at <= $1
				ORDER BY expires_at LIMIT 200 FOR UPDATE SKIP LOCKED)
			RETURNING id, merchant_id, amount_minor, currency, receipt`, now)
		if err != nil {
			return err
		}
		type expired struct {
			id, merchant, currency, receipt string
			amount                          int64
		}
		var list []expired
		for rows.Next() {
			var e expired
			if err := rows.Scan(&e.id, &e.merchant, &e.amount, &e.currency, &e.receipt); err != nil {
				rows.Close()
				return err
			}
			list = append(list, e)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, e := range list {
			if err := insertEventWithData(ctx, tx, "order.expired", e.id, map[string]any{
				"order_id": e.id, "merchant_id": e.merchant, "amount_minor": e.amount,
				"currency": e.currency, "receipt": e.receipt, "status": "expired",
			}, now); err != nil {
				return err
			}
		}
		n = len(list)
		return nil
	})
	return n, err
}
