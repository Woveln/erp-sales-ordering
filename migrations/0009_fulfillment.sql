CREATE TABLE fulfillment_snapshots (
    order_id TEXT NOT NULL REFERENCES orders(id),
    section TEXT NOT NULL CHECK (section IN ('production', 'shipment')),
    attempted_at INTEGER NOT NULL,
    verified_at INTEGER,
    source TEXT NOT NULL,
    entries TEXT CHECK (entries IS NULL OR json_valid(entries)),
    issue TEXT CHECK (issue IS NULL OR issue IN ('unavailable', 'incomplete', 'access_denied', 'format_changed')),
    PRIMARY KEY (order_id, section)
);
