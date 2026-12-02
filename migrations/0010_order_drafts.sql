CREATE TABLE order_drafts (
    id TEXT PRIMARY KEY,
    owner TEXT NOT NULL,
    revision TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    body TEXT NOT NULL CHECK (json_valid(body))
);

CREATE INDEX order_drafts_by_owner ON order_drafts(owner, updated_at DESC);
