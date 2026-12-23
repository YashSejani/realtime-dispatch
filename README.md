# realtime-dispatch

Order dispatch and live tracking backend for food delivery, built for the "Tomato Live" problem statement. One Go binary, Postgres as the source of truth, and Redis for rider locations, queues and live events.

- **Live:** https://realtime-dispatch.onrender.com
- **API docs:** https://realtime-dispatch.onrender.com/docs
- **Design, data model and trade-offs:** [ARCHITECTURE.md](ARCHITECTURE.md)

## Feature status

✅ working on the live link · ⏳ not built yet

| | Feature | Status |
|---|---|---|
| M1 | Auth, roles, validation, one error format, docs | ✅ |
| M2 | Order state machine, idempotent creation | ✅ |
| M3 | Rider locations, offline detection | ✅ |
| M4 | Dispatch | ✅ |
| M5 | Live tracking and ETA | ⏳ |
| M6 | Payment webhook | ✅ |
| M7 | AI support, delay reasons | ⏳ |
| G1 | Dispatch race tests | ⏳ |
| G2 | Simulator | ⏳ |
| Bonus | Rate limiting, batching, surge | ⏳ |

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

Create ready-to-use riders, restaurants and customers with tokens:

```bash
curl -X POST https://realtime-dispatch.onrender.com/api/eval/actors \
  -H 'Content-Type: application/json' \
  -d '{"riders":2,"restaurants":1,"customers":1,"near":{"lat":12.9716,"lng":77.5946},"rider_capacity":2}'
```

Then send a token as `Authorization: Bearer <token>`. You can also create your own customer account with `POST /api/auth/register`.

## AI usage log

| Phase | What AI did | What I decided or changed |
|---|---|---|
| Design | Claude reviewed my first architecture and found 21 problems (listed in ARCHITECTURE.md §16) | Chose auto-accept on payment, the industry-standard webhook replay handling, and a phase-based plan |
| 1 | Claude Code wrote the skeleton, schema, auth, eval hook, tests and deploy files | _to be filled in after my review_ |
| 2 | Claude Code wrote orders, the state machine, idempotency, the payment webhook and race tests | _to be filled in after my review_ |
| 3 | Claude Code wrote rider locations, offline detection and the Redis rebuild on boot, and corrected three gaps in the design (ARCHITECTURE.md §16, 22–24) | _to be filled in after my review_ |
| 4 | Claude Code wrote the queue, workers, offers, expiry, repair loop and race tests, and corrected more gaps in the design (§16, 25–31) | _to be filled in after my review_ |
