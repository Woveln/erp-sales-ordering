CREATE TABLE policy_import_batches (
    actor TEXT NOT NULL,
    batch_id TEXT NOT NULL,
    request_digest TEXT NOT NULL,
    receipt TEXT NOT NULL CHECK (json_valid(receipt)),
    created_at TEXT NOT NULL,
    PRIMARY KEY (actor, batch_id)
) WITHOUT ROWID;
