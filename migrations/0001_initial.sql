CREATE TABLE rebate_rates (customer_id INTEGER PRIMARY KEY, rate_bps INTEGER NOT NULL CHECK (rate_bps BETWEEN 0 AND 10000));

CREATE TABLE gift_rules (
    id INTEGER PRIMARY KEY,
    label TEXT NOT NULL,
    buy_product_id INTEGER NOT NULL,
    buy_quantity INTEGER NOT NULL CHECK (buy_quantity > 0),
    gift_product_id INTEGER NOT NULL,
    gift_quantity INTEGER NOT NULL CHECK (gift_quantity > 0)
);

CREATE TABLE orders (
    id TEXT PRIMARY KEY,
    number TEXT NOT NULL UNIQUE,
    customer_id INTEGER NOT NULL,
    state TEXT NOT NULL CHECK (state IN ('pending', 'approved', 'returned', 'cancelled')),
    created_at TEXT NOT NULL,
    approved_at TEXT,
    snapshot TEXT NOT NULL,
    total_cents INTEGER NOT NULL CHECK (total_cents >= 0),
    remark TEXT NOT NULL DEFAULT '',
    request_body TEXT NOT NULL
);

CREATE TABLE rebate_entries (
    id INTEGER PRIMARY KEY,
    order_id TEXT NOT NULL REFERENCES orders(id),
    month TEXT NOT NULL,
    amount_cents INTEGER NOT NULL,
    reason TEXT NOT NULL,
    request_id TEXT UNIQUE
);
CREATE UNIQUE INDEX rebate_confirmation ON rebate_entries(order_id) WHERE request_id IS NULL;
CREATE INDEX rebate_month ON rebate_entries(month);

CREATE TABLE contract_exports (
    order_id TEXT PRIMARY KEY REFERENCES orders(id),
    external_number TEXT NOT NULL UNIQUE,
    zhibang_number TEXT UNIQUE,
    linked_at TEXT
);
