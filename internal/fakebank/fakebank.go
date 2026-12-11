package fakebank

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"sandypay/internal/payment"
)

var ErrUnavailable = errors.New("fake bank unavailable")

// TestOTP is the only OTP the sandbox 3DS page accepts.
const TestOTP = "123456"

var testVPAs = map[string]bool{
	"success@sandypay": true, "failure@sandypay": true, "invalid@sandypay": true, "error@sandypay": true,
	"pending@sandypay": true, "pending-success@sandypay": true, "pending-failure@sandypay": true,
}

// IsTestVPA reports whether a VPA is a scripted scenario rather than a bank account.
func IsTestVPA(vpa string) bool { return testVPAs[vpa] }

// Accounts is the bank's ledger of customer accounts. Debit must be idempotent per reference.
type Accounts interface {
	// Debit returns a decline reason ("" on success).
	Debit(ctx context.Context, vpa, pin string, amountMinor int64, reference string) (string, error)
	Debited(ctx context.Context, reference string) (bool, error)
	// CheckPIN returns "" on success, or "unknown_vpa", "invalid_pin" or "account_locked".
	CheckPIN(ctx context.Context, vpa, pin string) (string, error)
	Exists(ctx context.Context, vpa string) (bool, error)
}

// CollectWindow is how long a collect request waits for the customer before it expires.
const CollectWindow = 5 * time.Minute

type Bank struct {
	accounts Accounts // nil means magic test instruments only
}

func New(accounts Accounts) Bank { return Bank{accounts: accounts} }

func (b Bank) Authorize(ctx context.Context, req payment.AuthorizationRequest) (payment.AuthorizationResult, error) {
	if err := ctx.Err(); err != nil {
		return payment.AuthorizationResult{}, err
	}
	switch req.Method {
	case "upi":
		return b.authorizeUPI(ctx, req)
	case "card":
		switch req.Instrument {
		case "tok_success", "tok_refund_fail":
			return approved(), nil
		case "tok_failure":
			return declined("insufficient_funds"), nil
		case "tok_pending":
			return pending("bank_pending", 5*time.Second), nil
		case "tok_3ds":
			return payment.AuthorizationResult{Status: payment.PaymentRequiresAction, BankReference: ref(), Reason: "otp_required"}, nil
		case "tok_error":
			return payment.AuthorizationResult{}, ErrUnavailable
		default:
			return payment.AuthorizationResult{Status: payment.PaymentFailed, Reason: "unknown_card_token"}, nil
		}
	case "netbanking":
		switch req.Instrument {
		case "testbank_success":
			return approved(), nil
		case "testbank_failure":
			return declined("bank_declined"), nil
		case "testbank_pending":
			return pending("bank_pending", 5*time.Second), nil
		default:
			return payment.AuthorizationResult{Status: payment.PaymentFailed, Reason: "unknown_bank"}, nil
		}
	default:
		return payment.AuthorizationResult{}, ErrUnavailable
	}
}

func (b Bank) authorizeUPI(ctx context.Context, req payment.AuthorizationRequest) (payment.AuthorizationResult, error) {
	if req.Flow == "collect" {
		// The bank pushes the request to the customer's app; nothing is debited until they approve.
		if b.accounts == nil || IsTestVPA(req.VPA) {
			return payment.AuthorizationResult{Status: payment.PaymentFailed, Reason: "collect_needs_bank_account"}, nil
		}
		exists, err := b.accounts.Exists(ctx, req.VPA)
		if err != nil {
			return payment.AuthorizationResult{}, err
		}
		if !exists {
			return payment.AuthorizationResult{Status: payment.PaymentFailed, Reason: "unknown_vpa"}, nil
		}
		return pending("awaiting_customer", CollectWindow), nil
	}
	switch req.VPA {
	case "success@sandypay":
		return approved(), nil
	case "failure@sandypay":
		return declined("insufficient_funds"), nil
	case "invalid@sandypay":
		return payment.AuthorizationResult{Status: payment.PaymentFailed, Reason: "invalid_vpa"}, nil
	case "pending@sandypay", "pending-success@sandypay", "pending-failure@sandypay":
		return pending("bank_pending", 5*time.Second), nil
	case "error@sandypay":
		return payment.AuthorizationResult{}, ErrUnavailable
	}
	if b.accounts == nil || !strings.HasSuffix(req.VPA, "@sandypay") {
		return payment.AuthorizationResult{Status: payment.PaymentFailed, Reason: "unknown_vpa"}, nil
	}
	reason, err := b.accounts.Debit(ctx, req.VPA, req.PIN, req.AmountMinor, req.PaymentID)
	if err != nil {
		return payment.AuthorizationResult{}, err // unknown outcome; reconciler asks Debited later
	}
	if reason != "" {
		return payment.AuthorizationResult{Status: payment.PaymentFailed, Reason: reason}, nil
	}
	return approved(), nil
}

// Resolve answers a status inquiry after a timeout, pending result, or abandoned 3DS page.
func (b Bank) Resolve(ctx context.Context, p payment.Payment) (payment.AuthorizationResult, error) {
	if err := ctx.Err(); err != nil {
		return payment.AuthorizationResult{}, err
	}
	if p.Status == payment.PaymentRequiresAction {
		return payment.AuthorizationResult{Status: payment.PaymentFailed, Reason: "authentication_timeout"}, nil
	}
	if p.Flow == "collect" && b.accounts != nil {
		// The customer may have approved just as the window closed; trust the debit record.
		debited, err := b.accounts.Debited(ctx, p.ID)
		if err != nil {
			return payment.AuthorizationResult{}, err
		}
		if debited {
			return approved(), nil
		}
		return payment.AuthorizationResult{Status: payment.PaymentFailed, Reason: "collect_expired"}, nil
	}
	instrument := p.VPA
	if p.Method == "card" || p.Method == "netbanking" {
		instrument = p.Instrument
	}
	switch instrument {
	case "success@sandypay", "pending@sandypay", "pending-success@sandypay", "tok_success", "tok_refund_fail", "testbank_success":
		return approved(), nil
	case "failure@sandypay", "invalid@sandypay", "pending-failure@sandypay", "tok_failure", "testbank_failure":
		return declined("insufficient_funds"), nil
	case "error@sandypay", "tok_error":
		return payment.AuthorizationResult{Status: payment.PaymentFailed, Reason: "bank_timeout"}, nil
	}
	if p.Method == "upi" && b.accounts != nil && strings.HasSuffix(p.VPA, "@sandypay") {
		debited, err := b.accounts.Debited(ctx, p.ID)
		if err != nil {
			return payment.AuthorizationResult{}, err
		}
		if debited {
			return approved(), nil
		}
		return payment.AuthorizationResult{Status: payment.PaymentFailed, Reason: "debit_not_found"}, nil
	}
	return pending("bank_unknown_result", time.Minute), nil
}

func (Bank) VerifyOTP(ctx context.Context, p payment.Payment, otp string) (payment.AuthorizationResult, error) {
	if err := ctx.Err(); err != nil {
		return payment.AuthorizationResult{}, err
	}
	if otp == TestOTP {
		return payment.AuthorizationResult{Status: payment.PaymentSucceeded, BankReference: p.BankReference}, nil
	}
	return payment.AuthorizationResult{Status: payment.PaymentFailed, BankReference: p.BankReference, Reason: "invalid_otp"}, nil
}

func approved() payment.AuthorizationResult {
	return payment.AuthorizationResult{Status: payment.PaymentSucceeded, BankReference: ref()}
}

func declined(reason string) payment.AuthorizationResult {
	return payment.AuthorizationResult{Status: payment.PaymentFailed, BankReference: ref(), Reason: reason}
}

func pending(reason string, after time.Duration) payment.AuthorizationResult {
	return payment.AuthorizationResult{Status: payment.PaymentPending, BankReference: ref(), Reason: reason, ResolveAfter: after}
}

func ref() string {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return "bank_" + hex.EncodeToString(b)
}

// ProcessRefund credits the customer. tok_refund_fail simulates a closed card so merchants
// can test refund.failed.
func (Bank) ProcessRefund(ctx context.Context, r payment.Refund) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if r.Instrument == "tok_refund_fail" {
		return "card_closed", nil
	}
	return "", nil
}

// RespondCollect authenticates the customer by PIN, then debits on approve.
// A wrong PIN or a locked account keeps the request pending so the customer can retry later.
func (b Bank) RespondCollect(ctx context.Context, p payment.Payment, pin string, approve bool) (payment.AuthorizationResult, error) {
	if b.accounts == nil {
		return payment.AuthorizationResult{}, ErrUnavailable
	}
	if !approve {
		reason, err := b.accounts.CheckPIN(ctx, p.VPA, pin)
		if err != nil || reason != "" {
			return payment.AuthorizationResult{Status: payment.PaymentPending, Reason: reason}, err
		}
		return declined("customer_declined"), nil
	}
	reason, err := b.accounts.Debit(ctx, p.VPA, pin, p.AmountMinor, p.ID)
	switch {
	case err != nil:
		return payment.AuthorizationResult{}, err
	case reason == "invalid_pin" || reason == "account_locked":
		return payment.AuthorizationResult{Status: payment.PaymentPending, Reason: reason}, nil
	case reason != "":
		return declined(reason), nil
	}
	return approved(), nil
}
