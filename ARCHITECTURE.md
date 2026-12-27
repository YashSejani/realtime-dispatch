# realtime-dispatch — Architecture

Order dispatch and live tracking backend, built for the "Tomato Live" problem statement (Software Engineer Backend, Round 2). One Go binary, clear modules, Postgres as the source of truth, Redis for hot state (locations, queue, timers, pub/sub).

> **Version 2.** Section 16 lists every decision changed in the review of v1 and why.

---

## 1. System overview

```mermaid
flowchart LR
    subgraph Clients
        C[Customer app]
        R[Restaurant app]
        D[Rider app<br/>ping every 5s]
        A[Admin / ops]
        P[Mock payment provider]
        T[Eval tests / simulator]
    end

    subgraph Server["realtime-dispatch (single Go binary on Render)"]
        direction TB
        API["HTTP API (chi)<br/>auth · validation · errors · /docs"]
        LOC["Location ingest<br/>(pipelined Redis writes)"]
        DW["Dispatch workers<br/>(Redis Stream consumer group)"]
        SW["Background loops<br/>offer expiry · rider offline · reconciler · delay classifier"]
        HUB["Realtime gateway<br/>SSE hub"]
        AI["AI support<br/>LLM + tool calls"]
    end

    PG[("Postgres (Neon)<br/>users · orders · offers · riders<br/>payments · events")]
    RD[("Redis (Render Key Value)<br/>GEO · ZSETs · Stream · Pub/Sub")]
    LLM[[LLM API<br/>Gemini free tier]]

    C & R & A & T --> API
    D --> LOC
    P -- signed webhook --> API
    API --> PG
    API -- XADD dispatch job --> RD
    LOC --> RD
    DW -- XREADGROUP --> RD
    DW -- reserve rider + create offer (tx) --> PG
    SW --> RD & PG
    RD -- PUBLISH order:{id} --> HUB
    HUB -- SSE events --> C
    AI --> PG & RD
    AI <--> LLM
```

**Why one binary:** the brief allows "one deployable with clear modules". Each module is a package with its own interface and can be split into its own service later with `ROLE=api|worker|all`. Dispatch never runs inside an HTTP request: the request only `XADD`s a job, and a worker goroutine consumes it.

| Module | Package | Responsibility |
|---|---|---|
| Auth | `internal/auth` | users, login, JWT issue/verify, `RequireRole` |
| Order API | `internal/orders` | create, read, list, state machine, idempotency |
| Location ingest | `internal/riders` | pings → Redis GEO, online/offline |
| Dispatch | `internal/dispatch` | queue consumer, rider selection, offers, timeouts, reconciler |
| Realtime gateway | `internal/tracking` | SSE hub, ETA computation |
| Payments | `internal/payments` | webhook signature, idempotent processing, auto-accept |
| AI support | `internal/support` | LLM tool calling, grounding, delay classifier |
| Admin | `internal/admin` | create restaurants/riders, delays report, reassign |
| Eval hooks | `internal/eval` | `/api/eval/actors` (behind `EVAL_ENABLED`) |

---

## 2. Tech stack

| Concern | Choice | Reason |
|---|---|---|
| Language | Go 1.26 | goroutines fit workers + SSE; one static binary |
| Router | `chi` | stdlib-compatible, middleware |
| DB access | `pgx/v5` + `sqlc` | typed queries, explicit SQL for locking |
| Migrations | `goose` (embedded) | run on boot |
| Redis | `go-redis/v9` | GEO, Streams, Pub/Sub, pipelines, Lua |
| Validation | `go-playground/validator/v10` | struct tags → one error format |
| JWT | `golang-jwt/jwt/v5` (HS256) | role claim |
| Passwords | `golang.org/x/crypto/bcrypt` | login for seeded and registered users |
| Docs | hand-written `api/openapi.yaml`, embedded; Scalar UI at `/docs` | |
| LLM | Gemini API (free tier) behind a `support.LLM` interface | free and supports function calling; swap provider by env |
| Tests | `testing` + `testcontainers-go` (Postgres+Redis) | real race tests |
| Deploy | Docker → Render free web service; Neon Postgres; Render Key Value | free until 31 Jan (see §13) |

> **Why not Vercel:** serverless functions are short-lived, so there's no place for a queue consumer or the 30 s offer timer, SSE is cut off by function time limits, and WebSockets aren't supported. We'd lose M4 and M5.

---

## 3. Data model (Postgres)

```mermaid
erDiagram
    users ||--o| customers : "is a"
    users ||--o| restaurants : "is a"
    users ||--o| riders : "is a"
    customers ||--o{ orders : places
    restaurants ||--o{ orders : prepares
    restaurants ||--o{ menu_items : sells
    riders ||--o{ offers : receives
    orders ||--o{ offers : "offered via"
    orders ||--o{ order_events : "audit trail"
    orders ||--o{ payment_events : "paid by"
    riders |o--o{ orders : delivers

    users {
        uuid id PK
        text email UK "NULL for eval actors"
        text password_hash "NULL for eval actors"
        text role "customer|restaurant|rider|admin"
        timestamptz created_at
    }
    customers {
        uuid id PK "= users.id"
        text name
        float lat
        float lng
    }
    restaurants {
        uuid id PK "= users.id"
        text name
        float lat
        float lng
        int avg_prep_secs
    }
    menu_items {
        uuid id PK
        uuid restaurant_id FK
        text name
        bigint price_paise
        bool available
    }
    riders {
        uuid id PK "= users.id"
        text name
        int capacity
        int load
        text status "ONLINE|OFFLINE"
        timestamptz last_seen_at
    }
    orders {
        uuid id PK
        uuid customer_id FK
        uuid restaurant_id FK
        uuid rider_id FK "NULL until accepted"
        text status "PLACED..DELIVERED|CANCELLED"
        text payment_status "PENDING|PAID|REFUND_PENDING"
        bigint items_paise
        bigint delivery_fee_paise
        bigint total_paise
        numeric surge_multiplier
        jsonb items
        float drop_lat
        float drop_lng
        text idempotency_key
        text request_hash
        text delay_reason
        int dispatch_attempts
        timestamptz dispatch_from "search restarted at, else NULL"
        timestamptz created_at
        timestamptz paid_at
        timestamptz accepted_at
        timestamptz ready_at
        timestamptz assigned_at
        timestamptz picked_up_at
        timestamptz delivered_at
        timestamptz cancelled_at
        timestamptz updated_at
    }
    offers {
        uuid id PK
        uuid order_id FK
        uuid rider_id FK
        text status "PENDING|ACCEPTED|EXPIRED|REJECTED|CANCELLED|RELEASED"
        timestamptz created_at
        timestamptz expires_at
        timestamptz responded_at
    }
    order_events {
        bigserial id PK
        uuid order_id FK
        text type "STATUS|RIDER_ASSIGNED|OFFER_EXPIRED|PAYMENT|..."
        text from_status
        text to_status
        text actor_role "customer|restaurant|rider|admin|system"
        uuid actor_id
        jsonb meta
        timestamptz at
    }
    payment_events {
        text event_id PK
        uuid order_id FK
        text type
        bigint amount_paise
        text outcome "APPLIED|AMOUNT_MISMATCH|ORDER_CANCELLED|IGNORED"
        timestamptz received_at
    }
```

`customers`, `restaurants` and `riders` share their id with `users`, so a JWT's `sub` is both the user id and the actor id. Per-status timestamps (`accepted_at`, `ready_at`, ...) are set by `orders.Transition`; the delay classifier and ETA read them directly instead of scanning `order_events`.

### Constraints that enforce correctness (the database is the last line of defense)

```sql
-- a rider can never hold more than capacity (pending offers + active orders)
ALTER TABLE riders ADD CONSTRAINT load_within_capacity CHECK (load >= 0 AND load <= capacity);
ALTER TABLE riders ADD CONSTRAINT capacity_positive  CHECK (capacity BETWEEN 1 AND 5);

-- closed sets of values
ALTER TABLE orders ADD CONSTRAINT status_valid CHECK (status IN ('PLACED','ACCEPTED','READY','PICKED_UP','DELIVERED','CANCELLED'));
ALTER TABLE orders ADD CONSTRAINT pay_valid    CHECK (payment_status IN ('PENDING','PAID','REFUND_PENDING'));
ALTER TABLE orders ADD CONSTRAINT money_valid  CHECK (total_paise > 0 AND total_paise = items_paise + delivery_fee_paise);
-- a rider is set exactly when the order is in a rider-owned state (or delivered/cancelled after one)
ALTER TABLE orders ADD CONSTRAINT rider_when_picked CHECK (status NOT IN ('PICKED_UP','DELIVERED') OR rider_id IS NOT NULL);

-- at most ONE live offer per order at any moment
CREATE UNIQUE INDEX one_pending_offer_per_order  ON offers(order_id) WHERE status = 'PENDING';
-- at most ONE accepted offer per order → no double assignment
CREATE UNIQUE INDEX one_accepted_offer_per_order ON offers(order_id) WHERE status = 'ACCEPTED';

-- idempotent order creation (kept forever: no expiry, so no "key reused after cleanup" edge case)
CREATE UNIQUE INDEX orders_idem ON orders(customer_id, idempotency_key);

-- read paths
CREATE INDEX offers_pending_by_rider ON offers(rider_id) WHERE status = 'PENDING';   -- GET /riders/:id/offers
CREATE INDEX offers_by_order        ON offers(order_id, created_at);                -- exclusion list in dispatch
CREATE INDEX offers_pending_expiry  ON offers(expires_at) WHERE status = 'PENDING'; -- deadline rebuild
CREATE INDEX orders_ready_unassigned ON orders(ready_at) WHERE status = 'READY' AND rider_id IS NULL; -- reconciler
CREATE INDEX orders_active ON orders(status) WHERE status NOT IN ('DELIVERED','CANCELLED');          -- classifier
CREATE INDEX order_events_by_order ON order_events(order_id, id);
```

Money is stored as integer paise; the API returns `total` in rupees as a JSON number (`total_paise / 100`).

### Lock ordering (prevents deadlocks)

Every transaction that touches more than one of these tables locks rows in the same order: **orders → offers → riders**. A transaction that starts from an offer id first reads the offer's `order_id` without a lock, then takes `SELECT … FROM orders WHERE id = $1 FOR UPDATE`, and only then updates the offer. With one global order, two transactions can never wait on each other in a cycle. As a safety net, `store.WithTx` retries a transaction up to 3 times on `40P01` (deadlock) and `40001` (serialization failure).

### Redis keys (hot, rebuildable state)

| Key | Type | Purpose | Rebuild on restart |
|---|---|---|---|
| `riders:geo` | GEO | positions of online riders | from next pings (≤5 s) |
| `riders:lastseen` | ZSET (score = unix ms) | online/offline detection | from next pings |
| `rider:{id}:loc` | HASH lat,lng,speed,heading,ts | ETA input, speed EWMA | from next pings |
| `rider:{id}:orders` | SET | which order channels a ping fans out to | from `orders` where rider_id = id and status in (READY, PICKED_UP) |
| `order:{id}:route` | HASH pickup lat/lng, drop lat/lng, status, ready_at | lets a ping compute ETA without touching Postgres | from `orders` on the same query |
| `dispatch` | STREAM (`MAXLEN ~ 10000`), group `dispatchers` | dispatch jobs | reconciler re-enqueues READY unassigned orders |
| `dispatch:delayed` | ZSET (score = due ms) | backoff when no rider is free | reconciler covers it |
| `offers:deadlines` | ZSET (score = expires ms) | 30 s timers | from `offers` where status = PENDING |
| `order:{id}` | Pub/Sub channel | tracking events | n/a |
| `bg:alive` | STRING | set once Redis was filled from Postgres; if it's missing, Redis was wiped and is rebuilt | n/a |
| `bg:dirty` | STRING | "something changed" flag that wakes the Postgres-reading loops (§13) | n/a |
| `dispatch:ready` | ZSET (score = ready ms) | lets waiting orders be retried oldest first | with `dispatch:delayed` |
| `surge:cells` | HASH cell → JSON, 60 s | surge multipliers | every 10 s |
| `rl:{kind}:{sub or address}` | HASH tokens, at | rate limit | n/a |

Redis can be wiped without losing correctness: every Redis structure can be rebuilt from Postgres or from the next pings. This is why the free Render Key Value instance (no persistence) is acceptable.

---

## 4. Auth, validation, errors (M1)

- **Users and login.** `POST /api/auth/login {email, password}` → `{token, role, id}`. `POST /api/auth/register {email, password, name, lat, lng}` creates a **customer**. Restaurants and riders are created by an admin (`POST /api/admin/restaurants`, `POST /api/admin/riders`), which also returns their login. The first admin is seeded on boot from `ADMIN_EMAIL` / `ADMIN_PASSWORD` (env only, never in the repo). `make seed` (or `go run ./cmd/seed`) creates demo logins for the README.
- **JWT HS256**, claims `{sub, role, exp}`, 24 h. `role ∈ customer | restaurant | rider | admin`. `sub` is the actor id, so a rider token's `sub` equals the rider id.
- Middleware: `RequestID → Logger (redacts ?token=) → Recoverer → CORS → BodyLimit(1 MB) → RateLimit → Auth(optional) → handler`. Per route: `RequireRole(...)` plus an ownership check (customer owns the order, rider is `:id`, restaurant owns the order).
- For SSE, `EventSource` can't set headers, so `/track` also accepts `?token=`.
- **Lenient input, strict validation.** Status values are case-insensitive (`"ready"` → `READY`). Unknown JSON fields are ignored. Types, ranges and required fields are strict.
- Every error has the same shape:

```json
{ "error": { "code": "INVALID_TRANSITION", "message": "cannot move order from PLACED to READY", "details": {"from":"PLACED","to":"READY"}, "request_id": "01JF..." } }
```

| HTTP | code examples |
|---|---|
| 400 | `VALIDATION_FAILED` (details = field → reason), `MALFORMED_JSON`, `IDEMPOTENCY_KEY_REQUIRED`, `BAD_SIGNATURE_HEADER` |
| 401 | `UNAUTHENTICATED`, `INVALID_CREDENTIALS`, `INVALID_SIGNATURE`, `STALE_SIGNATURE` |
| 403 | `FORBIDDEN` |
| 404 | `NOT_FOUND` (also for another user's order, so ids can't be probed) |
| 405 | `METHOD_NOT_ALLOWED` |
| 409 | `INVALID_TRANSITION`, `PAYMENT_PENDING`, `ALREADY_ASSIGNED`, `OFFER_NOT_PENDING`, `EMAIL_TAKEN`, `DUPLICATE_EVENT` |
| 410 | `OFFER_EXPIRED` |
| 413 | `BODY_TOO_LARGE` |
| 422 | `IDEMPOTENCY_KEY_REUSED` (same key, different body), `AMOUNT_MISMATCH` |
| 429 | `RATE_LIMITED` (with `Retry-After`) |
| 500 | `INTERNAL` (no internals leaked; the request id links to the log line) |
| 503 | `NOT_READY` (`/readyz` only; details name the failing dependency) |

---

## 5. Order state machine and idempotency (M2)

```mermaid
stateDiagram-v2
    [*] --> PLACED : POST /api/orders
    PLACED --> ACCEPTED : system, on payment.succeeded (auto-accept)
    ACCEPTED --> READY : restaurant → enqueue dispatch
    READY --> PICKED_UP : assigned rider
    PICKED_UP --> DELIVERED : assigned rider
    PLACED --> CANCELLED : customer / restaurant / admin
    ACCEPTED --> CANCELLED : restaurant / admin
    READY --> CANCELLED : admin (releases rider + offer)
    PICKED_UP --> CANCELLED : admin only
    DELIVERED --> [*]
    CANCELLED --> [*]
```

**Payment gating (M6 "only accept the order after payment succeeds").** An order is created `PLACED` with `payment_status = PENDING`. A verified `payment.succeeded` webhook sets `PAID` and, in the **same transaction**, moves the order `PLACED → ACCEPTED` with actor `system`. Nothing else can move an unpaid order forward:

- A restaurant sending `ACCEPTED` for an unpaid `PLACED` order gets `409 PAYMENT_PENDING`.
- A restaurant sending `ACCEPTED` for an order that is already `ACCEPTED` gets `200` with the order (idempotent no-op, see below).
- `READY`, `PICKED_UP` and `DELIVERED` are only reachable from `ACCEPTED`, which only payment can reach.

**Same-state requests are idempotent.** If the order is already in the requested status and the caller is allowed to make that transition, the API returns `200` with the order and writes nothing. This makes client retries safe and makes "restaurant accepts after auto-accept" work. A *different* illegal target (`PLACED → READY`, `DELIVERED → PLACED`, ...) is always `409 INVALID_TRANSITION`.

**403 or 409?** If the caller's role can never set the requested status (a customer asking for `READY`), it's `403 FORBIDDEN`. If the role can, but not from the current status (a customer cancelling an accepted order), it's `409 INVALID_TRANSITION`.

The transition table lives in code as data, `map[from]map[to][]Role`, and every transition runs as **one conditional UPDATE** through `orders.Transition(ctx, tx, id, from, to, actor)`:

```sql
UPDATE orders SET status = $to, <to>_at = now(), updated_at = now()
WHERE id = $id AND status = $from          -- optimistic guard: concurrent transitions can't both win
RETURNING *;
```

0 rows means `409 INVALID_TRANSITION` (the handler re-reads the order to report the real `from`). Every successful transition also inserts into `order_events` in the same transaction, and **after commit** publishes `status` to `order:{id}`. Side effects:

| Transition | Side effect (same tx unless noted) |
|---|---|
| PLACED → ACCEPTED | `paid_at`, `accepted_at` set (done by the webhook) |
| → READY | after commit: `XADD dispatch {order_id}` |
| → PICKED_UP | after commit: `HSET order:{id}:route status PICKED_UP` (ETA switches phase) |
| → DELIVERED | `riders.load -= 1`; after commit `SREM rider:{id}:orders`, `DEL order:{id}:route` |
| → CANCELLED with pending offer | offer → CANCELLED, `riders.load -= 1` |
| → CANCELLED with rider assigned | `riders.load -= 1`; after commit `SREM`, `DEL route` |
| → CANCELLED when `payment_status = PAID` | `payment_status = REFUND_PENDING` (shown to ops; refunds are out of scope) |

**Idempotent creation** (`Idempotency-Key` header is required, 1–255 chars, otherwise `400 IDEMPOTENCY_KEY_REQUIRED`):

1. Validate the body and compute `request_hash = sha256(canonical JSON of the validated request)`.
2. One statement does the claim and the insert:
   ```sql
   INSERT INTO orders (..., idempotency_key, request_hash) VALUES (...)
   ON CONFLICT (customer_id, idempotency_key) DO NOTHING
   RETURNING *;
   ```
   - A row came back: this request created the order → `201`.
   - No row: the key exists. If another request with the same key is still in flight, Postgres makes this insert **wait** on the unique index until that transaction commits or rolls back, so there's never a "half-created" state to see. Then `SELECT` the existing order:
     - `request_hash` differs → `422 IDEMPOTENCY_KEY_REUSED`
     - same hash → `201` with the current order and header `Idempotent-Replayed: true`
3. Keys are scoped per customer and kept for the life of the order. There's no cleanup job, so a reused key can never slip past the unique index.

### Order request body

The brief doesn't fix the body of `POST /api/orders`, so the API accepts the reasonable shapes and computes the total itself:

```json
{
  "restaurant_id": "uuid",                       // required
  "items": [                                     // optional; default: one "Meal" at ₹250 (an empty list is an error)
    {"menu_item_id": "uuid", "qty": 2},          // price comes from the menu (normal clients)
    {"name": "Paneer roll", "qty": 1, "price": 120}  // free-form price in rupees, 1–5000 (eval/mock catalog)
  ],
  "drop": {"lat": 12.97, "lng": 77.59}           // optional; default: the customer's saved location
}
```

- `qty` 1–20 (default 1), at most 20 lines. A free-form item without a price costs ₹250. The client never sends a total; `items_paise` is computed server-side.
- `delivery_fee_paise = ₹30 base × surge_multiplier` (§7 bonus). `total = items + delivery fee`.
- The drop point must be within 15 km of the restaurant (`400 VALIDATION_FAILED`, field `drop`).

---

## 6. Rider locations (M3)

`POST /api/riders/:id/location {lat, lng, heading?, speed?}`, rider token only, `:id == sub`. Returns `204`.

One **pipelined** Redis round-trip, with no Postgres on the hot path:

```
HMGET    rider:{id}:loc lat lng ts speed   (the previous ping, for the speed)
ZADD     riders:lastseen now_ms {id}       → returns 1 only if the rider was NOT online
GEOADD   riders:geo lng lat {id}
HSET     rider:{id}:loc lat lng ts heading, EXPIRE 1 h
SMEMBERS rider:{id}:orders
```

`ZADD` comes before `GEOADD` on purpose: if the offline sweep runs between the two, it already sees the fresh time and leaves the rider alone.

Then, only if the rider has active orders, a second step: save the speed (an EWMA of the speed the phone measured, or of distance/time between pings), and for each order read `order:{oid}:route`, compute the ETA in Go and `PUBLISH order:{oid}` a `location` and an `eta` event (Phase 6). Only the ETA uses the speed, so riders without orders cost exactly one round trip.

- **Coming back online.** `ZADD` returns the number of *new* members. If it returns 1, the rider was offline, and only then do we write Postgres: `UPDATE riders SET status='ONLINE', last_seen_at=<ping time> WHERE id=$1`. So Postgres sees one write per online/offline flip, not one per ping. If that write fails, the rider is taken out of Redis again, so the next ping retries it. (v1 bug: pings never wrote Postgres, so a rider swept offline stayed `OFFLINE` in Postgres forever and could never be reserved again.)
- **Offline detection.** A loop runs every 5 s. A small Lua script finds riders in `riders:lastseen` with score `< now − 60 s` and removes them from `riders:lastseen` and `riders:geo`. Redis runs a script without interruption, so no ping can land between the read and the removal. It returns each removed id **with the time of its last ping**, then one batch UPDATE sets `OFFLINE` where Postgres' `last_seen_at` isn't newer than that time. So a rider who came back in the meantime stays `ONLINE`. Both times come from the app's pings, so a clock difference between the app and the database can't matter. If the UPDATE fails, the riders are kept in memory and retried on the next sweep.
- **On boot** (`Rebuild`): riders that only one side thinks are online are set offline, and their next ping brings them back; `rider:{id}:orders` and `order:{id}:route` are rebuilt from Postgres.
- **Belt and braces:** dispatch also re-checks `lastseen` for each candidate, so a rider who went silent 61 s ago but hasn't been swept yet is skipped.
- **Validation:** lat ∈ [−85, 85] (the limit of Redis GEO), lng ∈ [−180, 180], speed 0–150 km/h. Out-of-range pings are 400, not stored.
- Pings are idempotent overwrites, so dropped or duplicate pings are harmless.

**How location writes scale (walkthrough question):**
- 5 000 active riders at one ping per 5 s is ~1 000 writes/s. One pipelined round trip per ping is trivial for a single Redis instance, which handles over 100k ops/s. Postgres sees only online/offline flips.
- Next steps: shard `riders:geo` by city or geohash cell (`riders:geo:{cell}`) across a Redis Cluster; put a stateless ingest tier in front that accepts the ping and does a fire-and-forget pipeline; move a sampled location trail to a time-series store (Timescale/ClickHouse) through a buffered channel.

---

## 7. Dispatch (M4)

### Flow

```mermaid
sequenceDiagram
    participant Rest as Restaurant
    participant API
    participant PG as Postgres
    participant RQ as Redis (stream/geo/zset)
    participant W as Dispatch worker
    participant Rider

    Rest->>API: POST /orders/:id/status {READY}
    API->>PG: UPDATE status READY (conditional)
    API->>RQ: XADD dispatch {order_id} (after commit)
    W->>RQ: XREADGROUP dispatchers
    W->>PG: load order (still READY, unassigned, no pending offer?)
    W->>RQ: GEOSEARCH riders:geo ... COUNT 500
    W->>PG: one query: which candidates are ONLINE with free capacity
    loop candidates (best score first)
        W->>PG: TX: lock order, reserve rider slot, INSERT offer(expires = now()+30s)
        alt reserved
            W->>RQ: ZADD offers:deadlines, PUBLISH (offer visible via GET /riders/:id/offers)
        end
    end
    W->>RQ: XACK
    Rider->>API: POST /riders/:id/offers/:offerId/accept
    API->>PG: TX: lock order, conditional accept (see below)
    API->>RQ: SADD rider:{id}:orders, HSET order:{id}:route, PUBLISH assigned
```

One reader goroutine (`XREADGROUP BLOCK 2s COUNT 10`) hands jobs to a pool of `DISPATCH_WORKERS` (default 8) goroutines, so waiting for work takes one Redis connection and not one per worker.

### Rider selection

1. `GEOSEARCH riders:geo FROMLONLAT <restaurant> BYRADIUS r km ASC COUNT 500`, widening from 3 to 5 to 8 km within the same job until a rider is free, so no order waits just because its rider is 4 km away.
2. Filter in **one** query that keeps distance order:
   ```sql
   SELECT id, capacity, load FROM riders
    WHERE id = ANY($candidates) AND status = 'ONLINE' AND load < capacity
      AND id NOT IN (SELECT rider_id FROM offers
                      WHERE order_id = $order AND created_at > now() - interval '3 minutes');
   ```
   Riders who timed out on this order are skipped for 3 minutes, not forever. (v1 excluded them forever, so with a small rider pool an order could starve once every nearby rider had timed out once.) Also drop riders stale in `lastseen`. The capacity check here is advisory; the reservation re-checks it.
3. Score = `distance_km − batching_bonus` (bonus, below). Try candidates best-first until a reservation succeeds.
4. If nobody is available: in Postgres `dispatch_attempts += 1, delay_reason = 'NO_RIDER_AVAILABLE'`; `ZADD dispatch:delayed` after 5 s, then every 10 s. The delayed loop moves due jobs back into the stream, but only while at least one rider is online: without riders a retry can't succeed, and it would keep Neon awake for nothing.
5. After 15 minutes as `READY` we stop looking. The order stays `READY` with `NO_RIDER_AVAILABLE` for ops to handle. Otherwise a forgotten order would take a slot from the next rider who comes online, hours later.

### Reservation: "never more than capacity"

A rider's `load` counts **pending offers + active orders**. A rider holding an offer has that slot reserved, so two concurrent dispatchers can't both fill the rider's last slot.

```sql
BEGIN;
-- lock the order first (lock order: orders → offers → riders) and re-check it's still dispatchable;
-- this also serializes against an admin cancelling the order right now
SELECT 1 FROM orders WHERE id = $order AND status = 'READY' AND rider_id IS NULL FOR UPDATE;   -- 0 rows → ACK job, stop
UPDATE riders SET load = load + 1
 WHERE id = $rider AND status = 'ONLINE' AND load < capacity;      -- 0 rows → ROLLBACK, try next candidate
INSERT INTO offers (id, order_id, rider_id, status, created_at, expires_at)
 VALUES ($id, $order, $rider, 'PENDING', now(), now() + interval '30 seconds');
 -- unique violation on one_pending_offer_per_order → another worker already offered it → ROLLBACK, stop
COMMIT;
```

The row lock on `riders` serializes concurrent reservations for the same rider, and under READ COMMITTED the second `UPDATE` re-evaluates `load < capacity` after the first commits. The `CHECK (load <= capacity)` constraint makes over-allocation impossible even if the code had a bug.

### Accept: "never two riders for one order"

`POST /api/riders/:id/offers/:offerId/accept` (rider, `:id == sub`):

```sql
BEGIN;
SELECT order_id FROM offers WHERE id = $offer AND rider_id = $rider;            -- no row → 404
SELECT status, rider_id FROM orders WHERE id = $order_id FOR UPDATE;          -- lock order first
UPDATE offers SET status = 'ACCEPTED', responded_at = now()
 WHERE id = $offer AND status = 'PENDING' AND expires_at > now();            -- DB clock is the authority
 -- 0 rows → re-read the offer: EXPIRED or past expires_at → 410 OFFER_EXPIRED; otherwise 409 OFFER_NOT_PENDING
UPDATE orders SET rider_id = $rider, assigned_at = now(), updated_at = now()
 WHERE id = $order_id AND rider_id IS NULL AND status = 'READY';             -- 0 rows → ROLLBACK, 409 ALREADY_ASSIGNED
INSERT INTO order_events (order_id, type, ...) VALUES ($order_id, 'RIDER_ASSIGNED', ...);
COMMIT;
-- after commit: ZREM offers:deadlines, SADD rider:{id}:orders, HSET order:{id}:route, PUBLISH assigned + eta
```

Response: `200` with the order JSON. The rider's `load` is unchanged on accept because the slot was already reserved when the offer was created.

`POST /api/riders/:id/offers/:offerId/reject` does the same conditional update to `REJECTED`, frees the slot (`load − 1`) and re-enqueues the order, so the next rider is asked immediately instead of after 30 s.

**Three independent layers stop double assignment:**
1. Only one PENDING offer per order can exist (partial unique index), so only one rider is ever being asked.
2. Accepting is a conditional update (`status='PENDING' AND expires_at > now()`) under the order's row lock, and the order update requires `rider_id IS NULL`.
3. `one_accepted_offer_per_order` is a unique index, so a second accepted offer is a constraint violation even if 1 and 2 had bugs.

There is **no Redis lock**. If the queue delivers a job twice, the second worker waits for the order's row lock, then hits `one_pending_offer_per_order` and rolls back.

### Offer timeout: "what if the rider accepts after 30 s?"

The expiry loop runs every 1 s:

```
ZRANGEBYSCORE offers:deadlines -inf now_ms LIMIT 0 100   → offer ids
for each: TX (lock order → offer → rider)
   UPDATE offers SET status='EXPIRED', responded_at=now()
    WHERE id=$1 AND status='PENDING' AND expires_at <= now()      -- same DB clock as accept
    RETURNING rider_id, order_id
   if 1 row: UPDATE riders SET load = load - 1 WHERE id = rider_id
             INSERT order_events (type 'OFFER_EXPIRED')
COMMIT; ZREM; XADD dispatch {order_id}   → next best rider (this rider is skipped for 3 min)
```

- **Accept after the deadline, before the loop runs:** the accept checks `expires_at > now()` against the DB clock, so it gets `410 OFFER_EXPIRED`. The loop then expires the offer and frees the slot.
- **Accept and expiry at the same instant:** both lock the order row first, so they run one after the other. The accept's condition is `expires_at > now()` and the expiry's is `expires_at <= now()`, both on the DB clock, so exactly one can match. Either the order is assigned (the expiry matches 0 rows), or the offer expires (the accept matches 0 rows and gets 410). The app server's clock never decides; it only says when to *look*. (v1's expiry had no time condition, so an app clock ahead of the DB could expire an offer the DB still considered live.)
- **Accept after the order moved on to another rider:** the offer is `EXPIRED`, so the answer is 410. Even a forged or replayed accept fails, because `orders.rider_id IS NULL` is false.
- Every step is idempotent, so running the loop on several instances is safe.

### Admin: reassign

If an assigned rider disappears before pickup, an admin can `POST /api/admin/orders/:id/reassign`: in one tx, the accepted offer → `RELEASED`, `orders.rider_id = NULL`, rider `load − 1`, event `RIDER_RELEASED`; after commit, re-enqueue. Only while the order is `READY`: once the food is picked up, it is with that rider. `dispatch_from` restarts the 15 minutes of searching (the order may have been ready for longer), and the released rider is never asked about this order again. Called for an order without a rider, it just restarts the search, which is how ops revive an order that was given up. This is a deliberate human action, never automatic, so the system never silently gives an order a second rider. The delay classifier flags these orders as `RIDER_OFFLINE` for ops.

### Reliability

- **Lost queue message** (a crash between commit and `XADD`): the reconciler re-enqueues `READY AND rider_id IS NULL AND no PENDING offer` orders whose `ready_at` is older than 10 s, unless a retry is already scheduled or the stream still has work. It also restores the timer of every PENDING offer: a crash between saving an offer and its `ZADD` would otherwise leave an offer that never expires and blocks its order. This is the cheap alternative to a transactional outbox.
- **Worker crash mid-job:** the message stays in the PEL; `XAUTOCLAIM` reclaims messages idle for more than 30 s.
- **Redis wiped:** on boot, or when `bg:alive` is missing, rebuild `offers:deadlines`, `rider:{id}:orders` and `order:{id}:route` from Postgres. The reconciler refills the stream.
- **Stream size:** `XADD … MAXLEN ~ 10000` and `XACK` + `XDEL` keep the free Redis instance's memory flat.

### Bonus: batching, surge, rate limiting
- **Batching:** a free rider who is about to collect an order (accepted, not picked up yet) counts as 1.5 km closer if the new order's pickup is within 500 m and its drop lies in the same direction (within 45°). So one rider carries both on one route, as long as `load < capacity`. Each batched offer adds a `BATCH_OFFERED` event to the order.
- **Surge:** every 10 s, while there is activity, waiting orders (`READY`, no rider, nobody being asked) and free riders are counted per geohash-5 cell (about 5 × 5 km) and saved in `surge:cells`. With at least 3 waiting orders, a ratio above 1.5 orders per free rider gives a multiplier of 1.25, above 3 gives 1.5. New orders there pay the multiplier on the delivery fee; it's stored on the order, so the total never changes afterwards. Dispatch starts at 5 km instead of 3. Waiting orders are always retried oldest first. Known limit: a rider just across a cell border isn't counted.
- **Rate limiting:** a token bucket in Redis (Lua, Redis clock) per JWT `sub`, or per address when anonymous, returning `429 RATE_LIMITED` with `Retry-After`. Limits are generous so a load test is never throttled: pings 5/s burst 20, writes 50/s burst 300, reads 100/s burst 500, logins and registrations 30/min per address. The webhook and the eval hook have no limit. If Redis is down, everyone gets through. `RATE_LIMIT_ENABLED` can switch it off. It costs one more Redis round trip per request.

---

## 8. Live tracking and ETA (M5)

`GET /api/orders/:id/track` uses **SSE** (`text/event-stream`). The customer who owns the order, or an admin, can subscribe.

- On connect, the server first sends a **snapshot**: current status, the rider's last location and the ETA.
- **Hub:** each instance holds one Redis `PSUBSCRIBE order:*` connection and fans messages out to local subscribers through `map[orderID]map[*client]struct{}` guarded by a mutex. Each client has a buffered channel; a slow client whose buffer is full is disconnected (it reconnects and gets a fresh snapshot) instead of blocking everyone. This works across multiple instances.
- Events (each has `id: <unix ms>`):
  ```
  event: snapshot   data: {"order_id","status","rider_id","location","eta_seconds","eta_at","phase"}
  event: status     data: {"order_id","status","at"}
  event: assigned   data: {"order_id","rider_id","at"}
  event: released   data: {"order_id","at"}   (reassigned by an admin)
  event: location   data: {"order_id","rider_id","lat","lng","at"}
  event: eta        data: {"order_id","eta_seconds","eta_at","phase":"TO_RESTAURANT|TO_CUSTOMER|PREPARING"}
  : heartbeat  (every 15 s, keeps proxies open)
  ```
- On reconnect (`Last-Event-ID`), the client gets a fresh snapshot; missed location events don't matter because only the latest position is useful.
- The stream sends the final `status` and closes after `DELIVERED` or `CANCELLED`. A browser then reconnects by itself, so a reconnect (`Last-Event-ID` present) to a finished order gets `204`, which tells it to stop.
- **No lost or old events while connecting:** the stream subscribes to the hub first and reads the snapshot second, then skips status events that aren't newer than the snapshot. When the hub reconnects to Redis, events may have been missed, so it ends all streams; they come back and get a fresh snapshot.
- Headers: `Content-Type: text/event-stream`, `Cache-Control: no-cache`, `X-Accel-Buffering: no`; flush after every event. The HTTP server's `WriteTimeout` would kill a long stream, and `ReadTimeout` would too, so the SSE handler clears the read deadline and sets a new 10 s write deadline for each event with `http.ResponseController`.

**ETA**, recomputed on every ping for each of the rider's active orders (inputs from `rider:{id}:loc` and `order:{id}:route`, no Postgres):

```
d(a,b)   = haversine(a,b) × 1.3                       (road-winding factor)
v        = clamp(EWMA of observed rider speed, 8, 35) km/h, default 18
handover = 120 s
no rider yet:   eta = prep_remaining + 5 min (find a rider, their ride, handover) + d(restaurant, drop)/v
before pickup:  eta = d(rider, restaurant)/v + handover + d(restaurant, drop)/v
after pickup:   eta = d(rider, drop)/v
not paid yet:   no eta
prep_remaining = max(0, accepted_at + avg_prep_secs − now)   (0 once READY)
```

A rider is only assigned once the food is ready, so riding and cooking never overlap. If the new arrival time is within 30 s of the one shown last, the old one stays, so the customer sees a calm countdown. It's sensible because it's always in minutes, never below 0, and falls as the rider gets closer.

---

## 9. Payments webhook (M6)

`POST /api/payments/webhook`, header `X-Signature: t=<unix>,v1=<hex>`. This follows the pattern used by Stripe and the Standard Webhooks spec: **signature + timestamp tolerance + event-id deduplication**.

1. Read the **raw body** (limit 64 KB) before any JSON parsing. Parse `t` and every `v1=` entry (providers send several during secret rotation). A missing or malformed header → `400 BAD_SIGNATURE_HEADER`.
2. **Timestamp tolerance:** `|now − t| > 300 s` → `401 STALE_SIGNATURE`. This rejects a captured request replayed later.
3. `expected = hex(HMAC_SHA256(WEBHOOK_SECRET, t + "." + rawBody))`, compared to each `v1` with `hmac.Equal` (constant time). No match → `401 INVALID_SIGNATURE`.
4. Parse JSON and validate (`id`, `type`, `data.order_id` uuid, `data.amount` number > 0). Unknown order → `404 NOT_FOUND` (nothing is stored, so there's no foreign-key error).
5. **Deduplicate and apply in one transaction:**
   ```sql
   SELECT ... FROM orders WHERE id = $order FOR UPDATE;
   INSERT INTO payment_events (event_id, order_id, type, amount_paise, outcome) VALUES (...)
   ON CONFLICT (event_id) DO NOTHING RETURNING event_id;
   ```
   - No row returned → this event id was already processed → `409 DUPLICATE_EVENT` and **no side effects**.
   - Otherwise apply `payment.succeeded`:
     - `amount` is in rupees, the same unit as the order's `total`; compare `round(amount × 100) == total_paise`. Mismatch → outcome `AMOUNT_MISMATCH`, order unchanged (stays `PENDING`, so a correct event can still pay it), `422 AMOUNT_MISMATCH`.
     - Order `CANCELLED` → outcome `ORDER_CANCELLED`, `payment_status = REFUND_PENDING`, `200`.
     - Order `PLACED` and `PENDING` → `payment_status = PAID`, `paid_at = now()`, and `orders.Transition(PLACED → ACCEPTED, actor=system)`. `200 {"received": true, "order": {...}}`.
     - Already `PAID` (a different event id for the same payment) → outcome `IGNORED`, `200`.
6. Other event types are acknowledged with `200` and not stored, so a real provider stops retrying.
7. After commit: `PUBLISH order:{id}` status `ACCEPTED`.

| Attack | Result |
|---|---|
| forged body or wrong secret | HMAC mismatch → 401 `INVALID_SIGNATURE` |
| captured request replayed after 5 min | timestamp outside tolerance → 401 `STALE_SIGNATURE` |
| captured request replayed within 5 min (same event id) | event id already in `payment_events` → 409 `DUPLICATE_EVENT`, **nothing changes** |
| same event re-signed with a new `t` | needs the secret, which the attacker doesn't have |
| tampered amount | signature covers the raw body → 401 |

**Why a duplicate gets 409:** the problem statement asks for replayed webhooks to be rejected, and an error makes a replay visible to whoever sends it. The other common practice (Stripe, Standard Webhooks) is a 200 without effect, because a provider retries every non-2xx answer: if our first answer gets lost, its retry sees a 409 and may be repeated until the provider gives up. That costs some traffic but can never pay twice, because the event id is saved in the same transaction as the payment. For a real provider I'd switch to 200; it's one line.

`WEBHOOK_SECRET=whsec_aiopen_r2_test` in the deployment environment (it's a published test secret from the brief, so it's also fine in `.env.example`).

---

## 10. AI support (M7)

`POST /api/support/ask {order_id?, question}` (customer or admin). `message` and `query` are accepted as aliases of `question`. If `order_id` is missing, the customer's most recent non-delivered order is used (or most recent order). Response:

```json
{ "answer": "...", "order_id": "...", "status": "READY", "eta_seconds": 540,
  "delay_reason": "NO_RIDER_AVAILABLE", "grounded": true, "source": "llm|template", "model": "gemini-…",
  "tool_calls": [{"name": "get_order_status", "result": {...}}] }
```

```mermaid
flowchart LR
    Q[question + order_id] --> G{auth: owns order?}
    G --> L[LLM with tools]
    L -- get_order_status --> PG[(Postgres)]
    L -- get_order_timeline --> PG
    L -- get_rider_location --> RD[(Redis)]
    L -- get_eta --> E[ETA module]
    L -- classify_delay --> C[Rule-based classifier]
    L --> V[Grounding check]
    V --> A[answer]
```

- **Tools** (fixed names): `get_order_status`, `get_order_timeline`, `get_rider_location`, `get_eta`, `classify_delay`.
- **Provider:** Gemini API free tier behind a small `support.Model` interface; another provider needs one adapter.
- **Model chain.** `LLM_MODEL` is a comma-separated list, best first. The free limits are per model (20 requests a day for the stronger ones, 500 for the Lite ones). On a `429` the server reads how long the limit lasts and skips the model until then; on an overload, an error or no reply within 5 s it skips it for 5 minutes. The next model takes over within the same question. At most 4 tool rounds and 15 s in total, then the template answers.
- **Two kinds of request.** Gemini doesn't allow "must call a tool" and "answer in JSON" together, so the first turn forces tool calls and later turns ask for JSON.
- **The order id is bound server-side.** Tools take no `order_id` argument; the executor always uses the authorized one, so the model can't read other users' orders.
- **System prompt:** answer only from tool results; always call `get_order_status` first; if a tool returns nothing, say you don't know; never guess a status or a time.
- **Structured output + grounding check.** The model must finish with JSON `{answer, status_mentioned, eta_minutes_mentioned}`. The server rejects the answer if `get_order_status` wasn't called; if `status_mentioned` differs from the real status; if the text claims another status ("has been delivered"), a rider who doesn't exist or a refund nobody promised; or if it contains any number or time that isn't the ETA (±2 minutes). Answers are in English, because that's what the check can read. A rejected answer is replaced by a **templated answer** built from the same tool data (`source: "template"`). The template is also used when the LLM is down, slow, rate-limited or not configured, so the endpoint always works on the live link.

**Delay classifier** is deterministic, so ops can trust it; the LLM only explains the result:

| Reason | Rule |
|---|---|
| `PAYMENT_PENDING` | PLACED and unpaid for more than 2 min |
| `KITCHEN_DELAY` | ACCEPTED for longer than `avg_prep_secs × 1.3` |
| `NO_RIDER_AVAILABLE` | READY and unassigned for more than 60 s, or a search already found nobody |
| `RIDER_OFFLINE` | no ping from the assigned rider for 60 s |
| `RIDER_DELAYED_TO_PICKUP` | assigned, rider's ETA to the restaurant more than 10 min, or assigned for 2 min, not yet at the restaurant, and smoothed speed under 8 km/h |
| `SLOW_ROUTE` | PICKED_UP for 2 min, not yet at the door, and smoothed speed under 8 km/h |
| `ON_TIME` | none of the above |

A single order and the ops page are classified when someone asks. For lists, a loop classifies active orders every 30 s, while there is recent activity, and stores the result in `orders.delay_reason`. Ops sees counts and the affected orders at `GET /api/admin/delays` (admin).

---

## 11. API surface

| Method & path | Role | Notes |
|---|---|---|
| `POST /api/auth/register` | public | creates a customer |
| `POST /api/auth/login` | public | `{token, role, id}` |
| `GET /api/me` | any | who am I |
| `GET /api/restaurants` | any | list with menus |
| `POST /api/orders` | customer | `Idempotency-Key` required; body in §5 |
| `GET /api/orders` | any | role-scoped list: my orders / my restaurant's / my deliveries / all (admin); `?status=`, cursor pagination |
| `GET /api/orders/:id` | owner / restaurant / assigned rider / admin | `{id, status, total, payment_status, rider_id, eta_seconds, delay_reason, items, ...}` |
| `POST /api/orders/:id/status` | per transition table | `{status, reason?}` |
| `GET /api/orders/:id/track` | owner / admin | SSE, `?token=` allowed |
| `POST /api/riders/:id/location` | rider (self) | `{lat, lng, heading?, speed?}` → 204 |
| `GET /api/riders/:id/offers` | rider (self) / admin | `{"offers":[{"offer_id","order_id","expires_at","pickup","drop"}]}` — pending only |
| `POST /api/riders/:id/offers/:offerId/accept` | rider (self) | 200 / 404 / 409 / 410 |
| `POST /api/riders/:id/offers/:offerId/reject` | rider (self) | 200 / 409 / 410 |
| `POST /api/payments/webhook` | signature | |
| `POST /api/support/ask` | customer / admin | |
| `GET /api/admin/delays` | admin | delay classification counts |
| `POST /api/admin/restaurants`, `POST /api/admin/riders` | admin | onboarding, returns a login |
| `POST /api/admin/orders/:id/reassign` | admin | §7 |
| `GET /api/admin/invariants` | admin | runs the §14 invariant SQL; the simulator uses it on the live URL |
| `GET /api/admin/surge` | admin | current demand/supply and multiplier per cell (bonus) |
| `POST /api/eval/actors` | none, only if `EVAL_ENABLED=true` (404 otherwise) | returns tokens |
| `GET /demo` | public | map page that plays a whole delivery and follows it over SSE |
| `GET /docs`, `GET /openapi.yaml`, `GET /healthz`, `GET /readyz` | public | `/healthz` = process up, no DB; `/readyz` = DB + Redis |

**Eval hook** `POST /api/eval/actors`: validates `0 ≤ n ≤ 500` for each kind and `rider_capacity` 1–5 (default 2). Creates the users and actors in one transaction at random points within about 2 km of `near`; each restaurant gets a 5-item menu. Riders are marked **online immediately** (seeded into `riders:geo` and `riders:lastseen`, `status = ONLINE`); they go offline after 60 s without pings, exactly like real riders. Each actor gets a JWT (24 h). Response shape exactly as in the brief (extra fields are not added).

---

## 12. Code layout

```
realtime-dispatch/
├── cmd/
│   ├── server/main.go          # wires everything; ROLE=all|api|worker
│   ├── seed/main.go            # demo logins for the README
│   └── simulator/main.go       # G2: 200+ orders, 100 moving riders
├── internal/
│   ├── config/                 # env parsing
│   ├── server/                 # wires the modules into one router, /docs page
│   ├── httpx/                  # middleware, apierr (error format), validation, ratelimit
│   ├── auth/                   # users, login, JWT issue/verify, RequireRole
│   ├── orders/                 # handlers, service, statemachine.go, idempotency.go
│   ├── riders/                 # location ingest, online/offline loop
│   ├── dispatch/               # worker.go, selector.go, offers.go, expiry.go, reconciler.go, surge.go
│   ├── eta/                    # arrival time maths, no I/O
│   ├── tracking/               # hub.go, sse.go
│   ├── restaurants/            # list with menus
│   ├── events/                 # publish order changes to Redis Pub/Sub
│   ├── geo/                    # distance maths
│   ├── payments/               # signature.go, webhook.go
│   ├── delay/                  # why an order is late: fixed rules, no I/O
│   ├── support/                # support.go, llm.go (model chain), gemini.go, facts.go (tools), grounding.go, template.go
│   ├── admin/                  # onboarding, delays, reassign
│   ├── eval/                   # actors hook
│   └── store/                  # sqlc-generated code + WithTx (retry on 40P01/40001)
├── db/
│   ├── migrations/             # goose SQL
│   └── queries/                # sqlc .sql
├── api/openapi.yaml
├── scripts/smoke.sh            # curl checks against any base URL (grows every phase)
├── tests/integration/          # testcontainers race tests (G1)
├── Dockerfile  render.yaml  docker-compose.yml  .env.example  Makefile
├── README.md  ARCHITECTURE.md  CLAUDE.md  BUILD_PLAN.md
└── .github/workflows/ci.yml
```

---

## 13. Deployment

```mermaid
flowchart LR
    GH[GitHub repo] -- push --> CI[GitHub Actions<br/>vet · test · race tests]
    GH -- auto deploy --> RW[Render web service<br/>Docker, free, Singapore]
    RW --> NEON[(Neon Postgres<br/>Singapore, direct URL)]
    RW --> KV[(Render Key Value<br/>internal URL)]
    UP[cron-job.org<br/>GET /healthz every 10 min] --> RW
```

- **Dockerfile:** multi-stage, `CGO_ENABLED=0`, distroless final image of about 20 MB. Migrations run on boot.
- **Region:** Render Singapore + Neon `ap-southeast-1` (closest to the graders in India, and the app↔DB hop stays ~1 ms instead of ~200 ms).
- **Env:** `DATABASE_URL`, `REDIS_URL`, `JWT_SECRET`, `WEBHOOK_SECRET=whsec_aiopen_r2_test`, `EVAL_ENABLED=true`, `ADMIN_EMAIL`, `ADMIN_PASSWORD`, `LLM_PROVIDER=gemini`, `LLM_API_KEY`, `LLM_MODEL`, `DISPATCH_WORKERS`, `RATE_LIMIT_ENABLED`, `PORT`.
- **HTTP server:** `ReadHeaderTimeout 5s`, `ReadTimeout 15s`, `WriteTimeout 30s` (SSE clears its own), `IdleTimeout 120s`.
- **Free-tier rules this design follows:**
  - **Render free web service** sleeps after 15 min without traffic, so cron-job.org hits `/healthz` every 10 min. One service running all month uses ~744 of the 750 free instance hours, so **only one free web service** may run in the workspace.
  - **Render free Postgres** expires after 30 days, before 31 Jan, hence Neon.
  - **Neon free** has a monthly compute allowance per project and scales to zero after 5 min idle; a compute that never idles burns through the allowance and is suspended until next month. So: set the compute size to the minimum (0.25 CU, autoscaling off). `/healthz` never touches Postgres. The background loops are **Redis-gated**: the expiry loop reads only `offers:deadlines`; the offline loop only writes Postgres when it removes someone; the reconciler and delay classifier only query Postgres when `bg:dirty` is set (any order write sets it with a 10-min TTL) and don't run otherwise. An idle system therefore lets Neon sleep. Check the current Free limits on Neon's limits page during setup.
  - **Neon connection:** use the **direct (non-pooled)** connection string. pgx caches prepared statements per connection, which breaks behind PgBouncer's transaction mode; the direct URL with `pgxpool` `MaxConns=10` avoids that.
  - **Render Key Value free:** one instance per workspace, memory only, restarts lose data, which this design tolerates (§3).
- **Graceful shutdown:** on SIGTERM, stop accepting connections, send SSE clients a final comment and close them, let workers finish the current job and skip `XACK` for unfinished ones so they're reclaimed, then close pools.

---

## 14. Testing strategy

| Layer | Tests |
|---|---|
| Unit | transition table (every legal and illegal pair, same-state no-op), HMAC verify (valid, forged, stale, future, malformed, multiple v1), ETA math, delay classifier rules, idempotency hash, grounding check (a wrong status is rejected) |
| Integration (testcontainers) | **G1 race tests:** 50 goroutines accept the same offer → exactly 1 success; 2 workers dispatch the same order → 1 pending offer; rider capacity 2 with 10 concurrent reservations → load never exceeds 2; accept racing the expiry loop at the deadline → exactly one winner; 20 concurrent `POST /orders` with one key → 1 order; the same webhook sent 10 times concurrently → paid once, 1 `ACCEPTED` event; cancel racing accept → consistent state |
| Invariant SQL, run after every test and simulator run | `SELECT order_id FROM offers WHERE status='ACCEPTED' GROUP BY 1 HAVING count(*)>1` → empty; `SELECT id FROM riders WHERE load > capacity` → empty; `load` = pending offers + active orders for every rider; every non-null `orders.rider_id` matches its one accepted offer |
| Smoke (`scripts/smoke.sh BASE_URL`) | the brief's contract end to end with curl + jq: eval actors → order → signed webhook → READY → offer → accept → pickup → deliver; forged and replayed webhook; illegal transition; SSE receives events |
| Simulator (G2) | `go run ./cmd/simulator -base https://... -orders 300 -riders 100 -duration 2m`: riders move toward targets and ping every 5 s, 10 % accept after 35 s on purpose to exercise timeouts, 5 % reject; prints the invariant report and p50/p95 time to assign |

---

## 15. Trade-offs

| Decision | Alternative | Why |
|---|---|---|
| Postgres constraints + conditional updates for assignment | Distributed Redis lock | Locks can expire mid-operation (GC pause, network); the DB row lock and unique index are transactional and can be proven correct |
| `load` counts pending offers | Count only accepted orders | Otherwise two concurrent offers could both be accepted by a rider with one free slot |
| One offer at a time per order | Broadcast to N riders, first accept wins | Simpler fairness and no thundering herd; costs latency (up to 30 s per refusal, less with reject). Could fan out to 2–3 riders under surge |
| Redis GEO for locations | PostGIS | Writes are in memory at about 1 000/s, `GEOSEARCH` is sub-ms, and nothing hits the DB per ping. Cost: no history |
| Redis Streams queue | Kafka / RabbitMQ / SQS | Already have Redis; consumer groups + PEL + `XAUTOCLAIM` give at-least-once delivery. Handlers are idempotent, so at-least-once is fine |
| Reconciler | Transactional outbox | Fewer moving parts; worst case is a 10 s dispatch delay after a crash |
| Auto-accept on payment | Restaurant accepts after payment | Removes a manual step and makes "only accept after payment" impossible to get wrong; a restaurant can still cancel an ACCEPTED order |
| Duplicate webhook → 409, no effect | 200 without effect | The brief asks for replays to be rejected. A real provider would expect 200 and may retry a 409; harmless, because nothing is applied twice (§9) |
| Idempotency key stored on `orders` | Separate keys table with TTL | One table, one unique index, no cleanup race |
| SSE | WebSocket | Traffic is one-way; plain HTTP, auto-reconnect, `Last-Event-ID`, works through proxies |
| Single binary | Microservices | Solo build on one free instance; package boundaries keep the split cheap later |
| Deterministic delay classifier + LLM phrasing | LLM decides the reason | Ops needs stable, auditable labels; the LLM can't invent a status |
| Manual reassign | Auto-reassign when the rider goes offline | An automatic second rider is exactly the double-assignment risk we're avoiding; ops decides |

**What I'd do next:** split ingest and dispatch workers into separate services, shard GEO by city cell, add a transactional outbox, fan out offers to 2–3 riders under surge, use real road ETAs (OSRM), and add Prometheus metrics (assignment latency, offer acceptance rate).

---

## 16. Changes from v1 (review log)

| # | v1 problem | Fix |
|---|---|---|
| 1 | Pings never wrote Postgres, so a rider swept `OFFLINE` stayed offline in Postgres forever, and the reservation `WHERE status='ONLINE'` could never match again | `ZADD` result detects the offline→online flip and writes Postgres only then (§6) |
| 2 | Offline sweep could remove a rider who pinged between the read and the removal | Conditional Lua removal + `last_seen_at` guard on the Postgres update (§6) |
| 3 | Accept locked offer → order while cancel locked order → offer: deadlock | Global lock order orders → offers → riders, tx retry on 40P01 (§3, §7) |
| 4 | Expiry had no time condition, so app/DB clock skew could expire a live offer | Expiry also requires `expires_at <= now()`; DB clock decides both sides (§7) |
| 5 | Reservation didn't re-check the order, so a just-cancelled order could get an offer | Reservation locks the order `FOR UPDATE` and re-checks `READY AND rider_id IS NULL` (§7) |
| 6 | Riders tried once were excluded forever; orders could starve | 3-minute cooldown per rider per order (§7) |
| 7 | `GEOSEARCH COUNT 20` + per-rider capacity checks: the 20 nearest could all be full while free riders sat farther away | `COUNT 50` + one Postgres filter query for status and capacity (§7) |
| 8 | Idempotency keys expired after 24 h but `orders_idem` stayed, so a reused key would hit a raw unique violation (500) | Key and hash live on `orders`, kept forever, one `INSERT … ON CONFLICT` (§5) |
| 9 | `payment_events` FK to orders: a webhook for an unknown order caused a 500 | Order is looked up first → 404 (§9) |
| 10 | Amount mismatch set `FAILED` permanently, so a later correct payment couldn't pay the order; amount unit unclear | Amount in rupees like `total`; a mismatch leaves the order payable and returns 422 (§9) |
| 11 | Pings needed order coordinates for the ETA, which meant a Postgres read per ping | `order:{id}:route` hash in Redis (§3, §6) |
| 12 | ETA added prep time and travel to the restaurant, but they overlap | `max(travel, prep_remaining)` (§8) |
| 13 | No way to get an admin token; no login for the README's "test logins" | `users` table, login, register, seeded admin, admin onboarding (§4) |
| 14 | Client sent item prices and the total wasn't defined | Server computes the total; menu items; lenient body because the brief doesn't fix it (§5) |
| 15 | No per-status timestamps, so the classifier had to scan `order_events` | `accepted_at`, `ready_at`, … columns (§3) |
| 16 | Neon pooled URL + pgx prepared statements break; loops polling Postgres every second keep Neon awake all month and use up the free compute | Direct URL; Redis-gated loops; `/healthz` without DB (§13) |
| 17 | Global `WriteTimeout` would cut SSE streams; slow SSE clients could block the hub | Per-handler deadline reset; buffered per-client channels with drop (§8) |
| 18 | Rate limits (10 writes/s) could throttle the graders' 300-order load test | Generous limits; webhook and eval exempt (§7) |
| 19 | AI grounding by keyword matching would reject "will be delivered soon" for a PICKED_UP order | Structured final JSON + status/ETA check (§10) |
| 20 | Same-state requests (e.g. ACCEPTED twice) were errors, which breaks retries and auto-accept | Same-state = idempotent 200 (§5) |
| 21 | No reject endpoint, so a rider saying no still cost 30 s | `POST …/offers/:offerId/reject` (§7) |
| 22 | The offline sweep compared the DB clock with a time taken from the app clock; a few ms of difference could leave a silent rider `ONLINE` in Postgres forever | Compare with the time of the rider's last ping (§6; found in Phase 3) |
| 23 | If the `ONLINE` write failed, every later ping looked like "already online", so the rider stayed `OFFLINE` in Postgres | Undo the Redis part, so the next ping retries (§6; found in Phase 3) |
| 24 | `GEOADD` before `ZADD` let a sweep in between remove the position of a rider who had just pinged | `ZADD` first (§6; found in Phase 3) |
| 25 | An order without a rider was retried every 30 s forever, which would keep Neon awake all month | Retries only while a rider is online (§7; found in Phase 4) |
| 26 | Forgotten `READY` orders would be offered to riders who come online hours later and fill their slots | Stop looking after 15 minutes and leave the order to ops (§7; found in Phase 4) |
| 27 | A crash between saving an offer and its Redis timer left an offer that never expires | The reconciler restores timers from Postgres (§7; found in Phase 4) |
| 28 | Redis wiped while the server runs was only noticed on the next boot | `bg:alive` marker (§3, §7; found in Phase 4) |
| 29 | The radius grew only with each attempt, so a rider 4 km away was asked 5 s late; with `COUNT 50`, 50 busy riders nearby could hide a free one | Widen within one job, `COUNT 500` (§7; found in Phase 4) |
| 30 | The reconciler's idle run every 10 min would keep Neon awake about half the time | Runs only after changes or failures (§13; found in Phase 4) |
| 31 | The Redis job lock added a failure mode and no safety | Removed; the row lock and the unique index already cover it (§7; found in Phase 4) |
| 32 | The retry wait grew to 30 s, so orders kept waiting after riders were free again | 5 s, then every 10 s (§7; found by the simulator in Phase 5) |
| 33 | `ReadTimeout` also cuts SSE streams, after 15 s: Go treats the expired read deadline as a lost client | Clear it per stream (§8; found in Phase 6) |
| 34 | A browser reconnects forever to the stream of a finished order | `204` on reconnect (§8; found in Phase 6) |
| 35 | ETA took `max(travel, prep)`, but a rider is only assigned once the food is ready | Dropped from the formula (§8) |
| 36 | `/` redirected to `/docs`; the uptime monitor counted that as a failure and the app fell asleep | `/` serves the docs directly |
| 37 | One fixed AI model would stop answering once its free limit is used up (20 to 500 requests a day) | A chain of models with automatic switching (§10; my idea in Phase 7) |
| 38 | Comparing only the status left room for invented minutes, riders and refunds | The check covers every number, rider and refund claim (§10; found in Phase 7) |
| 39 | Reassigning an order that had been ready for over 15 minutes would have been given up at once, and the same rider could be asked again | `dispatch_from` restarts the search; released riders are excluded (§7; found in Phase 9) |
| 40 | A replayed webhook was answered with 200 (industry practice), but the brief says "replayed webhooks rejected" | `409 DUPLICATE_EVENT` (§9; decided before submitting) |
