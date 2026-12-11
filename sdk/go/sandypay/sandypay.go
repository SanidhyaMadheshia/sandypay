// Package sandypay is a dependency-free Go client for the SandyPay sandbox API.
// It only uses the standard library so a merchant app can vendor this one file.
package sandypay

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type Client struct {
	BaseURL string // e.g. http://127.0.0.1:8080
	APIKey  string // sk_test_...
	HTTP    *http.Client
}

func New(baseURL, apiKey string) *Client {
	return &Client{BaseURL: strings.TrimRight(baseURL, "/"), APIKey: apiKey, HTTP: &http.Client{Timeout: 10 * time.Second}}
}

// APIError is a non-2xx response. Code is stable (e.g. "order_already_paid"); Message is for humans.
type APIError struct {
	Status  int    `json:"-"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *APIError) Error() string {
	return fmt.Sprintf("sandypay: %d %s: %s", e.Status, e.Code, e.Message)
}

type Order struct {
	ID          string    `json:"id"`
	AmountMinor int64     `json:"amount_minor"`
	Currency    string    `json:"currency"`
	Receipt     string    `json:"receipt"`
	Status      string    `json:"status"`
	ExpiresAt   time.Time `json:"expires_at"`
}

type CheckoutSession struct {
	ID          string `json:"id"`
	OrderID     string `json:"order_id"`
	CheckoutURL string `json:"checkout_url"`
	Status      string `json:"status"`
}

type Payment struct {
	ID             string `json:"id"`
	OrderID        string `json:"order_id"`
	AmountMinor    int64  `json:"amount_minor"`
	Currency       string `json:"currency"`
	Method         string `json:"method"`
	Status         string `json:"status"` // processing | requires_action | pending | succeeded | failed
	FailureReason  string `json:"failure_reason"`
	AmountRefunded int64  `json:"amount_refunded"`
	RefundStatus   string `json:"refund_status"`
}

type Refund struct {
	ID          string `json:"id"`
	PaymentID   string `json:"payment_id"`
	AmountMinor int64  `json:"amount_minor"`
	Status      string `json:"status"` // pending -> processed | failed; watch refund.* webhooks
}

// CreateOrder is safe to retry with the same idempotencyKey.
func (c *Client) CreateOrder(ctx context.Context, idempotencyKey string, amountMinor int64, receipt string) (Order, error) {
	var o Order
	err := c.do(ctx, http.MethodPost, "/v1/orders", idempotencyKey,
		map[string]any{"amount_minor": amountMinor, "currency": "INR", "receipt": receipt}, &o)
	return o, err
}

// CreateCheckoutSession returns the hosted page to redirect the customer to.
func (c *Client) CreateCheckoutSession(ctx context.Context, orderID, returnURL string) (CheckoutSession, error) {
	var s CheckoutSession
	err := c.do(ctx, http.MethodPost, "/v1/checkout/sessions", "",
		map[string]any{"order_id": orderID, "return_url": returnURL}, &s)
	return s, err
}

// GetPayment is the source of truth; never trust a browser redirect alone.
func (c *Client) GetPayment(ctx context.Context, paymentID string) (Payment, error) {
	var p Payment
	err := c.do(ctx, http.MethodGet, "/v1/payments/"+paymentID, "", nil, &p)
	return p, err
}

// Refund is safe to retry with the same idempotencyKey.
func (c *Client) Refund(ctx context.Context, idempotencyKey, paymentID string, amountMinor int64, reason string) (Refund, error) {
	var r Refund
	err := c.do(ctx, http.MethodPost, "/v1/payments/"+paymentID+"/refunds", idempotencyKey,
		map[string]any{"amount_minor": amountMinor, "reason": reason}, &r)
	return r, err
}

func (c *Client) do(ctx context.Context, method, path, idempotencyKey string, body, out any) error {
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.APIKey)
	req.Header.Set("Content-Type", "application/json")
	if idempotencyKey != "" {
		req.Header.Set("Idempotency-Key", idempotencyKey)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		var wrapper struct {
			Error APIError `json:"error"`
		}
		_ = json.Unmarshal(raw, &wrapper)
		wrapper.Error.Status = resp.StatusCode
		return &wrapper.Error
	}
	return json.Unmarshal(raw, out)
}

// Event is a verified webhook. Dedupe on ID: deliveries are at-least-once.
type Event struct {
	ID         string          `json:"id"`
	Type       string          `json:"type"`
	OccurredAt time.Time       `json:"occurred_at"`
	Data       json.RawMessage `json:"data"`
}

var ErrInvalidSignature = errors.New("sandypay: invalid webhook signature")

// VerifyWebhook checks the Webhook-Signature header against the RAW request body.
func VerifyWebhook(secret, signatureHeader string, body []byte, now time.Time) (Event, error) {
	var ts, sig string
	for _, part := range strings.Split(signatureHeader, ",") {
		k, v, _ := strings.Cut(part, "=")
		switch k {
		case "t":
			ts = v
		case "v1":
			sig = v
		}
	}
	unix, err := strconv.ParseInt(ts, 10, 64)
	if err != nil || sig == "" {
		return Event{}, ErrInvalidSignature
	}
	if d := now.Sub(time.Unix(unix, 0)); d > 5*time.Minute || d < -5*time.Minute {
		return Event{}, ErrInvalidSignature // stale: possible replay
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(ts + "."))
	mac.Write(body)
	if !hmac.Equal([]byte(hex.EncodeToString(mac.Sum(nil))), []byte(sig)) {
		return Event{}, ErrInvalidSignature
	}
	var e Event
	if err := json.Unmarshal(body, &e); err != nil {
		return Event{}, err
	}
	return e, nil
}
