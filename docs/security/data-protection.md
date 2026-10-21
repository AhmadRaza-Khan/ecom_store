# Data protection

Spec 34 §5. Laws in scope: Qatar PDPPL (Law 13/2016), UAE PDPL (Decree-Law 45/2021), KSA PDPL,
Bahrain and Oman PDPLs, EU GDPR (EU buyers or merchants). The public texts are on the website:
`/legal/privacy`, `/legal/dpa`, `/legal/terms`, `/legal/cookies`, `/legal/security`.

## Roles

| Data | Sooquna is | The merchant is |
|---|---|---|
| Merchant and staff accounts, billing, website visitors | Controller | — |
| A store's customers, orders, messages, analytics | Processor (on the merchant's instructions, DPA) | Controller |

## Records of processing

| Processing | Data | Purpose | Legal basis | Retention |
|---|---|---|---|---|
| Merchant accounts | name, email, phone, sign-in records, IP | provide the service, security | contract, legitimate interest | account lifetime; sign-in attempts 90 days |
| Store operation (as processor) | buyers' contact details, addresses, orders, payments status (no card data) | run the merchant's store | merchant's instructions | store lifetime (retention.md) |
| Transactional messages | recipient, template, delivery status | order and account emails, WhatsApp | contract | 13 months |
| Marketing email (as processor) | subscribed customers' emails, opens, clicks | merchant campaigns | buyer consent (recorded per channel) | 13 months, then anonymized |
| Storefront analytics (as processor) | pseudonymous visitor and session ids, pages, device, country | merchant reports | consent where required (cookie banner by region) | 13 months |
| Security logs | IP, user agent, actions | fraud prevention, audit | legitimate interest | 90 days – 3 years (retention.md) |
| Website contact form | name, email, message | answer the enquiry | consent | until answered + 12 months |

## Sub-processors

Listed publicly in `/legal/privacy` and `/legal/dpa` (merchants are told by email before a change).

| Sub-processor | Service | Location |
|---|---|---|
| DigitalOcean | servers, managed Postgres | India (Bangalore, blr1) |
| Cloudflare | DNS, CDN/proxy, Turnstile, R2 object storage, web analytics | global |
| SMTP2GO | email delivery | global |
| Meta | WhatsApp messages (when a store enables them) | global |
| Hostinger | Sooquna's own mailbox (info@sooquna.com) | global |

Payment providers and couriers a merchant connects are the merchant's own processors.

## Data residency

Data is stored in India (DigitalOcean blr1). Before onboarding merchants in a country with
localization rules (KSA PDPL transfer rules for certain data), evaluate per country; the platform
is built to run more than one cell (spec 02) if a country requires local hosting.

## Data subject requests

- **Store customers** ask the store. The merchant can export a customer's data (customers >
  privacy export) and erase a customer from the admin; Sooquna helps when asked (DPA).
- **Merchants and staff** email info@sooquna.com; answered within 30 days. Account data can be
  exported; deletion closes the account and follows the store purge.
- **Whole store**: the owner downloads everything from Settings > Store status > Export store data
  (JSON and CSV, without credentials; `internal/storeexport`). Closing and deletion: ops flow, 90 days.

## Breach notification

[incident-response.md](incident-response.md): merchants within 72 hours of becoming aware; the
merchant notifies its customers and authorities where its law requires.
