CREATE TABLE customer_product_freight (
    customer_id INTEGER NOT NULL CHECK (customer_id > 0),
    product_id INTEGER NOT NULL CHECK (product_id > 0),
    unit_cents INTEGER NOT NULL CHECK (unit_cents BETWEEN 0 AND 1000000),
    PRIMARY KEY (customer_id, product_id)
) WITHOUT ROWID;
