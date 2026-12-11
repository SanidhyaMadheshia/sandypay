package httpapi

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"sandypay/internal/checkout"
	"sandypay/internal/fakebank"
	"sandypay/internal/payment"
	"sandypay/internal/postgres"
)

// newTestServer wires the real handler stack to the isolated test database.
func newTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	dsn := os.Getenv("SANDYPAY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set SANDYPAY_TEST_DATABASE_URL to run HTTP tests")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, `TRUNCATE webhook_deliveries, webhook_endpoints, settlements, bank_transactions, bank_accounts,
		ledger_entries, ledger_transactions, outbox_events, refunds, checkout_sessions, payments, orders, api_keys, merchants
		RESTART IDENTITY CASCADE`); err != nil {
		t.Fatal(err)
	}
	store := postgres.New(pool)
	for _, m := range [][2]string{{"m_a", "sk_test_a"}, {"m_b", "sk_test_b"}} {
		if err := store.Seed(ctx, m[0], m[0], m[1]); err != nil {
			t.Fatal(err)
		}
	}
	svc := payment.NewService(store, fakebank.New(store))
	srv := httptest.NewServer(New(svc, checkout.NewService(store, svc), store, slog.New(slog.NewTextHandler(io.Discard, nil)), nil))
	t.Cleanup(srv.Close)
	return srv
}

type call struct {
	method, path, key, idem, body string
}

func do(t *testing.T, srv *httptest.Server, c call) (int, string, http.Header) {
	t.Helper()
	req, _ := http.NewRequest(c.method, srv.URL+c.path, strings.NewReader(c.body))
	if c.key != "" {
		req.Header.Set("Authorization", "Bearer "+c.key)
	}
	if c.idem != "" {
		req.Header.Set("Idempotency-Key", c.idem)
	}
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), resp.Header
}

func field(body, name string) string {
	i := strings.Index(body, `"`+name+`":"`)
	if i < 0 {
		return ""
	}
	rest := body[i+len(name)+4:]
	return rest[:strings.IndexByte(rest, '"')]
}

func TestHTTPContract(t *testing.T) {
	srv := newTestServer(t)
	expect := func(name string, gotCode int, body string, wantCode int, wantSub string) {
		t.Helper()
		if gotCode != wantCode || !strings.Contains(body, wantSub) {
			t.Errorf("%s: got %d %s, want %d containing %q", name, gotCode, body, wantCode, wantSub)
		}
	}

	code, body, _ := do(t, srv, call{"POST", "/v1/orders", "", "k1", `{"amount_minor":100,"currency":"INR"}`})
	expect("missing API key", code, body, 401, "unauthenticated")
	code, body, _ = do(t, srv, call{"POST", "/v1/orders", "sk_test_nope", "k1", `{"amount_minor":100,"currency":"INR"}`})
	expect("wrong API key", code, body, 401, "unauthenticated")
	code, body, _ = do(t, srv, call{"POST", "/v1/orders", "sk_test_a", "", `{"amount_minor":100,"currency":"INR"}`})
	expect("missing Idempotency-Key", code, body, 400, "Idempotency-Key")
	code, body, _ = do(t, srv, call{"POST", "/v1/orders", "sk_test_a", "k1", `{"amount_minor":100,"currency":"INR","admin":true}`})
	expect("unknown JSON field", code, body, 400, "validation_error")
	code, body, _ = do(t, srv, call{"POST", "/v1/orders", "sk_test_a", "k1", `{"amount_minor":-5,"currency":"USD"}`})
	expect("bad amount and currency", code, body, 400, "amount_minor")

	code, body, _ = do(t, srv, call{"POST", "/v1/orders", "sk_test_a", "k1", `{"amount_minor":5000,"currency":"INR","receipt":"r1"}`})
	expect("create order", code, body, 201, `"status":"created"`)
	orderID := field(body, "id")
	code, body, _ = do(t, srv, call{"POST", "/v1/orders", "sk_test_a", "k1", `{"amount_minor":9999,"currency":"INR","receipt":"r1"}`})
	expect("same key, different body", code, body, 409, "idempotency_conflict")

	code, body, _ = do(t, srv, call{"POST", "/v1/orders/" + orderID + "/payments", "sk_test_b", "p1", `{"method":"upi","vpa":"success@sandypay"}`})
	expect("other merchant cannot pay my order", code, body, 404, "not_found")
	code, body, _ = do(t, srv, call{"POST", "/v1/orders/" + orderID + "/payments", "sk_test_a", "p1", `{"method":"upi","vpa":"pending@sandypay"}`})
	expect("pending is 202", code, body, 202, `"status":"pending"`)

	code, body, _ = do(t, srv, call{"POST", "/v1/orders", "sk_test_a", "k2", `{"amount_minor":5000,"currency":"INR"}`})
	order2 := field(body, "id")
	code, body, _ = do(t, srv, call{"POST", "/v1/orders/" + order2 + "/payments", "sk_test_a", "p2", `{"method":"card","instrument":"tok_3ds"}`})
	expect("3DS is 202 with next action", code, body, 202, `"next_action_url":"/bank/3ds/pay_`)
	threeDS := field(body, "next_action_url")
	code, body, _ = do(t, srv, call{"POST", "/v1/orders/" + order2 + "/payments", "sk_test_a", "p2b", `{"method":"card","instrument":"4111111111111111"}`})
	expect("raw card numbers are refused", code, body, 400, "instrument")

	// 3DS form posts are form-encoded, and the return target must be our own checkout page.
	form := url.Values{"otp": {"123456"}, "return": {"https://evil.example/steal"}}
	req, _ := http.NewRequest("POST", srv.URL+threeDS, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if loc := resp.Header.Get("Location"); resp.StatusCode != 303 || strings.Contains(loc, "evil") {
		t.Errorf("open redirect: %d Location=%q", resp.StatusCode, loc)
	}

	code, body, _ = do(t, srv, call{"GET", "/v1/payments", "sk_test_b", "", ""})
	expect("merchant B sees none of A's payments", code, body, 200, `"payments":[]`)
	code, body, _ = do(t, srv, call{"POST", "/v1/webhook_deliveries/wd_x/retry", "sk_test_b", "", ""})
	expect("retry unknown delivery", code, body, 404, "not_found")
	code, body, _ = do(t, srv, call{"POST", "/v1/webhook_endpoints", "sk_test_a", "", `{"url":"ftp://x"}`})
	expect("webhook URL must be http(s)", code, body, 400, "url")

	code, body, _ = do(t, srv, call{"POST", "/v1/bank/accounts", "", "", `{"vpa":"success@sandypay","holder_name":"x","pin":"1234","balance_minor":1}`})
	expect("cannot shadow a test VPA", code, body, 400, "vpa")
	code, body, _ = do(t, srv, call{"POST", "/v1/bank/accounts/balance", "", "", `{"vpa":"ghost@sandypay","pin":"1234"}`})
	expect("unknown VPA looks like wrong PIN", code, body, 401, "invalid_credentials")

	code, _, hdr := do(t, srv, call{"GET", "/checkout.js", "", "", ""})
	if code != 200 || !strings.HasPrefix(hdr.Get("Content-Type"), "text/javascript") {
		t.Errorf("checkout.js: %d %s", code, hdr.Get("Content-Type"))
	}
	_, _, hdr = do(t, srv, call{"GET", "/dashboard", "", "", ""})
	if hdr.Get("X-Frame-Options") != "DENY" {
		t.Errorf("dashboard can be framed: %q", hdr.Get("X-Frame-Options"))
	}
	_, _, hdr = do(t, srv, call{"GET", "/healthz", "", "", ""})
	if hdr.Get("X-Request-ID") == "" {
		t.Error("missing X-Request-ID")
	}
}
