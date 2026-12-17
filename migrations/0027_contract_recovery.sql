-- 独立的合同归属、恢复与明细补写凭证，与 0026 地址状态分开。
-- 不修改历史快照，不回填旧订单；旧未关联记录由恢复逻辑按可能已发处理。
CREATE TABLE IF NOT EXISTS contract_claims (
    order_id TEXT PRIMARY KEY,
    return_revision INTEGER NOT NULL DEFAULT 0,
    instance TEXT NOT NULL,
    contract_number TEXT NOT NULL,
    customer_id INTEGER NOT NULL CHECK (customer_id > 0),
    zhibang_customer_id TEXT NOT NULL,
    payload_digest TEXT NOT NULL,
    mapping_version TEXT NOT NULL DEFAULT '',
    stage TEXT NOT NULL DEFAULT 'checking' CHECK (stage IN ('checking','possibly_sent','confirmed','conflict','rejected')),
    send_attempt INTEGER NOT NULL DEFAULT 0 CHECK (send_attempt >= 0),
    detail_attempt INTEGER NOT NULL DEFAULT 0 CHECK (detail_attempt >= 0),
    detail_plan_revision INTEGER NOT NULL DEFAULT 0,
    detail_status TEXT NOT NULL DEFAULT 'pending' CHECK (detail_status IN ('pending','possibly_sent','completed','manual','blocked')),
    detail_notes_json TEXT,
    add_receipt_json TEXT,
    candidate_ids_json TEXT,
    confirmed_ord TEXT NOT NULL DEFAULT '',
    observed_ord TEXT NOT NULL DEFAULT '',
    observed_number TEXT NOT NULL DEFAULT '',
    conflict_reason TEXT NOT NULL DEFAULT '',
    conflict_detail TEXT NOT NULL DEFAULT '',
    sticky INTEGER NOT NULL DEFAULT 0 CHECK (sticky IN (0,1)),
    operator TEXT NOT NULL DEFAULT '',
    lease_token TEXT,
    lease_generation INTEGER NOT NULL DEFAULT 0,
    lease_until_ms INTEGER,
    revision INTEGER NOT NULL DEFAULT 1 CHECK (revision >= 1),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS contract_claims_confirmed_contract
    ON contract_claims(instance, confirmed_ord) WHERE confirmed_ord <> '';
CREATE INDEX IF NOT EXISTS contract_claims_observed
    ON contract_claims(instance, observed_ord, order_id);
CREATE INDEX IF NOT EXISTS contract_claims_stage
    ON contract_claims(stage, updated_at);

CREATE TABLE IF NOT EXISTS contract_claim_history (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    order_id TEXT NOT NULL,
    revision INTEGER NOT NULL,
    stage TEXT NOT NULL,
    reason TEXT NOT NULL DEFAULT '',
    observed_ord TEXT NOT NULL DEFAULT '',
    detail_json TEXT,
    actor TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS contract_claim_history_order
    ON contract_claim_history(order_id, revision);

CREATE TABLE IF NOT EXISTS contract_detail_progress (
    order_id TEXT NOT NULL,
    claim_revision INTEGER NOT NULL,
    row_id INTEGER NOT NULL,
    line_index INTEGER NOT NULL,
    business_type TEXT NOT NULL,
    row_signature TEXT NOT NULL,
    before_json TEXT NOT NULL CHECK (json_valid(before_json)),
    target_json TEXT NOT NULL CHECK (json_valid(target_json)),
    send_sequence INTEGER NOT NULL DEFAULT 0,
    state TEXT NOT NULL CHECK (state IN ('planned','sent','matched','diff','manual','skipped')),
    readback_json TEXT,
    warning TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL,
    PRIMARY KEY (order_id, row_id, claim_revision)
);
CREATE INDEX IF NOT EXISTS contract_detail_progress_claim
    ON contract_detail_progress(order_id, claim_revision);

CREATE TABLE IF NOT EXISTS contract_shipping_attempts (
    order_id TEXT NOT NULL,
    attempt INTEGER NOT NULL CHECK (attempt > 0),
    selection_json TEXT NOT NULL CHECK (json_valid(selection_json)),
    target_json TEXT NOT NULL CHECK (json_valid(target_json)),
    request_json TEXT NOT NULL CHECK (json_valid(request_json)),
    state TEXT NOT NULL DEFAULT 'possibly_sent' CHECK (state IN ('possibly_sent','returned','verified','conflict','pending')),
    result_json TEXT,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    PRIMARY KEY (order_id, attempt)
);
CREATE INDEX IF NOT EXISTS contract_shipping_attempts_state
    ON contract_shipping_attempts(state, updated_at);

ALTER TABLE contract_shipping_progress ADD COLUMN lease_generation INTEGER NOT NULL DEFAULT 0;
