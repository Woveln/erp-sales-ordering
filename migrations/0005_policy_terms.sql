ALTER TABLE customer_product_rules ADD COLUMN rebate_per_unit_cents INTEGER
    CHECK (rebate_per_unit_cents BETWEEN 0 AND 1000000);
ALTER TABLE customer_product_rules ADD COLUMN enabled INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0,1));
ALTER TABLE customer_product_rules ADD COLUMN starts_on TEXT;
ALTER TABLE customer_product_rules ADD COLUMN ends_on TEXT;
ALTER TABLE customer_product_rules ADD COLUMN repeat_gift INTEGER NOT NULL DEFAULT 1 CHECK (repeat_gift IN (0,1));
ALTER TABLE customer_product_rules ADD COLUMN max_gift_uses INTEGER CHECK (max_gift_uses BETWEEN 1 AND 100000);
