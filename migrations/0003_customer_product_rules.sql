CREATE TABLE customer_product_rules (
    customer_id INTEGER NOT NULL CHECK (customer_id > 0),
    product_id INTEGER NOT NULL CHECK (product_id > 0),
    rebate_bps INTEGER NOT NULL CHECK (rebate_bps BETWEEN 0 AND 10000),
    gift_product_id INTEGER CHECK (gift_product_id > 0),
    buy_quantity INTEGER CHECK (buy_quantity BETWEEN 1 AND 100000),
    gift_quantity INTEGER CHECK (gift_quantity BETWEEN 1 AND 100000),
    label TEXT,
    updated_at TEXT NOT NULL,
    CHECK (
        (gift_product_id IS NULL AND buy_quantity IS NULL AND gift_quantity IS NULL AND label IS NULL)
        OR (gift_product_id IS NOT NULL AND buy_quantity IS NOT NULL AND gift_quantity IS NOT NULL AND label IS NOT NULL)
    ),
    PRIMARY KEY (customer_id, product_id)
) WITHOUT ROWID;
