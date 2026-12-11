package payment

import (
	"context"
	"errors"
	"strings"
	"time"
)

type Service struct {
	store Store
	bank  Bank
	now   func() time.Time
}

func NewService(store Store, bank Bank) *Service {
	return &Service{store: store, bank: bank, now: time.Now}
}

func (s *Service) CreateOrder(ctx context.Context, merchantID, idempotencyKey string, req OrderRequest) (Order, error) {
	req.Currency = strings.ToUpper(strings.TrimSpace(req.Currency))
	req.Receipt = strings.TrimSpace(req.Receipt)
	if err := ValidateIdempotencyKey(idempotencyKey); err != nil {
		return Order{}, &ValidationError{Fields: map[string]string{"Idempotency-Key": err.Error()}}
	}
	if err := ValidateOrder(req); err != nil {
		return Order{}, err
	}
	return s.store.CreateOrder(ctx, merchantID, idempotencyKey, req, s.now().Add(15*time.Minute).UTC())
}

func (s *Service) Pay(ctx context.Context, merchantID, orderID, idempotencyKey string, req PaymentRequest) (Payment, error) {
	req.Method = strings.ToLower(strings.TrimSpace(req.Method))
	req.VPA = strings.ToLower(strings.TrimSpace(req.VPA))
	if req.Flow == "" {
		req.Flow = "intent"
	}
	if err := ValidateIdempotencyKey(idempotencyKey); err != nil {
		return Payment{}, &ValidationError{Fields: map[string]string{"Idempotency-Key": err.Error()}}
	}
	if err := ValidatePayment(req); err != nil {
		return Payment{}, err
	}
	if strings.TrimSpace(orderID) == "" {
		return Payment{}, ErrNotFound
	}

	p, created, err := s.store.BeginPayment(ctx, merchantID, orderID, idempotencyKey, req, s.now().UTC())
	if err != nil || !created {
		return p, err
	}

	result, bankErr := s.bank.Authorize(ctx, AuthorizationRequest{
		PaymentID: p.ID, Method: p.Method, VPA: p.VPA, PIN: req.PIN, Instrument: p.Instrument, Flow: p.Flow,
		AmountMinor: p.AmountMinor, Currency: p.Currency,
	})
	if bankErr != nil {
		// A timeout/transport failure has an unknown outcome. Never report it as a decline.
		result = AuthorizationResult{Status: PaymentPending, Reason: "bank_unavailable"}
	}
	switch result.Status {
	case PaymentSucceeded, PaymentFailed, PaymentPending, PaymentRequiresAction:
	default:
		result = AuthorizationResult{Status: PaymentPending, Reason: "bank_unknown_result"}
	}
	return s.store.FinalizePayment(ctx, merchantID, p.ID, result)
}

// SubmitOTP completes card 3-D Secure. The payment ID is the unguessable handle the bank page holds.
func (s *Service) SubmitOTP(ctx context.Context, paymentID, otp string) (Payment, error) {
	p, err := s.store.GetPaymentByID(ctx, paymentID)
	if err != nil {
		return Payment{}, err
	}
	if p.Status != PaymentRequiresAction {
		return p, nil // already finished; a double submit must not fail or re-charge
	}
	result, err := s.bank.VerifyOTP(ctx, p, strings.TrimSpace(otp))
	if err != nil {
		return Payment{}, err
	}
	if result.Status == PaymentFailed && result.Reason == "invalid_otp" {
		attempts, err := s.store.RecordOTPFailure(ctx, p.ID)
		if err != nil {
			return Payment{}, err
		}
		if attempts < MaxOTPAttempts {
			p.OTPAttempts = attempts
			return p, ErrInvalidOTP // payment stays requires_action; the page asks again
		}
		result.Reason = "otp_attempts_exceeded"
	}
	return s.store.FinalizePayment(ctx, p.MerchantID, p.ID, result)
}

// ProcessRefunds sends pending refunds to the bank and records each outcome.
func (s *Service) ProcessRefunds(ctx context.Context) (int, error) {
	refunds, err := s.store.PendingRefunds(ctx, 100)
	if err != nil {
		return 0, err
	}
	done := 0
	var firstErr error
	for _, r := range refunds {
		failure, err := s.bank.ProcessRefund(ctx, r)
		if err == nil {
			err = s.store.CompleteRefund(ctx, r.ID, failure)
		}
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue // stays pending; retried next tick
		}
		done++
	}
	return done, firstErr
}

func (s *Service) GetPayment(ctx context.Context, merchantID, paymentID string) (Payment, error) {
	if strings.TrimSpace(paymentID) == "" {
		return Payment{}, ErrNotFound
	}
	return s.store.GetPayment(ctx, merchantID, paymentID)
}

func (s *Service) GetPaymentByID(ctx context.Context, paymentID string) (Payment, error) {
	if strings.TrimSpace(paymentID) == "" {
		return Payment{}, ErrNotFound
	}
	return s.store.GetPaymentByID(ctx, paymentID)
}

func (s *Service) Refund(ctx context.Context, merchantID, paymentID, idempotencyKey string, amountMinor int64, reason string) (Refund, error) {
	reason = strings.TrimSpace(reason)
	if err := ValidateIdempotencyKey(idempotencyKey); err != nil {
		return Refund{}, &ValidationError{Fields: map[string]string{"Idempotency-Key": err.Error()}}
	}
	if amountMinor <= 0 {
		return Refund{}, &ValidationError{Fields: map[string]string{"amount_minor": "must be greater than zero"}}
	}
	if len(reason) > 200 {
		return Refund{}, &ValidationError{Fields: map[string]string{"reason": "must be at most 200 characters"}}
	}
	return s.store.Refund(ctx, merchantID, paymentID, idempotencyKey, amountMinor, reason)
}

// ResolvePending performs the bank reconciliation that a real gateway does after timeouts.
func (s *Service) ResolvePending(ctx context.Context) (int, error) {
	payments, err := s.store.PaymentsNeedingResolution(ctx, 100)
	if err != nil {
		return 0, err
	}
	resolved := 0
	var firstErr error
	for _, p := range payments {
		result, err := s.bank.Resolve(ctx, p)
		if err != nil {
			next := s.now().Add(30 * time.Second).UTC()
			if err := s.store.ReschedulePending(ctx, p.ID, next); err != nil && firstErr == nil {
				firstErr = err
			}
			continue
		}
		if result.Status == PaymentPending {
			if p.Status == PaymentProcessing {
				if _, err := s.store.FinalizePayment(ctx, p.MerchantID, p.ID, result); err != nil {
					if firstErr == nil {
						firstErr = err
					}
					continue
				}
				resolved++
				continue
			}
			next := s.now().Add(30 * time.Second).UTC()
			if result.ResolveAfter > 0 {
				next = s.now().Add(result.ResolveAfter).UTC()
			}
			if err := s.store.ReschedulePending(ctx, p.ID, next); err != nil && firstErr == nil {
				firstErr = err
			}
			continue
		}
		if _, err := s.store.FinalizePayment(ctx, p.MerchantID, p.ID, result); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		resolved++
	}
	return resolved, firstErr
}

// RespondCollect lets the customer approve or decline a collect request from their app.
func (s *Service) RespondCollect(ctx context.Context, paymentID, vpa, pin string, approve bool) (Payment, error) {
	p, err := s.store.GetPaymentByID(ctx, paymentID)
	if err != nil {
		return Payment{}, err
	}
	if p.Flow != "collect" || p.Status != PaymentPending || p.VPA != strings.ToLower(strings.TrimSpace(vpa)) {
		return Payment{}, ErrNotCollectRequest // same error for every mismatch: don't reveal other VPAs' requests
	}
	result, err := s.bank.RespondCollect(ctx, p, pin, approve)
	if err != nil {
		return Payment{}, err
	}
	switch {
	case result.Status == PaymentPending && result.Reason == "account_locked":
		return p, ErrAccountLocked // request stays open
	case result.Status == PaymentPending:
		return p, ErrWrongPIN // request stays open so the customer can retry
	}
	final, err := s.store.FinalizePayment(ctx, p.MerchantID, p.ID, result)
	if errors.Is(err, ErrInvalidTransition) {
		// The reconciler finalized it first (it saw the same debit); report the stored outcome.
		return s.store.GetPaymentByID(ctx, p.ID)
	}
	return final, err
}
