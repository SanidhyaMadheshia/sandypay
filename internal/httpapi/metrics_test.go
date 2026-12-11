package httpapi

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMetrics(t *testing.T) {
	m := NewMetrics(func(context.Context) (map[string]float64, error) {
		return map[string]float64{"sandypay_ledger_imbalance_minor": 0, `sandypay_payments{status="succeeded"}`: 3}, nil
	})
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/payments/{id}", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(404) })
	h := m.Wrap(mux)
	for _, path := range []string{"/v1/payments/pay_a", "/v1/payments/pay_b", "/nope"} {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", path, nil))
	}
	rec := httptest.NewRecorder()
	m.ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	body, _ := io.ReadAll(rec.Body)
	out := string(body)
	for _, want := range []string{
		`sandypay_http_requests_total{route="/v1/payments/{id}",method="GET",status="4xx"} 2`, // IDs collapse to the pattern
		`sandypay_http_requests_total{route="unmatched",method="GET",status="4xx"} 1`,
		`sandypay_http_request_duration_seconds_count{route="/v1/payments/{id}",method="GET"} 2`,
		"sandypay_ledger_imbalance_minor 0",
		`sandypay_payments{status="succeeded"} 3`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "pay_a") {
		t.Error("raw IDs leaked into metric labels")
	}
}
