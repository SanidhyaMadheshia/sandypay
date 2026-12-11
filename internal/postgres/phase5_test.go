package postgres

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"sandypay/internal/fakebank"
	"sandypay/internal/payment"
)

func TestUPICollect(t *testing.T) {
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
	if err := store.Seed(ctx, "m_c", "Cinema", "sk_test_c"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateBankAccount(ctx, "riya@sandypay", "Riya", "1357", 5_000); err != nil {
		t.Fatal(err)
	}
	svc := payment.NewService(store, fakebank.New(store))
	collect := func(key string, amount int64) payment.Payment {
		t.Helper()
		o, err := svc.CreateOrder(ctx, "m_c", "o-"+key, payment.OrderRequest{AmountMinor: amount, Currency: "INR", Receipt: "seat_" + key})
		if err != nil {
			t.Fatal(err)
		}
		p, err := svc.Pay(ctx, "m_c", o.ID, "p-"+key, payment.PaymentRequest{Method: "upi", Flow: "collect", VPA: "riya@sandypay"})
		if err != nil || p.Status != payment.PaymentPending || p.FailureReason != "awaiting_customer" {
			t.Fatalf("collect %s: %s/%s err=%v", key, p.Status, p.FailureReason, err)
		}
		return p
	}
	balance := func() int64 {
		t.Helper()
		a, err := store.BankAccount(ctx, "riya@sandypay", "1357")
		if err != nil {
			t.Fatal(err)
		}
		return a.BalanceMinor
	}

	p := collect("a", 2_000)
	reqs, err := store.CollectRequests(ctx, "riya@sandypay", "1357")
	if err != nil || len(reqs) != 1 || reqs[0].PaymentID != p.ID || reqs[0].Merchant != "Cinema" || reqs[0].Receipt != "seat_a" {
		t.Fatalf("inbox: %+v err=%v", reqs, err)
	}
	if _, err := store.CollectRequests(ctx, "riya@sandypay", "0000"); err != ErrBadPIN {
		t.Fatalf("inbox with wrong PIN: %v", err)
	}
	if _, err := svc.RespondCollect(ctx, p.ID, "riya@sandypay", "0000", true); !errors.Is(err, payment.ErrWrongPIN) {
		t.Fatalf("approve with wrong PIN: %v", err)
	}
	if _, err := svc.RespondCollect(ctx, p.ID, "someone@sandypay", "1357", true); !errors.Is(err, payment.ErrNotCollectRequest) {
		t.Fatalf("approve as another VPA: %v", err)
	}
	got, err := svc.RespondCollect(ctx, p.ID, "riya@sandypay", "1357", true)
	if err != nil || got.Status != payment.PaymentSucceeded || balance() != 3_000 {
		t.Fatalf("approve: %s err=%v bal=%d", got.Status, err, balance())
	}
	assertLedger(t, ctx, pool, p.ID)
	if _, err := svc.RespondCollect(ctx, p.ID, "riya@sandypay", "1357", true); !errors.Is(err, payment.ErrNotCollectRequest) || balance() != 3_000 {
		t.Fatalf("second approve: err=%v bal=%d", err, balance())
	}

	p = collect("b", 1_000)
	got, err = svc.RespondCollect(ctx, p.ID, "riya@sandypay", "1357", false)
	if err != nil || got.Status != payment.PaymentFailed || got.FailureReason != "customer_declined" || balance() != 3_000 {
		t.Fatalf("decline: %s/%s err=%v", got.Status, got.FailureReason, err)
	}

	p = collect("c", 1_000)
	if _, err := pool.Exec(ctx, `UPDATE payments SET next_check_at=now()-interval '1 second' WHERE id=$1`, p.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ResolvePending(ctx); err != nil {
		t.Fatal(err)
	}
	got, _ = svc.GetPayment(ctx, "m_c", p.ID)
	if got.FailureReason != "collect_expired" || balance() != 3_000 {
		t.Fatalf("unanswered collect: %s/%s bal=%d", got.Status, got.FailureReason, balance())
	}
	if reqs, _ := store.CollectRequests(ctx, "riya@sandypay", "1357"); len(reqs) != 0 {
		t.Fatalf("inbox should be empty: %+v", reqs)
	}
}
