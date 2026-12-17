CREATE TABLE rebate_rules_next (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    scope TEXT NOT NULL CHECK (scope IN ('category','customer_all','customer_product')),
    category TEXT,
    customer_id INTEGER,
    product_id INTEGER,
    type_id INTEGER NOT NULL REFERENCES rebate_types(id),
    rate_bps INTEGER NOT NULL CHECK (rate_bps BETWEEN 0 AND 10000),
    per_unit_cents INTEGER CHECK (per_unit_cents IS NULL OR (per_unit_cents BETWEEN 0 AND 1000000 AND rate_bps = 0)),
    enabled INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0,1)),
    starts_on TEXT,
    ends_on TEXT,
    version INTEGER NOT NULL DEFAULT 1 CHECK (version >= 1),
    source TEXT NOT NULL DEFAULT 'manual',
    updated_by TEXT,
    updated_at TEXT NOT NULL,
    CHECK (
        (scope = 'category' AND category IS NOT NULL AND customer_id IS NULL AND product_id IS NULL)
        OR (scope = 'customer_all' AND category IS NULL AND customer_id IS NOT NULL AND product_id IS NULL)
        OR (scope = 'customer_product' AND category IS NULL AND customer_id IS NOT NULL AND product_id IS NOT NULL)
    ),
    CHECK (scope = 'customer_product' OR (type_id = 1 AND per_unit_cents IS NULL)),
    CHECK (starts_on IS NULL OR (length(starts_on) = 10 AND starts_on GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]')),
    CHECK (ends_on IS NULL OR (length(ends_on) = 10 AND ends_on GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]')),
    CHECK (starts_on IS NULL OR ends_on IS NULL OR starts_on <= ends_on)
);
CREATE TABLE gift_rules_v2_next (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    scope TEXT NOT NULL CHECK (scope IN ('all','customer')),
    customer_id INTEGER,
    product_id INTEGER NOT NULL CHECK (product_id > 0),
    no_auto_gift INTEGER NOT NULL DEFAULT 0 CHECK (no_auto_gift IN (0,1)),
    tiers_json TEXT NOT NULL DEFAULT '[]',
    enabled INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0,1)),
    starts_on TEXT,
    ends_on TEXT,
    version INTEGER NOT NULL DEFAULT 1 CHECK (version >= 1),
    source TEXT NOT NULL DEFAULT 'manual',
    updated_by TEXT,
    updated_at TEXT NOT NULL,
    CHECK ((scope = 'all' AND customer_id IS NULL) OR (scope = 'customer' AND customer_id IS NOT NULL)),
    CHECK (starts_on IS NULL OR (length(starts_on) = 10 AND starts_on GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]')),
    CHECK (ends_on IS NULL OR (length(ends_on) = 10 AND ends_on GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]')),
    CHECK (starts_on IS NULL OR ends_on IS NULL OR starts_on <= ends_on)
);
DELETE FROM sqlite_sequence WHERE name IN ('rebate_rules_next', 'gift_rules_v2_next', 'rebate_rules', 'gift_rules_v2');
INSERT INTO sqlite_sequence(name, seq)
SELECT 'rebate_rules_next', MAX(
    0,
    COALESCE((SELECT MAX(id) FROM rebate_rules), 0),
    COALESCE((SELECT MAX(rule_id) FROM rule_audit WHERE kind='rebate'), 0),
    COALESCE((SELECT MAX(target_id) FROM legacy_rule_records WHERE target_kind='rebate_rule'), 0)
);
INSERT INTO sqlite_sequence(name, seq)
SELECT 'gift_rules_v2_next', MAX(
    0,
    COALESCE((SELECT MAX(id) FROM gift_rules_v2), 0),
    COALESCE((SELECT MAX(rule_id) FROM rule_audit WHERE kind='gift'), 0),
    COALESCE((SELECT MAX(target_id) FROM legacy_rule_records WHERE target_kind='gift_rule'), 0),
    COALESCE((SELECT COUNT(*) FROM customer_product_rules), 0)
);
DROP TABLE rebate_rules;
ALTER TABLE rebate_rules_next RENAME TO rebate_rules;
CREATE UNIQUE INDEX rebate_rules_category_key ON rebate_rules(category,type_id) WHERE scope='category';
CREATE UNIQUE INDEX rebate_rules_customer_all_key ON rebate_rules(customer_id,type_id) WHERE scope='customer_all';
CREATE UNIQUE INDEX rebate_rules_customer_product_key ON rebate_rules(customer_id,product_id,type_id) WHERE scope='customer_product';
DROP TABLE gift_rules_v2;
ALTER TABLE gift_rules_v2_next RENAME TO gift_rules_v2;
CREATE UNIQUE INDEX gift_rules_v2_all_key ON gift_rules_v2(product_id) WHERE scope='all';
CREATE UNIQUE INDEX gift_rules_v2_customer_key ON gift_rules_v2(customer_id,product_id) WHERE scope='customer';

DROP VIEW freight_rates;
DROP TRIGGER customer_product_freight_audit_insert;
DROP TRIGGER customer_product_freight_audit_update;
DROP TRIGGER customer_product_freight_audit_delete;
DROP TABLE customer_product_freight;
CREATE TABLE customer_product_freight (
    customer_id INTEGER NOT NULL CHECK(customer_id>0),
    product_id INTEGER NOT NULL CHECK(product_id>0),
    unit_cents INTEGER NOT NULL CHECK(unit_cents BETWEEN 0 AND 1000000),
    PRIMARY KEY(customer_id,product_id)
) WITHOUT ROWID;
CREATE TRIGGER customer_product_freight_audit_insert AFTER INSERT ON customer_product_freight
BEGIN
    INSERT INTO customer_product_freight_audit(customer_id,product_id,new_unit_cents)
    VALUES(NEW.customer_id,NEW.product_id,NEW.unit_cents);
END;
CREATE TRIGGER customer_product_freight_audit_update AFTER UPDATE OF unit_cents ON customer_product_freight
WHEN OLD.unit_cents!=NEW.unit_cents
BEGIN
    INSERT INTO customer_product_freight_audit(customer_id,product_id,old_unit_cents,new_unit_cents)
    VALUES(NEW.customer_id,NEW.product_id,OLD.unit_cents,NEW.unit_cents);
END;
CREATE TRIGGER customer_product_freight_audit_delete AFTER DELETE ON customer_product_freight
BEGIN
    INSERT INTO customer_product_freight_audit(customer_id,product_id,old_unit_cents)
    VALUES(OLD.customer_id,OLD.product_id,OLD.unit_cents);
END;
CREATE VIEW freight_rates AS SELECT rate.*,
    (SELECT MAX(id) FROM customer_product_freight_audit audit
     WHERE audit.customer_id=rate.customer_id AND audit.product_id=rate.product_id AND audit.unit_id IS NULL) AS revision
FROM customer_product_freight rate;

ALTER TABLE freight_manual_entries ADD COLUMN policy_quantity TEXT;
ALTER TABLE freight_manual_entries ADD COLUMN unit_name TEXT;
