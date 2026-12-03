-- 统一返利/搭赠规则模型：新表、旧七表无损迁移与逐行留档。
-- 说明：迁移完成后旧表只读，计算只读取 rebate_rules / gift_rules_v2。

CREATE TABLE IF NOT EXISTS rebate_rules (
    id INTEGER PRIMARY KEY,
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
CREATE UNIQUE INDEX IF NOT EXISTS rebate_rules_category_key
    ON rebate_rules(category, type_id) WHERE scope = 'category';
CREATE UNIQUE INDEX IF NOT EXISTS rebate_rules_customer_all_key
    ON rebate_rules(customer_id, type_id) WHERE scope = 'customer_all';
CREATE UNIQUE INDEX IF NOT EXISTS rebate_rules_customer_product_key
    ON rebate_rules(customer_id, product_id, type_id) WHERE scope = 'customer_product';

CREATE TABLE IF NOT EXISTS gift_rules_v2 (
    id INTEGER PRIMARY KEY,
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
CREATE UNIQUE INDEX IF NOT EXISTS gift_rules_v2_all_key
    ON gift_rules_v2(product_id) WHERE scope = 'all';
CREATE UNIQUE INDEX IF NOT EXISTS gift_rules_v2_customer_key
    ON gift_rules_v2(customer_id, product_id) WHERE scope = 'customer';

CREATE TABLE IF NOT EXISTS rule_audit (
    id INTEGER PRIMARY KEY,
    kind TEXT NOT NULL CHECK (kind IN ('rebate','gift')),
    rule_id INTEGER NOT NULL,
    version INTEGER NOT NULL,
    action TEXT NOT NULL CHECK (action IN ('save','delete')),
    payload TEXT NOT NULL,
    actor TEXT NOT NULL,
    created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS rule_audit_rule ON rule_audit(kind, rule_id);

CREATE TABLE IF NOT EXISTS legacy_rule_records (
    id INTEGER PRIMARY KEY,
    batch TEXT NOT NULL,
    source_table TEXT NOT NULL,
    source_key TEXT NOT NULL,
    payload TEXT NOT NULL,
    target_kind TEXT,
    target_id INTEGER,
    note TEXT,
    archived_at TEXT NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS legacy_rule_records_key
    ON legacy_rule_records(batch, source_table, source_key);

-- 1. 客户指定商品分种类返利（最高优先级层）。
INSERT OR IGNORE INTO rebate_rules(scope,customer_id,product_id,type_id,rate_bps,per_unit_cents,enabled,starts_on,ends_on,version,source,updated_by,updated_at)
SELECT 'customer_product',customer_id,product_id,type_id,rate_bps,per_unit_cents,1,NULL,NULL,1,'migration','migration',strftime('%Y-%m-%dT%H:%M:%fZ','now')
FROM customer_product_rebates;

-- 2. 旧组合规则中的返利部分（仅当同坐标没有分种类返利时生效）。
INSERT OR IGNORE INTO rebate_rules(scope,customer_id,product_id,type_id,rate_bps,per_unit_cents,enabled,starts_on,ends_on,version,source,updated_by,updated_at)
SELECT 'customer_product',customer_id,product_id,1,rebate_bps,rebate_per_unit_cents,enabled,starts_on,ends_on,1,'migration','migration',strftime('%Y-%m-%dT%H:%M:%fZ','now')
FROM customer_product_rules
WHERE NOT EXISTS (
    SELECT 1 FROM customer_product_rebates r
    WHERE r.customer_id=customer_product_rules.customer_id
      AND r.product_id=customer_product_rules.product_id AND r.type_id=1
);

-- 3. 客户全部商品返利（仅正常返利）。
INSERT OR IGNORE INTO rebate_rules(scope,customer_id,type_id,rate_bps,enabled,version,source,updated_by,updated_at)
SELECT 'customer_all',customer_id,1,rate_bps,1,1,'migration','migration',strftime('%Y-%m-%dT%H:%M:%fZ','now')
FROM rebate_rates;

-- 4. 客户类别返利（仅正常返利）。
INSERT OR IGNORE INTO rebate_rules(scope,category,type_id,rate_bps,enabled,starts_on,ends_on,version,source,updated_by,updated_at)
SELECT 'category',category,1,rate_bps,enabled,starts_on,ends_on,1,'migration','migration',strftime('%Y-%m-%dT%H:%M:%fZ','now')
FROM customer_category_rebates;

-- 5. 旧组合规则中的搭赠（有赠品单档，无赠品则整组阻断）。
INSERT OR IGNORE INTO gift_rules_v2(scope,customer_id,product_id,no_auto_gift,tiers_json,enabled,starts_on,ends_on,version,source,updated_by,updated_at)
SELECT 'customer',customer_id,product_id,
       CASE WHEN gift_product_id IS NULL THEN 1 ELSE 0 END,
       CASE WHEN gift_product_id IS NULL THEN '[]' ELSE json_array(json_object(
           'buy_quantity',buy_quantity,'gift_product_id',gift_product_id,
           'gift_quantity',gift_quantity,'label',COALESCE(label,'客户搭赠'),
           'repeat',CASE WHEN repeat_gift=1 THEN json('true') ELSE json('false') END,
           'max_uses',max_gift_uses)) END,
       enabled,starts_on,ends_on,1,'migration','migration',strftime('%Y-%m-%dT%H:%M:%fZ','now')
FROM customer_product_rules;

-- 6. 商品通用搭赠（接管同商品旧表数据）。
INSERT OR IGNORE INTO gift_rules_v2(scope,product_id,no_auto_gift,tiers_json,enabled,starts_on,ends_on,version,source,updated_by,updated_at)
SELECT 'all',product_id,0,tiers_json,enabled,starts_on,ends_on,1,'migration','migration',strftime('%Y-%m-%dT%H:%M:%fZ','now')
FROM product_gift_defaults;

-- 7. 旧 gift_rules 归组为长期有效的通用搭赠；同门槛多行按 buy_quantity DESC,id 取一条。
INSERT OR IGNORE INTO gift_rules_v2(scope,product_id,no_auto_gift,tiers_json,enabled,version,source,updated_by,updated_at)
SELECT 'all',g.buy_product_id,0,
       (SELECT json_group_array(json_object(
            'buy_quantity',t.buy_quantity,'gift_product_id',t.gift_product_id,
            'gift_quantity',t.gift_quantity,'label',t.label,
            'repeat',json('true'),'max_uses',NULL))
         FROM (SELECT DISTINCT buy_quantity,gift_product_id,gift_quantity,label
               FROM gift_rules x
               WHERE x.buy_product_id=g.buy_product_id
                 AND x.id=(SELECT MIN(y.id) FROM gift_rules y
                           WHERE y.buy_product_id=x.buy_product_id AND y.buy_quantity=x.buy_quantity)
               ORDER BY buy_quantity DESC) t),
       1,1,'migration','migration',strftime('%Y-%m-%dT%H:%M:%fZ','now')
FROM gift_rules g
WHERE NOT EXISTS (SELECT 1 FROM product_gift_defaults p WHERE p.product_id=g.buy_product_id)
  AND NOT EXISTS (SELECT 1 FROM gift_rules_v2 v WHERE v.scope='all' AND v.product_id=g.buy_product_id)
GROUP BY g.buy_product_id;

-- 8. 原始数据逐行留档：七张旧表 + 返利种类字典。
INSERT OR IGNORE INTO legacy_rule_records(batch,source_table,source_key,payload,target_kind,target_id,note,archived_at)
SELECT '0018','customer_category_rebates',r.category,
       json_object('category',r.category,'rate_bps',r.rate_bps,'enabled',r.enabled,'starts_on',r.starts_on,'ends_on',r.ends_on,'updated_at',r.updated_at),
       'rebate_rule',(SELECT id FROM rebate_rules WHERE scope='category' AND category=r.category AND type_id=1),
       '客户类别正常返利',strftime('%Y-%m-%dT%H:%M:%fZ','now')
FROM customer_category_rebates r;

INSERT OR IGNORE INTO legacy_rule_records(batch,source_table,source_key,payload,target_kind,target_id,note,archived_at)
SELECT '0018','rebate_rates',CAST(r.customer_id AS TEXT),
       json_object('customer_id',r.customer_id,'rate_bps',r.rate_bps),
       'rebate_rule',(SELECT id FROM rebate_rules WHERE scope='customer_all' AND customer_id=r.customer_id AND type_id=1),
       '客户全部商品正常返利',strftime('%Y-%m-%dT%H:%M:%fZ','now')
FROM rebate_rates r;

INSERT OR IGNORE INTO legacy_rule_records(batch,source_table,source_key,payload,target_kind,target_id,note,archived_at)
SELECT '0018','customer_product_rules',r.customer_id || '-' || r.product_id,
       json_object('customer_id',r.customer_id,'product_id',r.product_id,'rebate_bps',r.rebate_bps,
                   'rebate_per_unit_cents',r.rebate_per_unit_cents,'gift_product_id',r.gift_product_id,
                   'buy_quantity',r.buy_quantity,'gift_quantity',r.gift_quantity,'label',r.label,
                   'enabled',r.enabled,'starts_on',r.starts_on,'ends_on',r.ends_on,
                   'repeat_gift',r.repeat_gift,'max_gift_uses',r.max_gift_uses),
       'rebate_rule',(SELECT id FROM rebate_rules WHERE scope='customer_product' AND customer_id=r.customer_id AND product_id=r.product_id AND type_id=1),
       CASE WHEN EXISTS (SELECT 1 FROM customer_product_rebates o WHERE o.customer_id=r.customer_id AND o.product_id=r.product_id AND o.type_id=1)
            THEN '返利部分已被客户指定商品分种类返利覆盖' ELSE '客户指定商品正常返利' END,
       strftime('%Y-%m-%dT%H:%M:%fZ','now')
FROM customer_product_rules r;

INSERT OR IGNORE INTO legacy_rule_records(batch,source_table,source_key,payload,target_kind,target_id,note,archived_at)
SELECT '0018','customer_product_rebates',r.customer_id || '-' || r.product_id || '-' || r.type_id,
       json_object('customer_id',r.customer_id,'product_id',r.product_id,'type_id',r.type_id,
                   'rate_bps',r.rate_bps,'per_unit_cents',r.per_unit_cents),
       'rebate_rule',(SELECT id FROM rebate_rules WHERE scope='customer_product' AND customer_id=r.customer_id AND product_id=r.product_id AND type_id=r.type_id),
       '客户指定商品分种类返利',strftime('%Y-%m-%dT%H:%M:%fZ','now')
FROM customer_product_rebates r;

INSERT OR IGNORE INTO legacy_rule_records(batch,source_table,source_key,payload,target_kind,target_id,note,archived_at)
SELECT '0018','product_gift_defaults',CAST(r.product_id AS TEXT),
       json_object('product_id',r.product_id,'enabled',r.enabled,'starts_on',r.starts_on,'ends_on',r.ends_on,'tiers_json',r.tiers_json,'updated_at',r.updated_at),
       'gift_rule',(SELECT id FROM gift_rules_v2 WHERE scope='all' AND product_id=r.product_id),
       '所有客户商品搭赠',strftime('%Y-%m-%dT%H:%M:%fZ','now')
FROM product_gift_defaults r;

INSERT OR IGNORE INTO legacy_rule_records(batch,source_table,source_key,payload,target_kind,target_id,note,archived_at)
SELECT '0018','gift_rules',CAST(r.id AS TEXT),
       json_object('id',r.id,'label',r.label,'buy_product_id',r.buy_product_id,'buy_quantity',r.buy_quantity,
                   'gift_product_id',r.gift_product_id,'gift_quantity',r.gift_quantity),
       'gift_rule',(SELECT id FROM gift_rules_v2 WHERE scope='all' AND product_id=r.buy_product_id),
       CASE
         WHEN EXISTS (SELECT 1 FROM product_gift_defaults p WHERE p.product_id=r.buy_product_id)
           THEN '迁移前已被商品搭赠记录阻断'
         WHEN r.id <> (SELECT MIN(y.id) FROM gift_rules y WHERE y.buy_product_id=r.buy_product_id AND y.buy_quantity=r.buy_quantity)
           THEN '同门槛重复档位未采用'
         ELSE '并入所有客户商品搭赠'
       END,
       strftime('%Y-%m-%dT%H:%M:%fZ','now')
FROM gift_rules r;

INSERT OR IGNORE INTO legacy_rule_records(batch,source_table,source_key,payload,target_kind,target_id,note,archived_at)
SELECT '0018','rebate_types',CAST(r.id AS TEXT),
       json_object('id',r.id,'name',r.name),
       'rebate_type',r.id,'保留原 ID 与名称继续引用',strftime('%Y-%m-%dT%H:%M:%fZ','now')
FROM rebate_types r;
