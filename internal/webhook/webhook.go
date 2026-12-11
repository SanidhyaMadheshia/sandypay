package webhook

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
	"log/slog"
	"math/rand"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/segmentio/kafka-go"
)

const SignatureTolerance = 5 * time.Minute

var (
	ErrBadHeader      = errors.New("malformed webhook signature")
	ErrBadSignature   = errors.New("webhook signature mismatch")
	ErrStaleTimestamp = errors.New("webhook timestamp outside tolerance")
)

func Sign(secret string, body []byte, at time.Time) string {
	ts := strconv.FormatInt(at.Unix(), 10)
	return "t=" + ts + ",v1=" + computeMAC(secret, ts, body)
}

func Verify(secret string, header string, body []byte, now time.Time) error {
	var ts, sig string
	for _, part := range strings.Split(header, ",") {
		key, value, _ := strings.Cut(part, "=")
		switch key {
		case "t":
			ts = value
		case "v1":
			sig = value
		}
	}
	if ts == "" || sig == "" {
		return ErrBadHeader
	}
	unix, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return ErrBadHeader
	}
	if d := now.Sub(time.Unix(unix, 0)); d > SignatureTolerance || d < -SignatureTolerance {
		return ErrStaleTimestamp
	}
	expected := computeMAC(secret, ts, body)
	if !hmac.Equal([]byte(expected), []byte(sig)) {
		return ErrBadSignature
	}
	return nil
}

func computeMAC(secret, ts string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(ts + "."))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

type Endpoint struct {
	ID         string    `json:"id"`
	MerchantID string    `json:"merchant_id"`
	URL        string    `json:"url"`
	Secret     string    `json:"-"`
	CreatedAt  time.Time `json:"created_at"`
}

type Delivery struct {
	ID         string    `json:"id"`
	EndpointID string    `json:"endpoint_id"`
	MerchantID string    `json:"merchant_id"`
	EventID    string    `json:"event_id"`
	EventType  string    `json:"event_type"`
	Payload    []byte    `json:"-"`
	Status     string    `json:"status"`
	Attempts   int       `json:"attempts"`
	LastError  string    `json:"last_error,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	URL        string    `json:"-"`
	Secret     string    `json:"-"`
}

type Store interface {
	CreateEndpoint(ctx context.Context, merchantID, url, secret string) (Endpoint, error)
	Endpoints(ctx context.Context, merchantID string) ([]Endpoint, error)
	InsertDeliveries(ctx context.Context, eventID, eventType, merchantID string, payload []byte) error
	DueDeliveries(ctx context.Context, limit int) ([]Delivery, error)
	MarkDelivered(ctx context.Context, id string, attempts int) error
	MarkRetry(ctx context.Context, id string, attempts int, next time.Time, lastErr string, failed bool) error
	DeliveriesForMerchant(ctx context.Context, merchantID string, limit int) ([]Delivery, error)
}

type Dispatcher struct {
	store  Store
	client *http.Client
	now    func() time.Time
}

func NewDispatcher(store Store) *Dispatcher {
	return &Dispatcher{store: store, client: &http.Client{Timeout: 5 * time.Second}, now: time.Now}
}

func (d *Dispatcher) Run(ctx context.Context) error {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		if _, err := d.DeliverDue(ctx); err != nil {
			slog.Error("webhook delivery", "error", err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func (d *Dispatcher) DeliverDue(ctx context.Context) (int, error) {
	deliveries, err := d.store.DueDeliveries(ctx, 20)
	if err != nil {
		return 0, err
	}
	delivered := 0
	var firstErr error
	for _, delivery := range deliveries {
		if err := d.deliver(ctx, delivery); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		delivered++
	}
	return delivered, firstErr
}

func (d *Dispatcher) deliver(ctx context.Context, delivery Delivery) error {
	attempt := delivery.Attempts + 1
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, delivery.URL, bytes.NewReader(delivery.Payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Webhook-Id", delivery.EventID)
	req.Header.Set("Webhook-Event", delivery.EventType)
	req.Header.Set("Webhook-Signature", Sign(delivery.Secret, delivery.Payload, d.now()))
	resp, err := d.client.Do(req)
	if err == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
		resp.Body.Close()
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return d.store.MarkDelivered(ctx, delivery.ID, attempt)
		}
		err = fmt.Errorf("receiver returned %s", resp.Status)
	}
	failed := attempt >= 8
	next := d.now().Add(backoff(attempt))
	if failed {
		next = d.now()
	}
	if markErr := d.store.MarkRetry(ctx, delivery.ID, attempt, next, err.Error(), failed); markErr != nil {
		return markErr
	}
	return err
}

func backoff(attempt int) time.Duration {
	d := time.Second << (attempt - 1)
	if d > time.Hour {
		d = time.Hour
	}
	return d + time.Duration(rand.Int63n(int64(d/2+1)))
}

// ConsumeEvents fans each Kafka event out to the merchant's current endpoints.
func ConsumeEvents(ctx context.Context, brokers []string, topic string, store Store) error {
	reader := kafka.NewReader(kafka.ReaderConfig{
		Brokers: brokers, GroupID: "sandypay-webhooks", Topic: topic, StartOffset: kafka.LastOffset,
	})
	defer reader.Close()
	for {
		msg, err := reader.FetchMessage(ctx)
		if err != nil {
			return err
		}
		var envelope struct {
			ID   string `json:"id"`
			Type string `json:"type"`
			Data struct {
				MerchantID string `json:"merchant_id"`
			} `json:"data"`
		}
		if err := json.Unmarshal(msg.Value, &envelope); err != nil || envelope.ID == "" || envelope.Data.MerchantID == "" {
			slog.Error("skipping malformed payment event", "offset", msg.Offset)
			_ = reader.CommitMessages(ctx, msg)
			continue
		}
		if err := store.InsertDeliveries(ctx, envelope.ID, envelope.Type, envelope.Data.MerchantID, msg.Value); err != nil {
			slog.Error("webhook fan-out", "error", err, "event_id", envelope.ID)
			if err := reader.SetOffset(msg.Offset); err != nil {
				return err
			}
			time.Sleep(500 * time.Millisecond)
			continue
		}
		if err := reader.CommitMessages(ctx, msg); err != nil {
			return err
		}
	}
}
