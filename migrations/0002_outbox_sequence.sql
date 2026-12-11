-- Kafka records for one payment must be relayed in commit order, even when timestamps tie.
ALTER TABLE outbox_events ADD COLUMN IF NOT EXISTS seq BIGSERIAL;
CREATE UNIQUE INDEX IF NOT EXISTS outbox_events_seq_idx ON outbox_events (seq);