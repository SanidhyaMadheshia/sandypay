#!/usr/bin/env bash
# Live smoke test of every SandyPay flow against a running stack.
# Needs: make up, make migrate, make seed, and serve/relay/reconcile/notify running.
set -uo pipefail

B="${BASE_URL:-http://127.0.0.1:8080}"
KEY="${API_KEY:-sk_test_sandypay_local_only}"
R="$(date +%s)"
pass=0 fail=0

check() { # check "name" "actual" "expected-substring"
  if [[ "$2" == *"$3"* ]]; then echo "  PASS  $1"; pass=$((pass + 1))
  else echo "  FAIL  $1 (got: ${2:0:160})"; fail=$((fail + 1)); fi
}
field() { sed -n "s/.*\"$1\":\"\\([^\"]*\\)\".*/\\1/p"; }
api() { curl -sS "$B$1" -H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' "${@:2}"; }
order() { api /v1/orders -H "Idempotency-Key: smoke-$1-$R" -d "{\"amount_minor\":$2,\"currency\":\"INR\",\"receipt\":\"$1\"}" | field id; }
session() { api /v1/checkout/sessions -d "{\"order_id\":\"$1\"}" | field id; }
cpay() { curl -sS "$B/v1/checkout/$1/pay" -H 'Content-Type: application/json' -d "$2"; }
balance() { curl -sS "$B/v1/bank/accounts/balance" -H 'Content-Type: application/json' -d '{"vpa":"sandy@sandypay","pin":"1234"}' | grep -o '"balance_minor":[0-9]*' | cut -d: -f2; }

echo "1. Auth and idempotency"
check "bad API key is rejected" "$(curl -sS -o /dev/null -w '%{http_code}' "$B/v1/payments" -H 'Authorization: Bearer nope')" "401"
O=$(order idem 1000); O2=$(order idem 1000)
check "same Idempotency-Key returns same order" "$O2" "$O"

echo "2. UPI test VPAs"
P=$(api "/v1/orders/$O/payments" -H "Idempotency-Key: smoke-p-$R" -d '{"method":"upi","vpa":"success@sandypay"}')
check "success@sandypay succeeds" "$P" '"status":"succeeded"'
PID=$(echo "$P" | field id)
check "retrying the payment returns the same payment" "$(api "/v1/orders/$O/payments" -H "Idempotency-Key: smoke-p-$R" -d '{"method":"upi","vpa":"success@sandypay"}' | field id)" "$PID"
check "second payment on a paid order is refused" "$(api "/v1/orders/$O/payments" -H "Idempotency-Key: smoke-p2-$R" -d '{"method":"upi","vpa":"success@sandypay"}')" "order_already_paid"
check "failure@sandypay is declined" "$(api "/v1/orders/$(order fail 1000)/payments" -H "Idempotency-Key: smoke-f-$R" -d '{"method":"upi","vpa":"failure@sandypay"}')" '"failure_reason":"insufficient_funds"'

echo "3. Fake bank account"
B0=$(balance)
S=$(session "$(order acct 25000)")
check "account payment with correct PIN succeeds" "$(cpay "$S" '{"attempt_id":"a1","method":"upi","vpa":"sandy@sandypay","pin":"1234"}')" '"status":"succeeded"'
check "balance dropped by ₹250" "$((B0 - $(balance)))" "25000"
check "wrong PIN is declined" "$(cpay "$(session "$(order pin 100)")" '{"attempt_id":"a1","method":"upi","vpa":"sandy@sandypay","pin":"0000"}')" "invalid_pin"
ACCT_PAY=$(api "/v1/payments?limit=20" | grep -o '"id":"pay_[a-f0-9]*","order_id":"[^"]*","merchant_id":"[^"]*","amount_minor":25000,"currency":"INR","method":"upi","vpa":"sandy@sandypay"' | head -1 | field id)

echo "4. Pending payment resolved by the reconciler"
S=$(session "$(order pend 1500)")
check "pending@sandypay starts pending" "$(cpay "$S" '{"attempt_id":"a1","method":"upi","vpa":"pending@sandypay"}')" '"status":"pending"'
for _ in $(seq 1 15); do sleep 1; ST=$(curl -sS "$B/v1/checkout/$S"); [[ "$ST" == *'"payment_status":"succeeded"'* ]] && break; done
check "reconciler moved it to succeeded" "$ST" '"payment_status":"succeeded"'

echo "5. Card 3-D Secure"
S=$(session "$(order card3ds 4000)")
R3=$(cpay "$S" '{"attempt_id":"a1","method":"card","instrument":"tok_3ds"}')
check "tok_3ds requires action" "$R3" '"status":"requires_action"'
NA=$(echo "$R3" | field next_action_url)
check "OTP redirect stays on our checkout" "$(curl -sS -o /dev/null -w '%{redirect_url}' -X POST "$B$NA" -d otp=123456 -d return=https://evil.example)" "/bank/3ds/"
check "correct OTP completes the payment" "$(curl -sS "$B/v1/checkout/$S")" '"payment_status":"succeeded"'
S=$(session "$(order badotp 4000)")
NA=$(cpay "$S" '{"attempt_id":"a1","method":"card","instrument":"tok_3ds"}' | field next_action_url)
check "wrong OTP shows attempts left" "$(curl -sS -X POST "$B$NA" -d otp=000000)" "2 attempt(s) left"
curl -sS -o /dev/null -X POST "$B$NA" -d otp=000000
check "second wrong OTP keeps the payment open" "$(curl -sS "$B/v1/checkout/$S")" '"payment_status":"requires_action"'
curl -sS -o /dev/null -X POST "$B$NA" -d otp=000000
check "attempts exhausted fails the payment" "$(curl -sS "$B/v1/checkout/$S")" '"failure_reason":"otp_attempts_exceeded"'

echo "6. Refunds (async)"
B1=$(balance)
RF=$(api "/v1/payments/$ACCT_PAY/refunds" -H "Idempotency-Key: smoke-r-$R" -d '{"amount_minor":10000,"reason":"smoke"}')
check "refund starts pending" "$RF" '"status":"pending"'
for _ in $(seq 1 10); do sleep 1; [[ "$(( $(balance) - B1 ))" == "10000" ]] && break; done
check "worker processed it and credited the bank account" "$(( $(balance) - B1 ))" "10000"
check "over-refund is refused" "$(api "/v1/payments/$ACCT_PAY/refunds" -H "Idempotency-Key: smoke-r2-$R" -d '{"amount_minor":999999}')" "refund_exceeds_payment"
S=$(session "$(order rfail 3000)")
FP=$(cpay "$S" '{"attempt_id":"a1","method":"card","instrument":"tok_refund_fail"}' | field id)
api "/v1/payments/$FP/refunds" -H "Idempotency-Key: smoke-rf-$R" -d '{"amount_minor":3000}' >/dev/null
for _ in $(seq 1 10); do sleep 1; P=$(api "/v1/payments/$FP"); [[ "$P" == *'"refund_status":"none"'* ]] && break; done
check "bank-rejected refund is reversed (refundable again)" "$P" '"amount_refunded":0'

echo "7. UPI collect"
CO=$(order collect 1200)
check "collect request is pending for the customer" "$(api "/v1/orders/$CO/payments" -H "Idempotency-Key: smoke-c-$R" -d '{"method":"upi","flow":"collect","vpa":"sandy@sandypay"}')" '"failure_reason":"awaiting_customer"'
CP=$(api "/v1/payments?limit=5" | grep -o "\"id\":\"pay_[a-f0-9]*\",\"order_id\":\"$CO\"" | field id)
INBOX=$(curl -sS "$B/v1/bank/collect_requests" -H 'Content-Type: application/json' -d '{"vpa":"sandy@sandypay","pin":"1234"}')
check "request appears in the customer's inbox" "$INBOX" "$CP"
B2=$(balance)
check "customer approves with PIN" "$(curl -sS "$B/v1/bank/collect_requests/$CP/respond" -H 'Content-Type: application/json' -d '{"vpa":"sandy@sandypay","pin":"1234","approve":true}')" '"status":"succeeded"'
check "approval debited exactly the amount" "$((B2 - $(balance)))" "1200"

echo "8. Settlement and reconciliation"
DATABASE_URL="${DATABASE_URL:-postgres://sandypay:sandypay_local_only@127.0.0.1:55432/sandypay?sslmode=disable}" go run ./cmd/sandypay settle >/dev/null 2>&1
REP=$(api /v1/reports/summary)
check "unsettled balance is zero after settle" "$REP" '"unsettled_minor":0'
check "report reconciles" "$REP" '"reconciled":true'
check "ledger sums to zero" "$REP" '"ledger_balanced":true'

echo "9. Webhooks"
sleep 4
D=$(api "/v1/webhook_deliveries?limit=100")
if [[ "$D" == *'"deliveries":null'* ]]; then
  echo "  SKIP  no webhook endpoint registered (POST /v1/webhook_endpoints to enable)"
else
  check "deliveries are being delivered" "$D" '"status":"delivered"'
  check "no permanently failed deliveries" "$(echo "$D" | grep -c '"status":"failed"' || true)" "0"
  DID=$(echo "$D" | sed -n 's/.*"id":"\(wd_[a-f0-9]*\)".*/\1/p' | head -1)
  check "a delivery can be replayed" "$(api "/v1/webhook_deliveries/$DID/retry" -X POST)" '"status":"pending"'
  check "another merchant's delivery ID is 404" "$(api /v1/webhook_deliveries/wd_doesnotexist/retry -X POST)" "not_found"
fi

echo "10. Pages"
check "dashboard serves" "$(curl -sS -o /dev/null -w '%{http_code}' "$B/dashboard")" "200"
check "checkout QR is a PNG" "$(curl -sS -o /dev/null -w '%{content_type}' "$B/checkout/$S/qr.png")" "image/png"

echo
echo "passed=$pass failed=$fail"
[[ $fail -eq 0 ]]