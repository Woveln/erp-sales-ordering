ALTER TABLE manual_shipping_attempts ADD COLUMN rev INTEGER NOT NULL DEFAULT 0;
ALTER TABLE manual_shipping_attempts ADD COLUMN drifted INTEGER NOT NULL DEFAULT 0;
UPDATE manual_shipping_attempts SET drifted=1, conflicted=0
WHERE state='verified' AND verified_digest IS NOT NULL AND conflicted=1;
