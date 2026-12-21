CREATE INDEX IF NOT EXISTS idx_click_ip_hash_link
    ON clicks (link_id, ip_hash, created_at DESC);
