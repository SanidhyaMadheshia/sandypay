package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"sandypay/internal/checkout"
	"sandypay/internal/id"
	"sandypay/internal/payment"
	"sandypay/internal/postgres"
	"sandypay/internal/webhook"
)

type Authenticator func(ctx context.Context, plaintextKey string) (string, error)

type Server struct {
	service      *payment.Service
	checkout     *checkout.Service
	webhookStore webhook.Store
	db           *postgres.Store
	authenticate Authenticator
	logger       *slog.Logger
}

// New builds the public API. metrics may be nil (tests).
func New(service *payment.Service, checkoutService *checkout.Service, db *postgres.Store, logger *slog.Logger, metrics *Metrics) http.Handler {
	s := &Server{service: service, checkout: checkoutService, webhookStore: db, db: db, authenticate: db.MerchantForAPIKey, logger: logger}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.Handle("POST /v1/orders", s.auth(http.HandlerFunc(s.createOrder)))
	mux.Handle("POST /v1/orders/{orderID}/payments", s.auth(http.HandlerFunc(s.pay)))
	mux.Handle("GET /v1/payments", s.auth(http.HandlerFunc(s.listPayments)))
	mux.Handle("GET /v1/payments/{paymentID}", s.auth(http.HandlerFunc(s.getPayment)))
	mux.Handle("POST /v1/payments/{paymentID}/refunds", s.auth(http.HandlerFunc(s.refundPayment)))
	mux.Handle("POST /v1/checkout/sessions", s.auth(http.HandlerFunc(s.createCheckoutSession)))
	mux.Handle("POST /v1/webhook_endpoints", s.auth(http.HandlerFunc(s.createWebhookEndpoint)))
	mux.Handle("GET /v1/webhook_endpoints", s.auth(http.HandlerFunc(s.listWebhookEndpoints)))
	mux.Handle("GET /v1/webhook_deliveries", s.auth(http.HandlerFunc(s.listWebhookDeliveries)))
	mux.Handle("POST /v1/webhook_deliveries/{id}/retry", s.auth(http.HandlerFunc(s.retryWebhookDelivery)))
	mux.Handle("DELETE /v1/webhook_endpoints/{id}", s.auth(http.HandlerFunc(s.disableWebhookEndpoint)))
	mux.Handle("POST /v1/webhook_endpoints/{id}/rotate_secret", s.auth(http.HandlerFunc(s.rotateWebhookSecret)))
	mux.Handle("GET /v1/settlements", s.auth(http.HandlerFunc(s.listSettlements)))
	mux.Handle("GET /v1/reports/summary", s.auth(http.HandlerFunc(s.report)))
	mux.HandleFunc("GET /dashboard", s.dashboard)
	mux.HandleFunc("GET /checkout.js", s.checkoutScript)
	mux.HandleFunc("GET /checkout/{sessionID}", s.checkoutPage)
	mux.HandleFunc("GET /checkout/{sessionID}/qr.png", s.checkoutQR)
	mux.HandleFunc("GET /v1/checkout/{sessionID}", s.getCheckoutSession)
	mux.HandleFunc("POST /v1/checkout/{sessionID}/pay", s.checkoutPay)
	// Fake bank surfaces: customer-facing, not merchant-authenticated.
	mux.HandleFunc("POST /v1/bank/accounts", s.createBankAccount)
	mux.HandleFunc("POST /v1/bank/accounts/balance", s.bankBalance)
	mux.HandleFunc("POST /v1/bank/collect_requests", s.listCollectRequests)
	mux.HandleFunc("POST /v1/bank/collect_requests/{paymentID}/respond", s.respondCollect)
	mux.HandleFunc("GET /bank/3ds/{paymentID}", s.threeDSPage)
	mux.HandleFunc("POST /bank/3ds/{paymentID}", s.threeDSSubmit)
	var h http.Handler = mux
	if metrics != nil {
		h = metrics.Wrap(mux)
	}
	return s.requestID(s.recover(h))
}

type contextKey string

const merchantKey contextKey = "merchant"

func (s *Server) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || token == "" {
			s.fail(w, r, payment.ErrUnauthenticated)
			return
		}
		merchantID, err := s.authenticate(r.Context(), token)
		if err != nil {
			s.fail(w, r, payment.ErrUnauthenticated)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), merchantKey, merchantID)))
	})
}

func (s *Server) createOrder(w http.ResponseWriter, r *http.Request) {
	var req payment.OrderRequest
	if err := decodeJSON(w, r, &req); err != nil {
		s.fail(w, r, &payment.ValidationError{Fields: map[string]string{"body": "must be valid JSON with known fields"}})
		return
	}
	merchantID := r.Context().Value(merchantKey).(string)
	order, err := s.service.CreateOrder(r.Context(), merchantID, r.Header.Get("Idempotency-Key"), req)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, order)
}

func (s *Server) pay(w http.ResponseWriter, r *http.Request) {
	var req payment.PaymentRequest
	if err := decodeJSON(w, r, &req); err != nil {
		s.fail(w, r, &payment.ValidationError{Fields: map[string]string{"body": "must be valid JSON with known fields"}})
		return
	}
	merchantID := r.Context().Value(merchantKey).(string)
	p, err := s.service.Pay(r.Context(), merchantID, r.PathValue("orderID"), r.Header.Get("Idempotency-Key"), req)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writePayment(w, p)
}

type paymentResponse struct {
	payment.Payment
	NextActionURL string `json:"next_action_url,omitempty"`
}

// writePayment maps non-final states to 202 and tells the caller where 3DS happens.
func writePayment(w http.ResponseWriter, p payment.Payment) {
	resp := paymentResponse{Payment: p}
	status := http.StatusOK
	switch p.Status {
	case payment.PaymentRequiresAction:
		resp.NextActionURL = "/bank/3ds/" + p.ID
		status = http.StatusAccepted
	case payment.PaymentPending, payment.PaymentProcessing:
		status = http.StatusAccepted
	}
	writeJSON(w, status, resp)
}

func (s *Server) refundPayment(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AmountMinor int64  `json:"amount_minor"`
		Reason      string `json:"reason"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		s.fail(w, r, &payment.ValidationError{Fields: map[string]string{"body": "must be valid JSON with known fields"}})
		return
	}
	merchantID := r.Context().Value(merchantKey).(string)
	refund, err := s.service.Refund(r.Context(), merchantID, r.PathValue("paymentID"), r.Header.Get("Idempotency-Key"), req.AmountMinor, req.Reason)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, refund)
}

func (s *Server) getPayment(w http.ResponseWriter, r *http.Request) {
	merchantID := r.Context().Value(merchantKey).(string)
	p, err := s.service.GetPayment(r.Context(), merchantID, r.PathValue("paymentID"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("request body must contain one JSON object")
	}
	return nil
}

func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	status := http.StatusInternalServerError
	code := "internal_error"
	message := "internal error"
	extra := map[string]any{}

	var validation *payment.ValidationError
	switch {
	case errors.As(err, &validation):
		status, code, message = http.StatusBadRequest, "validation_error", "request is invalid"
		extra["fields"] = validation.Fields
	case errors.Is(err, payment.ErrUnauthenticated):
		status, code, message = http.StatusUnauthorized, "unauthenticated", "invalid api key"
	case errors.Is(err, payment.ErrNotFound):
		status, code, message = http.StatusNotFound, "not_found", "resource not found"
	case errors.Is(err, payment.ErrOrderPaid):
		status, code, message = http.StatusConflict, "order_already_paid", err.Error()
	case errors.Is(err, payment.ErrOrderExpired):
		status, code, message = http.StatusConflict, "order_expired", err.Error()
	case errors.Is(err, payment.ErrOrderMismatch):
		status, code, message = http.StatusConflict, "order_mismatch", err.Error()
	case errors.Is(err, payment.ErrIdempotencyConflict):
		status, code, message = http.StatusConflict, "idempotency_conflict", err.Error()
	case errors.Is(err, payment.ErrPaymentInProgress):
		status, code, message = http.StatusConflict, "payment_in_progress", err.Error()
	case errors.Is(err, payment.ErrInvalidTransition):
		status, code, message = http.StatusConflict, "invalid_payment_state", err.Error()
	case errors.Is(err, payment.ErrPaymentNotRefundable):
		status, code, message = http.StatusConflict, "payment_not_refundable", err.Error()
	case errors.Is(err, payment.ErrRefundExceedsPayment):
		status, code, message = http.StatusConflict, "refund_exceeds_payment", err.Error()
	case errors.Is(err, checkout.ErrInvalidReturnURL):
		status, code, message = http.StatusBadRequest, "invalid_return_url", err.Error()
	}

	requestID, _ := r.Context().Value(requestIDKey).(string)
	if status == http.StatusInternalServerError {
		s.logger.Error("request failed", "request_id", requestID, "error", err)
	}
	body := map[string]any{"code": code, "message": message, "request_id": requestID}
	for k, v := range extra {
		body[k] = v
	}
	writeJSON(w, status, map[string]any{"error": body})
}

const requestIDKey contextKey = "request_id"

func (s *Server) requestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rid := id.New("req_")
		w.Header().Set("X-Request-ID", rid)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), requestIDKey, rid)))
	})
}

func (s *Server) recover(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				s.logger.Error("panic", "value", v)
				writeJSON(w, http.StatusInternalServerError, map[string]any{
					"error": map[string]any{"code": "internal_error", "message": "internal error"},
				})
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
