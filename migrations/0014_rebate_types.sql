CREATE TABLE rebate_types (
    id INTEGER PRIMARY KEY,
    name TEXT NOT NULL UNIQUE
);

INSERT INTO rebate_types (id,name) VALUES (1,'正常返利');

CREATE TABLE customer_product_rebates (
    customer_id INTEGER NOT NULL,
    product_id INTEGER NOT NULL,
    type_id INTEGER NOT NULL REFERENCES rebate_types(id),
    rate_bps INTEGER NOT NULL CHECK (rate_bps BETWEEN 0 AND 10000),
    per_unit_cents INTEGER CHECK (per_unit_cents BETWEEN 0 AND 1000000),
    CHECK (per_unit_cents IS NULL OR rate_bps=0),
    PRIMARY KEY (customer_id,product_id,type_id)
);
