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
--- Report (4m3s) ---
Orders: 300 created, 300 assigned, 300 delivered
Time from READY to a rider accepting: p50 4.1s, p95 34.7s, slowest 37.9s
Requests: 15669 (64 per second), p50 96 ms, p95 129 ms
     28  late accepts refused with 410
     13  offers rejected
     31  orders carried together with another on the same route
     29  orders sent twice
     26  repeated webhooks refused with 409
     25  safety reports from the server
Broken promises: 0 (no order with two riders, no rider over capacity, no late accept)
```

The long waits come from riders who ignore an offer on purpose: each one costs an order 30 seconds.

## AI usage log

I worked as the product owner and Claude Code as the developer: it wrote the code and the documents, I set the direction and made the decisions below. Two rules of mine shaped the whole project:

- **Working software after every phase.** I replaced the day-by-day plan with ten phases, each one tested and live before the next began, so I could have submitted at any point.
- **No code I can't explain.** After each phase I had it explained in plain language, including its mistakes, before I started the next one.

| Phase | What AI did | What I decided or changed |
|---|---|---|
| Design | Reviewed my first architecture and found 21 problems ([ARCHITECTURE.md](ARCHITECTURE.md) §16) | Wrote the first architecture and had it checked for bugs before any code existed. Asked for a complete system, not a prototype. Payment accepts an order automatically, so an unpaid order can never move on |
| 1 Foundation | Skeleton, schema, auth, eval hook, tests, deploy files | Set up Render, Neon, Redis, Gemini and the uptime monitor. Had `.env` prepared with placeholders and filled in the real keys myself |
| 2 Orders, payments | State machine, idempotency, signed webhook, race tests | Asked how large companies handle repeated webhooks and first chose their way, `200` without effect. Before submitting I weighed it against the brief, which says "rejected", and changed it to `409` |
| 3–5 Locations, dispatch, simulator | Rider map, queue and offers, repair loop, 300-order simulator, CI; found and fixed more design gaps (§16, 22–32) | Had every gap explained before moving on. They are the reason for rules like "stop searching after 15 minutes" |
| 6 Tracking | Arrival times, event hub, live stream | Spotted failing checks in the uptime monitor. That exposed a real problem: the redirect on `/` counted as an error, and the app was falling asleep |
| 7 AI support | Tools, answer check, delay rules | Looked up the free limits of every Gemini model and had the idea to **queue several models**, so the next one takes over when a limit is reached. It took over for real the same day |
| 8–9 Bonuses, admin, demo | Rate limiting, batching, surge, admin tools, map page | Chose to build the optional admin tools and the live map instead of submitting early |
| 10 Final checks | Contract test written from the brief's text, fresh-clone test, secret scan, live load test | Checked the result against the official list, which led to the webhook change above |
