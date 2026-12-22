-- name: CreateUser :exec
INSERT INTO users (id, email, password_hash, role) VALUES ($1, $2, $3, $4);

-- name: CreateCustomer :exec
INSERT INTO customers (id, name, lat, lng) VALUES ($1, $2, $3, $4);

-- name: GetLogin :one
SELECT id, role, password_hash FROM users WHERE email = $1;

-- name: GetMe :one
SELECT u.id, u.role, u.email, COALESCE(c.name, r.name, d.name, '')::text AS name
FROM users u
LEFT JOIN customers c ON c.id = u.id
LEFT JOIN restaurants r ON r.id = u.id
LEFT JOIN riders d ON d.id = u.id
WHERE u.id = $1;

-- name: UpsertAdmin :execrows
-- The env is the source of truth for the admin password. The WHERE stops this
-- from ever turning a non-admin account with the same email into an admin.
INSERT INTO users (id, email, password_hash, role) VALUES ($1, $2, $3, 'admin')
ON CONFLICT (email) DO UPDATE SET password_hash = EXCLUDED.password_hash
WHERE users.role = 'admin';
