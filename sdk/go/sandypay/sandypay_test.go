package sandypay

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"sandypay/internal/webhook"
)

// The SDK must accept exactly what the server's signer produces.
func TestVerifyWebhookMatchesServerSigner(t *testing.T) {
	body := []byte(`{"id":"evt_1","type":"payment.succeeded","occurred_at":"2026-12-11T00:00:00Z","data":{"payment_id":"pay_1"}}`)
	now := time.Now()
	e, err := VerifyWebhook("whsec_x", webhook.Sign("whsec_x", body, now), body, now)
	if err != nil || e.ID != "evt_1" || e.Type != "payment.succeeded" {
		t.Fatalf("event=%+v err=%v", e, err)
	}
	if _, err := VerifyWebhook("whsec_other", webhook.Sign("whsec_x", body, now), body, now); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("wrong secret: %v", err)
	}
	if _, err := VerifyWebhook("whsec_x", webhook.Sign("whsec_x", body, now.Add(-time.Hour)), body, now); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("replay: %v", err)
	}
}

func TestClientSendsAuthAndMapsErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk_test_x" || r.Header.Get("Idempotency-Key") != "k1" {
			t.Errorf("headers: %v", r.Header)
		}
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":{"code":"order_already_paid","message":"order is already paid"}}`))
	}))
	defer srv.Close()
	_, err := New(srv.URL, "sk_test_x").Refund(context.Background(), "k1", "pay_1", 100, "x")
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != 409 || apiErr.Code != "order_already_paid" {
		t.Fatalf("err=%v", err)
	}
}
