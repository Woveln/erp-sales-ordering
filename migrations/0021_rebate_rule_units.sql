-- 返利规则按销售单位配置：unit_id 为空表示全部单位（旧规则保持原行为）。
-- 同一范围、同一键、同一返利种类，每个单位一条规则；旧的无单位规则继续唯一。

ALTER TABLE rebate_rules ADD COLUMN unit_id INTEGER CHECK (unit_id IS NULL OR unit_id > 0);

-- 唯一索引按 COALESCE(unit_id, 0) 重建：先移除旧的、不带单位的索引，再建带单位的。
DROP INDEX IF EXISTS rebate_rules_category_key;
DROP INDEX IF EXISTS rebate_rules_customer_all_key;
DROP INDEX IF EXISTS rebate_rules_customer_product_key;

CREATE UNIQUE INDEX IF NOT EXISTS rebate_rules_category_key
    ON rebate_rules(category, type_id, COALESCE(unit_id, 0)) WHERE scope = 'category';
CREATE UNIQUE INDEX IF NOT EXISTS rebate_rules_customer_all_key
    ON rebate_rules(customer_id, type_id, COALESCE(unit_id, 0)) WHERE scope = 'customer_all';
CREATE UNIQUE INDEX IF NOT EXISTS rebate_rules_customer_product_key
    ON rebate_rules(customer_id, product_id, type_id, COALESCE(unit_id, 0)) WHERE scope = 'customer_product';
