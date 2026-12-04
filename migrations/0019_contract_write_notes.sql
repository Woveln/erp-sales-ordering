-- 智邦合同写入明细字段回查告警：advisory 键回查不一致时只记录，不拒绝关联。
CREATE TABLE IF NOT EXISTS contract_write_notes (
    order_id TEXT NOT NULL,
    kind TEXT NOT NULL,
    detail TEXT NOT NULL,
    created_at TEXT NOT NULL
);
