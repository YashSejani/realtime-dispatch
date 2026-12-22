-- name: GetRestaurant :one
SELECT * FROM restaurants WHERE id = $1;

-- name: GetCustomer :one
SELECT * FROM customers WHERE id = $1;

-- name: ListRestaurants :many
SELECT r.* FROM restaurants r JOIN users u ON u.id = r.id
ORDER BY u.created_at DESC, r.id LIMIT $1;

-- name: ListMenuItems :many
SELECT * FROM menu_items WHERE restaurant_id = ANY(@restaurant_ids::uuid[]) AND available ORDER BY name;

-- name: GetMenuItems :many
-- Filtering by restaurant stops a customer ordering another restaurant's item.
SELECT * FROM menu_items WHERE restaurant_id = $1 AND id = ANY(@ids::uuid[]) AND available;
