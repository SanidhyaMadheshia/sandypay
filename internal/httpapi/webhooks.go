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
