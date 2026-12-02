ALTER TABLE orders ADD COLUMN return_revision INTEGER NOT NULL DEFAULT 0;

CREATE TABLE order_resubmissions (
    request_id TEXT PRIMARY KEY,
    order_id TEXT NOT NULL REFERENCES orders(id),
    return_revision INTEGER NOT NULL,
    request_body TEXT NOT NULL,
    previous_snapshot TEXT NOT NULL,
    previous_remark TEXT NOT NULL,
    submitted_at TEXT NOT NULL,
    UNIQUE(order_id, return_revision)
);
