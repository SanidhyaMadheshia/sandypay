-- Phase 3: fake bank accounts, card 3DS, settlements.

-- shortcut: the fake bank shares the gateway database; split it out when the bank becomes its own service.
CREATE TABLE bank_accounts (
    vpa           TEXT PRIMARY KEY,
    holder_name   TEXT NOT NULL,
    pin_hash      TEXT NOT NULL,
    balance_minor BIGINT NOT NULL CHECK (balance_minor >= 0),
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- One debit per payment and one credit per refund; the unique key makes retries safe.
CREATE TABLE bank_transactions (
    id           BIGSERIAL PRIMARY KEY,
    vpa          TEXT NOT NULL REFERENCES bank_accounts(vpa),
    reference    TEXT NOT NULL,
    kind         TEXT NOT NULL CHECK (kind IN ('debit', 'credit')),
    amount_minor BIGINT NOT NULL CHECK (amount_minor > 0),
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (reference, kind)
);
CREATE INDEX bank_transactions_vpa ON bank_transactions (vpa, id DESC);

ALTER TABLE payments DROP CONSTRAINT payments_status_check;
ALTER TABLE payments ADD CONSTRAINT payments_status_check
    CHECK (status IN ('processing', 'requires_action', 'succeeded', 'failed', 'pending'));

ALTER TABLE ledger_transactions DROP CONSTRAINT ledger_transactions_kind_check;
ALTER TABLE ledger_transactions ADD CONSTRAINT ledger_transactions_kind_check
    CHECK (kind IN ('capture', 'refund', 'settlement'));

CREATE TABLE settlements (
    id                    TEXT PRIMARY KEY,
    merchant_id           TEXT NOT NULL REFERENCES merchants(id),
    amount_minor          BIGINT NOT NULL CHECK (amount_minor > 0),
    currency              TEXT NOT NULL CHECK (currency = 'INR'),
    ledger_transaction_id TEXT NOT NULL REFERENCES ledger_transactions(id),
    cutoff                TIMESTAMPTZ NOT NULL,
    created_at            TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX settlements_merchant_created ON settlements (merchant_id, created_at DESC);