CREATE UNIQUE INDEX IF NOT EXISTS uidx_clicks_idempotency_key
    ON clicks (idempotency_key)
    WHERE idempotency_key <> '';
