package postgres

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"sandypay/internal/fakebank"
	"sandypay/internal/payment"
)

func TestPaymentFlowAgainstPostgres(t *testing.T) {
	dsn := os.Getenv("SANDYPAY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set SANDYPAY_TEST_DATABASE_URL to run Postgres integration tests")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, `TRUNCATE ledger_entries, ledger_transactions, outbox_events, refunds, payments, orders, api_keys, merchants RESTART IDENTITY CASCADE`); err != nil {
		t.Fatal(err)
	}

	store := New(pool)
	if err := store.Seed(ctx, "m_test", "Test Merchant", "sk_test_integration"); err != nil {
		t.Fatal(err)
	}
	merchantID, err := store.MerchantForAPIKey(ctx, "sk_test_integration")
	if err != nil || merchantID != "m_test" {
		t.Fatalf("api key auth: merchant=%q err=%v", merchantID, err)
	}
	if _, err := store.MerchantForAPIKey(ctx, "wrong"); !errors.Is(err, payment.ErrUnauthenticated) {
		t.Fatalf("wrong API key error=%v", err)
	}
	svc := payment.NewService(store, fakebank.New(store))

	orderReq := payment.OrderRequest{AmountMinor: 49_900, Currency: "INR", Receipt: "booking_42"}
	order, err := svc.CreateOrder(ctx, "m_test", "order-idem-1", orderReq)
	if err != nil {
		t.Fatal(err)
	}
	again, err := svc.CreateOrder(ctx, "m_test", "order-idem-1", orderReq)
	if err != nil || again.ID != order.ID {
		t.Fatalf("idempotent order: id=%s err=%v", again.ID, err)
	}
	conflict := orderReq
	conflict.AmountMinor++
	if _, err := svc.CreateOrder(ctx, "m_test", "order-idem-1", conflict); !errors.Is(err, payment.ErrIdempotencyConflict) {
		t.Fatalf("changed request with same key: %v", err)
	}

	payReq := payment.PaymentRequest{Method: "upi", VPA: "success@sandypay"}
	p, err := svc.Pay(ctx, "m_test", order.ID, "payment-idem-1", payReq)
	if err != nil {
		t.Fatal(err)
	}
	if p.Status != payment.PaymentSucceeded {
		t.Fatalf("payment status=%s reason=%s", p.Status, p.FailureReason)
	}
	assertLedger(t, ctx, pool, p.ID)

	var merchantBalance int64
	if err := pool.QueryRow(ctx, `SELECT COALESCE(SUM(amount_minor),0) FROM ledger_entries WHERE account='merchant:m_test'`).Scan(&merchantBalance); err != nil {
		t.Fatal(err)
	}
	if merchantBalance != -48_902 {
		t.Fatalf("merchant balance=%d want -48902", merchantBalance)
	}

	var orderStatus payment.OrderStatus
	if err := pool.QueryRow(ctx, `SELECT status FROM orders WHERE id=$1`, order.ID).Scan(&orderStatus); err != nil {
		t.Fatal(err)
	}
	if orderStatus != payment.OrderPaid {
		t.Fatalf("order status=%s want paid", orderStatus)
	}

	// Same key returns the same payment, without another ledger or outbox row.
	againPayment, err := svc.Pay(ctx, "m_test", order.ID, "payment-idem-1", payReq)
	if err != nil || againPayment.ID != p.ID || againPayment.BankReference != p.BankReference {
		t.Fatalf("idempotent payment: id=%s err=%v", againPayment.ID, err)
	}
	assertLedger(t, ctx, pool, p.ID)
	var outboxCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM outbox_events WHERE aggregate_id=$1`, p.ID).Scan(&outboxCount); err != nil {
		t.Fatal(err)
	}
	if outboxCount != 2 {
		t.Fatalf("outbox events=%d want 2", outboxCount)
	}

	// Refunds append compensating entries; they never rewrite the capture.
	refund, err := svc.Refund(ctx, "m_test", p.ID, "refund-idem-1", 10_000, "customer request")
	if err != nil {
		t.Fatal(err)
	}
	assertRefundState(t, ctx, pool, p.ID, 10_000, "partial")
	againRefund, err := svc.Refund(ctx, "m_test", p.ID, "refund-idem-1", 10_000, "customer request")
	if err != nil || againRefund.ID != refund.ID {
		t.Fatalf("idempotent refund: id=%s err=%v", againRefund.ID, err)
	}
	var refundCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM refunds WHERE payment_id=$1`, p.ID).Scan(&refundCount); err != nil {
		t.Fatal(err)
	}
	if refundCount != 1 {
		t.Fatalf("refund count=%d want 1", refundCount)
	}
	if _, err := svc.Refund(ctx, "m_test", p.ID, "refund-idem-2", 40_000, "too much"); !errors.Is(err, payment.ErrRefundExceedsPayment) {
		t.Fatalf("over-refund: %v", err)
	}
	if _, err := svc.Refund(ctx, "m_test", p.ID, "refund-idem-3", 39_900, "remaining"); err != nil {
		t.Fatal(err)
	}
	assertRefundState(t, ctx, pool, p.ID, 49_900, "refunded")
	assertLedger(t, ctx, pool, p.ID)
	var refundEvents int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM outbox_events WHERE aggregate_id=$1 AND event_type='refund.created'`, p.ID).Scan(&refundEvents); err != nil {
		t.Fatal(err)
	}
	if refundEvents != 2 {
		t.Fatalf("refund events=%d want 2", refundEvents)
	}

	if _, err := svc.Pay(ctx, "m_test", order.ID, "payment-idem-2", payReq); !errors.Is(err, payment.ErrOrderPaid) {
		t.Fatalf("second success on paid order: %v", err)
	}

	// A definitive decline has an event but no money movement.
	failedOrder, err := svc.CreateOrder(ctx, "m_test", "order-idem-2", payment.OrderRequest{AmountMinor: 500, Currency: "INR", Receipt: "booking_43"})
	if err != nil {
		t.Fatal(err)
	}
	failed, err := svc.Pay(ctx, "m_test", failedOrder.ID, "payment-idem-1", payment.PaymentRequest{Method: "upi", VPA: "failure@sandypay"})
	if err != nil {
		t.Fatal(err)
	}
	if failed.Status != payment.PaymentFailed || failed.FailureReason != "insufficient_funds" {
		t.Fatalf("failed payment: %s/%s", failed.Status, failed.FailureReason)
	}
	assertNoLedger(t, ctx, pool, failed.ID)
	if _, err := svc.GetPayment(ctx, "m_other", failed.ID); !errors.Is(err, payment.ErrNotFound) {
		t.Fatalf("cross-merchant read: %v", err)
	}

	// Unknown bank result becomes pending and can be retried by the same request.
	pendingOrder, err := svc.CreateOrder(ctx, "m_test", "order-idem-3", payment.OrderRequest{AmountMinor: 700, Currency: "INR"})
	if err != nil {
		t.Fatal(err)
	}
	pending, err := svc.Pay(ctx, "m_test", pendingOrder.ID, "payment-idem-1", payment.PaymentRequest{Method: "upi", VPA: "error@sandypay"})
	if err != nil {
		t.Fatal(err)
	}
	if pending.Status != payment.PaymentPending || pending.FailureReason != "bank_unavailable" {
		t.Fatalf("pending payment: %s/%s", pending.Status, pending.FailureReason)
	}
	assertNoLedger(t, ctx, pool, pending.ID)

	// Regression: a pending row with no next_check_at (pre-migration data) must not be orphaned.
	if _, err := pool.Exec(ctx, `UPDATE payments SET next_check_at=NULL WHERE id=$1`, pending.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ResolvePending(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ := svc.GetPayment(ctx, "m_test", pending.ID); got.Status == payment.PaymentPending {
		t.Fatalf("pending payment with NULL next_check_at was never resolved")
	}

	// Concurrent retries of one attempt produce one bank call/one capture.
	concurrentOrder, err := svc.CreateOrder(ctx, "m_test", "order-idem-4", payment.OrderRequest{AmountMinor: 1_000, Currency: "INR"})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	ids := make(chan string, 8)
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p, err := svc.Pay(ctx, "m_test", concurrentOrder.ID, "payment-idem-concurrent", payReq)
			ids <- p.ID
			errs <- err
		}()
	}
	wg.Wait()
	close(ids)
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent pay: %v", err)
		}
	}
	var first string
	for id := range ids {
		if first == "" {
			first = id
		}
		if id != first {
			t.Fatalf("concurrent retry created %s and %s", first, id)
		}
	}
	assertLedger(t, ctx, pool, first)

	// Pending payments are resolved by the reconciliation worker, not left forever.
	resolveOrder, err := svc.CreateOrder(ctx, "m_test", "order-idem-6", payment.OrderRequest{AmountMinor: 1_100, Currency: "INR"})
	if err != nil {
		t.Fatal(err)
	}
	pendingResolved, err := svc.Pay(ctx, "m_test", resolveOrder.ID, "payment-idem-resolve", payment.PaymentRequest{Method: "upi", VPA: "pending@sandypay"})
	if err != nil {
		t.Fatal(err)
	}
	if pendingResolved.Status != payment.PaymentPending {
		t.Fatalf("pending setup status=%s", pendingResolved.Status)
	}
	if _, err := pool.Exec(ctx, `UPDATE payments SET next_check_at=now()-interval '1 second' WHERE id=$1`, pendingResolved.ID); err != nil {
		t.Fatal(err)
	}
	n, err := svc.ResolvePending(ctx)
	if err != nil || n == 0 {
		t.Fatalf("resolve pending: n=%d err=%v", n, err)
	}
	pendingResolved, err = svc.GetPayment(ctx, "m_test", pendingResolved.ID)
	if err != nil {
		t.Fatal(err)
	}
	if pendingResolved.Status != payment.PaymentSucceeded {
		t.Fatalf("reconciled status=%s reason=%s", pendingResolved.Status, pendingResolved.FailureReason)
	}
	assertLedger(t, ctx, pool, pendingResolved.ID)

	// A bank confirmation after order expiry is captured for accounting, but cannot mark the order paid.
	lateOrder, err := svc.CreateOrder(ctx, "m_test", "order-idem-5", payment.OrderRequest{AmountMinor: 900, Currency: "INR"})
	if err != nil {
		t.Fatal(err)
	}
	latePayment, created, err := store.BeginPayment(ctx, "m_test", lateOrder.ID, "payment-idem-late", payReq, time.Now().UTC())
	if err != nil || !created {
		t.Fatalf("begin late payment: created=%v err=%v", created, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE orders SET expires_at=now()-interval '1 second' WHERE id=$1`, lateOrder.ID); err != nil {
		t.Fatal(err)
	}
	latePayment, err = store.FinalizePayment(ctx, "m_test", latePayment.ID, payment.AuthorizationResult{Status: payment.PaymentSucceeded, BankReference: "bank_late"})
	if err != nil {
		t.Fatal(err)
	}
	if latePayment.Status != payment.PaymentSucceeded {
		t.Fatalf("late payment status=%s", latePayment.Status)
	}
	if err := pool.QueryRow(ctx, `SELECT status FROM orders WHERE id=$1`, lateOrder.ID).Scan(&orderStatus); err != nil {
		t.Fatal(err)
	}
	if orderStatus != payment.OrderExpired {
		t.Fatalf("late-captured order status=%s want expired", orderStatus)
	}
	assertLedger(t, ctx, pool, latePayment.ID)
	// Late success is refunded in full automatically, so the customer is never charged for a lost order.
	assertRefundState(t, ctx, pool, latePayment.ID, 900, "refunded")
	var lateRefundEvents int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM outbox_events WHERE aggregate_id=$1 AND event_type='refund.created'`, latePayment.ID).Scan(&lateRefundEvents); err != nil {
		t.Fatal(err)
	}
	if lateRefundEvents != 1 {
		t.Fatalf("auto-refund events=%d want 1", lateRefundEvents)
	}
	// Replaying the same finalization must not refund twice.
	if _, err := store.FinalizePayment(ctx, "m_test", latePayment.ID, payment.AuthorizationResult{Status: payment.PaymentSucceeded, BankReference: "bank_late"}); err != nil {
		t.Fatal(err)
	}
	assertRefundState(t, ctx, pool, latePayment.ID, 900, "refunded")

	// The expiry job expires stale unpaid orders and emits order.expired exactly once.
	stale, err := svc.CreateOrder(ctx, "m_test", "order-idem-stale", payment.OrderRequest{AmountMinor: 300, Currency: "INR"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE orders SET expires_at=now()-interval '1 second' WHERE id=$1`, stale.ID); err != nil {
		t.Fatal(err)
	}
	if n, err := store.ExpireOrders(ctx, time.Now().UTC()); err != nil || n < 1 {
		t.Fatalf("expire: n=%d err=%v", n, err)
	}
	if n, _ := store.ExpireOrders(ctx, time.Now().UTC()); n != 0 {
		t.Fatalf("second expire run touched %d orders", n)
	}
	var expiredEvents int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM outbox_events WHERE aggregate_id=$1 AND event_type='order.expired'`, stale.ID).Scan(&expiredEvents); err != nil {
		t.Fatal(err)
	}
	if expiredEvents != 1 {
		t.Fatalf("order.expired events=%d want 1", expiredEvents)
	}
	if _, err := svc.Pay(ctx, "m_test", stale.ID, "pay-stale", payReq); !errors.Is(err, payment.ErrOrderExpired) {
		t.Fatalf("paying an expired order: %v", err)
	}
}

func assertLedger(t *testing.T, ctx context.Context, pool *pgxpool.Pool, paymentID string) {
	t.Helper()
	var sum int64
	var count int
	if err := pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(le.amount_minor),0), count(*)
		FROM ledger_entries le JOIN ledger_transactions lt ON lt.id=le.transaction_id
		WHERE lt.payment_id=$1`, paymentID).Scan(&sum, &count); err != nil {
		t.Fatal(err)
	}
	if sum != 0 || count < 2 {
		t.Fatalf("ledger sum=%d count=%d", sum, count)
	}
	var txCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM ledger_transactions WHERE payment_id=$1 AND kind='capture'`, paymentID).Scan(&txCount); err != nil {
		t.Fatal(err)
	}
	if txCount != 1 {
		t.Fatalf("capture transactions=%d want 1", txCount)
	}
}

func assertNoLedger(t *testing.T, ctx context.Context, pool *pgxpool.Pool, paymentID string) {
	t.Helper()
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM ledger_transactions WHERE payment_id=$1`, paymentID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("non-success payment has %d ledger transactions", count)
	}
}

func assertRefundState(t *testing.T, ctx context.Context, pool *pgxpool.Pool, paymentID string, amount int64, status string) {
	t.Helper()
	var gotAmount int64
	var gotStatus string
	if err := pool.QueryRow(ctx, `SELECT amount_refunded, refund_status FROM payments WHERE id=$1`, paymentID).Scan(&gotAmount, &gotStatus); err != nil {
		t.Fatal(err)
	}
	if gotAmount != amount || gotStatus != status {
		t.Fatalf("refund state amount=%d status=%s, want %d/%s", gotAmount, gotStatus, amount, status)
	}
}
