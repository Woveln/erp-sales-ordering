ALTER TABLE orders ADD COLUMN created_by TEXT;
CREATE INDEX orders_created_by ON orders(created_by);
