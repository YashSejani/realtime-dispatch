# Build plan — phase by phase

**Deadline: Sun 27 Dec, 11:59 PM IST.** Live link must stay up until 31 Jan.

There are no days in this plan. There are **10 phases**. Do them in order, whenever you have time. Each phase:
- ends with the app **working, deployed and committed**, so stopping after any phase still leaves a working submission;
- has a **prompt** to paste into Claude Code, a **done-when** checklist, and the **points** it unlocks;
- is sized for one sitting (≈ 2–5 hours). If a sitting ends mid-phase, commit what works (`wip:` is fine) and push.

After every prompt: **read the diff and make sure you can explain every line.** The walkthrough is 50 % of the score.

---

## Rules that hold for every phase

1. **Commit across the days.** The brief checks "commits across the 5 days". On any day you touch the project, push at least one real commit (even a test or a doc fix). If you know a day will be busy, keep one small task back for it (e.g. a README section, a unit test) so the history still shows that day. Never fake commit dates.
2. **Deploy at the end of every phase from Phase 1 onwards** and run `./scripts/smoke.sh https://<your-app>.onrender.com`. Mandatory items only score if they work on the live link.
3. **Never break the contract.** Paths, JSON field names and test hooks in CLAUDE.md are fixed.
4. **Update as you go:** `api/openapi.yaml`, the README feature-status table, and the README **AI usage log** (one line per phase: what you asked the AI to do, what you changed or rejected by hand).
5. Every phase's prompt starts with: *"Read CLAUDE.md and ARCHITECTURE.md first."* (Claude Code reads CLAUDE.md on its own; the architecture is the spec.)

---

## Priority map (what to protect if time runs short)

| Phase | Unlocks | Points at stake |
|---|---|---|
| 0 Setup | the live link | everything |
| 1 Foundation | M1, docs, eval hook | 10 |
| 2 Orders + payments | M2, M6 | 15 + 10 |
| 3 Locations | M3 | 10 |
| 4 Dispatch | M4 | 20 |
| 5 Race tests + simulator | G1, G2, proof for M4 | part of 20 + 10 |
| 6 Tracking + ETA | M5 | 15 |
| 7 AI support | M7 | 10 |
| 8 Bonus | rate limit, batching, surge | up to +30 |
| 9 Completeness + polish | admin, demo page, hardening | engineering 10 |
| 10 Docs + submit | README, checks | required to submit |

**Minimum safe checkpoint:** Phases 0–4 deployed ≈ 75 points available. Aim to finish Phase 4 by **Wed 23 Dec**, Phase 7 by **Fri 25 Dec**, and keep **Sun 27 Dec** for Phase 10 only.

---

## Phase 0 — Accounts, repo, empty deploy (≈ 1 h)

No code from the AI yet; this is clicking through dashboards.

1. Create a **new public GitHub repo** `realtime-dispatch` (must be created after 21 Dec). Copy `ARCHITECTURE.md`, `CLAUDE.md`, `BUILD_PLAN.md` in. Add `.gitignore` (`.env`, binaries).
2. **Neon:** create a project in `AWS ap-southeast-1 (Singapore)`. Set the compute to the smallest size with autoscaling off. Copy the **direct** (not pooled) connection string. Check the current Free-plan limits page and note them in the README.
3. **Render:** create a **Key Value** instance (free, Singapore) and note its internal URL. Create a **web service** from the repo (Docker, free, Singapore). Only one free web service in the workspace.
4. Render env vars: `DATABASE_URL`, `REDIS_URL`, `JWT_SECRET` (random 32+ bytes), `WEBHOOK_SECRET=whsec_aiopen_r2_test`, `EVAL_ENABLED=true`, `ADMIN_EMAIL`, `ADMIN_PASSWORD`.
5. **Gemini:** get a free API key in Google AI Studio and look up which models the free tier offers; note the strongest one with function calling for `LLM_MODEL`. Don't put the key anywhere in the repo.
6. **cron-job.org:** `GET https://<app>.onrender.com/healthz` every 10 min. Save it **disabled** and turn it on once Phase 1 is live, because repeated failures can get the job switched off.

**Done when:** repo is public with the three docs committed; all accounts exist.
**Commit:** `docs: architecture, rules and build plan`

---

## Phase 1 — Foundation: skeleton, schema, auth, docs, eval hook (M1)

**Prompt:**
> Read CLAUDE.md and ARCHITECTURE.md first. Scaffold the Go module `github.com/<your-username>/realtime-dispatch` with the layout in §12. Add docker-compose (postgres:16, redis:7), `internal/config` from env with `.env.example`, slog JSON logging, and the chi router with the middleware chain in §4 (RequestID, Recoverer, Logger that redacts `?token=`, CORS, 1 MB body limit), and HTTP server timeouts from §13. Build `internal/httpx/apierr` with the error format and every code in §4, and validator integration that returns `VALIDATION_FAILED` with per-field details and `MALFORMED_JSON` for bad JSON. Write one goose migration with **every** table, column, CHECK constraint and index in §3 (including users, menu_items, per-status timestamps), and set up sqlc and `store.WithTx` with retry on 40P01/40001. Implement auth from §4: register (customer), login, `/api/me`, JWT issue/verify, `RequireRole`, admin seeded from env on boot. Implement `POST /api/eval/actors` behind `EVAL_ENABLED` exactly as §11 says (validation, one tx, menus, riders online in Redis, 404 when disabled). Add `/healthz` (no DB) and `/readyz` (DB + Redis). Serve Scalar UI at `/docs` for an embedded `api/openapi.yaml` that documents everything built so far. Add a multi-stage distroless Dockerfile, `render.yaml`, a Makefile, and `scripts/smoke.sh BASE_URL` that checks healthz, eval actors, login and the 401 error body. Unit-test JWT, the error format and the validator.

**Done when (on the live URL):**
- [ ] `/docs` renders; `/healthz` 200; `/readyz` 200.
- [ ] `POST /api/eval/actors` returns exactly the brief's shape; with `EVAL_ENABLED=false` it's 404.
- [ ] admin login works; a bad token gets the standard 401 body; a bad body gets `VALIDATION_FAILED` with field details.
- [ ] `smoke.sh` passes against live.

**Commits:** `feat: project skeleton and config` · `feat: schema and migrations` · `feat: auth, roles and error format` · `feat: eval actors hook and docs` · `chore: docker and render deploy`

---

## Phase 2 — Orders, state machine, idempotency, payments (M2, M6)

**Prompt:**
> Read CLAUDE.md and ARCHITECTURE.md first. Implement §5: `POST /api/orders` with the required Idempotency-Key using one `INSERT … ON CONFLICT (customer_id, idempotency_key) DO NOTHING RETURNING`, request hash, `422 IDEMPOTENCY_KEY_REUSED`, replay with `Idempotent-Replayed: true`; the lenient request body with server-computed totals, menu prices, free-form price bounds, default drop point and the 15 km check. `GET /api/orders/:id` and `GET /api/orders` with role/ownership checks (404 for other people's orders), `GET /api/restaurants`. `POST /api/orders/:id/status` with a data-driven transition table, `orders.Transition` (one conditional UPDATE + order_events + per-status timestamp in one tx, publish after commit), same-state requests returning 200 with no writes, `PAYMENT_PENDING` for an unpaid accept, and every side effect in the §5 table that doesn't need dispatch yet (cancellation → REFUND_PENDING when paid). Then implement §9 exactly: raw body, multiple v1 values, 300 s tolerance, constant-time compare, 404 for unknown order, `payment_events` dedupe in the same tx, amount in rupees, AMOUNT_MISMATCH leaves the order payable, auto-accept PLACED→ACCEPTED with actor system, duplicate → 409 `DUPLICATE_EVENT` with no side effects. Tests: table-driven unit tests for every legal, illegal and same-state transition per role; signature tests (valid, forged, stale, future, malformed, multiple v1); integration tests for 20 concurrent creates with one key → 1 order, and the same webhook 10× concurrently → paid once. Extend smoke.sh with: create order, signed webhook → ACCEPTED, forged webhook → 401, replay → duplicate and order unchanged, illegal transition → 409. Update openapi.yaml.

**Done when (on the live URL):**
- [ ] Same Idempotency-Key twice → same order id; different body → 422.
- [ ] Order JSON always has `id`, `status`, `total` (rupees).
- [ ] Signed webhook → order `ACCEPTED`, `payment_status: PAID`; forged → 401; stale `t` → 401; replay → 409 `DUPLICATE_EVENT` and nothing changes.
- [ ] Restaurant: ACCEPTED on unpaid order → 409 `PAYMENT_PENDING`; READY works after payment; `PLACED → READY` → 409.
- [ ] smoke.sh passes against live.

**Commits:** `feat: order creation with idempotency keys` · `feat: order state machine` · `feat: signed payment webhook with auto-accept` · `test: transitions, signatures, idempotency races`

---

## Phase 3 — Rider locations and online/offline (M3)

**Prompt:**
> Read CLAUDE.md and ARCHITECTURE.md first. Implement §6: `POST /api/riders/:id/location` (rider self only, validated ranges, 204) as one pipelined Redis call (GEOADD, ZADD, HSET with speed EWMA, SMEMBERS), writing Postgres `ONLINE` only when ZADD reports a new member. Implement the offline loop every 5 s with the conditional Lua removal and the `last_seen_at`-guarded batch UPDATE. On boot, rebuild `rider:{id}:orders` and `order:{id}:route` from Postgres. Leave the second (publish) pipeline as a no-op hook for Phase 6. Every background loop takes a context and stops cleanly; none queries Postgres while idle. Tests: unit test for the EWMA; integration test that a rider silent for 60 s (use an injectable clock or a short threshold in tests) is removed from GEO and marked OFFLINE, and that the next ping brings them back ONLINE in Postgres. Extend smoke.sh with a ping. Update openapi.yaml.

**Done when (on the live URL):**
- [ ] Pings return 204; another rider's token → 403; bad lat → 400.
- [ ] A rider who stops pinging for 60 s disappears from `riders:geo` and is `OFFLINE` in Postgres; one ping brings them back.
- [ ] Neon dashboard shows the compute going idle when nobody is using the app.

**Commits:** `feat: rider location ingest` · `feat: rider online/offline detection` · `test: offline detection`

---

## Phase 4 — Dispatch: worker, offers, accept, expiry, reconciler (M4) — the 20-point item

**Prompt:**
> Read CLAUDE.md and ARCHITECTURE.md first. Implement §7 exactly. On →READY, `XADD dispatch` after commit (MAXLEN ~10000). A pool of `DISPATCH_WORKERS` goroutines on consumer group `dispatchers` with XAUTOCLAIM for messages idle > 30 s and the optional Redis job lock. Rider selection: GEOSEARCH COUNT 50 with 3/5/8 km radius steps, one Postgres filter query (ONLINE, load < capacity, 3-minute cooldown per order), lastseen re-check, then the reservation transaction exactly as shown (lock order FOR UPDATE first, conditional rider UPDATE, offer INSERT, unique violation → stop). No rider → dispatch_attempts, delay_reason, `dispatch:delayed` backoff and a loop that moves due jobs back. `GET /api/riders/:id/offers` (pending only, brief's shape plus expires_at/pickup/drop). Accept exactly as shown (offer read, order FOR UPDATE, conditional offer update, conditional order update, event; 404/409/410 mapping; after commit ZREM, SADD, HSET route, publish). Reject endpoint. Expiry loop every 1 s with the `expires_at <= now()` condition, load decrement, event, re-enqueue. Reconciler (Redis-gated by `bg:dirty`). Load decrement and Redis cleanup on DELIVERED and every CANCELLED case in §5. PICKED_UP/DELIVERED only by the assigned rider. Comment every concurrency-sensitive query with why it is safe. Extend smoke.sh with the full happy path: eval actors → order → webhook → READY → poll offers → accept → PICKED_UP → DELIVERED, plus accept-after-expiry → 410. Update openapi.yaml.

**Done when (on the live URL):**
- [ ] An order marked READY shows up in the nearest rider's offers within ~1 s.
- [ ] Accept → order has `rider_id`; a second rider can never get it.
- [ ] Ignore an offer for 30 s → it disappears and goes to the next rider; accepting the old one → 410.
- [ ] A rider with capacity 2 never holds more than 2 offers + orders.
- [ ] DELIVERED frees the rider's slot.

**Commits:** `feat: dispatch queue and worker pool` · `feat: rider selection and offer reservation` · `feat: offer accept and reject` · `feat: offer expiry and reconciler`

---

## Phase 5 — Race tests, simulator, CI (G1, G2)

**Prompt:**
> Read CLAUDE.md and ARCHITECTURE.md first. Write integration tests with testcontainers-go for every G1 case in §14 (50 concurrent accepts of one offer; 2 workers on one order; capacity 2 with 10 concurrent reservations; accept racing expiry at the deadline; cancel racing accept), each followed by the invariant SQL checks, run with `-race`. Then write `cmd/simulator` per §14: create actors via the eval hook, 100 riders that move toward their targets and ping every 5 s, 300 orders paid through signed webhooks over 2 minutes, restaurants mark READY, riders poll offers and accept (10 % after 35 s, 5 % reject), then pick up and deliver; print the invariant report (it may query the API only, not the DB, so it works against the live URL — add an admin-only `GET /api/admin/invariants` endpoint that runs the invariant SQL) and assignment latency p50/p95. Add GitHub Actions CI: vet, unit tests, race integration tests.

Then **run the simulator against the live URL** and fix whatever it finds. Paste its report into the README.

**Done when:**
- [ ] `go test -race -tags=integration ./tests/integration/...` green locally and in CI.
- [ ] Simulator on live: 0 double assignments, 0 riders over capacity, every order assigned or explained.

**Commits:** `test: dispatch race tests` · `feat: load simulator` · `ci: github actions` · `fix: <whatever the simulator found>`

---

## Phase 6 — Live tracking and ETA (M5)

**Prompt:**
> Read CLAUDE.md and ARCHITECTURE.md first. Implement §8: the SSE hub (one PSUBSCRIBE order:* per instance, mutex-guarded map, buffered per-client channels, slow clients dropped), `GET /api/orders/:id/track` (owner/admin, header or `?token=`), snapshot on connect, `status`/`assigned`/`location`/`eta` events with unix-ms ids, 15 s heartbeats, close after DELIVERED/CANCELLED, SSE headers and the per-request write-deadline reset. Fill in the second ping pipeline from §6: for each active order read `order:{id}:route`, compute the ETA, publish `location` and `eta`. ETA module exactly as §8 (haversine × 1.3, EWMA speed clamp, max(travel, prep), handover, smoothing) with unit tests. Add `eta_seconds` to the order JSON. Integration test: subscribe, move the order through its states and pings, assert the events arrive in order. Extend smoke.sh to check that `/track` streams a snapshot. Update openapi.yaml and add an SSE section to the README with a `curl -N` example.

**Done when (on the live URL):**
- [ ] `curl -N ".../api/orders/<id>/track?token=..."` shows a snapshot, then location + eta every ~5 s while the simulator runs, and status changes as they happen.
- [ ] ETA falls as the rider approaches and is never negative.

**Commits:** `feat: sse hub and tracking endpoint` · `feat: eta module` · `test: tracking events`

---

## Phase 7 — AI support and delay classifier (M7)

**Prompt:**
> Read CLAUDE.md and ARCHITECTURE.md first. Implement §10: the deterministic delay classifier as a pure function with table-driven tests, the 30 s Redis-gated loop that stores `delay_reason`, and `GET /api/admin/delays`. A provider-agnostic `support.LLM` interface with a Gemini implementation (model from `LLM_MODEL`, 8 s timeout, max 4 tool rounds). Tools with the exact names in §10, bound server-side to the authorized order id (no order_id argument). `POST /api/support/ask` with the aliases and the default-to-latest-order rule. Structured final JSON, the grounding check, and the templated fallback (also used when no key is set or the LLM errors). Response shape exactly as §10. Tests with a fake LLM: a model that claims the wrong status is replaced by the template; a model that skips get_order_status is replaced; no key → template. Update openapi.yaml.

**Done when (on the live URL):**
- [ ] "where is my order?" and "why is it late?" return answers that match `GET /api/orders/:id`.
- [ ] With the LLM key removed, the endpoint still answers (`source: "template"`).
- [ ] `/api/admin/delays` shows counts after a simulator run.

**Commits:** `feat: delay classifier` · `feat: grounded ai support with tool calls` · `test: grounding check`

---

## Phase 8 — Bonus: rate limiting, batching, surge (+30)

Do them in this order; each one is independent and worth shipping alone.

**Prompt:**
> Read CLAUDE.md and ARCHITECTURE.md first. Implement the three bonuses in §7. (1) Rate limiting: a Redis token bucket (Lua) per JWT sub or IP with the limits listed, `429 RATE_LIMITED` with Retry-After, webhook and eval exempt, `RATE_LIMIT_ENABLED` switch; test it. (2) Batching: the scoring bonus for riders with a nearby pickup and similar drop bearing while load < capacity; unit-test the scorer; make the simulator report how many riders carried 2 orders on one route. (3) Surge: per geohash-5 demand/supply, wider first radius, oldest-first, surge_multiplier stored on new orders and applied to the delivery fee; unit-test; expose the current surge per cell at `GET /api/admin/surge`. Update openapi.yaml and README.

**Done when:** each bonus is visible on the live link (429 after a burst; simulator shows batched deliveries; admin surge endpoint shows a multiplier during a simulator run).

**Commits:** `feat: rate limiting` · `feat: order batching` · `feat: surge-aware dispatch`

---

## Phase 9 — Completeness and hardening

**Prompt:**
> Read CLAUDE.md and ARCHITECTURE.md first. Finish the remaining API surface in §11: admin onboarding of restaurants and riders, admin reassign (§7), `cmd/seed` with demo logins for every role. Add graceful shutdown per §13. Add a single static demo page at `/demo` (plain HTML + Leaflet from a CDN, no build step) that logs in as a customer, shows an order's live rider marker, status and ETA from the SSE stream. Review every handler for: ownership checks, 404 vs 403, validation messages, no internal errors leaked. Run `go vet`, `staticcheck` and `gitleaks detect`.

**Done when:** every endpoint in §11 exists and is in `/docs`; the demo page shows a moving rider during a simulator run; gitleaks is clean.

**Commits:** `feat: admin onboarding and reassign` · `feat: demo tracking page` · `chore: graceful shutdown and hardening`

---

## Phase 10 — Docs, final checks, submit (keep Sun 27 Dec for this)

- `api/openapi.yaml` matches every endpoint (open `/docs` and try each).
- **README.md:** what it is; live URL; architecture summary + link; setup (`docker compose up -d`, `make run`); `.env.example`; **test logins** (seeded accounts + how to get tokens from `/api/eval/actors`); feature-status table (M1–M7, G1, G2, each bonus: ✅/⚠️ with a note); SSE example; simulator command and its last live report; **AI usage log**.
- ARCHITECTURE.md still matches the code (update §16 if anything changed while building).
- `gitleaks detect` on the full history; check `git log -p | grep -i secret`.
- Live link in an **incognito** window: `/docs`, `/healthz`, smoke.sh, then one last simulator run.
- Check cron-job.org is pinging and Neon/Render usage is well inside the free limits for January.
- Submit with the 3-line summary:

> Go backend for food delivery dispatch: an order state machine with idempotent creation, signed payment webhooks that auto-accept paid orders, Redis GEO rider tracking, a Redis Streams dispatch worker, SSE live tracking with ETA, and grounded AI support. Double assignment and over-capacity are prevented by Postgres conditional updates, partial unique indexes and a CHECK constraint under a fixed lock order, proven by race tests and a 300-order simulator on the live URL. Next: shard locations by city cell, a transactional outbox, and multi-rider offers under surge.

**Commit:** `docs: readme, feature status, ai usage log`

---

## Walkthrough cheat-sheet (the three questions they announced)

1. **How do you prevent double assignment?** Three layers in Postgres. Only one PENDING offer per order (partial unique index), so only one rider is ever being asked. Accept runs in one transaction under the order's row lock: a conditional UPDATE on the offer (`status='PENDING' AND expires_at > now()`) and a conditional UPDATE on the order (`rider_id IS NULL AND status='READY'`). A unique index on ACCEPTED offers is the final guard. Capacity: `riders.load` counts pending offers + active orders, the reservation is `UPDATE … WHERE load < capacity`, and a CHECK constraint makes `load > capacity` impossible. All multi-table transactions lock orders → offers → riders, so there are no deadlocks. There's no Redis lock: Redis only finds candidates and wakes the workers up.
2. **What if a rider accepts after the timeout?** The database clock decides. Accept requires `expires_at > now()`; expiry requires `expires_at <= now()`. Both take the order's row lock first, so they run one after the other and exactly one condition can match: the late accept gets `410 OFFER_EXPIRED`. The expiry frees the rider's slot (`load − 1`) and re-enqueues the order for the next best rider; the one who timed out is skipped for 3 minutes.
3. **How do location writes scale?** One pipelined Redis round trip per ping (GEOADD, ZADD, HSET, SMEMBERS) and no Postgres on the hot path; Postgres sees only online/offline flips, detected from ZADD's return value. 5k riders at one ping per 5 s is ~1k writes/s, easy for one Redis. Next: shard GEO by city or geohash cell across a Redis Cluster, a stateless ingest tier, and a sampled trail into a time-series DB.

Likely follow-ups: why SSE over WebSocket; why a reconciler instead of an outbox; what happens if Redis is wiped; why a duplicate webhook gets 409 (and when 200 would be better); why auto-accept on payment.
