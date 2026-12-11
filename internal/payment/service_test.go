package payment

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestCanTransition(t *testing.T) {
	tests := []struct {
		from, to PaymentStatus
		want     bool
	}{
		{PaymentProcessing, PaymentSucceeded, true},
		{PaymentProcessing, PaymentFailed, true},
		{PaymentProcessing, PaymentPending, true},
		{PaymentPending, PaymentSucceeded, true},
		{PaymentPending, PaymentFailed, true},
		{PaymentSucceeded, PaymentFailed, false},
		{PaymentFailed, PaymentSucceeded, false},
		{PaymentSucceeded, PaymentSucceeded, false},
	}
	for _, tt := range tests {
		if got := CanTransition(tt.from, tt.to); got != tt.want {
			t.Errorf("CanTransition(%s,%s)=%v want %v", tt.from, tt.to, got, tt.want)
		}
	}
}

func TestFeeFor(t *testing.T) {
	if got := FeeFor(49_900); got != 998 {
		t.Fatalf("FeeFor(49900)=%d want 998", got)
	}
	if got := FeeFor(1); got != 0 {
		t.Fatalf("FeeFor(1)=%d want 0", got)
	}
}

func TestValidation(t *testing.T) {
	if err := ValidateOrder(OrderRequest{AmountMinor: 0, Currency: "INR"}); err == nil {
		t.Fatal("zero amount accepted")
	}
	if err := ValidateOrder(OrderRequest{AmountMinor: 100, Currency: "USD"}); err == nil {
		t.Fatal("non-INR currency accepted")
	}
	if err := ValidatePayment(PaymentRequest{Method: "card", VPA: "success@sandypay"}); err == nil {
		t.Fatal("card accepted before it is implemented")
	}
	if err := ValidatePayment(PaymentRequest{Method: "upi", VPA: "not-a-vpa"}); err == nil {
		t.Fatal("malformed VPA accepted")
	}
	if err := ValidatePayment(PaymentRequest{Method: "upi", VPA: "success@sandypay"}); err != nil {
		t.Fatalf("valid VPA rejected: %v", err)
	}
	if err := ValidatePayment(PaymentRequest{Method: "card", Instrument: "tok_success"}); err != nil {
		t.Fatalf("valid card token rejected: %v", err)
	}
	if err := ValidatePayment(PaymentRequest{Method: "netbanking", Instrument: "testbank_success"}); err != nil {
		t.Fatalf("valid netbanking instrument rejected: %v", err)
	}
	if err := ValidatePayment(PaymentRequest{Method: "card", Instrument: "4111111111111111"}); err == nil {
		t.Fatal("real-looking card number accepted")
	}
}

type fakeStore struct {
	payment       Payment
	created       bool
	beginCalls    int
	finalizeCalls int
	otpFailures   int
}

func (f *fakeStore) CreateOrder(context.Context, string, string, OrderRequest, time.Time) (Order, error) {
	return Order{ID: "order_test", Status: OrderCreated}, nil
}
func (f *fakeStore) BeginPayment(context.Context, string, string, string, PaymentRequest, time.Time) (Payment, bool, error) {
	f.beginCalls++
	return f.payment, f.created, nil
}
func (f *fakeStore) FinalizePayment(_ context.Context, _, _ string, r AuthorizationResult) (Payment, error) {
	f.finalizeCalls++
	f.payment.Status = r.Status
	f.payment.BankReference = r.BankReference
	f.payment.FailureReason = r.Reason
	return f.payment, nil
}
func (f *fakeStore) GetPayment(context.Context, string, string) (Payment, error) {
	return f.payment, nil
}
func (f *fakeStore) GetPaymentByID(context.Context, string) (Payment, error) {
	return f.payment, nil
}
func (f *fakeStore) Refund(context.Context, string, string, string, int64, string) (Refund, error) {
	return Refund{ID: "rfnd_test", Status: "processed"}, nil
}
func (f *fakeStore) PaymentsNeedingResolution(context.Context, int) ([]Payment, error) {
	return nil, nil
}
func (f *fakeStore) ReschedulePending(context.Context, string, time.Time) error { return nil }
func (f *fakeStore) RecordOTPFailure(context.Context, string) (int, error) {
	f.otpFailures++
	return f.otpFailures, nil
}
func (f *fakeStore) PendingRefunds(context.Context, int) ([]Refund, error) { return nil, nil }
func (f *fakeStore) CompleteRefund(context.Context, string, string) error  { return nil }

func TestOTPRetryLimit(t *testing.T) {
	store := &fakeStore{payment: Payment{ID: "pay_1", MerchantID: "m_1", Status: PaymentRequiresAction}}
	svc := NewService(store, bankFunc(nil))
	for i := 1; i < MaxOTPAttempts; i++ {
		if _, err := svc.SubmitOTP(context.Background(), "pay_1", "000000"); !errors.Is(err, ErrInvalidOTP) {
			t.Fatalf("wrong OTP %d: err=%v", i, err)
		}
	}
	if store.finalizeCalls != 0 {
		t.Fatalf("payment finalized before attempts ran out")
	}
	p, err := svc.SubmitOTP(context.Background(), "pay_1", "000000")
	if err != nil || p.Status != PaymentFailed || p.FailureReason != "otp_attempts_exceeded" {
		t.Fatalf("last attempt: status=%s reason=%s err=%v", p.Status, p.FailureReason, err)
	}
}

type bankFunc func(context.Context, AuthorizationRequest) (AuthorizationResult, error)

func (f bankFunc) Authorize(ctx context.Context, req AuthorizationRequest) (AuthorizationResult, error) {
	return f(ctx, req)
}
func (f bankFunc) Resolve(context.Context, Payment) (AuthorizationResult, error) {
	return AuthorizationResult{Status: PaymentSucceeded}, nil
}
func (f bankFunc) VerifyOTP(_ context.Context, _ Payment, otp string) (AuthorizationResult, error) {
	if otp == "123456" {
		return AuthorizationResult{Status: PaymentSucceeded}, nil
	}
	return AuthorizationResult{Status: PaymentFailed, Reason: "invalid_otp"}, nil
}

func TestSubmitOTP(t *testing.T) {
	store := &fakeStore{payment: Payment{ID: "pay_1", MerchantID: "m_1", Status: PaymentRequiresAction}}
	p, err := NewService(store, bankFunc(nil)).SubmitOTP(context.Background(), "pay_1", " 123456 ")
	if err != nil || p.Status != PaymentSucceeded || store.finalizeCalls != 1 {
		t.Fatalf("good OTP: status=%s err=%v finalize=%d", p.Status, err, store.finalizeCalls)
	}
	// A second submit after completion is a no-op, never a second finalize.
	if _, err := NewService(store, bankFunc(nil)).SubmitOTP(context.Background(), "pay_1", "123456"); err != nil || store.finalizeCalls != 1 {
		t.Fatalf("double submit: err=%v finalize=%d", err, store.finalizeCalls)
	}
}

func TestPayMapsBankOutcomes(t *testing.T) {
	tests := []struct {
		name       string
		result     AuthorizationResult
		bankErr    error
		wantStatus PaymentStatus
		wantReason string
	}{
		{"success", AuthorizationResult{Status: PaymentSucceeded, BankReference: "bank_1"}, nil, PaymentSucceeded, ""},
		{"decline", AuthorizationResult{Status: PaymentFailed, Reason: "insufficient_funds"}, nil, PaymentFailed, "insufficient_funds"},
		{"pending", AuthorizationResult{Status: PaymentPending, Reason: "bank_pending"}, nil, PaymentPending, "bank_pending"},
		{"transport error is pending", AuthorizationResult{}, errors.New("timeout"), PaymentPending, "bank_unavailable"},
		{"unknown status is pending", AuthorizationResult{Status: "surprise"}, nil, PaymentPending, "bank_unknown_result"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := &fakeStore{created: true, payment: Payment{ID: "pay_1", Status: PaymentProcessing, VPA: "success@sandypay"}}
			bank := bankFunc(func(context.Context, AuthorizationRequest) (AuthorizationResult, error) {
				return tt.result, tt.bankErr
			})
			p, err := NewService(store, bank).Pay(context.Background(), "m_1", "order_1", "idem_1", PaymentRequest{Method: "upi", VPA: "success@sandypay"})
			if err != nil {
				t.Fatal(err)
			}
			if p.Status != tt.wantStatus || p.FailureReason != tt.wantReason {
				t.Fatalf("got status=%s reason=%q, want %s/%q", p.Status, p.FailureReason, tt.wantStatus, tt.wantReason)
			}
			if store.finalizeCalls != 1 {
				t.Fatalf("finalize calls=%d want 1", store.finalizeCalls)
			}
		})
	}
}

func TestPayRetryDoesNotCallBankAgain(t *testing.T) {
	store := &fakeStore{created: false, payment: Payment{ID: "pay_existing", Status: PaymentSucceeded}}
	bankCalls := 0
	bank := bankFunc(func(context.Context, AuthorizationRequest) (AuthorizationResult, error) {
		bankCalls++
		return AuthorizationResult{Status: PaymentSucceeded}, nil
	})
	p, err := NewService(store, bank).Pay(context.Background(), "m_1", "order_1", "idem_1", PaymentRequest{Method: "upi", VPA: "success@sandypay"})
	if err != nil {
		t.Fatal(err)
	}
	if p.ID != "pay_existing" || bankCalls != 0 || store.finalizeCalls != 0 {
		t.Fatalf("retry caused side effects: payment=%s bank=%d finalize=%d", p.ID, bankCalls, store.finalizeCalls)
	}
}

func (f bankFunc) ProcessRefund(context.Context, Refund) (string, error) { return "", nil }

func (f bankFunc) RespondCollect(context.Context, Payment, string, bool) (AuthorizationResult, error) {
	return AuthorizationResult{Status: PaymentSucceeded}, nil
}
