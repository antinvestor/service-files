-- Backup raw IP and user agent, then make sure those columns exist so the
-- setup hash step can read them. See apps/redirect/RETENTION.md.
-- One statement: Frame applies each migration file as a single command.
DO $mig$
BEGIN
    IF to_regclass('clicks') IS NULL THEN
        RETURN;
    END IF;

    EXECUTE 'ALTER TABLE clicks ADD COLUMN IF NOT EXISTS ip_address VARCHAR(45) NOT NULL DEFAULT ''''';
    EXECUTE 'ALTER TABLE clicks ADD COLUMN IF NOT EXISTS user_agent TEXT NOT NULL DEFAULT ''''';
    EXECUTE 'ALTER TABLE clicks ADD COLUMN IF NOT EXISTS ip_hash VARCHAR(64) NOT NULL DEFAULT ''''';
    EXECUTE 'ALTER TABLE clicks ADD COLUMN IF NOT EXISTS user_agent_hash VARCHAR(64) NOT NULL DEFAULT ''''';
    EXECUTE 'ALTER TABLE clicks ADD COLUMN IF NOT EXISTS is_bot BOOLEAN NOT NULL DEFAULT FALSE';
    EXECUTE 'ALTER TABLE clicks ADD COLUMN IF NOT EXISTS idempotency_key VARCHAR(80) NOT NULL DEFAULT ''''';

    EXECUTE 'CREATE TABLE IF NOT EXISTS clicks_pii_backup (
        id VARCHAR(50) PRIMARY KEY,
        link_id VARCHAR(50) NOT NULL DEFAULT '''',
        affiliate_id VARCHAR(50) NOT NULL DEFAULT '''',
        ip_address VARCHAR(45) NOT NULL DEFAULT '''',
        user_agent TEXT NOT NULL DEFAULT '''',
        created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
        backed_up_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
    )';

    EXECUTE 'INSERT INTO clicks_pii_backup (id, link_id, affiliate_id, ip_address, user_agent, created_at)
        SELECT c.id,
               COALESCE(c.link_id, ''''),
               COALESCE(c.affiliate_id, ''''),
               COALESCE(c.ip_address, ''''),
               COALESCE(c.user_agent, ''''),
               c.created_at
        FROM clicks c
        WHERE (COALESCE(c.ip_address, '''') <> '''' OR COALESCE(c.user_agent, '''') <> '''')
          AND NOT EXISTS (SELECT 1 FROM clicks_pii_backup b WHERE b.id = c.id)';
END
$mig$;
