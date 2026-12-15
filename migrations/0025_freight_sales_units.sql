DROP TRIGGER customer_product_freight_audit_insert;
DROP TRIGGER customer_product_freight_audit_update;
DROP TRIGGER customer_product_freight_audit_delete;
ALTER TABLE customer_product_freight RENAME TO legacy_customer_product_freight;

CREATE TABLE customer_product_freight (
    customer_id INTEGER NOT NULL CHECK (customer_id > 0),
    product_id INTEGER NOT NULL CHECK (product_id > 0),
    unit_id INTEGER NOT NULL CHECK (unit_id > 0),
    unit_cents INTEGER NOT NULL CHECK (unit_cents BETWEEN 0 AND 1000000),
    PRIMARY KEY (customer_id, product_id, unit_id)
) WITHOUT ROWID;

ALTER TABLE freight_manual_entries ADD COLUMN unit_id INTEGER CHECK (unit_id > 0);
ALTER TABLE customer_product_freight_audit ADD COLUMN unit_id INTEGER CHECK (unit_id > 0);
CREATE INDEX customer_product_freight_audit_unit
    ON customer_product_freight_audit(customer_id, product_id, unit_id, id);

CREATE TRIGGER customer_product_freight_audit_insert
AFTER INSERT ON customer_product_freight
BEGIN
    INSERT INTO customer_product_freight_audit(customer_id, product_id, unit_id, new_unit_cents)
    VALUES (NEW.customer_id, NEW.product_id, NEW.unit_id, NEW.unit_cents);
END;

CREATE TRIGGER customer_product_freight_audit_update
AFTER UPDATE OF unit_cents ON customer_product_freight
WHEN OLD.unit_cents != NEW.unit_cents
BEGIN
    INSERT INTO customer_product_freight_audit(customer_id, product_id, unit_id, old_unit_cents, new_unit_cents)
    VALUES (NEW.customer_id, NEW.product_id, NEW.unit_id, OLD.unit_cents, NEW.unit_cents);
END;

CREATE TRIGGER customer_product_freight_audit_delete
AFTER DELETE ON customer_product_freight
BEGIN
    INSERT INTO customer_product_freight_audit(customer_id, product_id, unit_id, old_unit_cents)
    VALUES (OLD.customer_id, OLD.product_id, OLD.unit_id, OLD.unit_cents);
END;

CREATE VIEW freight_rates AS
SELECT rate.*, (SELECT MAX(id) FROM customer_product_freight_audit audit
                WHERE audit.customer_id=rate.customer_id AND audit.product_id=rate.product_id
                AND audit.unit_id=rate.unit_id) AS revision
FROM customer_product_freight rate;
