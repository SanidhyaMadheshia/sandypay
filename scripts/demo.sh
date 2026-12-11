#!/usr/bin/env bash
set -euo pipefail

BASE_URL="${BASE_URL:-http://127.0.0.1:8080}"
API_KEY="${API_KEY:-sk_test_sandypay_local_only}"
RUN_ID="$(date +%s)"

request() {
  local method="$1" path="$2" key="$3" body="$4"
  curl -fsS -X "$method" "$BASE_URL$path" \
    -H "Authorization: Bearer $API_KEY" \
    -H "Idempotency-Key: $key" \
    -H 'Content-Type: application/json' \
    -d "$body"
}

echo '--- create ₹499 order for booking_42'
ORDER="$(request POST /v1/orders "demo-$RUN_ID-order-1" '{"amount_minor":49900,"currency":"INR","receipt":"booking_42"}')"
echo "$ORDER"
ORDER_ID="$(printf '%s' "$ORDER" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')"

echo '--- pay with success@sandypay'
PAYMENT="$(request POST "/v1/orders/$ORDER_ID/payments" "demo-$RUN_ID-payment-1" '{"method":"upi","vpa":"success@sandypay"}')"
echo "$PAYMENT"
PAYMENT_ID="$(printf '%s' "$PAYMENT" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')"

echo '--- retry the same payment request (same ID, no second capture)'
request POST "/v1/orders/$ORDER_ID/payments" "demo-$RUN_ID-payment-1" '{"method":"upi","vpa":"success@sandypay"}'
echo

echo '--- source-of-truth read'
curl -fsS "$BASE_URL/v1/payments/$PAYMENT_ID" -H "Authorization: Bearer $API_KEY"
echo

echo '--- create a second order and decline it'
FAILED_ORDER="$(request POST /v1/orders "demo-$RUN_ID-order-2" '{"amount_minor":50000,"currency":"INR","receipt":"booking_43"}')"
FAILED_ORDER_ID="$(printf '%s' "$FAILED_ORDER" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')"
request POST "/v1/orders/$FAILED_ORDER_ID/payments" "demo-$RUN_ID-payment-2" '{"method":"upi","vpa":"failure@sandypay"}'
echo

if command -v docker >/dev/null 2>&1; then
  echo '--- ledger and outbox rows for the successful payment'
  docker compose exec -T postgres psql -U sandypay -d sandypay -c \
    "SELECT lt.kind, le.account, le.amount_minor, le.currency
     FROM ledger_entries le JOIN ledger_transactions lt ON lt.id=le.transaction_id
     WHERE lt.payment_id='$PAYMENT_ID' ORDER BY le.id;" \
    -c "SELECT event_type, aggregate_id, sent_at IS NOT NULL AS published
        FROM outbox_events WHERE aggregate_id='$PAYMENT_ID' ORDER BY created_at;"
fi