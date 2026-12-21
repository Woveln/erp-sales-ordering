ALTER TABLE manual_shipping_attempts ADD COLUMN request_id TEXT NOT NULL DEFAULT '';
UPDATE manual_shipping_attempts SET request_id = confirmation_id WHERE state = 'pending';
