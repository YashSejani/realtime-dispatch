#!/usr/bin/env bash
# End-to-end checks against a running server.
#   ./scripts/smoke.sh https://realtime-dispatch.onrender.com
# Set ADMIN_EMAIL and ADMIN_PASSWORD to also check the admin login.
set -uo pipefail
BASE="${1:-http://localhost:8080}"; BASE="${BASE%/}"
pass=0; fail=0; STATUS=""; BODY=""

# call METHOD PATH [JSON] [TOKEN] [HEADER] → sets STATUS and BODY
call() {
  local out args=(-sS -m 60 -X "$1" -w $'\n%{http_code}')
  [ -n "${4:-}" ] && args+=(-H "Authorization: Bearer $4")
  [ -n "${5:-}" ] && args+=(-H "$5")
  if [ -n "${3:-}" ]; then
    # Body on stdin, so passwords don't show up in the process list.
    out=$(printf '%s' "$3" | curl "${args[@]}" -H 'Content-Type: application/json' --data-binary @- "$BASE$2")
  else
    out=$(curl "${args[@]}" "$BASE$2")
  fi
  STATUS="${out##*$'\n'}"; BODY="${out%$'\n'*}"
}
# check NAME EXPECTED_STATUS [JQ_CONDITION]
check() {
  if [ "$STATUS" = "$2" ] && { [ -z "${3:-}" ] || jq -e "$3" >/dev/null 2>&1 <<<"$BODY"; }; then
    pass=$((pass + 1)); echo "ok    $1"
  else
    # The body isn't printed: it may contain a token.
    fail=$((fail + 1)); echo "FAIL  $1 (status $STATUS, wanted $2${3:+, and $3}) code=$(jq -r '.error.code // "-"' 2>/dev/null <<<"$BODY")"
  fi
}
ERR='.error | has("code") and has("message") and has("details") and (.request_id | length > 0)'

echo "== $BASE"
# A random town, so riders from other test runs can't be offered these orders.
NEAR=$(printf '{"lat":%d.%02d,"lng":%d.%02d}' $((15 + RANDOM % 10)) $((RANDOM % 100)) $((75 + RANDOM % 10)) $((RANDOM % 100)))
call GET /healthz;      check "healthz" 200 '.status == "ok"'
call GET /readyz;       check "readyz: postgres and redis" 200 '.checks == {"postgres":"ok","redis":"ok"}'
call GET /docs;         check "docs page" 200
call GET /openapi.yaml; check "openapi document" 200
call GET /api/nope;     check "unknown path uses the error format" 404 "$ERR"

call GET /demo; check "demo page" 200

echo "== eval actors"
call POST /api/eval/actors "{\"riders\":2,\"restaurants\":1,\"customers\":1,\"near\":$NEAR,\"rider_capacity\":2}"
check "exact response shape" 201 '
  (keys == ["customers","restaurants","riders"])
  and (.riders | length == 2 and all(keys == ["capacity","id","token"] and .capacity == 2))
  and (.restaurants | length == 1 and all(keys == ["id","token"]))
  and (.customers | length == 1 and all(keys == ["id","token"]))'
RIDER=$(jq -r '.riders[0].token // empty' <<<"$BODY"); RIDER_ID=$(jq -r '.riders[0].id // empty' <<<"$BODY")
RIDER2=$(jq -r '.riders[1].token // empty' <<<"$BODY"); RIDER2_ID=$(jq -r '.riders[1].id // empty' <<<"$BODY")
KITCHEN=$(jq -r '.restaurants[0].token // empty' <<<"$BODY"); KITCHEN_ID=$(jq -r '.restaurants[0].id // empty' <<<"$BODY")
CUSTOMER=$(jq -r '.customers[0].token // empty' <<<"$BODY")
call GET /api/me "" "$RIDER"; check "rider token works" 200 ".role == \"rider\" and .id == \"$RIDER_ID\""
call POST /api/eval/actors '{"riders":-1,"near":{"lat":999}}'
check "invalid input names each field" 400 '.error.code == "VALIDATION_FAILED" and (.error.details | keys == ["near.lat","near.lng","riders"])'

echo "== auth"
EMAIL="smoke-$(date +%s)-$RANDOM@example.com"; PASS="smoke-pass-$RANDOM$RANDOM"
NEW=$(jq -nc --arg e "$EMAIL" --arg p "$PASS" '{email:$e,password:$p,name:"Smoke",lat:12.97,lng:77.59}')
call POST /api/auth/register "$NEW"; check "register" 201 '.role == "customer" and (.token | length > 0)'
call POST /api/auth/register "$NEW"; check "same email again" 409 '.error.code == "EMAIL_TAKEN"'
call POST /api/auth/login "$(jq -nc --arg e "$EMAIL" --arg p "$PASS" '{email:$e,password:$p}')"
check "login" 200 '.token | length > 0'
call POST /api/auth/login "$(jq -nc --arg e "$EMAIL" '{email:$e,password:"wrong-password"}')"
check "wrong password" 401 '.error.code == "INVALID_CREDENTIALS"'
call POST /api/auth/login '{"email":'; check "broken JSON" 400 '.error.code == "MALFORMED_JSON"'
call GET /api/me;                      check "no token" 401 '.error.code == "UNAUTHENTICATED"'
call GET /api/me "" "not.a.token";     check "bad token uses the error format" 401 "$ERR"
if [ -n "${ADMIN_EMAIL:-}" ] && [ -n "${ADMIN_PASSWORD:-}" ]; then
  call POST /api/auth/login "$(jq -nc --arg e "$ADMIN_EMAIL" --arg p "$ADMIN_PASSWORD" '{email:$e,password:$p}')"
  check "admin login" 200 '.role == "admin"'; ADMIN=$(jq -r '.token // empty' <<<"$BODY")
else
  echo "skip  admin login (ADMIN_EMAIL / ADMIN_PASSWORD not set)"
fi

echo "== orders"
# The brief publishes this test secret.
SECRET="${WEBHOOK_SECRET:-whsec_aiopen_r2_test}"
# pay EVENT_ID ORDER_ID AMOUNT [SECRET] [TIMESTAMP]
pay() {
  local body t sig
  body=$(jq -nc --arg e "$1" --arg o "$2" --argjson a "$3" '{id:$e,type:"payment.succeeded",data:{order_id:$o,amount:$a}}')
  t="${5:-$(date +%s)}"
  sig=$(printf '%s.%s' "$t" "$body" | openssl dgst -sha256 -hmac "${4:-$SECRET}" | awk '{print $NF}')
  call POST /api/payments/webhook "$body" "" "X-Signature: t=$t,v1=$sig"
}
KEY="smoke-$(date +%s)-$RANDOM"
NEW_ORDER=$(jq -nc --arg r "$KITCHEN_ID" '{restaurant_id:$r,items:[{name:"Paneer Roll",qty:2,price:120.5}]}')
call GET /api/restaurants "" "$CUSTOMER"; check "restaurants with menus" 200 '.restaurants[0].menu | length > 0'
call POST /api/orders "$NEW_ORDER" "$CUSTOMER"; check "order without Idempotency-Key" 400 '.error.code == "IDEMPOTENCY_KEY_REQUIRED"'
call POST /api/orders "$NEW_ORDER" "$CUSTOMER" "Idempotency-Key: $KEY"
check "create order" 201 '.status == "PLACED" and .total == 271 and .payment_status == "PENDING"'
ORDER=$(jq -r '.id // empty' <<<"$BODY")
call POST /api/orders "$NEW_ORDER" "$CUSTOMER" "Idempotency-Key: $KEY"; check "same key, same order" 201 ".id == \"$ORDER\""
call POST /api/orders "$(jq -c '.items[0].qty = 3' <<<"$NEW_ORDER")" "$CUSTOMER" "Idempotency-Key: $KEY"
check "same key, different body" 422 '.error.code == "IDEMPOTENCY_KEY_REUSED"'
call POST "/api/orders/$ORDER/status" '{"status":"ACCEPTED"}' "$KITCHEN"; check "accept before payment" 409 '.error.code == "PAYMENT_PENDING"'
call POST "/api/orders/$ORDER/status" '{"status":"READY"}' "$KITCHEN"; check "illegal transition" 409 '.error.code == "INVALID_TRANSITION"'
call GET "/api/orders/$ORDER" "" "$RIDER"; check "someone else's order is hidden" 404 "$ERR"

echo "== payments"
pay "evt-$KEY" "$ORDER" 271 wrong-secret; check "forged webhook" 401 '.error.code == "INVALID_SIGNATURE"'
pay "evt-$KEY" "$ORDER" 271 "$SECRET" "$(($(date +%s) - 600))"; check "old webhook" 401 '.error.code == "STALE_SIGNATURE"'
pay "evt-low-$KEY" "$ORDER" 1; check "wrong amount" 422 '.error.code == "AMOUNT_MISMATCH"'
call GET "/api/orders/$ORDER" "" "$CUSTOMER"; check "order still unpaid" 200 '.status == "PLACED" and .payment_status == "PENDING"'
pay "evt-$KEY" "$ORDER" 271; check "payment accepts the order" 200 '.received and .order.status == "ACCEPTED" and .order.payment_status == "PAID"'
call GET "/api/orders/$ORDER" "" "$CUSTOMER"; BEFORE=$(jq -S 'del(.eta_seconds)' <<<"$BODY") # the arrival time counts down by itself
pay "evt-$KEY" "$ORDER" 271; check "replayed webhook" 409 '.error.code == "DUPLICATE_EVENT"'
call GET "/api/orders/$ORDER" "" "$CUSTOMER"
[ "$BEFORE" = "$(jq -S 'del(.eta_seconds)' <<<"$BODY")" ] && SAME=true || SAME=false
check "replay changed nothing" 200 "$SAME"
call POST "/api/orders/$ORDER/status" '{"status":"READY"}' "$KITCHEN"; check "restaurant marks READY" 200 '.status == "READY"'
call GET "/api/orders?status=READY" "" "$CUSTOMER"; check "list my orders" 200 ".orders | map(.id) == [\"$ORDER\"]"

echo "== riders"
call POST "/api/riders/$RIDER_ID/location" "$NEAR" "$RIDER"; check "rider sends location" 204
call POST "/api/riders/$RIDER2_ID/location" "$NEAR" "$RIDER"; check "another rider's location" 403 '.error.code == "FORBIDDEN"'
call POST "/api/riders/$RIDER_ID/location" '{"lat":91,"lng":77.5}' "$RIDER"; check "impossible latitude" 400 '.error.details | keys == ["lat"]'

echo "== dispatch"
# find_offer ORDER_ID → who was asked (ASKED_ID, ASKED), the other rider (OTHER_ID, OTHER) and OFFER
find_offer() {
  OFFER=""
  for _ in $(seq 40); do
    call GET "/api/riders/$RIDER_ID/offers" "" "$RIDER"; OFFER=$(jq -r --arg o "$1" '.offers[]? | select(.order_id == $o) | .offer_id' <<<"$BODY")
    ASKED_ID=$RIDER_ID; ASKED=$RIDER; OTHER_ID=$RIDER2_ID; OTHER=$RIDER2
    [ -n "$OFFER" ] && return
    call GET "/api/riders/$RIDER2_ID/offers" "" "$RIDER2"; OFFER=$(jq -r --arg o "$1" '.offers[]? | select(.order_id == $o) | .offer_id' <<<"$BODY")
    ASKED_ID=$RIDER2_ID; ASKED=$RIDER2; OTHER_ID=$RIDER_ID; OTHER=$RIDER
    [ -n "$OFFER" ] && return
    sleep 0.2
  done
}
find_offer "$ORDER"; check "READY order is offered to a rider" 200 '.offers[0] | has("offer_id") and has("order_id")'
FIRST_ID=$ASKED_ID; FIRST=$ASKED; FIRST_OFFER=$OFFER; SECOND_ID=$OTHER_ID; SECOND=$OTHER
# A second order, whose offer is ignored until it expires.
call POST /api/orders "$NEW_ORDER" "$CUSTOMER" "Idempotency-Key: $KEY-2"; ORDER2=$(jq -r '.id // empty' <<<"$BODY")
pay "evt-$KEY-2" "$ORDER2" 271
# Follow it live until the end, about 35 seconds: longer than the server's normal time limits.
STREAM=$(mktemp); curl -sN -m 100 -H "Authorization: Bearer $CUSTOMER" "$BASE/api/orders/$ORDER2/track" >"$STREAM" & STREAM_PID=$!
call POST "/api/orders/$ORDER2/status" '{"status":"READY"}' "$KITCHEN"
find_offer "$ORDER2"; IGNORED_AT=$(date +%s); IGNORED=$OFFER; SLOW_ID=$ASKED_ID; SLOW=$ASKED

call POST "/api/riders/$SECOND_ID/offers/$FIRST_OFFER/accept" "" "$SECOND"; check "another rider's offer" 404 "$ERR"
call POST "/api/riders/$FIRST_ID/offers/$FIRST_OFFER/accept" "" "$FIRST"; check "rider accepts" 200 ".id == \"$ORDER\" and .rider_id == \"$FIRST_ID\""
call POST "/api/riders/$FIRST_ID/offers/$FIRST_OFFER/accept" "" "$FIRST"; check "accepting twice" 409 '.error.code == "OFFER_NOT_PENDING"'
call POST "/api/orders/$ORDER/status" '{"status":"PICKED_UP"}' "$SECOND"; check "only the assigned rider picks up" 404 "$ERR"
call POST "/api/orders/$ORDER/status" '{"status":"PICKED_UP"}' "$FIRST"; check "picked up" 200 '.status == "PICKED_UP"'
call POST "/api/orders/$ORDER/status" '{"status":"DELIVERED"}' "$FIRST"; check "delivered" 200 '.status == "DELIVERED"'

call GET "/api/orders/$ORDER2" "" "$CUSTOMER"; REAL=$(jq -r .status <<<"$BODY")
call POST /api/support/ask '{"question":"Where is my order, and why is it late?"}' "$CUSTOMER"
check "support answer matches the order" 200 ".order_id == \"$ORDER2\" and .status == \"$REAL\" and .grounded and (.answer | length > 0)"
echo "      answered by: $(jq -r '.model // .source' <<<"$BODY")"
call POST /api/support/ask "{\"question\":\"where?\",\"order_id\":\"$ORDER2\"}" "$RIDER"; check "support is for customers" 403 '.error.code == "FORBIDDEN"'

echo "      (waiting for an ignored offer to expire)"
while [ $(($(date +%s) - IGNORED_AT)) -lt 32 ]; do sleep 1; done
call POST "/api/riders/$SLOW_ID/offers/$IGNORED/accept" "" "$SLOW"; check "accept after 30 seconds" 410 '.error.code == "OFFER_EXPIRED"'
find_offer "$ORDER2"; [ -n "$OFFER" ] && [ "$ASKED_ID" != "$SLOW_ID" ] && NEXT=true || NEXT=false
check "the next rider is asked" 200 "$NEXT"
call POST "/api/riders/$ASKED_ID/offers/$OFFER/accept" "" "$ASKED"; check "and accepts" 200 ".rider_id == \"$ASKED_ID\""
# Finish it, so nothing is left behind.
call POST "/api/riders/$ASKED_ID/location" "$NEAR" "$ASKED"
call POST "/api/orders/$ORDER2/status" '{"status":"PICKED_UP"}' "$ASKED"
call GET "/api/orders/$ORDER2" "" "$CUSTOMER"; check "order shows an arrival time" 200 '.eta_seconds >= 0'
call POST "/api/orders/$ORDER2/status" '{"status":"DELIVERED"}' "$ASKED"; check "second order delivered" 200 '.status == "DELIVERED"'

echo "== live tracking"
wait "$STREAM_PID"; check "stream ended by itself after DELIVERED" 200 "$([ $? = 0 ] && echo true || echo false)"
SEEN=$(sed -n 's/^event: //p' "$STREAM" | sort -u | tr '\n' ' ')
for e in snapshot status assigned location eta; do
  check "stream sent: $e" 200 "$([[ " $SEEN" == *" $e "* ]] && echo true || echo false)"
done
check "heartbeat kept it open" 200 "$(grep -q '^: heartbeat' "$STREAM" && echo true || echo false)"
check "last status is DELIVERED" 200 "$(grep -A1 '^event: status' "$STREAM" | tail -1 | grep -q '"DELIVERED"' && echo true || echo false)"
rm -f "$STREAM"
call GET "/api/orders/$ORDER2/track" "" "$RIDER"; check "tracking is for the customer" 403 '.error.code == "FORBIDDEN"'

echo "== rate limit"
CODES=$(seq 60 | xargs -P 60 -I{} curl -s -o /dev/null -m 30 -D - -X POST -H "Authorization: Bearer $RIDER2" -H 'Content-Type: application/json' -d "$NEAR" "$BASE/api/riders/$RIDER2_ID/location" | tr -d '\r')
STATUS=200
check "a flood of pings gets 429" 200 "$(grep -q '^HTTP.* 429' <<<"$CODES" && echo true || echo false)"
check "with Retry-After" 200 "$(grep -qi '^retry-after: [0-9]' <<<"$CODES" && echo true || echo false)"
call POST "/api/riders/$RIDER_ID/location" "$NEAR" "$RIDER"; check "other riders are not affected" 204

echo "== safety"
call GET /api/admin/invariants "" "$CUSTOMER"; check "safety report is for admins" 403 '.error.code == "FORBIDDEN"'
if [ -n "${ADMIN:-}" ]; then
  call GET /api/admin/delays "" "$ADMIN"; check "delay report for ops" 200 '(.counts | type) == "object" and .last_24h.orders > 0'
  call GET /api/admin/surge "" "$ADMIN"; check "surge report for ops" 200 '(.cells | type) == "array"'
  call GET /api/admin/invariants "" "$ADMIN"; check "no broken promises in the whole database" 200 '.ok and .checked.orders > 0'
fi

echo; echo "$pass passed, $fail failed"
[ "$fail" -eq 0 ]
