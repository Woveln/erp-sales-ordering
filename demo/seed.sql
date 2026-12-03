BEGIN IMMEDIATE;
INSERT OR IGNORE INTO rebate_rules(scope,customer_id,type_id,rate_bps,enabled,version,source,updated_by,updated_at)
VALUES ('customer_all',1,1,200,1,1,'seed','demo','2026-01-01T00:00:00+08:00'),
       ('customer_all',2,1,150,1,1,'seed','demo','2026-01-01T00:00:00+08:00');
INSERT OR IGNORE INTO gift_rules_v2(scope,product_id,no_auto_gift,tiers_json,enabled,version,source,updated_by,updated_at)
VALUES ('all',1,0,'[{"buy_quantity":10,"gift_product_id":1,"gift_quantity":2,"label":"买 10 箱赠 2 箱","repeat":true,"max_uses":null}]',1,1,'seed','demo','2026-01-01T00:00:00+08:00');
COMMIT;
