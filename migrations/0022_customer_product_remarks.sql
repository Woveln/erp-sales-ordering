CREATE TABLE customer_product_remarks (
    customer_id INTEGER NOT NULL,
    product_id INTEGER NOT NULL,
    remark TEXT NOT NULL CHECK (length(remark) BETWEEN 1 AND 200),
    version TEXT NOT NULL,
    PRIMARY KEY (customer_id, product_id)
);
