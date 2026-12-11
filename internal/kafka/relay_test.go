package kafka

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	kafkago "github.com/segmentio/kafka-go"

	"sandypay/internal/id"
)

func TestRelayPublishesOutboxToKafka(t *testing.T) {
	dsn := os.Getenv("SANDYPAY_TEST_DATABASE_URL")
	brokersEnv := os.Getenv("SANDYPAY_TEST_KAFKA_BROKERS")
	if dsn == "" || brokersEnv == "" {
		t.Skip("set SANDYPAY_TEST_DATABASE_URL and SANDYPAY_TEST_KAFKA_BROKERS to run Kafka integration tests")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, `TRUNCATE outbox_events`); err != nil {
		t.Fatal(err)
	}
	brokers := strings.Split(brokersEnv, ",")
	if err := EnsureTopic(ctx, brokers, DefaultTopic); err != nil {
		t.Fatal(err)
	}

	eventID := id.UUID()
	aggregateID := id.New("pay_")
	payload := []byte(fmt.Sprintf(`{"id":%q,"type":"payment.succeeded","data":{"payment_id":%q}}`, eventID, aggregateID))
	if _, err := pool.Exec(ctx, `INSERT INTO outbox_events (id, aggregate_id, event_type, payload) VALUES ($1,$2,'payment.succeeded',$3)`,
		eventID, aggregateID, payload); err != nil {
		t.Fatal(err)
	}

	relay := NewRelay(pool, brokers, DefaultTopic)
	t.Cleanup(func() { _ = relay.Close() })
	n, err := relay.relayBatch(ctx)
	if err != nil || n != 1 {
		t.Fatalf("relayed=%d err=%v", n, err)
	}
	var sent bool
	if err := pool.QueryRow(ctx, `SELECT sent_at IS NOT NULL FROM outbox_events WHERE id=$1`, eventID).Scan(&sent); err != nil {
		t.Fatal(err)
	}
	if !sent {
		t.Fatal("outbox row not marked sent")
	}
	if n, err := relay.relayBatch(ctx); err != nil || n != 0 {
		t.Fatalf("second relay sent duplicate batch: n=%d err=%v", n, err)
	}

	group := "sandypay-test-" + id.New("")
	reader := kafkago.NewReader(kafkago.ReaderConfig{
		Brokers: brokers, GroupID: group, Topic: DefaultTopic, StartOffset: kafkago.FirstOffset,
	})
	t.Cleanup(func() { _ = reader.Close() })
	readCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	for {
		msg, err := reader.ReadMessage(readCtx)
		if err != nil {
			t.Fatalf("waiting for event: %v", err)
		}
		var envelope struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(msg.Value, &envelope) != nil || envelope.ID != eventID {
			continue
		}
		if string(msg.Key) != aggregateID {
			t.Fatalf("key=%q want %q", msg.Key, aggregateID)
		}
		var gotID string
		for _, h := range msg.Headers {
			if h.Key == "id" {
				gotID = string(h.Value)
			}
		}
		if gotID != eventID {
			t.Fatalf("header id=%q want %q", gotID, eventID)
		}
		break
	}
}
