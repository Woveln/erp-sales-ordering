CREATE TABLE customer_category_rebates (
    category TEXT PRIMARY KEY,
    rate_bps INTEGER NOT NULL CHECK (rate_bps BETWEEN 0 AND 10000),
    enabled INTEGER NOT NULL CHECK (enabled IN (0,1)),
    starts_on TEXT,
    ends_on TEXT,
    updated_at TEXT NOT NULL
) WITHOUT ROWID;

CREATE TABLE product_gift_defaults (
    product_id INTEGER PRIMARY KEY CHECK (product_id > 0),
    enabled INTEGER NOT NULL CHECK (enabled IN (0,1)),
    starts_on TEXT,
    ends_on TEXT,
    tiers_json TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
