package checkout

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"

	"sandypay/internal/payment"
)

var ErrInvalidReturnURL = errors.New("return_url must be an absolute http(s) URL")

type Session struct {
	ID            string                `json:"id"`
	MerchantID    string                `json:"merchant_id"`
	OrderID       string                `json:"order_id"`
	AmountMinor   int64                 `json:"amount_minor"`
	Currency      string                `json:"currency"`
	Receipt       string                `json:"receipt"`
	ReturnURL     string                `json:"return_url,omitempty"`
	URL           string                `json:"checkout_url,omitempty"`
	Status        string                `json:"status"`
	PaymentID     string                `json:"payment_id,omitempty"`
	PaymentStatus payment.PaymentStatus `json:"payment_status,omitempty"`
	FailureReason string                `json:"failure_reason,omitempty"`
	ExpiresAt     time.Time             `json:"expires_at"`
	CreatedAt     time.Time             `json:"created_at"`
}

type Store interface {
	CreateCheckoutSession(ctx context.Context, merchantID, orderID, returnURL string, expiresAt time.Time) (Session, error)
	GetCheckoutSession(ctx context.Context, sessionID string) (Session, error)
}

type Service struct {
	store    Store
	payments *payment.Service
	now      func() time.Time
}

func NewService(store Store, payments *payment.Service) *Service {
	return &Service{store: store, payments: payments, now: time.Now}
}

func (s *Service) CreateSession(ctx context.Context, merchantID, orderID, returnURL string) (Session, error) {
	if returnURL != "" {
		u, err := url.Parse(returnURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return Session{}, ErrInvalidReturnURL
		}
	}
	if strings.TrimSpace(orderID) == "" {
		return Session{}, payment.ErrNotFound
	}
	return s.store.CreateCheckoutSession(ctx, merchantID, orderID, returnURL, s.now().Add(15*time.Minute).UTC())
}

func (s *Service) Get(ctx context.Context, sessionID string) (Session, error) {
	if strings.TrimSpace(sessionID) == "" {
		return Session{}, payment.ErrNotFound
	}
	return s.store.GetCheckoutSession(ctx, sessionID)
}

func (s *Service) Pay(ctx context.Context, sessionID, attemptID string, req payment.PaymentRequest) (payment.Payment, error) {
	session, err := s.store.GetCheckoutSession(ctx, sessionID)
	if err != nil {
		return payment.Payment{}, err
	}
	if session.Status == "expired" {
		return payment.Payment{}, payment.ErrOrderExpired
	}
	if session.Status == "completed" {
		return payment.Payment{}, payment.ErrOrderPaid
	}
	if strings.TrimSpace(attemptID) == "" || len(attemptID) > 80 {
		return payment.Payment{}, &payment.ValidationError{Fields: map[string]string{"attempt_id": "must be 1..80 characters"}}
	}
	return s.payments.Pay(ctx, session.MerchantID, session.OrderID, "checkout:"+sessionID+":"+attemptID, req)
}
