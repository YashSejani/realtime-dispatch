-- name: LatestOrder :one
-- The order a customer most likely asks about: the newest one still on its way, or
-- else the newest one.
SELECT id FROM orders WHERE customer_id = $1
ORDER BY (status IN ('DELIVERED', 'CANCELLED')), created_at DESC LIMIT 1;

-- name: ListOrderEvents :many
SELECT type, to_status, at FROM order_events WHERE order_id = $1 ORDER BY id LIMIT 50;

-- name: ListActiveOrders :many
SELECT sqlc.embed(o), sqlc.embed(r) FROM orders o JOIN restaurants r ON r.id = o.restaurant_id
WHERE o.status NOT IN ('DELIVERED', 'CANCELLED') AND o.created_at > now() - interval '24 hours'
ORDER BY o.created_at LIMIT 1000;

-- name: SaveDelayReasons :exec
-- An empty reason means on time and is stored as NULL. The status check skips orders
-- that moved on since they were read.
UPDATE orders SET delay_reason = NULLIF(d.reason, '')
FROM (SELECT unnest(@ids::uuid[]) AS id, unnest(@statuses::text[]) AS status, unnest(@reasons::text[]) AS reason) AS d
WHERE orders.id = d.id AND orders.status = d.status;

-- name: DelayHistory :one
-- What slowed down the orders of the last 24 hours, from their timestamps.
SELECT count(*)::bigint AS orders,
  count(*) FILTER (WHERE o.status = 'DELIVERED')::bigint AS delivered,
  count(*) FILTER (WHERE o.ready_at - o.accepted_at > r.avg_prep_secs * interval '1.3 seconds')::bigint AS kitchen_delay,
  count(*) FILTER (WHERE o.dispatch_attempts > 0 OR o.assigned_at - o.ready_at > interval '1 minute')::bigint AS no_rider_available,
  count(*) FILTER (WHERE o.picked_up_at - o.assigned_at > interval '10 minutes')::bigint AS rider_delayed_to_pickup
FROM orders o JOIN restaurants r ON r.id = o.restaurant_id
WHERE o.created_at > now() - interval '24 hours';
