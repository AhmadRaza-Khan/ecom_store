# Retention schedule

Spec 34 §5: data is kept only as long as it's needed, and a job removes it. Times are from the
row's creation unless noted. "Store lifetime" means: kept while the store exists, removed when the
store is purged (90 days after it's closed, ops deletion flow, spec 31).

| Data | Kept | Removed by |
|---|---|---|
| **Commerce records** (products, customers, orders, invoices, content, settings) | Store lifetime; the merchant deletes or erases (customer erasure, spec 10) | merchant actions, store purge |
| Erased customers | Immediately when the merchant erases them: contact details, addresses and event text are anonymized; orders keep their amounts for the merchant's accounts | `customers.Erase` |
| Store activity log (`audit_events`) | 3 years (plan tiers may shorten) | `audit.partitions` (monthly partitions) |
| Platform audit log | 2 years | `audit.partitions` |
| Sign-in attempts | 90 days | `identity` partition job |
| OAuth codes, tokens, sessions | Until expiry | `oauth.cleanup` (hourly) |
| Customer sign-in codes and sessions | Until expiry | `customers.cleanup` |
| Idempotency keys | 24 hours | `idempotency.cleanup` |
| Carts | 1 day after expiry | `checkout` cart sweep |
| API request logs, webhook deliveries | 30 days | `apps.maintenance` (daily partitions) |
| Analytics events | 13 months, or the store's longer setting | `analytics.retention` (partitions) |
| Visitor sessions | 13 months | `retention.purge` |
| Transactional email and WhatsApp log (`messages`) | 13 months | `retention.purge` |
| Marketing email messages | 13 months, then the address and merge values are cleared (counts stay for campaign reports) | `retention.purge` |
| Ad-platform conversion deliveries | 90 days | `retention.purge` |
| Admin notification bell | 180 days | `retention.purge` |
| Email suppressions (bounces, unsubscribes) | Kept: required to keep honouring them | — |
| Store export files | Overwritten per export; the object store's lifecycle rule removes `exports/` after 7 days (owner action: R2 lifecycle on `sooquna-private`, prefix `exports/`) | R2 lifecycle |
| Database backups (offsite) | 35 days | bucket lifecycle rule |
| Closed stores | 90 days after closing, then purged; billing, partner and trust records are kept as a tombstone | ops deletion flow (`OPS_STORE_RETENTION`) |
| Server and proxy logs | Caddy: 5 × 50 MiB per host (rotated); journald defaults | log rotation |

`internal/retention/retention.go` holds the rules without a job of their own; `TestSchedule`
checks each one. A new table holding personal data gets a row here and, if it grows without
bound, a rule there.
