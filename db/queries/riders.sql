-- name: MarkRiderOnline :execrows
-- Runs only when a rider comes online, not on every ping.
UPDATE riders SET status = 'ONLINE', last_seen_at = sqlc.arg(seen)::timestamptz WHERE id = sqlc.arg(id);

-- name: MarkRidersOffline :execrows
-- Each rider comes with the time of the last ping we know of. If Postgres has a
-- newer time, the rider came back while this was on its way, so they stay ONLINE.
-- Both times come from the same ping, so clock differences between the app and the
-- database can't matter. Redis keeps whole milliseconds, hence the extra one.
UPDATE riders SET status = 'OFFLINE'
FROM (SELECT unnest(sqlc.arg(ids)::uuid[]) AS id, unnest(sqlc.arg(seen)::timestamptz[]) AS seen) AS gone
WHERE riders.id = gone.id AND riders.status = 'ONLINE' AND riders.last_seen_at < gone.seen + interval '1 millisecond';

-- name: ListOnlineRiders :many
SELECT id FROM riders WHERE status = 'ONLINE';

-- name: ListActiveDeliveries :many
-- Orders that a rider is on the way with, to rebuild Redis on boot.
SELECT o.id, o.rider_id, o.status, o.ready_at, o.drop_lat, o.drop_lng, r.lat AS pickup_lat, r.lng AS pickup_lng
FROM orders o JOIN restaurants r ON r.id = o.restaurant_id
WHERE o.rider_id IS NOT NULL AND o.status IN ('READY', 'PICKED_UP');
