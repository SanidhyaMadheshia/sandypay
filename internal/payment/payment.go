package payment

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

type OrderStatus string
type PaymentStatus string

const (
	OrderCreated   OrderStatus = "created"
	OrderAttempted OrderStatus = "attempted"
	OrderPaid      OrderStatus = "paid"
	OrderExpired   OrderStatus = "expired"

	PaymentProcessing     PaymentStatus = "processing"
	PaymentRequiresAction PaymentStatus = "requires_action"
	PaymentSucceeded      PaymentStatus = "succeeded"
	PaymentFailed         PaymentStatus = "failed"
	PaymentPending        PaymentStatus = "pending"
)

var (
	ErrNotFound             = errors.New("not found")
	ErrOrderPaid            = errors.New("order is already paid")
	ErrOrderExpired         = errors.New("order has expired")
	ErrOrderMismatch        = errors.New("payment does not match order")
	ErrIdempotencyConflict  = errors.New("idempotency key reused with a different request")
	ErrInvalidTransition    = errors.New("invalid payment state transition")
	ErrPaymentInProgress    = errors.New("another payment attempt is in progress")
	ErrUnauthenticated      = errors.New("invalid api key")
	ErrPaymentNotRefundable = errors.New("payment is not refundable")
	ErrRefundExceedsPayment = errors.New("refund exceeds captured amount")
	ErrInvalidOTP           = errors.New("incorrect OTP")
	ErrNotCollectRequest    = errors.New("not an open collect request for this VPA")
	ErrWrongPIN             = errors.New("incorrect UPI PIN")
	ErrAccountLocked        = errors.New("too many wrong PINs; account locked for 15 minutes")
)

var paymentTransitions = map[PaymentStatus]map[PaymentStatus]bool{
	PaymentProcessing:     {PaymentSucceeded: true, PaymentFailed: true, PaymentPending: true, PaymentRequiresAction: true},
	PaymentRequiresAction: {PaymentSucceeded: true, PaymentFailed: true},
	PaymentPending:        {PaymentSucceeded: true, PaymentFailed: true},
}

func CanTransition(from, to PaymentStatus) bool {
	return paymentTransitions[from][to]
}

// ValidationError collects safe field errors for the API caller.
type ValidationError struct {
	Fields map[string]string
}

func (e *ValidationError) Error() string {
	return fmt.Sprintf("invalid request: %d field(s)", len(e.Fields))
}

type Order struct {
	ID             string      `json:"id"`
	MerchantID     string      `json:"merchant_id"`
	AmountMinor    int64       `json:"amount_minor"`
	Currency       string      `json:"currency"`
	Receipt        string      `json:"receipt"`
	Status         OrderStatus `json:"status"`
	IdempotencyKey string      `json:"-"`
	ExpiresAt      time.Time   `json:"expires_at"`
	CreatedAt      time.Time   `json:"created_at"`
}

type Payment struct {
	ID             string        `json:"id"`
	OrderID        string        `json:"order_id"`
	MerchantID     string        `json:"merchant_id"`
	AmountMinor    int64         `json:"amount_minor"`
	Currency       string        `json:"currency"`
	Method         string        `json:"method"`
	VPA            string        `json:"vpa,omitempty"`
	Instrument     string        `json:"instrument,omitempty"`
	Flow           string        `json:"flow"` // intent | collect
	Status         PaymentStatus `json:"status"`
	BankReference  string        `json:"bank_reference,omitempty"`
	FailureReason  string        `json:"failure_reason,omitempty"`
	AmountRefunded int64         `json:"amount_refunded"`
	RefundStatus   string        `json:"refund_status"`
	OTPAttempts    int           `json:"-"`
	IdempotencyKey string        `json:"-"`
	CreatedAt      time.Time     `json:"created_at"`
	UpdatedAt      time.Time     `json:"updated_at"`
}

type OrderRequest struct {
	AmountMinor int64  `json:"amount_minor"`
	Currency    string `json:"currency"`
	Receipt     string `json:"receipt"`
}

type PaymentRequest struct {
	Method     string `json:"method"`
	VPA        string `json:"vpa,omitempty"`
	PIN        string `json:"pin,omitempty"`
	Instrument string `json:"instrument,omitempty"`
	Flow       string `json:"flow,omitempty"` // "" or "intent" (pay now) | "collect" (approve in app)
}

type AuthorizationRequest struct {
	PaymentID   string
	Method      string
	VPA         string
	PIN         string
	Instrument  string
	Flow        string
	AmountMinor int64
	Currency    string
}

type AuthorizationResult struct {
	Status        PaymentStatus
	BankReference string
	Reason        string
	ResolveAfter  time.Duration
}

type Refund struct {
	ID             string    `json:"id"`
	PaymentID      string    `json:"payment_id"`
	MerchantID     string    `json:"merchant_id"`
	AmountMinor    int64     `json:"amount_minor"`
	Reason         string    `json:"reason,omitempty"`
	Status         string    `json:"status"` // pending | processed | failed
	FailureReason  string    `json:"failure_reason,omitempty"`
	Instrument     string    `json:"-"` // VPA or token the money returns to; set for bank processing
	IdempotencyKey string    `json:"-"`
	CreatedAt      time.Time `json:"created_at"`
}

// MaxOTPAttempts is how many wrong OTPs a 3DS page allows before failing the payment.
const MaxOTPAttempts = 3

// Store owns SQL transaction boundaries. Implementations must make BeginPayment idempotent.
type Store interface {
	CreateOrder(ctx context.Context, merchantID, idempotencyKey string, req OrderRequest, expiresAt time.Time) (Order, error)
	BeginPayment(ctx context.Context, merchantID, orderID, idempotencyKey string, req PaymentRequest, now time.Time) (Payment, bool, error)
	FinalizePayment(ctx context.Context, merchantID, paymentID string, result AuthorizationResult) (Payment, error)
	GetPayment(ctx context.Context, merchantID, paymentID string) (Payment, error)
	// GetPaymentByID is for bank-side pages (3DS) that are not merchant-authenticated.
	GetPaymentByID(ctx context.Context, paymentID string) (Payment, error)
	Refund(ctx context.Context, merchantID, paymentID, idempotencyKey string, amountMinor int64, reason string) (Refund, error)
	PaymentsNeedingResolution(ctx context.Context, limit int) ([]Payment, error)
	ReschedulePending(ctx context.Context, paymentID string, next time.Time) error
	// RecordOTPFailure atomically counts a wrong OTP and returns the new total.
	RecordOTPFailure(ctx context.Context, paymentID string) (int, error)
	PendingRefunds(ctx context.Context, limit int) ([]Refund, error)
	// CompleteRefund settles a pending refund; failureReason "" means the bank accepted it.
	CompleteRefund(ctx context.Context, refundID, failureReason string) error
}

// Bank is the extension point. A timeout is an unknown outcome, not a decline.
type Bank interface {
	Authorize(ctx context.Context, req AuthorizationRequest) (AuthorizationResult, error)
	Resolve(ctx context.Context, p Payment) (AuthorizationResult, error)
	VerifyOTP(ctx context.Context, p Payment, otp string) (AuthorizationResult, error)
	// ProcessRefund returns a failure reason, or "" when the bank credits the customer.
	ProcessRefund(ctx context.Context, r Refund) (string, error)
	// RespondCollect is the customer's answer to a collect request, authenticated by UPI PIN.
	RespondCollect(ctx context.Context, p Payment, pin string, approve bool) (AuthorizationResult, error)
}

func ValidateIdempotencyKey(key string) error {
	if key == "" || len(key) > 128 {
		return errors.New("Idempotency-Key must be 1..128 characters")
	}
	return nil
}

func ValidateOrder(req OrderRequest) error {
	fields := map[string]string{}
	if req.AmountMinor <= 0 || req.AmountMinor > 100_000_000 {
		fields["amount_minor"] = "must be between 1 and 100000000"
	}
	if req.Currency != "INR" {
		fields["currency"] = "must be INR"
	}
	if len(req.Receipt) > 100 {
		fields["receipt"] = "must be at most 100 characters"
	}
	if len(fields) > 0 {
		return &ValidationError{Fields: fields}
	}
	return nil
}

func ValidatePayment(req PaymentRequest) error {
	fields := map[string]string{}
	switch req.Method {
	case "upi":
		if !ValidVPA(req.VPA) {
			fields["vpa"] = "must look like name@bank"
		}
	case "card":
		if !strings.HasPrefix(req.Instrument, "tok_") {
			fields["instrument"] = "must be a sandbox token such as tok_success"
		}
	case "netbanking":
		if !strings.HasPrefix(req.Instrument, "testbank_") {
			fields["instrument"] = "must be a sandbox bank such as testbank_success"
		}
	default:
		fields["method"] = "must be upi, card, or netbanking"
	}
	switch req.Flow {
	case "", "intent":
	case "collect":
		if req.Method != "upi" {
			fields["flow"] = "collect is only for upi"
		}
	default:
		fields["flow"] = "must be intent or collect"
	}
	if len(fields) > 0 {
		return &ValidationError{Fields: fields}
	}
	return nil
}

func ValidVPA(v string) bool {
	if len(v) < 5 || len(v) > 80 || v != strings.ToLower(v) {
		return false
	}
	local, domain, ok := strings.Cut(v, "@")
	if !ok || local == "" || domain == "" || strings.Contains(domain, "@") {
		return false
	}
	for _, r := range local + domain {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

const FeeBasisPoints int64 = 200

func FeeFor(amountMinor int64) int64 {
	return amountMinor * FeeBasisPoints / 10_000
}
