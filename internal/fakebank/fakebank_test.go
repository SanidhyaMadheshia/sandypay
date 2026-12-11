package fakebank

import (
	"context"
	"errors"
	"testing"

	"sandypay/internal/payment"
)

func TestScenarios(t *testing.T) {
	tests := []struct {
		vpa        string
		wantStatus payment.PaymentStatus
		wantReason string
		wantErr    bool
	}{
		{"success@sandypay", payment.PaymentSucceeded, "", false},
		{"failure@sandypay", payment.PaymentFailed, "insufficient_funds", false},
		{"invalid@sandypay", payment.PaymentFailed, "invalid_vpa", false},
		{"pending@sandypay", payment.PaymentPending, "bank_pending", false},
		{"error@sandypay", "", "", true},
		{"unknown@sandypay", payment.PaymentFailed, "unknown_vpa", false},
	}
	for _, tt := range tests {
		t.Run(tt.vpa, func(t *testing.T) {
			got, err := New(nil).Authorize(context.Background(), payment.AuthorizationRequest{Method: "upi", VPA: tt.vpa})
			if (err != nil) != tt.wantErr {
				t.Fatalf("err=%v wantErr=%v", err, tt.wantErr)
			}
			if err != nil && !errors.Is(err, ErrUnavailable) {
				t.Fatalf("unexpected error: %v", err)
			}
			if got.Status != tt.wantStatus || got.Reason != tt.wantReason {
				t.Fatalf("got %s/%s want %s/%s", got.Status, got.Reason, tt.wantStatus, tt.wantReason)
			}
		})
	}
}
func TestCardAndNetbanking(t *testing.T) {
	tests := []struct {
		method, instrument string
		want               payment.PaymentStatus
	}{
		{"card", "tok_success", payment.PaymentSucceeded},
		{"card", "tok_failure", payment.PaymentFailed},
		{"card", "tok_pending", payment.PaymentPending},
		{"netbanking", "testbank_success", payment.PaymentSucceeded},
		{"netbanking", "testbank_failure", payment.PaymentFailed},
		{"netbanking", "testbank_pending", payment.PaymentPending},
	}
	for _, tt := range tests {
		t.Run(tt.method+"/"+tt.instrument, func(t *testing.T) {
			got, err := New(nil).Authorize(context.Background(), payment.AuthorizationRequest{Method: tt.method, Instrument: tt.instrument})
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != tt.want {
				t.Fatalf("status=%s want %s", got.Status, tt.want)
			}
		})
	}
}

func TestResolve(t *testing.T) {
	tests := []struct {
		method, instrument, vpa string
		want                    payment.PaymentStatus
	}{
		{"upi", "", "pending@sandypay", payment.PaymentSucceeded},
		{"upi", "", "pending-failure@sandypay", payment.PaymentFailed},
		{"upi", "", "error@sandypay", payment.PaymentFailed},
		{"card", "tok_success", "", payment.PaymentSucceeded},
		{"netbanking", "testbank_pending", "", payment.PaymentPending},
	}
	for _, tt := range tests {
		t.Run(tt.method+"/"+tt.instrument+tt.vpa, func(t *testing.T) {
			got, err := New(nil).Resolve(context.Background(), payment.Payment{Method: tt.method, Instrument: tt.instrument, VPA: tt.vpa})
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != tt.want {
				t.Fatalf("status=%s want %s", got.Status, tt.want)
			}
		})
	}
}

type memAccounts struct {
	balance map[string]int64
	pin     map[string]string
	debits  map[string]bool
}

func (m *memAccounts) Debit(_ context.Context, vpa, pin string, amount int64, ref string) (string, error) {
	if m.debits[ref] {
		return "", nil
	}
	if _, ok := m.balance[vpa]; !ok {
		return "unknown_vpa", nil
	}
	if m.pin[vpa] != pin {
		return "invalid_pin", nil
	}
	if m.balance[vpa] < amount {
		return "insufficient_funds", nil
	}
	m.balance[vpa] -= amount
	m.debits[ref] = true
	return "", nil
}

func (m *memAccounts) Debited(_ context.Context, ref string) (bool, error) { return m.debits[ref], nil }

func TestAccountDebits(t *testing.T) {
	acc := &memAccounts{
		balance: map[string]int64{"sandy@sandypay": 1_000},
		pin:     map[string]string{"sandy@sandypay": "1234"},
		debits:  map[string]bool{},
	}
	bank := New(acc)
	pay := func(pin string, amount int64, ref string) payment.AuthorizationResult {
		t.Helper()
		got, err := bank.Authorize(context.Background(), payment.AuthorizationRequest{
			PaymentID: ref, Method: "upi", VPA: "sandy@sandypay", PIN: pin, AmountMinor: amount,
		})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := pay("0000", 100, "pay_1"); got.Status != payment.PaymentFailed || got.Reason != "invalid_pin" {
		t.Fatalf("wrong PIN: %+v", got)
	}
	if got := pay("1234", 5_000, "pay_2"); got.Reason != "insufficient_funds" {
		t.Fatalf("overdraft: %+v", got)
	}
	if got := pay("1234", 600, "pay_3"); got.Status != payment.PaymentSucceeded {
		t.Fatalf("debit: %+v", got)
	}
	pay("1234", 600, "pay_3") // retry of the same payment must not debit twice
	if acc.balance["sandy@sandypay"] != 400 {
		t.Fatalf("balance=%d want 400", acc.balance["sandy@sandypay"])
	}
	r, _ := bank.Resolve(context.Background(), payment.Payment{ID: "pay_3", Method: "upi", VPA: "sandy@sandypay"})
	if r.Status != payment.PaymentSucceeded {
		t.Fatalf("resolve debited: %+v", r)
	}
	r, _ = bank.Resolve(context.Background(), payment.Payment{ID: "pay_9", Method: "upi", VPA: "sandy@sandypay"})
	if r.Status != payment.PaymentFailed {
		t.Fatalf("resolve missing debit: %+v", r)
	}
}

func Test3DS(t *testing.T) {
	bank := New(nil)
	got, _ := bank.Authorize(context.Background(), payment.AuthorizationRequest{Method: "card", Instrument: "tok_3ds"})
	if got.Status != payment.PaymentRequiresAction {
		t.Fatalf("tok_3ds status=%s", got.Status)
	}
	p := payment.Payment{Status: payment.PaymentRequiresAction, BankReference: got.BankReference}
	if r, _ := bank.VerifyOTP(context.Background(), p, TestOTP); r.Status != payment.PaymentSucceeded {
		t.Fatalf("good OTP: %+v", r)
	}
	if r, _ := bank.VerifyOTP(context.Background(), p, "000000"); r.Reason != "invalid_otp" {
		t.Fatalf("bad OTP: %+v", r)
	}
	if r, _ := bank.Resolve(context.Background(), p); r.Reason != "authentication_timeout" {
		t.Fatalf("abandoned 3DS: %+v", r)
	}
}

func (m *memAccounts) CheckPIN(_ context.Context, vpa, pin string) (string, error) {
	if _, ok := m.balance[vpa]; !ok {
		return "unknown_vpa", nil
	}
	if m.pin[vpa] != pin {
		return "invalid_pin", nil
	}
	return "", nil
}

func (m *memAccounts) Exists(_ context.Context, vpa string) (bool, error) {
	_, ok := m.balance[vpa]
	return ok, nil
}

func TestCollect(t *testing.T) {
	acc := &memAccounts{
		balance: map[string]int64{"sandy@sandypay": 1_000},
		pin:     map[string]string{"sandy@sandypay": "1234"},
		debits:  map[string]bool{},
	}
	bank := New(acc)
	ctx := context.Background()
	got, _ := bank.Authorize(ctx, payment.AuthorizationRequest{PaymentID: "pay_c", Method: "upi", Flow: "collect", VPA: "sandy@sandypay", AmountMinor: 400})
	if got.Status != payment.PaymentPending || got.Reason != "awaiting_customer" || acc.balance["sandy@sandypay"] != 1_000 {
		t.Fatalf("collect request debited or not pending: %+v bal=%d", got, acc.balance["sandy@sandypay"])
	}
	if got, _ := bank.Authorize(ctx, payment.AuthorizationRequest{Method: "upi", Flow: "collect", VPA: "nobody@sandypay"}); got.Reason != "unknown_vpa" {
		t.Fatalf("unknown VPA: %+v", got)
	}
	p := payment.Payment{ID: "pay_c", Method: "upi", Flow: "collect", VPA: "sandy@sandypay", AmountMinor: 400, Status: payment.PaymentPending}
	if r, _ := bank.RespondCollect(ctx, p, "0000", true); r.Status != payment.PaymentPending || r.Reason != "invalid_pin" {
		t.Fatalf("wrong PIN must keep request open: %+v", r)
	}
	if r, _ := bank.RespondCollect(ctx, p, "1234", true); r.Status != payment.PaymentSucceeded || acc.balance["sandy@sandypay"] != 600 {
		t.Fatalf("approve: %+v bal=%d", r, acc.balance["sandy@sandypay"])
	}
	if r, _ := bank.Resolve(ctx, p); r.Status != payment.PaymentSucceeded {
		t.Fatalf("resolve after approval must see the debit: %+v", r)
	}
	p.ID = "pay_d"
	if r, _ := bank.RespondCollect(ctx, p, "1234", false); r.Reason != "customer_declined" {
		t.Fatalf("decline: %+v", r)
	}
	if r, _ := bank.Resolve(ctx, p); r.Reason != "collect_expired" {
		t.Fatalf("unanswered collect: %+v", r)
	}
}
