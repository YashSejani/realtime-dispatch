-- name: InsertOrder :one
-- Creates the order, or returns no row if this customer already used the key.
-- If another request with the same key is still running, Postgres makes this one
-- wait on the orders_idem index until that transaction finishes. So two copies of
-- a request can never both insert, however close together they arrive.
INSERT INTO orders (id, customer_id, restaurant_id, items_paise, delivery_fee_paise, total_paise,
                    surge_multiplier, items, drop_lat, drop_lng, idempotency_key, request_hash)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
ON CONFLICT (customer_id, idempotency_key) DO NOTHING
RETURNING *;

-- name: GetOrderByKey :one
SELECT * FROM orders WHERE customer_id = $1 AND idempotency_key = $2;

-- name: GetOrder :one
SELECT * FROM orders WHERE id = $1;

-- name: LockOrder :one
-- Takes the order's row lock. In our lock order (orders, offers, riders) this
-- always comes first, so two transactions can't wait for each other in a circle.
SELECT * FROM orders WHERE id = $1 FOR UPDATE;

-- name: ListOrders :many
-- Newest first. The (created_at, id) pair is the cursor: id breaks ties between
-- orders created at the same moment, so no order is skipped or repeated.
SELECT * FROM orders
WHERE (sqlc.narg(customer_id)::uuid IS NULL OR customer_id = sqlc.narg(customer_id))
  AND (sqlc.narg(restaurant_id)::uuid IS NULL OR restaurant_id = sqlc.narg(restaurant_id))
  AND (sqlc.narg(rider_id)::uuid IS NULL OR rider_id = sqlc.narg(rider_id))
  AND (sqlc.narg(status)::text IS NULL OR status = sqlc.narg(status))
  AND (sqlc.narg(before_at)::timestamptz IS NULL
       OR (created_at, id) < (sqlc.narg(before_at)::timestamptz, sqlc.narg(before_id)::uuid))
ORDER BY created_at DESC, id DESC
LIMIT @page_size;

-- name: TransitionOrder :one
-- One conditional UPDATE. If two requests try to move the same order at once, the
-- second waits for the first, re-checks "status = from_status" on the new row and
-- matches nothing. So exactly one wins, without reading first.
-- The payment check is repeated here so no code path can accept an unpaid order.
UPDATE orders SET
    status         = @to_status::text,
    payment_status = CASE WHEN @to_status = 'CANCELLED' AND payment_status = 'PAID'
                          THEN 'REFUND_PENDING' ELSE payment_status END,
    accepted_at    = CASE WHEN @to_status = 'ACCEPTED'  THEN now() ELSE accepted_at END,
    ready_at       = CASE WHEN @to_status = 'READY'     THEN now() ELSE ready_at END,
    picked_up_at   = CASE WHEN @to_status = 'PICKED_UP' THEN now() ELSE picked_up_at END,
    delivered_at   = CASE WHEN @to_status = 'DELIVERED' THEN now() ELSE delivered_at END,
    cancelled_at   = CASE WHEN @to_status = 'CANCELLED' THEN now() ELSE cancelled_at END,
    updated_at     = now()
WHERE id = @id AND status = @from_status::text
  AND (@to_status <> 'ACCEPTED' OR payment_status = 'PAID')
RETURNING *;

-- name: SetPaymentStatus :exec
UPDATE orders SET payment_status = $2, paid_at = now(), updated_at = now() WHERE id = $1;

-- name: InsertOrderEvent :exec
INSERT INTO order_events (order_id, type, from_status, to_status, actor_role, actor_id, meta)
VALUES ($1, $2, $3, $4, $5, $6, $7);

-- name: InsertPaymentEvent :execrows
-- 0 rows means this event id was already processed. A copy arriving at the same
-- moment waits here until the first one commits, then sees the conflict.
INSERT INTO payment_events (event_id, order_id, type, amount_paise, outcome)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (event_id) DO NOTHING;
