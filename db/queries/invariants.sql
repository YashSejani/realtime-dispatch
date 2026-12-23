-- name: CheckInvariants :one
-- Things that must be true at every moment; every violation count must be 0.
-- It's one statement on purpose: a statement sees one snapshot of the database, so
-- running it in the middle of heavy traffic can't mix old and new rows.
SELECT
  (SELECT count(*) FROM (SELECT 1 FROM offers WHERE status = 'ACCEPTED'
                         GROUP BY order_id HAVING count(*) > 1) x)::bigint AS double_assignments,
  (SELECT count(*) FROM riders WHERE load > capacity)::bigint AS riders_over_capacity,
  -- load must be exactly: open offers + orders being delivered
  (SELECT count(*) FROM riders r
   LEFT JOIN (SELECT rider_id, count(*) AS n FROM offers WHERE status = 'PENDING' GROUP BY rider_id) f ON f.rider_id = r.id
   LEFT JOIN (SELECT rider_id, count(*) AS n FROM orders WHERE status IN ('READY', 'PICKED_UP') GROUP BY rider_id) o ON o.rider_id = r.id
   WHERE r.load <> COALESCE(f.n, 0) + COALESCE(o.n, 0))::bigint AS wrong_rider_loads,
  (SELECT count(*) FROM orders o WHERE o.rider_id IS NOT NULL AND NOT EXISTS
     (SELECT 1 FROM offers f WHERE f.order_id = o.id AND f.rider_id = o.rider_id AND f.status = 'ACCEPTED'))::bigint AS riders_without_accept,
  (SELECT count(*) FROM offers f JOIN orders o ON o.id = f.order_id
   WHERE f.status = 'PENDING' AND (o.status <> 'READY' OR o.rider_id IS NOT NULL))::bigint AS offers_on_settled_orders,
  (SELECT count(*) FROM orders WHERE payment_status = 'PENDING' AND status NOT IN ('PLACED', 'CANCELLED'))::bigint AS unpaid_orders_moving,
  (SELECT count(*) FROM orders)::bigint AS orders_checked,
  (SELECT count(*) FROM riders)::bigint AS riders_checked;
