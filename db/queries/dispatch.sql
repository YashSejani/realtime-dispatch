-- Lock order in every transaction here: orders, then offers, then riders.

-- name: GetDispatchable :one
-- An order that still needs a rider: READY, unassigned and nobody being asked now.
-- After max_wait we stop looking: the food is cold, and it's up to ops.
SELECT o.id, r.lat, r.lng, o.drop_lat, o.drop_lng
FROM orders o JOIN restaurants r ON r.id = o.restaurant_id
WHERE o.id = @id AND o.status = 'READY' AND o.rider_id IS NULL
  AND COALESCE(o.dispatch_from, o.ready_at) > now() - @max_wait::interval
  AND NOT EXISTS (SELECT 1 FROM offers f WHERE f.order_id = o.id AND f.status = 'PENDING');

-- name: ListAvailableRiders :many
-- Which of these riders have a free slot and were not asked about this order in the
-- last 3 minutes. A rider the order was taken from is never asked again. Only a filter: ReserveSlot checks the capacity again.
SELECT id, load FROM riders
WHERE id = ANY(@ids::uuid[]) AND status = 'ONLINE' AND load < capacity
  AND NOT EXISTS (SELECT 1 FROM offers f WHERE f.order_id = @order_id AND f.rider_id = riders.id
                  AND (f.created_at > now() - interval '3 minutes' OR f.status = 'RELEASED'));

-- name: LockUnassigned :one
-- Locks the order and checks it still needs a rider. A cancel that got the lock
-- first is seen here, because Postgres re-checks the WHERE after waiting.
SELECT id FROM orders WHERE id = $1 AND status = 'READY' AND rider_id IS NULL FOR UPDATE;

-- name: ReserveSlot :execrows
-- Takes one of the rider's slots. Two workers doing this at once for the same rider
-- run one after the other, and the second sees the new load. So the last slot is
-- never given out twice.
UPDATE riders SET load = load + 1 WHERE id = $1 AND status = 'ONLINE' AND load < capacity;

-- name: ReleaseSlot :exec
-- Gives a slot back. Always in the same transaction as the change that ended the
-- offer or the delivery, so it happens exactly once.
UPDATE riders SET load = load - 1 WHERE id = $1;

-- name: InsertOffer :one
-- Fails on one_pending_offer_per_order if someone is already being asked.
INSERT INTO offers (id, order_id, rider_id, expires_at)
VALUES ($1, $2, $3, now() + interval '30 seconds')
RETURNING expires_at;

-- name: MarkNoRider :one
UPDATE orders SET dispatch_attempts = dispatch_attempts + 1, delay_reason = 'NO_RIDER_AVAILABLE'
WHERE id = $1 AND status = 'READY' AND rider_id IS NULL
RETURNING dispatch_attempts, ready_at;

-- name: GetOffer :one
SELECT id, order_id, rider_id, status, (expires_at <= now())::boolean AS overdue FROM offers WHERE id = $1;

-- name: AnswerOffer :execrows
-- A rider's accept or reject. It counts only while the offer is open by the
-- database's clock. ExpireOffer has the opposite time condition and both run under
-- the order's lock, so an offer is either answered or expired, never both.
UPDATE offers SET status = @status::text, responded_at = now()
WHERE id = @id AND status = 'PENDING' AND expires_at > now();

-- name: ExpireOffer :one
UPDATE offers SET status = 'EXPIRED', responded_at = now()
WHERE id = $1 AND status = 'PENDING' AND expires_at <= now()
RETURNING rider_id;

-- name: CancelPendingOffer :one
UPDATE offers SET status = 'CANCELLED', responded_at = now()
WHERE order_id = $1 AND status = 'PENDING'
RETURNING rider_id;

-- name: AssignRider :one
-- "rider_id IS NULL" makes a second rider impossible, whatever happened before.
UPDATE orders SET rider_id = @rider_id::uuid, assigned_at = now(), updated_at = now(), delay_reason = NULL
WHERE id = @id AND rider_id IS NULL AND status = 'READY'
RETURNING *;

-- name: ListOpenOffers :many
SELECT f.id, f.order_id, f.expires_at, r.lat AS pickup_lat, r.lng AS pickup_lng, o.drop_lat, o.drop_lng
FROM offers f JOIN orders o ON o.id = f.order_id JOIN restaurants r ON r.id = o.restaurant_id
WHERE f.rider_id = $1 AND f.status = 'PENDING' AND f.expires_at > now()
ORDER BY f.created_at;

-- name: ListPendingDeadlines :many
SELECT id, expires_at FROM offers WHERE status = 'PENDING';

-- name: ListForgottenOrders :many
-- Orders that need a rider while nobody is being asked. Normally a queue job exists
-- for each; the caller checks that. The 10 seconds leave new orders alone.
SELECT o.id FROM orders o
WHERE o.status = 'READY' AND o.rider_id IS NULL
  AND o.ready_at < now() - interval '10 seconds' AND COALESCE(o.dispatch_from, o.ready_at) > now() - @max_wait::interval
  AND NOT EXISTS (SELECT 1 FROM offers f WHERE f.order_id = o.id AND f.status = 'PENDING')
ORDER BY o.ready_at LIMIT 500;

-- name: ListUpcomingPickups :many
-- What these riders are about to collect. Orders they already picked up don't count:
-- those riders have left the restaurant.
SELECT o.rider_id::uuid AS rider_id, r.lat, r.lng, o.drop_lat, o.drop_lng
FROM orders o JOIN restaurants r ON r.id = o.restaurant_id
WHERE o.rider_id = ANY(@rider_ids::uuid[]) AND o.status = 'READY';

-- name: ListWaitingOrderPlaces :many
-- An order that is being offered already holds a rider's slot, so it isn't short of one.
SELECT r.lat, r.lng FROM orders o JOIN restaurants r ON r.id = o.restaurant_id
WHERE o.status = 'READY' AND o.rider_id IS NULL AND COALESCE(o.dispatch_from, o.ready_at) > now() - interval '15 minutes'
  AND NOT EXISTS (SELECT 1 FROM offers f WHERE f.order_id = o.id AND f.status = 'PENDING');

-- name: ListFreeRiders :many
SELECT id FROM riders WHERE status = 'ONLINE' AND load < capacity;
