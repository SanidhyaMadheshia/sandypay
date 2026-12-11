# LLD: SandyPay payment core

> Design method: [Learning LLD guide](../../Learning/system-design/01-lld-and-design-patterns.md) and [practice template](../../Learning/system-design/04-practice-templates-and-free-ai-playbook.md#lld-design-template). Scope: the Go payment core through phase 1; later clients and rails use the same contracts.

## Scope

- Actors: merchant backend, customer, fake bank, outbox relay.
- Functional requirements: authenticate a merchant; create an order; attempt one payment; return status; record money movements; publish events.
- Non-functional requirements: integer money, atomic writes, retry-safe APIs, merchant isolation, local testability, no real payment data.
- Assumptions: INR, one merchant seeded locally, API and relay are separate processes from one binary.
- Out of scope: actual checkout UI, React Native implementation, refund execution, webhook dispatcher, settlement, real network bank calls.

## Use cases

1. Merchant creates an order for a seat selection.
2. Customer pays using `success@sandypay`, `failure@sandypay`, or a pending scenario.
3. Merchant retries a request with the same idempotency key and receives the same resource.
4. Merchant reads payment status after returning from checkout.
5. Relay publishes the events recorded by the payment transaction.

## Edge cases and errors

1. Same idempotency key, same request: return the original order/payment; do not call the bank again.
2. Same idempotency key, different body: `409 idempotency_conflict` (fingerprint validation lands with phase 2 network calls).
3. Two payment attempts for one order: allow retries after a definitive failure, but never a second success.
4. Payment after the order is paid: `409 order_already_paid`; amount/currency mismatch: `409 order_mismatch`.
5. Unknown or malformed VPA: `failed` with a safe reason; malformed JSON or amount: `400`.
6. Bank timeout/unknown result: `pending`, not `failed`; reconciliation resolves it later.
7. Repeated/out-of-order finalization: conditional transition affects zero rows; never append a second ledger transaction.
8. Kafka unavailable: payment remains committed and outbox row remains unpublished; relay retries.
9. Bank success after `expires_at`: payment and ledger are captured, order becomes `expired`, and a full refund (`order_expired`) is written in the same transaction. The reconciler's expiry job emits `order.expired` when the window closes, so merchants release inventory first.

## Core model

### Entities

- **Merchant:** owns API keys, orders, and webhook configuration.
- **Order:** amount the merchant wants to collect. `created -> attempted -> paid`, or `expired`.
- **Payment:** one attempt against an order. `processing -> succeeded | failed | pending`; `pending -> succeeded | failed`.
- **LedgerTransaction:** one business fact such as capture or refund.
- **LedgerEntry:** signed amount in one account; a transaction's entries sum to zero.
- **OutboxEvent:** event awaiting Kafka publication, written in the business transaction.
- **Refund (later):** a new compensating transaction, never an update/delete of the capture.

### Value objects and constants

- Money is `int64` minor units plus an ISO currency string. No float and no premature `Money` framework.
- `PaymentStatus`, `OrderStatus`, and failure reason are strings constrained in Go and SQL.
- VPA and idempotency key are trimmed strings with length/format validation at the trust boundary.

### Invariants

1. Payment amount equals order amount; currency is `INR`; payment merchant matches order merchant.
2. A payment transition is legal only from its current state.
3. At most one payment per order can be `succeeded`.
4. A ledger transaction has at least two nonzero entries and `SUM(amount_minor) = 0` per currency.
5. One payment has at most one capture ledger transaction.
6. Ledger and outbox rows are written in the same transaction as the business state change.
7. Events contain a stable event ID and payment ID; consumers dedupe even though producer retries.
8. API-key and resource lookups are scoped to the authenticated merchant.

## Class diagram

```mermaid
classDiagram
    class Service {
        +CreateOrder(ctx, merchantID, idemKey, req) Order
        +Pay(ctx, merchantID, orderID, idemKey, req) Payment
        +GetPayment(ctx, merchantID, paymentID) Payment
    }
    class Store {
        <<interface>>
        +CreateOrder(...) Order
        +BeginPayment(...) Payment, bool, error
        +FinalizePayment(...) Payment
        +GetPayment(...) Payment
    }
    class Bank {
        <<interface>>
        +Authorize(ctx, AuthorizationRequest) AuthorizationResult
    }
    class PostgresStore
    class FakeBank
    class Order {
        +ID string
        +MerchantID string
        +AmountMinor int64
        +Currency string
        +Status OrderStatus
        +IdempotencyKey string
        +ExpiresAt time.Time
    }
    class Payment {
        +ID string
        +OrderID string
        +AmountMinor int64
        +Status PaymentStatus
        +BankReference string
        +FailureReason string
    }
    class LedgerEntry {
        +TransactionID string
        +Account string
        +AmountMinor int64
        +Currency string
    }
    Service --> Store
    Service --> Bank
    PostgresStore ..|> Store
    FakeBank ..|> Bank
    Store ..> Order
    Store ..> Payment
    PostgresStore ..> LedgerEntry
```

`Service` contains orchestration and state rules. `PostgresStore` owns SQL and transaction boundaries. `FakeBank` is deliberately small: it maps a test VPA to a result and creates a fake bank reference. HTTP handlers only decode, authenticate, call the service, and map errors.

## Payment state diagram

```mermaid
stateDiagram-v2
    [*] --> processing: payment attempt inserted + event
    processing --> succeeded: bank confirms
    processing --> failed: definitive decline
    processing --> pending: timeout / unknown result
    pending --> succeeded: late confirmation (later)
    pending --> failed: confirmed failure (later)
    succeeded --> partially_refunded: partial refund (later)
    partially_refunded --> refunded: remaining refund (later)
    succeeded --> refunded: full refund (later)
    failed --> [*]
    refunded --> [*]
```

Refund states are modeled as separate refund resources in the implementation so a refund failure does not corrupt a successful capture.

## Important sequence: pay an order

```mermaid
sequenceDiagram
    participant M as Merchant backend
    participant H as HTTP handler
    participant S as payment.Service
    participant DB as PostgresStore
    participant B as FakeBank
    participant R as Outbox relay
    participant K as Kafka
    M->>H: POST /v1/orders (Bearer key, Idempotency-Key)
    H->>S: CreateOrder(merchantID, idemKey, amount)
    S->>DB: INSERT order ON CONFLICT return existing
    DB-->>S: order
    S-->>M: 201 order
    M->>H: POST /v1/orders/{id}/payments (new Idempotency-Key, VPA)
    H->>S: Pay(...)
    S->>DB: BeginPayment transaction
    DB->>DB: lock order; insert processing payment + payment.processing outbox
    DB-->>S: payment, created=true
    Note over S,DB: A retry gets created=false and returns the existing payment without calling Bank.
    S->>B: Authorize(fake VPA, amount, payment ID)
    B-->>S: succeeded / failed / pending
    S->>DB: FinalizePayment transaction
    DB->>DB: conditional transition + optional ledger + outbox event
    DB-->>S: final payment
    S-->>M: 200 succeeded/failed, or 202 pending
    R->>DB: claim unpublished outbox rows
    R->>K: publish key=payment ID, header id=event ID
    R->>DB: mark sent
```

The bank call is outside the DB transaction. A real bank uses a unique request/reference ID so recovery can ask whether the attempt happened before retrying. Phase 1 leaves a crash-created `processing` row for manual inspection; automatic recovery is a named gap, not hidden.

## Interfaces and extension points

- `Bank` is the real change point: deterministic fake now, fake bank HTTP service later, a real provider only if that ever becomes legal and desired.
- `Store` has one Postgres implementation. Service tests use a small fake store; there is no repository-per-table layer.
- `internal/kafka` is an output adapter. The relay uses the same `segmentio/kafka-go` version already exercised in `Learning/go-projects`.
- `Clock func() time.Time` is injected only where expiry/tests need it.
- Hosted checkout and React Native call the same service. No client-specific payment rules.
- Webhook dispatch, refunds, and settlement are separate later packages because they have separate failure/retry behavior.

## Package layout

```text
sandypay/
  cmd/sandypay/main.go          # config, logging, migrate/seed/serve/relay commands
  internal/payment/             # entities, transitions, service, Store and Bank ports
  internal/postgres/            # Store implementation, ledger/outbox SQL, integration test
  internal/httpapi/             # auth middleware, handlers, JSON errors
  internal/kafka/               # producer and polling outbox relay
  internal/fakebank/            # deterministic VPA scenarios
  migrations/0001_init.sql      # schema and constraints
  scripts/demo.sh               # curl-based local smoke test
  compose.yaml                  # Postgres 16 + Kafka, localhost only
```

## Data and API details

### Request/response example

```http
POST /v1/orders
Authorization: Bearer sk_test_sandypay_local_only
Idempotency-Key: booking-42-order-1
Content-Type: application/json

{"amount_minor":49900,"currency":"INR","receipt":"booking_42"}
```

```json
{
  "id": "order_...",
  "merchant_id": "m_bookmyshow",
  "amount_minor": 49900,
  "currency": "INR",
  "receipt": "booking_42",
  "status": "created",
  "expires_at": "2026-12-11T...Z"
}
```

```http
POST /v1/orders/order_.../payments
Authorization: Bearer sk_test_sandypay_local_only
Idempotency-Key: booking-42-payment-1
Content-Type: application/json

{"method":"upi","vpa":"success@sandypay"}
```

Response is `200` for `succeeded`/`failed`, `202` for `pending`. A decline is a successfully created payment resource, so it is not an HTTP transport error.

### Test scenarios

| Instrument | Result | Merchant integration lesson |
|---|---|---|
| `success@sandypay` | `succeeded` | Verify capture, ledger, and event |
| `failure@sandypay` | `failed`, `insufficient_funds` | Do not fulfill the booking |
| `invalid@sandypay` | `failed`, `invalid_vpa` | Show a correctable payment error |
| `pending@sandypay` | `pending`, `bank_pending` | Poll/wait for webhook; do not show success or failure early |
| `error@sandypay` | `pending`, `bank_unavailable` | A timeout has an unknown outcome |

### Minimal schema

- `merchants(id PK, name, created_at)`
- `api_keys(id PK, merchant_id FK, key_hash UNIQUE, prefix, created_at, revoked_at)`
- `orders(id PK, merchant_id FK, amount_minor CHECK > 0, currency, receipt, status, idempotency_key, expires_at, created_at, updated_at, UNIQUE(merchant_id,idempotency_key))`
- `payments(id PK, order_id FK, merchant_id FK, amount_minor, currency, method, vpa, status, bank_reference UNIQUE NULL, failure_reason, idempotency_key, created_at, updated_at, UNIQUE(order_id,idempotency_key))`
- `ledger_transactions(id PK, payment_id FK NULL, kind, created_at)`
- `ledger_entries(id PK, transaction_id FK, account, amount_minor CHECK <> 0, currency, UNIQUE(transaction_id, account))`
- `outbox_events(id UUID PK, aggregate_id, event_type, payload JSONB, created_at, sent_at NULL)`

Indexes: merchant recent orders/payments; partial index on unpublished outbox; payment lookup by merchant and ID. `BIGSERIAL` entry IDs preserve insertion order, not global business ordering.

### Kafka contract

- Topic: `sandypay.payments.events.v1`; 3 partitions; key: payment ID.
- Headers: `id` = event UUID, `type` = event type.
- Envelope: `id`, `type`, `occurred_at`, `data` with payment ID, order ID, merchant ID, amount, currency, status, and failure reason.
- Event types: `payment.processing`, `payment.succeeded`, `payment.failed`, `payment.pending`.
- No API keys, customer credentials, or VPA PIN in events. The fake VPA is a test instrument, not secret authentication material.

## Tests

- **Happy path:** order is idempotent; successful payment captures once; ledger sums to zero; merchant balance is derived; two events are outboxed.
- **Invalid input:** bad amount/currency/VPA/body and missing auth/idempotency key.
- **Boundary case:** same idempotency key under concurrent requests; duplicate finalize; second success on a paid order; Kafka down after commit.
- **Integration:** real Postgres test for idempotent retry, balanced entries, failed payment with no ledger, and outbox atomicity. Skips only when no test DSN is configured.
- **Unit:** state-transition table and fake-bank scenarios.
- **End-to-end:** script creates order, pays success and failure, reads status, and relay consumes published Kafka records.

## Trade-offs

1. **No service layer per entity:** one `payment.Service` holds the small coherent workflow; splitting order/payment/refund services now would add interfaces without removing complexity.
2. **Polling outbox:** 500 ms polling lag and a DB query are acceptable locally; CDC/Debezium becomes useful when lag or operational CDC expertise justifies it.
3. **In-process fake bank:** deterministic and cheap to test, but cannot model network partitions faithfully. The `Bank` port is the upgrade point.
4. **No Redis:** Postgres uniqueness and row locks meet the correctness need at this scale. Cache merchant status reads only if measured read load justifies it.
5. **State in Postgres, events in Kafka:** Kafka is not queried for merchant status and is not treated as a distributed database.

## Future extension: BookMyShow clone

1. Booking backend reserves seats with its own short expiry and creates a SandyPay order with `receipt=booking_<id>`.
2. It stores `order_id`, but never treats the browser redirect as proof of payment.
3. It verifies SandyPay webhook signatures and dedupes by event ID; on `payment.succeeded`, it re-fetches payment and confirms seats atomically if the reservation is still valid.
4. On `payment.failed`, it releases the reservation. On `pending`, it keeps the hold until SandyPay's expiry/resolution rule.
5. A late success after reservation expiry triggers a refund in the later refund phase, not an overbooked seat.

This is why order expiry, pending state, idempotency, and compensating refunds are part of the design before the UI.