-- +goose Up
-- When the search for a rider started again, after an admin took the order from its
-- rider. NULL means it started at ready_at. A separate column, so ready_at keeps
-- telling the truth about the kitchen.
ALTER TABLE orders ADD COLUMN dispatch_from timestamptz;

-- +goose Down
ALTER TABLE orders DROP COLUMN dispatch_from;
