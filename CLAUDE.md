# CLAUDE.md — rules for building realtime-dispatch

Read `ARCHITECTURE.md` before any change. It is the spec. If code and spec disagree, stop and ask.

## Non-negotiables (automated tests depend on these)
- Endpoint paths, JSON field names and the test hooks must match the brief **exactly**:
  - `POST /api/eval/actors` request `{"riders","restaurants","customers","near":{"lat","lng"},"rider_capacity"}` → `{"riders":[{"id","token","capacity"}],"restaurants":[{"id","token"}],"customers":[{"id","token"}]}`. Only enabled when `EVAL_ENABLED=true`.
  - `GET /api/riders/:id/offers` → `{"offers":[{"offer_id","order_id"}]}` (pending only).
  - `POST /api/payments/webhook`, header `X-Signature: t=<unix>,v1=<hex HMAC-SHA256(secret, "<t>.<raw body>")>`, body `{"id","type":"payment.succeeded","data":{"order_id","amount"}}`.
  - Order JSON always includes `id`, `status`, `total`.
  - OpenAPI docs served at `/docs`.
- Dispatch never runs inside an HTTP handler. Handlers only `XADD` to the `dispatch` stream.
- Correctness of assignment and capacity must come from Postgres (conditional UPDATEs, partial unique indexes, CHECK constraint), never from a Redis lock alone.
- Every error response uses `internal/httpx/apierr` → `{"error":{"code","message","details","request_id"}}`.
- Money is integer paise internally; `total` in JSON is rupees; webhook `data.amount` is rupees too.
- Payment auto-accepts: a verified `payment.succeeded` moves `PLACED → ACCEPTED` (actor `system`) in the same tx that sets `PAID`. Same-state status requests return 200 with no writes.
- A duplicate webhook event id returns `200 {"received":true,"duplicate":true}` with no side effects (Stripe / Standard Webhooks practice). Stale timestamp or bad HMAC → 401.

## Concurrency rules
- Lock order in every multi-table tx: **orders → offers → riders**. A tx that starts from an offer reads its `order_id` unlocked, then `SELECT … FROM orders … FOR UPDATE`, then touches the offer.
- `store.WithTx` retries on `40P01` and `40001` (max 3).
- Time comparisons for offers use the DB clock (`now()`) on both sides: accept `expires_at > now()`, expiry `expires_at <= now()`.
- Redis writes and `PUBLISH` happen only after commit.
- Background loops must not query Postgres when idle (Neon free compute); gate them on Redis (`offers:deadlines`, `bg:dirty`).

## Conventions
- Go 1.24, `chi`, `pgx/v5`, `sqlc`, `goose`, `go-redis/v9`, `validator/v10`, `golang-jwt/v5`, `log/slog` (JSON).
- SQL lives in `db/queries/*.sql`; run `sqlc generate` after edits. Migrations are in `db/migrations`, numbered, never edited after commit.
- Every state change goes through `orders.Transition(ctx, tx, id, from, to, actor)`: one conditional UPDATE + `order_events` insert in the same tx; publish to Redis **after** commit.
- Background loops (`dispatch.Worker`, sweepers, reconciler, hub) take a `context.Context` and stop cleanly on cancel.
- Small, readable functions with a comment explaining *why* for every concurrency-sensitive query. The author must be able to explain every line in a walkthrough.
- No secrets in the repo; add new env vars to `.env.example` and `internal/config`.

## Commands
- `docker compose up -d` (postgres:16, redis:7) → `go run ./cmd/server`
- `go test ./...` (unit) · `go test -race -tags=integration ./tests/integration/...` (needs Docker)
- `go run ./cmd/simulator -base http://localhost:8080`
- `./scripts/smoke.sh http://localhost:8080` (and against the live URL after every deploy)
- Postgres: use Neon's **direct** (non-pooled) connection string with pgx.

## Git
- Never add Claude or any AI as co-author: no `Co-Authored-By` lines, no "Generated with" lines in commits or PRs.
- Small commits, conventional prefixes (`feat:`, `fix:`, `test:`, `docs:`). Push at the end of every work session. Work follows `BUILD_PLAN.md` phase by phase.

## Definition of done for any feature
1. Works against the live URL. 2. Has a test (race test for anything touching offers or riders.load). 3. Is in `api/openapi.yaml`. 4. README feature-status table updated.
