CREATE TABLE order_number_counters (
    day TEXT PRIMARY KEY,
    last_seq INTEGER NOT NULL CHECK (last_seq >= 1)
) WITHOUT ROWID;
