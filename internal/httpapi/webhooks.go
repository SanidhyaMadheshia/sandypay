package httpapi

import (
	"net/http"
	"net/url"

	"sandypay/internal/id"
	"sandypay/internal/payment"
)

func (s *Server) createWebhookEndpoint(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL string `json:"url"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		s.fail(w, r, &payment.ValidationError{Fields: map[string]string{"body": "must be valid JSON with known fields"}})
		return
	}
	u, err := url.Parse(req.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		s.fail(w, r, &payment.ValidationError{Fields: map[string]string{"url": "must be an absolute http(s) URL"}})
		return
	}
	merchantID := r.Context().Value(merchantKey).(string)
	secret := id.New("whsec_")
	endpoint, err := s.webhookStore.CreateEndpoint(r.Context(), merchantID, req.URL, secret)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"id": endpoint.ID, "merchant_id": endpoint.MerchantID, "url": endpoint.URL,
		"secret": secret, "created_at": endpoint.CreatedAt,
	})
}

func (s *Server) listWebhookEndpoints(w http.ResponseWriter, r *http.Request) {
	merchantID := r.Context().Value(merchantKey).(string)
	endpoints, err := s.webhookStore.Endpoints(r.Context(), merchantID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"endpoints": endpoints})
}

func (s *Server) listWebhookDeliveries(w http.ResponseWriter, r *http.Request) {
	merchantID := r.Context().Value(merchantKey).(string)
	deliveries, err := s.webhookStore.DeliveriesForMerchant(r.Context(), merchantID, 50)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deliveries": deliveries})
}

func (s *Server) retryWebhookDelivery(w http.ResponseWriter, r *http.Request) {
	s.webhookAction(w, r, func(merchantID, id string) (bool, error) {
		return s.db.RetryDelivery(r.Context(), merchantID, id)
	}, map[string]any{"status": "pending"})
}

func (s *Server) disableWebhookEndpoint(w http.ResponseWriter, r *http.Request) {
	s.webhookAction(w, r, func(merchantID, id string) (bool, error) {
		return s.db.DisableEndpoint(r.Context(), merchantID, id)
	}, map[string]any{"active": false})
}

func (s *Server) rotateWebhookSecret(w http.ResponseWriter, r *http.Request) {
	secret := id.New("whsec_")
	s.webhookAction(w, r, func(merchantID, endpointID string) (bool, error) {
		return s.db.RotateSecret(r.Context(), merchantID, endpointID, secret)
	}, map[string]any{"secret": secret})
}

// webhookAction runs a merchant-scoped update and maps "no row" to 404 so IDs of other merchants leak nothing.
func (s *Server) webhookAction(w http.ResponseWriter, r *http.Request, act func(merchantID, id string) (bool, error), body map[string]any) {
	ok, err := act(r.Context().Value(merchantKey).(string), r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !ok {
		s.fail(w, r, payment.ErrNotFound)
		return
	}
	body["id"] = r.PathValue("id")
	writeJSON(w, http.StatusOK, body)
}
