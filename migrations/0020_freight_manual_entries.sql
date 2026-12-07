-- 手填明细运费留痕：订单提交成功时每行存一条，供运费清单回看与「采纳」为正式规则。
-- 金额仍是整数分/单位；quantity 为订单行数量，unit_cents × quantity 即该行运费。
CREATE TABLE IF NOT EXISTS freight_manual_entries (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    order_id TEXT NOT NULL,
    order_number TEXT NOT NULL,
    customer_id INTEGER NOT NULL CHECK (customer_id > 0),
    product_id INTEGER NOT NULL CHECK (product_id > 0),
    unit_cents INTEGER NOT NULL CHECK (unit_cents BETWEEN 0 AND 1000000),
    quantity INTEGER NOT NULL CHECK (quantity > 0),
    created_at TEXT NOT NULL,
    created_by TEXT
);
CREATE INDEX IF NOT EXISTS freight_manual_entries_recent
    ON freight_manual_entries(created_at DESC, id DESC);
