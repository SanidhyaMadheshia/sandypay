package postgres

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"sandypay/internal/fakebank"
	"sandypay/internal/payment"
)

func TestAsyncRefundsLimitsAndWebhookAdmin(t *testing.T) {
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
	if _, err := pool.Exec(ctx, `TRUNCATE webhook_deliveries, webhook_endpoints, settlements, bank_transactions, bank_accounts,
		ledger_entries, ledger_transactions, outbox_events, refunds, checkout_sessions, payments, orders, api_keys, merchants
		RESTART IDENTITY CASCADE`); err != nil {
		t.Fatal(err)
	}
	store := New(pool)
	if err := store.Seed(ctx, "m_p4", "Phase 4", "sk_test_p4"); err != nil {
		t.Fatal(err)
	}
	svc := payment.NewService(store, fakebank.New(store))
	pay := func(key string, req payment.PaymentRequest) payment.Payment {
		t.Helper()
		o, err := svc.CreateOrder(ctx, "m_p4", "o-"+key, payment.OrderRequest{AmountMinor: 10_000, Currency: "INR"})
		if err != nil {
			t.Fatal(err)
		}
		p, err := svc.Pay(ctx, "m_p4", o.ID, "p-"+key, req)
		if err != nil || p.Status != payment.PaymentSucceeded {
			t.Fatalf("pay %s: %s err=%v", key, p.Status, err)
		}
		return p
	}
	refundStatus := func(id string) (status, reason string) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT status, failure_reason FROM refunds WHERE id=$1`, id).Scan(&status, &reason); err != nil {
			t.Fatal(err)
		}
		return
	}

	// A refund the bank rejects is reversed: ledger and refundable amount go back to before.
	p := pay("fail", payment.PaymentRequest{Method: "card", Instrument: "tok_refund_fail"})
	r, err := svc.Refund(ctx, "m_p4", p.ID, "r-fail", 4_000, "test")
	if err != nil || r.Status != "pending" {
		t.Fatalf("refund create: %+v err=%v", r, err)
	}
	if _, err := svc.ProcessRefunds(ctx); err != nil {
		t.Fatal(err)
	}
	if st, reason := refundStatus(r.ID); st != "failed" || reason != "card_closed" {
		t.Fatalf("refund outcome: %s/%s", st, reason)
	}
	assertRefundState(t, ctx, pool, p.ID, 0, "none")
	rep, err := store.Report(ctx, "m_p4")
	if err != nil || !rep.Reconciled || !rep.LedgerBalanced || rep.RefundedMinor != 0 {
		t.Fatalf("report after failed refund: %+v err=%v", rep, err)
	}
	if _, err := svc.ProcessRefunds(ctx); err != nil { // re-running must not reverse twice
		t.Fatal(err)
	}
	if rep2, _ := store.Report(ctx, "m_p4"); rep2 != rep {
		t.Fatalf("second ProcessRefunds changed books: %+v -> %+v", rep, rep2)
	}
	var failedEvents int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM outbox_events WHERE aggregate_id=$1 AND event_type='refund.failed'`, p.ID).Scan(&failedEvents); err != nil || failedEvents != 1 {
		t.Fatalf("refund.failed events=%d err=%v", failedEvents, err)
	}
	// The full amount is refundable again after a failure.
	if _, err := svc.Refund(ctx, "m_p4", p.ID, "r-full", 10_000, "retry"); err != nil {
		t.Fatalf("refund after failure: %v", err)
	}

	// A successful card refund goes pending -> processed.
	p = pay("ok", payment.PaymentRequest{Method: "card", Instrument: "tok_success"})
	r, _ = svc.Refund(ctx, "m_p4", p.ID, "r-ok", 10_000, "")
	if _, err := svc.ProcessRefunds(ctx); err != nil {
		t.Fatal(err)
	}
	if st, _ := refundStatus(r.ID); st != "processed" {
		t.Fatalf("refund outcome: %s", st)
	}

	// Five wrong PINs lock the account, and even the right PIN is refused while locked.
	if _, err := store.CreateBankAccount(ctx, "lock@sandypay", "Lock Test", "2468", 50_000); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < maxPINAttempts; i++ {
		if _, err := store.BankAccount(ctx, "lock@sandypay", "0000"); err != ErrBadPIN {
			t.Fatalf("wrong PIN %d: %v", i, err)
		}
	}
	if _, err := store.BankAccount(ctx, "lock@sandypay", "2468"); err != ErrLocked {
		t.Fatalf("correct PIN while locked: %v", err)
	}
	if reason, _ := store.Debit(ctx, "lock@sandypay", "2468", 100, "pay_locked"); reason != "account_locked" {
		t.Fatalf("debit while locked: %q", reason)
	}
	if _, err := pool.Exec(ctx, `UPDATE bank_accounts SET locked_until=now()-interval '1 second' WHERE vpa='lock@sandypay'`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.BankAccount(ctx, "lock@sandypay", "2468"); err != nil {
		t.Fatalf("after lockout expires: %v", err)
	}

	// Webhook admin is scoped to the owning merchant.
	ep, err := store.CreateEndpoint(ctx, "m_p4", "http://127.0.0.1:1/hook", "whsec_a")
	if err != nil {
		t.Fatal(err)
	}
	if ok, _ := store.RotateSecret(ctx, "m_other", ep.ID, "whsec_x"); ok {
		t.Fatal("another merchant rotated the secret")
	}
	if ok, _ := store.RotateSecret(ctx, "m_p4", ep.ID, "whsec_b"); !ok {
		t.Fatal("rotate failed")
	}
	if err := store.InsertDeliveries(ctx, "00000000-0000-4000-8000-000000000001", "payment.succeeded", "m_p4", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	var deliveryID string
	if err := pool.QueryRow(ctx, `SELECT id FROM webhook_deliveries WHERE endpoint_id=$1`, ep.ID).Scan(&deliveryID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE webhook_deliveries SET status='failed', attempts=8 WHERE id=$1`, deliveryID); err != nil {
		t.Fatal(err)
	}
	if ok, _ := store.RetryDelivery(ctx, "m_other", deliveryID); ok {
		t.Fatal("another merchant retried the delivery")
	}
	if ok, err := store.RetryDelivery(ctx, "m_p4", deliveryID); !ok || err != nil {
		t.Fatalf("retry: ok=%v err=%v", ok, err)
	}
	due, _ := store.DueDeliveries(ctx, 10)
	if len(due) != 1 || due[0].Attempts != 0 || due[0].Secret != "whsec_b" {
		t.Fatalf("requeued delivery: %+v", due)
	}
	if ok, _ := store.DisableEndpoint(ctx, "m_p4", ep.ID); !ok {
		t.Fatal("disable failed")
	}
	if due, _ := store.DueDeliveries(ctx, 10); len(due) != 0 {
		t.Fatalf("disabled endpoint still receives deliveries: %d", len(due))
	}
}
