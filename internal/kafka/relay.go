package kafka

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	kafkago "github.com/segmentio/kafka-go"
)

const DefaultTopic = "sandypay.payments.events.v1"

type Relay struct {
	pool   *pgxpool.Pool
	writer *kafkago.Writer
	topic  string
}

func NewRelay(pool *pgxpool.Pool, brokers []string, topic string) *Relay {
	if topic == "" {
		topic = DefaultTopic
	}
	return &Relay{
		pool:  pool,
		topic: topic,
		writer: &kafkago.Writer{
			Addr: kafkago.TCP(brokers...), Topic: topic, Balancer: &kafkago.Hash{},
			RequiredAcks: kafkago.RequireAll, BatchTimeout: 10 * time.Millisecond,
		},
	}
}

func (r *Relay) Close() error { return r.writer.Close() }

func (r *Relay) Run(ctx context.Context) error {
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		n, err := r.relayBatch(ctx)
		if err != nil && !errors.Is(err, context.Canceled) {
			slog.Error("outbox relay", "error", err)
		}
		if n == 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-ticker.C:
			}
		}
	}
}

// relayBatch is at-least-once: a crash after Kafka ack but before sent_at commit duplicates.
func (r *Relay) relayBatch(ctx context.Context) (int, error) {
	n := 0
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT id, aggregate_id, event_type, payload FROM outbox_events
			WHERE sent_at IS NULL ORDER BY seq LIMIT 100 FOR UPDATE SKIP LOCKED`)
		if err != nil {
			return err
		}
		var msgs []kafkago.Message
		var ids []string
		for rows.Next() {
			var id, aggregateID, eventType string
			var payload []byte
			if err := rows.Scan(&id, &aggregateID, &eventType, &payload); err != nil {
				rows.Close()
				return err
			}
			ids = append(ids, id)
			msgs = append(msgs, kafkago.Message{
				Key: []byte(aggregateID), Value: payload,
				Headers: []kafkago.Header{{Key: "id", Value: []byte(id)}, {Key: "type", Value: []byte(eventType)}},
			})
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		if len(msgs) == 0 {
			return nil
		}
		if err := r.writer.WriteMessages(ctx, msgs...); err != nil {
			return err // rollback; same rows are retried on the next poll
		}
		if _, err := tx.Exec(ctx, `UPDATE outbox_events SET sent_at=now() WHERE id=ANY($1::uuid[])`, ids); err != nil {
			return err
		}
		n = len(msgs)
		slog.Info("outbox relayed", "events", n)
		return nil
	})
	return n, err
}

func EnsureTopic(ctx context.Context, brokers []string, topic string) error {
	conn, err := kafkago.DialContext(ctx, "tcp", brokers[0])
	if err != nil {
		return err
	}
	defer conn.Close()
	controller, err := conn.Controller()
	if err != nil {
		return err
	}
	cc, err := kafkago.DialContext(ctx, "tcp", fmt.Sprintf("%s:%d", controller.Host, controller.Port))
	if err != nil {
		return err
	}
	defer cc.Close()
	err = cc.CreateTopics(kafkago.TopicConfig{Topic: topic, NumPartitions: 3, ReplicationFactor: 1})
	if err != nil && !strings.Contains(err.Error(), "already exists") {
		return err
	}
	return nil
}
