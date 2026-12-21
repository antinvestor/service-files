-- Stable idempotency keys for rows written before the queue existed.
-- Empty keys would collide on the partial unique index added next.
UPDATE clicks
SET idempotency_key = 'legacy:' || id
WHERE idempotency_key = '' OR idempotency_key IS NULL;
