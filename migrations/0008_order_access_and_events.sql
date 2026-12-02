ALTER TABLE orders ADD COLUMN source TEXT NOT NULL DEFAULT 'staff'
    CHECK (source IN ('staff', 'customer'));

CREATE INDEX orders_by_customer ON orders(customer_id, created_at);

CREATE TABLE order_events (
    id INTEGER PRIMARY KEY,
    order_id TEXT NOT NULL REFERENCES orders(id),
    actor TEXT NOT NULL,
    action TEXT NOT NULL CHECK (action IN ('approved', 'returned', 'cancelled')),
    created_at TEXT NOT NULL
);
