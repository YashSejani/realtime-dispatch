-- name: CreateRestaurant :exec
INSERT INTO restaurants (id, name, lat, lng, avg_prep_secs) VALUES ($1, $2, $3, $4, $5);

-- name: CreateRider :exec
INSERT INTO riders (id, name, capacity) VALUES ($1, $2, $3);

-- name: ReleaseAcceptedOffer :execrows
-- Must run before another rider can accept: an order can have only one ACCEPTED offer.
UPDATE offers SET status = 'RELEASED' WHERE order_id = $1 AND status = 'ACCEPTED';

-- name: RestartDispatch :one
-- Takes the rider off the order and starts the 15 minutes of searching again.
UPDATE orders SET rider_id = NULL, assigned_at = NULL, dispatch_from = now(), updated_at = now()
WHERE id = $1 AND status = 'READY'
RETURNING *;
