package webhook

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestSignature(t *testing.T) {
	secret := "whsec_test"
	body := []byte(`{"id":"evt_1","type":"payment.succeeded"}`)
	now := time.Unix(1_700_000_000, 0)
	header := Sign(secret, body, now)
	if err := Verify(secret, header, body, now.Add(time.Minute)); err != nil {
		t.Fatalf("valid signature rejected: %v", err)
	}
	if err := Verify(secret, header, []byte(`{"id":"evt_2"}`), now); err != ErrBadSignature {
		t.Fatalf("tampered body error=%v", err)
	}
	if err := Verify(secret, header, body, now.Add(10*time.Minute)); err != ErrStaleTimestamp {
		t.Fatalf("stale signature error=%v", err)
	}
	if err := Verify("wrong", header, body, now); err != ErrBadSignature {
		t.Fatalf("wrong secret error=%v", err)
	}
}

type fakeStore struct {
	delivery  Delivery
	delivered bool
	attempts  int
	retry     bool
	failed    bool
}

func (f *fakeStore) CreateEndpoint(context.Context, string, string, string) (Endpoint, error) {
	return Endpoint{}, nil
}
func (f *fakeStore) Endpoints(context.Context, string) ([]Endpoint, error) { return nil, nil }
func (f *fakeStore) InsertDeliveries(context.Context, string, string, string, []byte) error {
	return nil
}
func (f *fakeStore) DueDeliveries(context.Context, int) ([]Delivery, error) {
	if f.delivered || f.retry {
		return nil, nil
	}
	return []Delivery{f.delivery}, nil
}
func (f *fakeStore) MarkDelivered(_ context.Context, _ string, attempts int) error {
	f.delivered = true
	f.attempts = attempts
	return nil
}
func (f *fakeStore) MarkRetry(_ context.Context, _ string, attempts int, _ time.Time, _ string, failed bool) error {
	f.retry = true
	f.attempts = attempts
	f.failed = failed
	return nil
}
func (f *fakeStore) DeliveriesForMerchant(context.Context, string, int) ([]Delivery, error) {
	return nil, nil
}

func TestDispatcherDeliversSignedRequest(t *testing.T) {
	body := []byte(`{"id":"evt_1","type":"payment.succeeded","data":{"merchant_id":"m_test"}}`)
	secret := "whsec_test"
	received := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received = true
		gotBody, _ := io.ReadAll(r.Body)
		if string(gotBody) != string(body) {
			t.Errorf("body=%s", gotBody)
		}
		if r.Header.Get("Webhook-Id") != "evt_1" || r.Header.Get("Webhook-Event") != "payment.succeeded" {
			t.Errorf("missing webhook headers: %v", r.Header)
		}
		if err := Verify(secret, r.Header.Get("Webhook-Signature"), gotBody, time.Now()); err != nil {
			t.Errorf("signature: %v", err)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	store := &fakeStore{delivery: Delivery{
		ID: "wd_1", EventID: "evt_1", EventType: "payment.succeeded", Payload: body,
		URL: server.URL, Secret: secret,
	}}
	n, err := NewDispatcher(store).DeliverDue(context.Background())
	if err != nil || n != 1 {
		t.Fatalf("delivered=%d err=%v", n, err)
	}
	if !received || !store.delivered || store.attempts != 1 {
		t.Fatalf("received=%v delivered=%v attempts=%d", received, store.delivered, store.attempts)
	}
}

func TestDispatcherRetriesFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "try later", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	store := &fakeStore{delivery: Delivery{ID: "wd_1", URL: server.URL, Secret: "whsec_test", Payload: []byte(`{}`)}}
	n, err := NewDispatcher(store).DeliverDue(context.Background())
	if err == nil || n != 0 {
		t.Fatalf("delivered=%d err=%v", n, err)
	}
	if !store.retry || store.attempts != 1 || store.failed {
		t.Fatalf("retry=%v attempts=%d failed=%v", store.retry, store.attempts, store.failed)
	}
}
