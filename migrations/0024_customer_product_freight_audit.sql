CREATE TABLE customer_product_freight_audit (
    id INTEGER PRIMARY KEY,
    customer_id INTEGER NOT NULL,
    product_id INTEGER NOT NULL,
    old_unit_cents INTEGER,
    new_unit_cents INTEGER,
    actor TEXT,
    batch_id TEXT,
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

CREATE INDEX customer_product_freight_audit_coordinate
    ON customer_product_freight_audit(customer_id, product_id, id);

CREATE TRIGGER customer_product_freight_audit_insert
AFTER INSERT ON customer_product_freight
BEGIN
    INSERT INTO customer_product_freight_audit(customer_id, product_id, new_unit_cents)
    VALUES (NEW.customer_id, NEW.product_id, NEW.unit_cents);
END;

CREATE TRIGGER customer_product_freight_audit_update
AFTER UPDATE OF unit_cents ON customer_product_freight
WHEN OLD.unit_cents != NEW.unit_cents
BEGIN
    INSERT INTO customer_product_freight_audit(customer_id, product_id, old_unit_cents, new_unit_cents)
    VALUES (NEW.customer_id, NEW.product_id, OLD.unit_cents, NEW.unit_cents);
END;

CREATE TRIGGER customer_product_freight_audit_delete
AFTER DELETE ON customer_product_freight
BEGIN
    INSERT INTO customer_product_freight_audit(customer_id, product_id, old_unit_cents)
    VALUES (OLD.customer_id, OLD.product_id, OLD.unit_cents);
END;
