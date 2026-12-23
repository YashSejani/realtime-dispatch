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
call GET /healthz;      check "healthz" 200 '.status == "ok"'
call GET /readyz;       check "readyz: postgres and redis" 200 '.checks == {"postgres":"ok","redis":"ok"}'
call GET /docs;         check "docs page" 200
call GET /openapi.yaml; check "openapi document" 200
call GET /api/nope;     check "unknown path uses the error format" 404 "$ERR"

echo "== eval actors"
call POST /api/eval/actors '{"riders":2,"restaurants":1,"customers":1,"near":{"lat":12.9716,"lng":77.5946},"rider_capacity":2}'
check "exact response shape" 201 '
  (keys == ["customers","restaurants","riders"])
  and (.riders | length == 2 and all(keys == ["capacity","id","token"] and .capacity == 2))
  and (.restaurants | length == 1 and all(keys == ["id","token"]))
  and (.customers | length == 1 and all(keys == ["id","token"]))'
RIDER=$(jq -r '.riders[0].token // empty' <<<"$BODY"); RIDER_ID=$(jq -r '.riders[0].id // empty' <<<"$BODY")
RIDER2_ID=$(jq -r '.riders[1].id // empty' <<<"$BODY")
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
  check "admin login" 200 '.role == "admin"'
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
pay "evt-$KEY" "$ORDER" 271; check "payment accepts the order" 200 '.duplicate == false and .order.status == "ACCEPTED" and .order.payment_status == "PAID"'
call GET "/api/orders/$ORDER" "" "$CUSTOMER"; BEFORE=$(jq -S . <<<"$BODY")
pay "evt-$KEY" "$ORDER" 271; check "replayed webhook" 200 '.duplicate == true'
call GET "/api/orders/$ORDER" "" "$CUSTOMER"
[ "$BEFORE" = "$(jq -S . <<<"$BODY")" ] && SAME=true || SAME=false
check "replay changed nothing" 200 "$SAME"
call POST "/api/orders/$ORDER/status" '{"status":"READY"}' "$KITCHEN"; check "restaurant marks READY" 200 '.status == "READY"'
call GET "/api/orders?status=READY" "" "$CUSTOMER"; check "list my orders" 200 ".orders | map(.id) == [\"$ORDER\"]"

echo "== riders"
HERE='{"lat":12.9716,"lng":77.5946}'
call POST "/api/riders/$RIDER_ID/location" "$HERE" "$RIDER"; check "rider sends location" 204
call POST "/api/riders/$RIDER2_ID/location" "$HERE" "$RIDER"; check "another rider's location" 403 '.error.code == "FORBIDDEN"'
call POST "/api/riders/$RIDER_ID/location" '{"lat":91,"lng":77.5}' "$RIDER"; check "impossible latitude" 400 '.error.details | keys == ["lat"]'

echo; echo "$pass passed, $fail failed"
[ "$fail" -eq 0 ]
