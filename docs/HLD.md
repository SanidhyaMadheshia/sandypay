# HLD: SandyPay

> Design method: [Learning HLD guide](../../Learning/system-design/02-hld-and-system-design.md) and [practice template](../../Learning/system-design/04-practice-templates-and-free-ai-playbook.md#hld-design-template). Scope rule: the smallest design that teaches correct payment behavior.

## 1. Requirements

### Users and core flows

- **Merchant:** a project such as the future BookMyShow clone. It creates orders, starts payment, checks status, requests refunds, and receives webhooks.
- **Customer:** pays a merchant through SandyPay hosted checkout, a UPI deep link/QR, or the SandyPay React Native app.
- **Fake bank/payment rail:** approves or declines test payments and can resolve pending payments late.
- **Operator:** inspects transactions, webhook deliveries, ledger entries, and settlements.

Core flows:

1. Merchant creates an order and gets a SandyPay order ID.
2. Customer pays with a test UPI VPA, card, or netbanking instrument.
3. SandyPay records one final business outcome and balanced money entries.
4. SandyPay publishes events; the merchant verifies webhooks and/or fetches payment status.
5. Refunds, settlements, and reconciliation are later phases.

### Functional requirements

- Merchant API-key authentication with test/live key namespaces; only fake mode is enabled.
- Order creation with an idempotency key.
- One order can have multiple payment attempts, but at most one successful payment.
- Explicit payment state machine; invalid and out-of-order transitions do not change state.
- Deterministic failure scenarios for merchant integration tests.
- Append-only, double-entry ledger. No mutable authoritative balance field.
- Transactional outbox and Kafka events with per-payment ordering and stable event IDs.
- Signed merchant webhooks with retry, delivery history, and replay (phase 2).
- Hosted checkout and SandyPay React Native app using the same backend (phase 3).

### Non-functional requirements

- No real money, real card data, real bank calls, or real customer PII.
- Postgres is authoritative. A merchant must be able to reconcile a redirect against server-side status.
- At-least-once event delivery; idempotent effects instead of claims of end-to-end exactly-once.
- Local target: p95 API latency below 200 ms when fake-bank delay is disabled.
- Every balance-changing operation is atomic and auditable.
- Bind to localhost by default. Secrets come from environment variables.

### Assumptions

- One developer, one merchant initially, one region, one Postgres, one Kafka broker.
- INR only, amounts in integer minor units (paise), never floating point.
- Traffic estimates are a sizing sanity check, not a production capacity claim.

### Out of scope for now

- Real cards, PCI DSS, bank integrations, PCI/PII storage, KYC, fraud ML, multi-currency.
- Real settlement or payout.
- Microservices, Kubernetes, Redis, Debezium, schema registry, multi-region, CQRS, event sourcing.
- A merchant dashboard beyond the minimum API/CLI needed to debug the current phase.

## 2. Estimates

- Initial use: one merchant, 1–5 developers/test clients, fewer than 10 payment attempts/second.
- Read/write ratio: roughly 2:1 (status checks and dashboard reads versus order/payment writes).
- Storage: about 5 KB per successful payment across tables, indexes, ledger, and outbox, before Kafka replication. 100,000 payments is about 500 MB in Postgres.
- Kafka event: below 2 KB; 3 partitions are enough for three relay/consumer workers and preserve per-payment order. Partition count is a learning choice, not a throughput requirement.
- Latency target: order/payment APIs below 200 ms locally; asynchronous notifications are separate from the API response.
- The first scaling step is one more stateless API/relay process. Postgres and Kafka replication are future work.

## 3. API and data model

### Main merchant API

| Method | Path | Purpose |
|---|---|---|
| POST | `/v1/orders` | Create an order; requires `Idempotency-Key` |
| POST | `/v1/orders/{orderID}/payments` | Attempt payment; requires a new `Idempotency-Key` per attempt |
| GET | `/v1/payments/{paymentID}` | Merchant-scoped source of truth after redirects |
| GET | `/v1/payments/{paymentID}/ledger` | Local/debug view of balanced entries (later) |
| POST | `/v1/payments/{paymentID}/refunds` | Full/partial compensating transaction (phase 2) |
| POST | `/v1/webhooks/test` | Create a test merchant event (phase 2) |

All write APIs require `Authorization: Bearer sk_test_...`. IDs and idempotency keys are scoped to the authenticated merchant. Error responses use a stable `code`, safe `message`, and request ID.

### Payment state

`processing -> succeeded | failed | pending`; `pending -> succeeded | failed`.

`succeeded` can later gain `partially_refunded -> refunded`; refund state does not rewrite the original payment.

### Core entities

- `merchants`, `api_keys`
- `orders`, `payments`
- `ledger_transactions`, `ledger_entries`
- `outbox_events`
- Later: `webhook_endpoints`, `webhook_deliveries`, `refunds`, `bank_accounts`, `settlements`, `reconciliation_items`

### Access patterns

- Insert order once per `(merchant_id, idempotency_key)`.
- Insert payment attempt once per `(order_id, idempotency_key)`.
- Lock one order/payment row for a state transition.
- Insert ledger entries and outbox event in the same transaction as a successful payment.
- Fetch merchant-scoped payment by ID.
- Relay scans unpublished outbox rows in database sequence order.

## 4. Baseline architecture

```mermaid
flowchart LR
    M["Merchant backend<br/>BookMyShow clone"] -->|"HTTPS + API key<br/>idempotency key"| API["SandyPay Go API"]
    C["Customer browser / React Native app"] -->|"checkout / UPI intent"| API
    API --> PG[("PostgreSQL<br/>orders, payments, ledger, outbox")]
    API --> FB["Fake bank adapter<br/>deterministic scenarios"]
    Relay["Outbox relay<br/>same Go binary, relay command"] -->|"poll unpublished rows"| PG
    Relay -->|"acks=all, key=payment ID"| K[("Kafka<br/>sandypay.payments.events.v1")]
    K --> WH["Webhook dispatcher (phase 2)"]
    WH -->|"signed HTTPS POST"| M
    K --> OBS["Notification / audit consumers (later)"]
```

One deployable Go module with a `serve` API command and a `relay` worker command. Package boundaries follow the Go capstone in Learning: domain rules in `internal/payment`, Postgres adapter in `internal/postgres`, HTTP adapter in `internal/httpapi`, Kafka adapter in `internal/kafka`, wiring in `cmd/sandypay`.

The fake bank lives behind a small `Bank` interface. Phase 1 uses a pure deterministic adapter in-process; a fake bank service can replace it later without changing merchant APIs.

## 5. Deep dive 1: money correctness, idempotency, and ledger

### Idempotency

`Idempotency-Key` is a merchant-provided unique operation ID. Postgres enforces uniqueness; it is not an in-memory cache.

- Order: `UNIQUE(merchant_id, idempotency_key)`.
- Payment attempt: `UNIQUE(order_id, idempotency_key)`.
- A retry returns the original row and does not call the fake bank again.
- A successful bank reference is unique, preventing one bank confirmation from settling two payments.
- `Idempotency-Key` reuse with a different request body is rejected with `409` (request-fingerprint check is added before real network calls).

### State transition and ledger

A successful payment is one Postgres transaction:

1. Lock payment and order rows.
2. Check current state, merchant, amount, currency, and order status.
3. Change `processing -> succeeded` with a conditional update.
4. Mark the order paid.
5. Insert one ledger transaction and at least two entries whose signed amounts sum to zero.
6. Insert `payment.succeeded` into the outbox.
7. Commit.

For a payment of 49,900 paise with a 2% fee:

| Account | Signed amount |
|---|---:|
| `bank:customer` (debit) | +49,900 |
| `merchant:m_bookmyshow` (credit) | -48,902 |
| `platform:fees` (credit) | -998 |
| **Sum** | **0** |

Debits are positive and credits are negative. The example uses exact integers; 2% is 998 paise. Balance is derived from entries. There is no direct balance update to forget or apply twice. Refunds insert a new compensating transaction.

The current `PostgresStore` checks the balanced invariant before writes and integration tests verify it against Postgres. A database trigger can enforce this invariant if other writers are introduced.

If a bank confirmation arrives after `expires_at`, SandyPay still records the successful payment and balanced ledger entries, but marks the order `expired` instead of `paid`. The money is real within the simulation and must be refunded; it must never silently fulfill a booking.

## 6. Deep dive 2: events, delivery, and notification

Writing a payment row and then calling Kafka is a dual write: a crash loses the event, while a Kafka success followed by a DB failure invents an event. The outbox makes the event part of the same local transaction as the payment.

- Relay scans unpublished outbox rows in sequence order with `FOR UPDATE SKIP LOCKED`, publishes with `acks=all`, marks them sent, and commits.
- A crash after Kafka ack but before the DB commit causes a duplicate, so event ID is stable and consumers deduplicate.
- Kafka key is payment ID; events for one payment stay ordered in one partition.
- Topic `sandypay.payments.events.v1`, 3 partitions, delete retention, no compact requirement.
- Phase 2 webhook dispatcher consumes Kafka, signs the raw JSON body with `t=<unix>,v1=<HMAC-SHA256(secret, t + "." + body)>`, retries with backoff/jitter, persists each attempt, and dead-letters exhausted deliveries.

Merchant rule: redirect parameters are only a UX hint. The merchant verifies the signature and processes the webhook idempotently, and fetches `GET /v1/payments/{id}` when needed. Webhooks are at least once and may be out of order; the payment state machine rejects invalid transitions.

## 7. Reliability

- **Timeouts/retries:** HTTP client timeouts on every outbound call. Kafka producer uses `acks=all`; retryable publishes are retried by the relay.
- **Duplicate work:** unique idempotency keys, conditional state updates, unique bank references, stable event IDs, inbox/deduplication in consumers.
- **Failure modes:** bank decline, invalid VPA, pending bank response, repeated request, concurrent payment attempts, API crash after bank call, Kafka unavailable, webhook timeout/5xx, late success after failure, refund after settlement.
- **Phase 1 gap:** a process crash after the fake-bank call but before finalization leaves `processing`; reconciliation/recovery is required before adding a network bank.
- **Recovery:** Postgres backups plus replayable outbox. Failed webhook deliveries get retry and operator replay in phase 2.
- **Graceful shutdown:** stop HTTP intake, finish in-flight requests within a deadline, then close DB/Kafka.

## 8. Observability

- Structured JSON `slog` logs with request ID, merchant ID, order ID, payment ID, event ID, attempt count; never log API keys, VPA PINs, or full sensitive payloads.
- Metrics: request rate/latency/error by route, payment outcomes by reason, pending age, outbox lag and depth, Kafka publish errors, webhook attempts/latency/failures (phase 2).
- Traces only when there is more than one deployable request path; propagate one correlation ID now.
- Local alerts: outbox oldest-unpublished age over 1 minute, Kafka publish failures, growing dead-letter count, ledger imbalance (should always be zero).
- SLO for learning: 99% of non-delayed payment requests complete without 5xx; correctness invariants are not traded for latency.

## 9. Security

- API keys are random, stored only as SHA-256 hashes, shown once, and revocable. Only test keys work in fake mode.
- Constant-time comparison is unnecessary when lookup is by fixed-length random-key hash; it becomes necessary if comparing candidate hashes directly.
- Merchant scoping is enforced on every order/payment/refund query.
- Validate amount, currency, VPA, ID format, body size, and `Idempotency-Key`. Never accept card PAN/CVV; test cards will use opaque tokens.
- HMAC-signed webhooks include a timestamp to reject replays.
- Local-only Docker ports and localhost binding by default. No real secrets in the repository.
- Ledger, payment transitions, refunds, and key revocation are audit events.

## 10. Trade-offs and future work

1. **Modular monolith before microservices:** one transaction and one debug path teach the invariants first; it costs independent scaling/deployment.
2. **Postgres outbox polling before Debezium:** fewer moving parts and already demonstrated in Learning; it costs polling latency/load and careful relay handling.
3. **Derived balances before cached balances:** less code and no cache invalidation; it costs more aggregation work if volume grows.
4. **Kafka only for asynchronous events:** HTTP remains request/response; this avoids a distributed monolith and Kafka-as-RPC.
5. **At-least-once + idempotency before Kafka exactly-once claims:** duplicate delivery remains observable and testable; merchant DB/webhook side effects are outside Kafka transactions.

Future work: hosted checkout, webhook dispatcher and refunds, fake bank service with accounts and late callbacks, React Native wallet with deep links/QR, settlement/reconciliation, and a BookMyShow clone integration. Move to another service only when a real boundary or scaling need appears.

## Learning sources used

- `Learning/system-design/02-hld-and-system-design.md`
- `Learning/system-design/04-practice-templates-and-free-ai-playbook.md`
- `Learning/learning-tracks/go-backend/22-architecture-capstone-and-cheat-sheet.md`
- `Learning/learning-tracks/kafka/14-designing-topics-and-partitions.md`
- `Learning/learning-tracks/kafka/18-architecture-patterns.md`
- `Learning/go-projects/11-outbox-debezium-cdc`, `12-postgresql`, `13-api-key-auth`, `14-webhooks`