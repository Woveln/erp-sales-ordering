ALTER TABLE manual_shipping_attempts ADD COLUMN verified_digest TEXT;
ALTER TABLE manual_shipping_attempts ADD COLUMN conflicted INTEGER NOT NULL DEFAULT 0;
UPDATE manual_shipping_attempts SET verified_digest=target_digest WHERE state='verified';
UPDATE manual_shipping_attempts SET conflicted=1 WHERE state='conflict';
