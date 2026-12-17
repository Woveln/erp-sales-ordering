-- Unified PR #89 V2 contract observation, immutable first-read plan, and
-- append-only write/send ledger.
--
-- Canonical PR #89 migration order (Integrator-owned exclusively):
--   0001..0025 : Released v1.0.24 baseline (immutable checksums)
--   0026       : 0026_contract_shipping_progress.sql (shipping-selection-go)
--   0027       : 0027_contract_recovery.sql          (shipping-selection-go)
--   0028       : 0028_policy_purchase_main.sql       (main-unit-policy-go)
--   0029       : 0029_contract_observation_ledger.sql (this migration)
--
-- Legacy records keep protocol_version=0, add_evidence='unknown',
-- observation='legacy' and remain strictly read-only on recovery.

ALTER TABLE contract_claims ADD COLUMN protocol_version INTEGER NOT NULL DEFAULT 0 CHECK (protocol_version IN (0, 2));
ALTER TABLE contract_claims ADD COLUMN add_evidence TEXT NOT NULL DEFAULT 'unknown' CHECK (add_evidence IN ('unknown', 'code200_unbound', 'acknowledged', 'rejected'));
ALTER TABLE contract_claims ADD COLUMN observation TEXT NOT NULL DEFAULT 'legacy' CHECK (observation IN ('legacy', 'unread', 'reading', 'planned', 'observed_unknown'));
ALTER TABLE contract_claims ADD COLUMN candidate_ord TEXT NOT NULL DEFAULT '';
ALTER TABLE contract_claims ADD COLUMN observation_id TEXT NOT NULL DEFAULT '';
ALTER TABLE contract_claims ADD COLUMN plan_digest TEXT NOT NULL DEFAULT '';
ALTER TABLE contract_claims ADD COLUMN plan_count INTEGER NOT NULL DEFAULT 0 CHECK (plan_count >= 0);
ALTER TABLE contract_claims ADD COLUMN inflight_phase TEXT NOT NULL DEFAULT '';
ALTER TABLE contract_claims ADD COLUMN effective_send_json TEXT;
ALTER TABLE contract_claims ADD COLUMN final_evidence_digest TEXT NOT NULL DEFAULT '';
ALTER TABLE contract_claims ADD COLUMN snapshot_digest TEXT NOT NULL DEFAULT '';
ALTER TABLE contract_claims ADD COLUMN add_veto_json TEXT;
ALTER TABLE contract_claims ADD COLUMN plan_generation INTEGER NOT NULL DEFAULT 0 CHECK (plan_generation >= 0);
ALTER TABLE contract_claims ADD COLUMN entry_mode TEXT NOT NULL DEFAULT '';
ALTER TABLE contract_claims ADD COLUMN trusted_remote_customer_id TEXT NOT NULL DEFAULT '';
ALTER TABLE contract_claims ADD COLUMN remote_customer_verified INTEGER NOT NULL DEFAULT 0 CHECK (remote_customer_verified IN (0, 1));
ALTER TABLE contract_claims ADD COLUMN add_request_digest TEXT NOT NULL DEFAULT '';
ALTER TABLE contract_claims ADD COLUMN contract_list_json_text INTEGER NOT NULL DEFAULT 0 CHECK (contract_list_json_text IN (0, 1));
ALTER TABLE contract_claims ADD COLUMN last_observation_seq INTEGER NOT NULL DEFAULT 0 CHECK (last_observation_seq >= 0);
ALTER TABLE contract_claims ADD COLUMN last_observation_digest TEXT NOT NULL DEFAULT '';

CREATE UNIQUE INDEX IF NOT EXISTS contract_claims_candidate_active
    ON contract_claims(instance, candidate_ord)
    WHERE candidate_ord <> '' AND stage NOT IN ('conflict', 'rejected');
CREATE INDEX IF NOT EXISTS contract_claims_observation
    ON contract_claims(order_id, observation_id)
    WHERE observation_id <> '';

-- Immutable first-read bound plan rows (INSERT once per plan_generation, never UPDATE).
CREATE TABLE IF NOT EXISTS contract_detail_plans (
    order_id TEXT NOT NULL,
    plan_generation INTEGER NOT NULL CHECK (plan_generation > 0),
    snapshot_index INTEGER NOT NULL CHECK (snapshot_index >= 0),
    row_id INTEGER NOT NULL CHECK (row_id > 0),
    native_json TEXT NOT NULL CHECK (json_valid(native_json)),
    presence_json TEXT NOT NULL CHECK (json_valid(presence_json)),
    target_json TEXT NOT NULL CHECK (json_valid(target_json)),
    initial_allow_json TEXT NOT NULL CHECK (json_valid(initial_allow_json)),
    deny_json TEXT NOT NULL CHECK (json_valid(deny_json)),
    row_digest TEXT NOT NULL,
    created_at TEXT NOT NULL,
    PRIMARY KEY (order_id, plan_generation, row_id),
    UNIQUE (order_id, plan_generation, snapshot_index)
);
CREATE INDEX IF NOT EXISTS contract_detail_plans_order
    ON contract_detail_plans(order_id, plan_generation);

-- Append-only structured observation ledger (bounded business evidence & digests only;
-- raw HTTP bodies and tokens are never stored here).
CREATE TABLE IF NOT EXISTS contract_observations (
    order_id TEXT NOT NULL,
    observation_seq INTEGER NOT NULL CHECK (observation_seq > 0),
    observation_id TEXT NOT NULL,
    stage TEXT NOT NULL CHECK (stage IN ('receipt', 'first', 'pre_patch', 'post_patch', 'pre_address', 'final')),
    attempt INTEGER NOT NULL DEFAULT 0 CHECK (attempt >= 0),
    remote_ord TEXT NOT NULL DEFAULT '',
    request_digest TEXT NOT NULL DEFAULT '',
    raw_digest TEXT NOT NULL DEFAULT '',
    transport_outcome TEXT NOT NULL,
    http_status INTEGER NOT NULL DEFAULT 0,
    evidence_json TEXT NOT NULL CHECK (json_valid(evidence_json)),
    binding_digest TEXT NOT NULL DEFAULT '',
    prev_digest TEXT NOT NULL DEFAULT '',
    digest TEXT NOT NULL,
    actor TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    PRIMARY KEY (order_id, observation_seq),
    UNIQUE (order_id, observation_id)
);
CREATE INDEX IF NOT EXISTS contract_observations_order_stage
    ON contract_observations(order_id, stage, observation_seq);

-- Append-only write/send ledger for one-shot add / detail_post / shipping_put attempts.
CREATE TABLE IF NOT EXISTS contract_write_ledger (
    order_id TEXT NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('add', 'detail_post', 'shipping_put')),
    attempt INTEGER NOT NULL CHECK (attempt > 0),
    observation_seq INTEGER NOT NULL DEFAULT 0 CHECK (observation_seq >= 0),
    plan_generation INTEGER NOT NULL DEFAULT 0 CHECK (plan_generation >= 0),
    request_digest TEXT NOT NULL,
    effective_subset_json TEXT NOT NULL CHECK (json_valid(effective_subset_json)),
    state TEXT NOT NULL CHECK (state IN ('claimed', 'returned', 'uncertain', 'rejected', 'verified', 'conflict')),
    http_status INTEGER NOT NULL DEFAULT 0,
    transport_outcome TEXT NOT NULL DEFAULT '',
    response_digest TEXT NOT NULL DEFAULT '',
    outcome_json TEXT CHECK (outcome_json IS NULL OR json_valid(outcome_json)),
    prev_digest TEXT NOT NULL DEFAULT '',
    digest TEXT NOT NULL,
    actor TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    PRIMARY KEY (order_id, kind, attempt)
);
CREATE INDEX IF NOT EXISTS contract_write_ledger_order_state
    ON contract_write_ledger(order_id, state, updated_at);

-- Audit log for explicit branch-provenance migrations (e.g. legacy 0026_contract_native_detail).
CREATE TABLE IF NOT EXISTS migration_provenance_log (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    source_branch TEXT NOT NULL,
    source_version INTEGER NOT NULL,
    source_checksum_hex TEXT NOT NULL,
    target_version INTEGER NOT NULL,
    frozen_orders INTEGER NOT NULL DEFAULT 0,
    migrated_at TEXT NOT NULL
);
