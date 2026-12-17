-- 独立持久化合同收货地址设置/核对进度，与订单审核、返利和合同明细补写分开。
-- instance+contract_ord 唯一，防止同一智邦合同被多个订单重复设址；进程重启后仍先查后判。
CREATE TABLE IF NOT EXISTS contract_shipping_progress (
    order_id TEXT PRIMARY KEY,
    return_revision INTEGER NOT NULL DEFAULT 0,
    instance TEXT NOT NULL,
    contract_ord TEXT NOT NULL,
    contract_number TEXT NOT NULL,
    customer_id INTEGER NOT NULL CHECK (customer_id > 0),
    zhibang_customer_id TEXT NOT NULL,
    selection_json TEXT NOT NULL CHECK (json_valid(selection_json)),
    status TEXT NOT NULL CHECK (status IN ('pending_verification','conflict','verified')),
    reason TEXT NOT NULL DEFAULT '',
    detail_status TEXT NOT NULL DEFAULT 'pending' CHECK (detail_status IN ('pending','completed')),
    attempt INTEGER NOT NULL DEFAULT 0 CHECK (attempt >= 0),
    revision INTEGER NOT NULL DEFAULT 1 CHECK (revision >= 1),
    sticky INTEGER NOT NULL DEFAULT 0 CHECK (sticky IN (0,1)),
    lease_token TEXT,
    lease_until TEXT,
    last_read_json TEXT,
    notes_json TEXT,
    operator TEXT,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS contract_shipping_progress_contract
    ON contract_shipping_progress(instance, contract_ord);
CREATE INDEX IF NOT EXISTS contract_shipping_progress_status
    ON contract_shipping_progress(status, updated_at);
