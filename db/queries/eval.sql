-- COPY sends all rows in one round trip, so creating hundreds of actors stays fast.

-- name: CopyUsers :copyfrom
INSERT INTO users (id, role) VALUES ($1, $2);

-- name: CopyCustomers :copyfrom
INSERT INTO customers (id, name, lat, lng) VALUES ($1, $2, $3, $4);

-- name: CopyRestaurants :copyfrom
INSERT INTO restaurants (id, name, lat, lng) VALUES ($1, $2, $3, $4);

-- name: CopyMenuItems :copyfrom
INSERT INTO menu_items (id, restaurant_id, name, price_paise) VALUES ($1, $2, $3, $4);

-- name: CopyRiders :copyfrom
INSERT INTO riders (id, name, capacity, status, last_seen_at) VALUES ($1, $2, $3, $4, $5);
