# Security incident response

Spec 34 §6, §5 (breach notification). For outages without a security angle, see spec 36 runbooks.

## Severity

| Sev | Examples | Response |
|---|---|---|
| 1 | Data of more than one store exposed; production credentials leaked; active intrusion | Immediately, around the clock |
| 2 | One store's data exposed; account takeover; payment manipulation | Within 4 hours |
| 3 | Vulnerability reported, not exploited | Per [vulnerability-management.md](vulnerability-management.md) SLAs |

## Steps

1. **Record.** Start a private incident note: time found, who, what is known. Keep every step timestamped.
2. **Contain** (pick what applies):
   - Rotate the exposed secret: `ENCRYPTION_KEYS` (prepend a new key with `sooqunactl secret keyring`,
     keep the old one until re-encrypted), `OAUTH_HMAC_SECRETS`, OAuth signing key
     (`sooqunactl keys rotate`), database role passwords (`ALTER ROLE … PASSWORD`, update the env file),
     R2 / SMTP2GO / Cloudflare / payment provider keys (in their dashboards, then the env file), and `deploy.sh`.
   - Revoke access: a user's sessions (ops console > Users > Revoke sessions), app tokens (the
     store's admin > Apps), the deploy SSH key (GitHub secret and `~deploy/.ssh/authorized_keys`).
   - Block: Cloudflare WAF rule or IP block; freeze a store (ops console); take a host off (Caddy route).
3. **Preserve evidence** before cleaning up: Caddy logs (`/var/log/caddy/*.log`), `journalctl`,
   container logs (`docker compose logs`), audit events (`audit_events`, `platform_audit_events`),
   a database snapshot (DigitalOcean fork).
4. **Eradicate and recover:** fix the cause, deploy, restore data if needed ([../runbooks/restore.md](../runbooks/restore.md)).
5. **Notify** (personal data breach):
   - Affected **merchants within 72 hours** of becoming aware (DPA): what happened, data involved,
     likely consequences, what we did, a contact. Email the store owner; dashboard banner for wide incidents.
   - For Sooquna's own data (merchant accounts) the controller duties are ours: notify the
     authority where required (Qatar: Ministry of Communications and Information Technology,
     Compliance and Data Protection Department; EU: the lead supervisory authority) and the
     affected people when the risk is high.
   - Merchants notify their own customers and authorities (they are the controllers).
6. **Review** within 2 weeks: timeline, cause, what worked, follow-up issues with owners and dates.

## Contacts

| Who | How |
|---|---|
| Security reports | info@sooquna.com (security.txt) |
| DigitalOcean support | cloud.digitalocean.com > Support |
| Cloudflare | dash.cloudflare.com > Support |
| Payment providers | each provider's merchant support (for key revocation) |
