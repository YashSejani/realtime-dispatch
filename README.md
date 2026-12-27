# realtime-dispatch

Order dispatch and live tracking backend for food delivery, built for the "Tomato Live" problem statement. One Go binary, Postgres as the source of truth, and Redis for rider locations, queues and live events.

[![CI](https://github.com/YashSejani/realtime-dispatch/actions/workflows/ci.yml/badge.svg)](https://github.com/YashSejani/realtime-dispatch/actions/workflows/ci.yml)

- **Live:** https://realtime-dispatch.onrender.com
- **Live map demo:** https://realtime-dispatch.onrender.com/demo (press the button and watch a real order being delivered)
- **API docs:** https://realtime-dispatch.onrender.com/docs
- **Design, data model and trade-offs:** [ARCHITECTURE.md](ARCHITECTURE.md)

## Feature status

✅ working on the live link

| | Feature | Status |
|---|---|---|
| M1 | Auth, roles, validation, one error format, docs | ✅ |
| M2 | Order state machine, idempotent creation | ✅ |
| M3 | Rider locations, offline detection | ✅ |
| M4 | Dispatch | ✅ |
| M5 | Live tracking and ETA | ✅ |
| M6 | Payment webhook | ✅ |
| M7 | AI support, delay reasons | ✅ |
| G1 | Dispatch race tests | ✅ |
| G2 | Simulator | ✅ |
| Bonus | Rate limiting per user and address, `429` with `Retry-After` | ✅ |
| Bonus | Batching: one rider for orders on the same route | ✅ |
| Bonus | Surge: higher fee and wider search where riders are missing | ✅ |

## Run it locally

Needs Go 1.26+ and Docker.

```bash
cp .env.example .env    # then set JWT_SECRET and ADMIN_PASSWORD; the file says how
make run                # starts Postgres and Redis, runs migrations, serves on :8080
```

In another terminal:

```bash
make test               # go vet and unit tests
make integration        # race tests, in their own Docker containers
make smoke              # end-to-end checks against localhost
make smoke BASE=https://realtime-dispatch.onrender.com
```

Every setting is listed in [.env.example](.env.example).

## Test logins

| Role | Email | Password |
|---|---|---|
| Customer | `customer@demo.tomato.test` | `tomato-demo-2026` |
| Restaurant | `restaurant@demo.tomato.test` | `tomato-demo-2026` |
| Rider | `rider@demo.tomato.test` | `tomato-demo-2026` |

Log in with `POST /api/auth/login`. They were made with `go run ./cmd/seed -base <url>`. The admin login isn't public; it comes from the environment.

Create ready-to-use riders, restaurants and customers with tokens:

```bash
curl -X POST https://realtime-dispatch.onrender.com/api/eval/actors \
  -H 'Content-Type: application/json' \
  -d '{"riders":2,"restaurants":1,"customers":1,"near":{"lat":12.9716,"lng":77.5946},"rider_capacity":2}'
```

Then send a token as `Authorization: Bearer <token>`. You can also create your own customer account with `POST /api/auth/register`.

## Live tracking

`GET /api/orders/{id}/track` streams an order with server-sent events (SSE): first a snapshot, then every status change, rider position and arrival time, until the order is delivered.

```bash
curl -N -H "Authorization: Bearer <customer token>" \
  https://realtime-dispatch.onrender.com/api/orders/<order id>/track
```

```
id: 1766800000000
event: location
data: {"order_id":"…","rider_id":"…","lat":12.9716,"lng":77.5946,"at":"…"}

id: 1766800000001
event: eta
data: {"order_id":"…","eta_seconds":420,"eta_at":"…","phase":"TO_CUSTOMER"}
```

In a browser, use `new EventSource(url + "?token=" + token)`, because `EventSource` can't send headers.

## AI support

`POST /api/support/ask` with `{"question": "Why is my order late?"}` answers a customer's question about their order.

- **The AI only gets facts from tools** (`get_order_status`, `get_eta`, `classify_delay` and two more). The server picks the order, so the AI can't look at anyone else's.
- **Every answer is checked** against those facts before it's sent: status, minutes, riders, refunds. A wrong answer is replaced by a template built from the same facts.
- **Several models, best first.** If one reaches its limit, is overloaded or is too slow, the next one takes over by itself. Set your own list with `LLM_MODEL=model-a,model-b`.
- **It works without AI too.** With no key, or with every limit used up, the template answers.

Delay reasons come from fixed rules, not from the AI. Ops see them at `GET /api/admin/delays`.

## Simulator

A busy evening through the public API: customers order and pay, restaurants cook, and riders drive around, answer offers and deliver. About 10% of the riders' answers come too late and 5% are a no. Some orders and webhooks are sent twice on purpose.

```bash
go run ./cmd/simulator -base https://realtime-dispatch.onrender.com
```

It takes the admin login from `ADMIN_EMAIL` and `ADMIN_PASSWORD` to also read the server's own safety report (`GET /api/admin/invariants`) every 10 seconds. It exits with 1 if any promise was broken or an order wasn't delivered. Riders drive about 10 times faster than in real life, so a run takes minutes and not an evening.

Last run against the live link, on 27 Dec 2026, with 100 riders and 300 orders in 2 minutes:

```
--- Report (3m40s) ---
Orders: 300 created, 300 assigned, 300 delivered
Time from READY to a rider accepting: p50 4.2s, p95 35.0s, slowest 70.6s
Requests: 14643 (66 per second), p50 95 ms, p95 127 ms
     34  late accepts refused with 410
     22  offers rejected
     33  orders carried together with another on the same route
     31  orders sent twice
     23  safety reports from the server
     24  webhooks sent twice
Broken promises: 0 (no order with two riders, no rider over capacity, no late accept)
```

The long waits come from riders who ignore an offer on purpose: each one costs an order 30 seconds.

## AI usage log

Claude Code wrote the code and the documents, phase by phase. I set the direction, made the decisions below and started each phase.

| Phase | What AI did | What I decided or changed |
|---|---|---|
| Design | Claude reviewed my first architecture and found 21 problems (listed in ARCHITECTURE.md §16) | Chose auto-accept on payment, the industry-standard webhook replay handling, and a phase-based plan |
| 1 | Claude Code wrote the skeleton, schema, auth, eval hook, tests and deploy files | Chose the hosting (Render, Neon, Render Key Value) and set up the accounts, keys and deployment |
| 2 | Claude Code wrote orders, the state machine, idempotency, the payment webhook and race tests | Payment accepts the order automatically; a repeated webhook gets `200` and changes nothing, as payment providers expect |
| 3 | Claude Code wrote rider locations, offline detection and the Redis rebuild on boot, and corrected three gaps in the design (ARCHITECTURE.md §16, 22–24) | Kept the proposed design |
| 4 | Claude Code wrote the queue, workers, offers, expiry, repair loop and race tests, and corrected more gaps in the design (§16, 25–31) | Kept the proposed design |
| 5 | Claude Code wrote the simulator, the safety report and the GitHub Actions workflow | Kept the proposed design |
| 6 | Claude Code wrote the arrival time maths, the event hub and the tracking stream | Noticed in the uptime monitor that its checks were failing; that showed the redirect on `/` was keeping the app from staying awake |
| 7 | Claude Code wrote the delay rules, the AI support with tools, the answer check and the model chain | Chose a free AI tier and looked up the limits of its models. My idea: queue several models, so the next one takes over when a limit is reached |
| 8 | Claude Code wrote rate limiting, batching and surge | Kept the proposed design |
| 9 | Claude Code wrote admin onboarding, reassign, the seed command and the demo page | Kept the proposed design |
| 10 | Claude Code checked everything against the brief: a contract test written from its text, a fresh clone, the secret scan and the live load test | Supplied the official checklist |
