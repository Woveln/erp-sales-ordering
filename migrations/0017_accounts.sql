-- 统一角色模型：以 accounts 表替代 admin_members 与 SALES_ACCOUNT_ACCESS。
-- 客户账号保存本地密码哈希；管理员与审核/财务账号仍使用智邦账号密码登录。
CREATE TABLE accounts (
    username      TEXT COLLATE NOCASE PRIMARY KEY,
    role          TEXT NOT NULL CHECK (role IN ('admin', 'review_finance', 'customer')),
    customer_id   INTEGER,
    customer_name TEXT,
    password_hash TEXT,
    created_at    TEXT NOT NULL,
    created_by    TEXT NOT NULL,
    CHECK (
        (role = 'customer' AND customer_id IS NOT NULL AND password_hash IS NOT NULL)
        OR (role IN ('admin', 'review_finance') AND customer_id IS NULL AND password_hash IS NULL)
    )
);

CREATE UNIQUE INDEX accounts_customer_id ON accounts(customer_id) WHERE customer_id IS NOT NULL;

INSERT OR IGNORE INTO accounts(username, role, customer_id, customer_name, password_hash, created_at, created_by)
SELECT username, 'admin', NULL, NULL, NULL,
       strftime('%Y-%m-%dT%H:%M:%fZ', 'now'), 'migration'
FROM admin_members;

DROP TABLE admin_members;
