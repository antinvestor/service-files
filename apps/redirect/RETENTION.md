# Redirect click retention

Click rows store a salted HMAC-SHA256 of the client IP and user agent, plus coarse fields (country, device class, browser, OS, bot flag). Raw IP addresses and user agents are not written to new rows.

## Windows

| Data | Default | Environment |
| --- | --- | --- |
| Hashed click rows | 180 days (`4320h`) | `CLICK_RETENTION` |
| Pre-hash backup of raw IP and user agent (`clicks_pii_backup`) | 30 days (`720h`) | `CLICK_PII_BACKUP_RETENTION` |

Trustage runs `RunMaintenance(RETENTION)` daily and `RunMaintenance(ROLLUP)` hourly. The redirect process does not run its own timer. Both passes are idempotent and take no database locks.

## Migration of existing rows

1. The setup migration copies any row that still has a raw IP or user agent into `clicks_pii_backup` before those columns are cleared.
2. The same setup step then writes `ip_hash` and `user_agent_hash` with `CLICK_HASH_SALT` and blanks the raw columns.
3. The backup is the only remaining copy of the raw values. The retention pass deletes a backup row once it is older than `CLICK_PII_BACKUP_RETENTION` and the live row has been hashed (or the live row is already gone). A backup row whose live click is still unhashed is kept.

`CLICK_HASH_SALT` is required in a secure deployment. Losing the salt makes historical hashes unmatchable with new ones; it does not reveal the raw values.

## What a unique click means

`unique_click_count` counts one visitor per salted IP hash per link per rolling 24 hours. Bots and clicks with no IP are excluded. `affiliate_id` is an opaque owner reference; stawi-jobs stores canonical job ids there. This service does not add affiliate logic.
