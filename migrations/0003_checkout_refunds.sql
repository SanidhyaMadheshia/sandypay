-- Phase 2: hosted checkout, more sandbox rails, refunds, and pending resolution.
ALTER TABLE payments DROP CONSTRAINT payments_method_check;
ALTER TABLE payments ADD CONSTRAINT payments_method_check CHECK (method IN ('upi', 'card', 'netbanking'));
ALTER TABLE payments ADD COLUMN instrument TEXT NOT NULL DEFAULT '';
ALTER TABLE payments ADD COLUMN next_check_at TIMESTAMPTZ;
ALTER TABLE payments ADD COLUMN amount_refunded BIGINT NOT NULL DEFAULT 0 CHECK (amount_refunded >= 0);
ALTER TABLE payments ADD COLUMN refund_status TEXT NOT NULL DEFAULT 'none' CHECK (refund_status IN ('none', 'partial', 'refunded'));

-- Multiple partial refunds are allowed; a payment still has only one capture.
ALTER TABLE ledger_transactions DROP CONSTRAINT ledger_transactions_payment_id_kind_key;
CREATE UNIQUE INDEX ledger_capture_once ON ledger_transactions (payment_id) WHERE kind = 'capture';

CREATE TABLE checkout_sessions (
    id          TEXT PRIMARY KEY,
    merchant_id TEXT NOT NULL REFERENCES merchants(id),
    order_id    TEXT NOT NULL UNIQUE REFERENCES orders(id),
    return_url  TEXT NOT NULL DEFAULT '',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at  TIMESTAMPTZ NOT NULL
);

CREATE TABLE refunds (
    id              TEXT PRIMARY KEY,
    payment_id      TEXT NOT NULL REFERENCES payments(id),
    merchant_id     TEXT NOT NULL REFERENCES merchants(id),
    amount_minor    BIGINT NOT NULL CHECK (amount_minor > 0),
    reason          TEXT NOT NULL DEFAULT '',
    status          TEXT NOT NULL CHECK (status = 'processed'),
    idempotency_key TEXT NOT NULL,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (payment_id, idempotency_key)
);
CREATE INDEX refunds_merchant_created ON refunds (merchant_id, created_at DESC);
CREATE INDEX payments_resolution ON payments (next_check_at) WHERE status = 'pending';