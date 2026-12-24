-- JetHub 能力补齐：账号手动顺序（order_index）与单账号出口代理（proxy_url）。
ALTER TABLE provider_accounts ADD COLUMN order_index INTEGER NOT NULL DEFAULT 0;
ALTER TABLE provider_accounts ADD COLUMN proxy_url TEXT NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS idx_provider_accounts_order
    ON provider_accounts (provider, order_index, created_at);
