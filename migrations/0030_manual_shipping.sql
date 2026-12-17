CREATE TABLE manual_shipping_attempts (
    confirmation_id TEXT PRIMARY KEY NOT NULL,
    order_id TEXT NOT NULL UNIQUE REFERENCES orders(id),
    operator TEXT NOT NULL,
    target_digest TEXT NOT NULL,
    state TEXT NOT NULL CHECK (state IN ('ready', 'pending', 'verified', 'conflict')),
    created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
);
