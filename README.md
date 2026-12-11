# SandyPay

A fake Razorpay-style payment gateway for learning and for other projects. It is not connected to a bank or card network and never handles real money.

Phase 1 proves the money-critical path:

```text
merchant -> Go API -> fake bank -> Postgres payment + double-entry ledger + outbox
                                      |
                                      v
                               polling relay -> Kafka
```

Design docs: [HLD](docs/HLD.md), [LLD](docs/LLD.md). They use the templates in `~/projects/Learning`. New to mobile? Start with the [mobile dev, testing and debugging guide](docs/MOBILE_DEV_GUIDE.md).

## What works now

- Merchant API-key auth (SHA-256-hashed key lookup).
- `POST /v1/orders`, `POST /v1/orders/{id}/payments`, `GET /v1/payments/{id}`.
- `Idempotency-Key` on writes, enforced by Postgres uniqueness.
- Explicit payment state machine with success, decline, pending, and unknown-bank-result handling.
- Atomic capture: payment state, order state, balanced ledger entries, and outbox in one transaction.
- Outbox relay to Kafka with stable event IDs and payment-ID keys.
- Deterministic test VPAs.
- Unit tests plus Postgres/Kafka integration tests.

Still out of scope: real money, real card numbers, KYC, chargebacks/disputes, multi-currency.

## Phase 2 (built)

- **Hosted checkout:** `POST /v1/checkout/sessions` returns a `checkout_url`. The page offers UPI, sandbox card tokens and sandbox netbanking, plus a QR encoding `sandypay://pay?session=cs_…`.
- **Refunds:** `POST /v1/payments/{id}/refunds` (partial or full, idempotent). Each refund is a new balanced ledger transaction; the capture is never edited.
- **Pending recovery:** `make reconcile` asks the fake bank about `pending` and stuck `processing` payments and finalizes them.
- **Webhooks:** register with `POST /v1/webhook_endpoints` (secret shown once), inspect with `GET /v1/webhook_deliveries`. `make notify` consumes Kafka, signs each body (`Webhook-Signature: t=<unix>,v1=<hmac-sha256>`), retries with backoff up to 8 attempts.

Processes to run: `make serve`, `make relay`, `make reconcile`, `make notify`.

Extra test instruments: cards `tok_success|tok_failure|tok_pending|tok_error`, netbanking `testbank_success|testbank_failure|testbank_pending`, UPI `pending-failure@sandypay`.

## Phase 3 (built)

- **Fake bank accounts:** `make seed` creates `sandy@sandypay` (PIN `1234`, ₹10,000). Create more with `POST /v1/bank/accounts {vpa, holder_name, pin, balance_minor}`; check with `POST /v1/bank/accounts/balance {vpa, pin}`. PINs are bcrypt-hashed. Debits are idempotent per payment, and UPI refunds credit the account back.
- **Card 3-D Secure:** card token `tok_3ds` returns `requires_action` with `next_action_url`. The bank OTP page accepts `123456`. A wrong OTP fails the payment, and the reconciler fails abandoned OTP pages after 5 minutes (`authentication_timeout`).
- **Settlements:** `go run ./cmd/sandypay settle` pays each merchant what the ledger owes (`merchant:X` → `payout:X`). It never pays the same balance twice and never pays a negative balance. Run it from cron for T+1 batches.
- **Reconciliation report:** `GET /v1/reports/summary` checks `captured − refunded − fees − settled = unsettled` and that the whole ledger sums to zero.
- **Merchant dashboard:** `http://127.0.0.1:8080/dashboard`. Sign in with the test API key to see balances, payments with a refund button, settlements and webhook deliveries.
- **SDKs:** `sdk/go/sandypay` (Go) and `sdk/js/sandypay.mjs` (Node 18+). Both use only the standard library and include `VerifyWebhook`/`verifyWebhook`. Tests: `go test ./sdk/...` and `node --test sdk/js/sandypay.test.mjs`.

Webhook events now include `payment.requires_action`, `refund.processed` and `settlement.processed`.

- **Order expiry:** the `reconcile` process also expires unpaid orders past `expires_at` (15 minutes) and emits `order.expired`. Use it to release a held seat.
- **Late-success auto-refund:** if the bank confirms a payment after its order expired, SandyPay captures it (`payment.succeeded`) and immediately refunds it in full (`refund.processed`, reason `order_expired`) in the same transaction. The customer is never charged for an order the merchant gave up.

## Phase 4 (built)

- **Asynchronous refunds:** `POST /v1/payments/{id}/refunds` returns `status: pending` and emits `refund.created`. The merchant's balance is debited at once. The `reconcile` worker then asks the bank, which leads to either `processed` (customer credited, `refund.processed`) or `failed` (`refund.failed`). A failed refund writes a reversal that negates its ledger entries, so the amount becomes refundable again. Test with card token `tok_refund_fail`, which pays fine but whose refunds are rejected with `card_closed`.
- **3DS OTP retries:** a wrong OTP shows "N attempt(s) left". After 3 wrong OTPs the payment fails with `otp_attempts_exceeded`.
- **UPI PIN lockout:** 5 wrong PINs lock a bank account for 15 minutes. While locked, payments fail with `account_locked` and balance checks return HTTP 423.
- **Webhook management:** `POST /v1/webhook_deliveries/{id}/retry` replays a delivery with a fresh attempt budget. `DELETE /v1/webhook_endpoints/{id}` disables an endpoint. `POST /v1/webhook_endpoints/{id}/rotate_secret` returns a new secret, and the old one stops working at once. All three return 404 for another merchant's IDs.

## Phase 5 (built)

- **UPI collect:** the merchant sends `POST /v1/orders/{id}/payments {"method":"upi","flow":"collect","vpa":"sandy@sandypay"}` and gets `202 pending / awaiting_customer`. Nothing is debited yet. The customer sees the request in the wallet (`POST /v1/bank/collect_requests {vpa, pin}`) and approves or declines it with their PIN (`POST /v1/bank/collect_requests/{payment_id}/respond {vpa, pin, approve}`). A wrong PIN keeps the request open. Unanswered requests expire after 5 minutes (`collect_expired`). Collect needs a real sandbox bank account, not a test VPA.
- **Wallet app:** sign in with VPA + PIN to see the balance, a payment-request inbox with Approve/Decline, and recent activity. It checks for new requests every 4 seconds and shows an in-app banner when one arrives. True push notifications need `expo-notifications` and a development build (Expo Go on Android can't receive pushes).

## Phase 6 (built)

- **`checkout.js`:** a drop-in modal, like Razorpay's, served at `/checkout.js`. Your server creates a checkout session, and the page calls `SandyPay.open({ checkoutUrl, onSuccess, onFailure, onClose })`. `onSuccess` is only a UX hint; verify with `GET /v1/payments/{id}` before fulfilling. Try it with `python3 scripts/demo_merchant.py`, then open http://127.0.0.1:3000.
- **Browser E2E test:** `scripts/e2e_checkout.mjs` drives Chrome through the demo merchant: opens the modal, pays with a 3DS card, enters a wrong OTP and then the right one, and checks the server confirms the seat. It needs `playwright-core`; see the comment at the top of the file.
- **Metrics:** Prometheus text on a loopback-only admin port, `http://127.0.0.1:9100/metrics` (`ADMIN_ADDR` to change). Covers request counts and latency per route, outbox backlog and lag, in-flight payments and the oldest one's age, pending refunds, failed webhooks, and `sandypay_ledger_imbalance_minor`, which must always be 0. Alert on the age and imbalance gauges.
- **CI:** `.github/workflows/ci.yml` runs gofmt, vet, unit tests with the race detector, and integration tests against real Postgres and Kafka. It also runs the Node SDK tests, the mobile type check, and the helper self-check.
- **HTTP contract tests:** `internal/httpapi/httpapi_test.go` covers auth, validation, idempotency conflicts, merchant isolation, raw-card refusal, open-redirect protection, and security headers.

## SandyPay wallet app (`mobile/`)

Expo + Expo Router + NativeWind, with shadcn-style components in `mobile/components/ui` (React Native Reusables pattern, copied locally). Screens: home, QR scan, confirm payment with live pending polling, and `sandypay://` deep links.

```bash
cd mobile
EXPO_PUBLIC_SANDYPAY_API_URL=http://<your-LAN-IP>:8080 npx expo start
```

On a phone, the API must be reachable on your LAN, so run the API with `HTTP_ADDR=0.0.0.0:8080`, but only on a trusted network.

## Run locally

Requirements: Go 1.23+, Docker with Compose.

```bash
cd ~/projects/sandypay
make up          # Postgres on 127.0.0.1:55432, Kafka on 127.0.0.1:19092
make migrate
make seed        # merchant m_bookmyshow + local key below
make serve       # API on http://127.0.0.1:8080
```

In a second terminal:

```bash
make relay       # creates sandypay.payments.events.v1 and relays outbox rows
```

In a third:

```bash
make demo        # success, idempotent retry, status read, decline, ledger/outbox query
```

Local-only test key: `sk_test_sandypay_local_only`.

To see the events in Kafka:

```bash
docker compose exec kafka /opt/kafka/bin/kafka-console-consumer.sh \
  --bootstrap-server localhost:9092 \
  --topic sandypay.payments.events.v1 --from-beginning --timeout-ms 10000
```

## Test VPAs

| VPA | Payment result | Integration lesson |
|---|---|---|
| `success@sandypay` | `succeeded` | Fulfill only after verified success |
| `failure@sandypay` | `failed` / `insufficient_funds` | Do not fulfill |
| `invalid@sandypay` | `failed` / `invalid_vpa` | Ask for another instrument |
| `pending@sandypay` | `pending` / `bank_pending` | Wait; never show early success/failure |
| `error@sandypay` | `pending` / `bank_unavailable` | A timeout has an unknown outcome |

A payment decline is a payment resource with `status=failed`, not an HTTP transport failure.

## Manual API example

```bash
curl -sS http://127.0.0.1:8080/v1/orders \
  -H 'Authorization: Bearer sk_test_sandypay_local_only' \
  -H 'Idempotency-Key: booking-42-order-1' \
  -H 'Content-Type: application/json' \
  -d '{"amount_minor":49900,"currency":"INR","receipt":"booking_42"}'
```

Amounts are integer paise. `49900` means ₹499.00. Never use floats for money.

## Test

```bash
make test            # unit tests; integration tests skip without a DSN
make test-integration  # real Postgres ledger/idempotency + real Kafka relay tests
```

Integration tests are intentionally separate so normal `go test ./...` remains fast. `make test-integration` requires `make up`; it creates/uses a separate `sandypay_test` database so your local demo data is never truncated.

## For the BookMyShow clone

1. Create a SandyPay order from your booking backend and store `order_id` with your seat reservation.
2. Start payment with a fresh `Idempotency-Key` per attempt.
3. Verify the eventual webhook (phase 2) and/or fetch `GET /v1/payments/{id}` before confirming seats.
4. Treat `pending` as unknown. Do not release or confirm purely from a browser redirect.
5. Release the seat on `order.expired`. If a late `payment.succeeded` arrives afterwards, SandyPay has already refunded it; don't re-confirm the seat.

## Layout

```text
cmd/sandypay/       migrate, seed, serve, relay commands
internal/payment/   domain states, validation, service, ports
internal/postgres/  SQL transactions, ledger, outbox, API-key lookup
internal/httpapi/   auth middleware and REST handlers
internal/kafka/     topic setup and polling outbox relay
internal/fakebank/   deterministic bank outcomes
migrations/         Postgres schema
docs/               HLD and LLD
scripts/demo.sh     curl-based smoke test
```