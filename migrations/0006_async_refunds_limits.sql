-- Phase 4: async refunds, retry limits.

-- Refunds start pending; the bank later processes or rejects them.
ALTER TABLE refunds DROP CONSTRAINT refunds_status_check;
ALTER TABLE refunds ADD CONSTRAINT refunds_status_check CHECK (status IN ('pending', 'processed', 'failed'));
ALTER TABLE refunds ADD COLUMN failure_reason TEXT NOT NULL DEFAULT '';
ALTER TABLE refunds ADD COLUMN ledger_transaction_id TEXT REFERENCES ledger_transactions(id);
ALTER TABLE refunds ADD COLUMN completed_at TIMESTAMPTZ;
CREATE INDEX refunds_pending ON refunds (created_at) WHERE status = 'pending';

-- A failed refund is undone with a reversal that negates its ledger entries.
ALTER TABLE ledger_transactions DROP CONSTRAINT ledger_transactions_kind_check;
ALTER TABLE ledger_transactions ADD CONSTRAINT ledger_transactions_kind_check
    CHECK (kind IN ('capture', 'refund', 'refund_reversal', 'settlement'));

ALTER TABLE payments ADD COLUMN otp_attempts INT NOT NULL DEFAULT 0;

ALTER TABLE bank_accounts ADD COLUMN failed_pin_attempts INT NOT NULL DEFAULT 0;
ALTER TABLE bank_accounts ADD COLUMN locked_until TIMESTAMPTZ;