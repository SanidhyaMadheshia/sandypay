package postgres

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"sandypay/internal/fakebank"
	"sandypay/internal/payment"
)

func TestBankThreeDSAndSettlement(t *testing.T) {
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
	if _, err := pool.Exec(ctx, `TRUNCATE settlements, bank_transactions, bank_accounts, ledger_entries, ledger_transactions,
		outbox_events, refunds, checkout_sessions, payments, orders, api_keys, merchants RESTART IDENTITY CASCADE`); err != nil {
		t.Fatal(err)
	}
	store := New(pool)
	if err := store.Seed(ctx, "m_p3", "Phase 3", "sk_test_p3"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateBankAccount(ctx, "asha@sandypay", "Asha", "4321", 10_000); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateBankAccount(ctx, "asha@sandypay", "Asha", "4321", 10_000); err != ErrAccountExists {
		t.Fatalf("duplicate account: %v", err)
	}
	svc := payment.NewService(store, fakebank.New(store))
	order := func(key string, amount int64) payment.Order {
		t.Helper()
		o, err := svc.CreateOrder(ctx, "m_p3", key, payment.OrderRequest{AmountMinor: amount, Currency: "INR"})
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	balance := func() int64 {
		t.Helper()
		a, err := store.BankAccount(ctx, "asha@sandypay", "4321")
		if err != nil {
			t.Fatal(err)
		}
		return a.BalanceMinor
	}

	// Wrong PIN declines without moving money.
	o1 := order("o1", 4_000)
	p, err := svc.Pay(ctx, "m_p3", o1.ID, "p1", payment.PaymentRequest{Method: "upi", VPA: "asha@sandypay", PIN: "0000"})
	if err != nil || p.Status != payment.PaymentFailed || p.FailureReason != "invalid_pin" || balance() != 10_000 {
		t.Fatalf("wrong pin: %s/%s bal=%d err=%v", p.Status, p.FailureReason, balance(), err)
	}
	if _, err := store.BankAccount(ctx, "asha@sandypay", "0000"); err != ErrBadPIN {
		t.Fatalf("balance with wrong PIN: %v", err)
	}

	// Correct PIN debits the account once, even when retried.
	p, err = svc.Pay(ctx, "m_p3", o1.ID, "p2", payment.PaymentRequest{Method: "upi", VPA: "asha@sandypay", PIN: "4321"})
	if err != nil || p.Status != payment.PaymentSucceeded || balance() != 6_000 {
		t.Fatalf("debit: %s bal=%d err=%v", p.Status, balance(), err)
	}
	if _, err := svc.Pay(ctx, "m_p3", o1.ID, "p2", payment.PaymentRequest{Method: "upi", VPA: "asha@sandypay", PIN: "4321"}); err != nil || balance() != 6_000 {
		t.Fatalf("retry debited twice: bal=%d err=%v", balance(), err)
	}

	// Insufficient funds.
	o2 := order("o2", 9_000)
	p, _ = svc.Pay(ctx, "m_p3", o2.ID, "p3", payment.PaymentRequest{Method: "upi", VPA: "asha@sandypay", PIN: "4321"})
	if p.FailureReason != "insufficient_funds" || balance() != 6_000 {
		t.Fatalf("overdraft: %s bal=%d", p.FailureReason, balance())
	}

	// Refund credits the customer's account back.
	if _, err := svc.Refund(ctx, "m_p3", p2ID(t, ctx, store, o1.ID), "r1", 1_500, "partial"); err != nil {
		t.Fatal(err)
	}
	if balance() != 6_000 {
		t.Fatalf("pending refund credited early: bal=%d want 6000", balance())
	}
	if n, err := svc.ProcessRefunds(ctx); err != nil || n != 1 {
		t.Fatalf("process refunds: n=%d err=%v", n, err)
	}
	if balance() != 7_500 {
		t.Fatalf("refund credit: bal=%d want 7500", balance())
	}

	// Card 3DS: requires_action, then OTP succeeds; a wrong OTP fails a second order.
	o3 := order("o3", 2_000)
	p, err = svc.Pay(ctx, "m_p3", o3.ID, "p4", payment.PaymentRequest{Method: "card", Instrument: "tok_3ds"})
	if err != nil || p.Status != payment.PaymentRequiresAction {
		t.Fatalf("3ds start: %s err=%v", p.Status, err)
	}
	p, err = svc.SubmitOTP(ctx, p.ID, fakebank.TestOTP)
	if err != nil || p.Status != payment.PaymentSucceeded {
		t.Fatalf("3ds otp: %s err=%v", p.Status, err)
	}
	assertLedger(t, ctx, pool, p.ID)
	o4 := order("o4", 2_000)
	p, _ = svc.Pay(ctx, "m_p3", o4.ID, "p5", payment.PaymentRequest{Method: "card", Instrument: "tok_3ds"})
	for i := 1; i < payment.MaxOTPAttempts; i++ {
		got, err := svc.SubmitOTP(ctx, p.ID, "999999")
		if !errors.Is(err, payment.ErrInvalidOTP) || got.Status != payment.PaymentRequiresAction {
			t.Fatalf("wrong OTP %d: status=%s err=%v", i, got.Status, err)
		}
	}
	p, _ = svc.SubmitOTP(ctx, p.ID, "999999")
	if p.Status != payment.PaymentFailed || p.FailureReason != "otp_attempts_exceeded" {
		t.Fatalf("bad otp: %s/%s", p.Status, p.FailureReason)
	}

	// Abandoned 3DS times out through the reconciler.
	o5 := order("o5", 2_000)
	p, _ = svc.Pay(ctx, "m_p3", o5.ID, "p6", payment.PaymentRequest{Method: "card", Instrument: "tok_3ds"})
	if _, err := pool.Exec(ctx, `UPDATE payments SET updated_at=now()-interval '10 minutes' WHERE id=$1`, p.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ResolvePending(ctx); err != nil {
		t.Fatal(err)
	}
	p, _ = svc.GetPayment(ctx, "m_p3", p.ID)
	if p.FailureReason != "authentication_timeout" {
		t.Fatalf("abandoned 3ds: %s/%s", p.Status, p.FailureReason)
	}

	// Settlement pays exactly what the ledger owes, once, and the report reconciles.
	rep, err := store.Report(ctx, "m_p3")
	if err != nil {
		t.Fatal(err)
	}
	// captured 4000 + 2000, refunded 1500, fee = 2% net of the partial refund fee
	if rep.CapturedMinor != 6_000 || rep.RefundedMinor != 1_500 || !rep.Reconciled || !rep.LedgerBalanced {
		t.Fatalf("report before settle: %+v", rep)
	}
	owed := rep.UnsettledMinor
	settled, err := store.Settle(ctx, time.Now().UTC())
	if err != nil || len(settled) != 1 || settled[0].AmountMinor != owed {
		t.Fatalf("settle: %+v err=%v owed=%d", settled, err, owed)
	}
	again, err := store.Settle(ctx, time.Now().UTC())
	if err != nil || len(again) != 0 {
		t.Fatalf("second settle paid again: %+v err=%v", again, err)
	}
	rep, _ = store.Report(ctx, "m_p3")
	if rep.UnsettledMinor != 0 || rep.SettledMinor != owed || !rep.Reconciled || !rep.LedgerBalanced {
		t.Fatalf("report after settle: %+v", rep)
	}

	// A refund after payout leaves the merchant owing money; settlement must not pay a negative amount.
	if _, err := svc.Refund(ctx, "m_p3", p2ID(t, ctx, store, o1.ID), "r2", 1_000, "after payout"); err != nil {
		t.Fatal(err)
	}
	if again, _ := store.Settle(ctx, time.Now().UTC()); len(again) != 0 {
		t.Fatalf("settled a negative balance: %+v", again)
	}
	rep, _ = store.Report(ctx, "m_p3")
	if rep.UnsettledMinor >= 0 || !rep.Reconciled {
		t.Fatalf("report after post-payout refund: %+v", rep)
	}
}

// p2ID returns the succeeded payment for an order.
func p2ID(t *testing.T, ctx context.Context, store *Store, orderID string) string {
	t.Helper()
	var id string
	if err := store.pool.QueryRow(ctx, `SELECT id FROM payments WHERE order_id=$1 AND status='succeeded'`, orderID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}
