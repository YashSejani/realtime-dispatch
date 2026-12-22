-- +goose Up

-- Every actor is a user. customers/restaurants/riders share the user's id, so
-- the JWT "sub" is both the user id and the actor id.
CREATE TABLE users (
    id            uuid PRIMARY KEY,
    email         text UNIQUE,  -- stored lower-case; NULL for eval actors (they only get tokens)
    password_hash text,
    role          text NOT NULL CHECK (role IN ('customer', 'restaurant', 'rider', 'admin')),
    created_at    timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT login_is_complete CHECK ((email IS NULL) = (password_hash IS NULL))
);

CREATE TABLE customers (
    id   uuid PRIMARY KEY REFERENCES users (id) ON DELETE CASCADE,
    name text NOT NULL,
    lat  double precision NOT NULL CHECK (lat BETWEEN -90 AND 90),
    lng  double precision NOT NULL CHECK (lng BETWEEN -180 AND 180)
);

CREATE TABLE restaurants (
    id            uuid PRIMARY KEY REFERENCES users (id) ON DELETE CASCADE,
    name          text NOT NULL,
    lat           double precision NOT NULL CHECK (lat BETWEEN -90 AND 90),
    lng           double precision NOT NULL CHECK (lng BETWEEN -180 AND 180),
    avg_prep_secs integer NOT NULL DEFAULT 600 CHECK (avg_prep_secs > 0)
);

CREATE TABLE menu_items (
    id            uuid PRIMARY KEY,
    restaurant_id uuid NOT NULL REFERENCES restaurants (id) ON DELETE CASCADE,
    name          text NOT NULL,
    price_paise   bigint NOT NULL CHECK (price_paise > 0),
    available     boolean NOT NULL DEFAULT true
);
CREATE INDEX menu_items_by_restaurant ON menu_items (restaurant_id);

CREATE TABLE riders (
    id           uuid PRIMARY KEY REFERENCES users (id) ON DELETE CASCADE,
    name         text NOT NULL,
    capacity     integer NOT NULL DEFAULT 2,
    load         integer NOT NULL DEFAULT 0,  -- pending offers + active orders
    status       text NOT NULL DEFAULT 'OFFLINE' CHECK (status IN ('ONLINE', 'OFFLINE')),
    last_seen_at timestamptz,
    CONSTRAINT capacity_positive CHECK (capacity BETWEEN 1 AND 5),
    -- The last line of defence for "never more than they can carry": even a buggy
    -- query cannot commit a load above capacity.
    CONSTRAINT load_within_capacity CHECK (load >= 0 AND load <= capacity)
);

CREATE TABLE orders (
    id                 uuid PRIMARY KEY,
    customer_id        uuid NOT NULL REFERENCES customers (id),
    restaurant_id      uuid NOT NULL REFERENCES restaurants (id),
    rider_id           uuid REFERENCES riders (id),  -- NULL until a rider accepts
    status             text NOT NULL DEFAULT 'PLACED',
    payment_status     text NOT NULL DEFAULT 'PENDING',
    items_paise        bigint NOT NULL,
    delivery_fee_paise bigint NOT NULL,
    total_paise        bigint NOT NULL,
    surge_multiplier   numeric(3, 2) NOT NULL DEFAULT 1.00 CHECK (surge_multiplier >= 1),
    items              jsonb NOT NULL,
    drop_lat           double precision NOT NULL CHECK (drop_lat BETWEEN -90 AND 90),
    drop_lng           double precision NOT NULL CHECK (drop_lng BETWEEN -180 AND 180),
    idempotency_key    text NOT NULL,
    request_hash       text NOT NULL,
    delay_reason       text,
    dispatch_attempts  integer NOT NULL DEFAULT 0,
    created_at         timestamptz NOT NULL DEFAULT now(),
    paid_at            timestamptz,
    accepted_at        timestamptz,
    ready_at           timestamptz,
    assigned_at        timestamptz,
    picked_up_at       timestamptz,
    delivered_at       timestamptz,
    cancelled_at       timestamptz,
    updated_at         timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT status_valid CHECK (status IN ('PLACED', 'ACCEPTED', 'READY', 'PICKED_UP', 'DELIVERED', 'CANCELLED')),
    CONSTRAINT pay_valid CHECK (payment_status IN ('PENDING', 'PAID', 'REFUND_PENDING')),
    CONSTRAINT money_valid CHECK (total_paise > 0 AND total_paise = items_paise + delivery_fee_paise),
    CONSTRAINT rider_when_picked CHECK (status NOT IN ('PICKED_UP', 'DELIVERED') OR rider_id IS NOT NULL)
);
-- Idempotent creation: a second insert with the same key conflicts here.
CREATE UNIQUE INDEX orders_idem ON orders (customer_id, idempotency_key);
CREATE INDEX orders_by_restaurant ON orders (restaurant_id, created_at DESC);
CREATE INDEX orders_by_rider ON orders (rider_id, created_at DESC) WHERE rider_id IS NOT NULL;
CREATE INDEX orders_ready_unassigned ON orders (ready_at) WHERE status = 'READY' AND rider_id IS NULL;
CREATE INDEX orders_active ON orders (status) WHERE status NOT IN ('DELIVERED', 'CANCELLED');

CREATE TABLE offers (
    id           uuid PRIMARY KEY,
    order_id     uuid NOT NULL REFERENCES orders (id) ON DELETE CASCADE,
    rider_id     uuid NOT NULL REFERENCES riders (id),
    status       text NOT NULL DEFAULT 'PENDING'
                 CHECK (status IN ('PENDING', 'ACCEPTED', 'EXPIRED', 'REJECTED', 'CANCELLED', 'RELEASED')),
    created_at   timestamptz NOT NULL DEFAULT now(),
    expires_at   timestamptz NOT NULL,
    responded_at timestamptz
);
-- Only one rider can be asked at a time...
CREATE UNIQUE INDEX one_pending_offer_per_order ON offers (order_id) WHERE status = 'PENDING';
-- ...and only one offer can ever be the accepted one: no double assignment.
CREATE UNIQUE INDEX one_accepted_offer_per_order ON offers (order_id) WHERE status = 'ACCEPTED';
CREATE INDEX offers_pending_by_rider ON offers (rider_id) WHERE status = 'PENDING';
CREATE INDEX offers_by_order ON offers (order_id, created_at);
CREATE INDEX offers_pending_expiry ON offers (expires_at) WHERE status = 'PENDING';

CREATE TABLE order_events (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    order_id    uuid NOT NULL REFERENCES orders (id) ON DELETE CASCADE,
    type        text NOT NULL,
    from_status text,
    to_status   text,
    actor_role  text NOT NULL CHECK (actor_role IN ('customer', 'restaurant', 'rider', 'admin', 'system')),
    actor_id    uuid,
    meta        jsonb,
    at          timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX order_events_by_order ON order_events (order_id, id);

CREATE TABLE payment_events (
    event_id     text PRIMARY KEY,  -- the provider's event id: a replay conflicts here
    order_id     uuid NOT NULL REFERENCES orders (id) ON DELETE CASCADE,
    type         text NOT NULL,
    amount_paise bigint NOT NULL,
    outcome      text NOT NULL CHECK (outcome IN ('APPLIED', 'AMOUNT_MISMATCH', 'ORDER_CANCELLED', 'IGNORED')),
    received_at  timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE payment_events, order_events, offers, orders, riders, menu_items, restaurants, customers, users;
