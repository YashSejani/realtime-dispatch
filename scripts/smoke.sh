#!/usr/bin/env bash
# End-to-end checks against a running server.
#   ./scripts/smoke.sh https://realtime-dispatch.onrender.com
# Set ADMIN_EMAIL and ADMIN_PASSWORD to also check the admin login.
set -uo pipefail
BASE="${1:-http://localhost:8080}"; BASE="${BASE%/}"
pass=0; fail=0; STATUS=""; BODY=""

# call METHOD PATH [JSON] [TOKEN] → sets STATUS and BODY
call() {
  local out args=(-sS -m 60 -X "$1" -w $'\n%{http_code}')
  [ -n "${4:-}" ] && args+=(-H "Authorization: Bearer $4")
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

echo; echo "$pass passed, $fail failed"
[ "$fail" -eq 0 ]
