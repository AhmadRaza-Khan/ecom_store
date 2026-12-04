# What sooquna.com claims, and the code that makes it true

The site may only claim what ships. Each claim below maps to the code that
implements it. Before adding a claim to `src/i18n/*.ts`, add its row here.
`scripts/check-content.mjs` re-checks the numeric facts and every
integration marked `live` against the Go code on each build.

## Numbers the copy states

| Claim | Where on the site | Source of truth |
|---|---|---|
| 30-day (one month) free trial, no card to start | hero note, pricing, FAQ | `internal/billing/service.go` `DefaultTrialDays`, `StartSubscription` (no payment method needed). Checked by the script. |
| The free trial is of Basic only; Grow and Advanced start from it and are paid from day one | pricing (card buttons and note, intro), FAQ | `internal/billing/service.go` `TrialPlan`; `internal/store/provision.go` `stepSubscription`. Checked by the script (`site.trialPlan`). |
| Plan names, prices, limits, flags | pricing cards and table, FAQ "plans start at…" | `GET /public/v1/plans` at build time (`src/lib/plans.ts`). Nothing typed by hand. |
| 0% transaction fee from Sooquna | pricing, FAQ, local-services section | specs 29 §3 (default 0%); no fee is charged anywhere in `internal/payments` or `internal/billing`. `src/content/site.ts` `transactionFeePercent`. |
| Partner revenue share: 20% for 24 months | /partners | `internal/partner/service.go` `ReferralSharePct`, `ReferralShareMonths`. Checked by the script. |
| App developers keep all of their first USD 1M in app revenue, then 85% | /apps | `internal/apps/charges.go` `AppFeeFreeMinor` (QAR 3,640,000 ≈ USD 1M) and the default `revenue_share_percent` (85) in migration `202612050102_app_store.sql`. |
| Apps by developers are reviewed before listing; you approve what they charge | /apps | `internal/apps/listing.go` (checks, `SubmitListing`), `internal/apps/opsstore.go` `DecideSubmission`; `internal/apps/charges.go` `SetChargeDecision`. |
| Prices in QAR | pricing cards, FAQ | Plans are priced and charged in QAR (`plans.currency`, migration 202610280061); shown as the API returns them, never converted. |
| Enterprise: custom pricing by quote | pricing (fourth card), admin Settings > Plan | Not a plan in billing: the card links to the contact form (topic `enterprise`, `internal/leads` Topics). |

## Integrations (`src/content/integrations.ts`)

| Integration | Status | Code |
|---|---|---|
| SkipCash (cards, Apple Pay; QA) | live | `internal/payments/skipcash.go` |
| QNB (cards, Apple Pay, Google Pay; QA) | live | `internal/payments/qnb.go` |
| Cash on delivery (+ WhatsApp confirmation) | live | `internal/payments/service.go` `ProviderCOD`; `internal/engage/cod.go`; WhatsApp template `cod_confirmation` (`internal/notify/whatsapp/en.json`) |
| Sadad (QA) | live | `internal/payments/sadad.go` |
| MyFatoorah (Gulf, mada/KNET/Benefit/Apple Pay) | live | `internal/payments/myfatoorah.go` |
| Tap Payments | live | `internal/payments/tap.go` |
| PayLater (QA) | live | `internal/payments/paylater.go` |
| Tabby (AE, SA) | live | `internal/payments/tabby.go` |
| Tamara (SA, AE, KW, BH, OM) | live | `internal/payments/tamara.go` |
| Bank transfer / manual methods | live | `internal/payments/service.go` `ProviderBank`, `ProviderManual` |
| Aramex (rates, labels, tracking) | live | `internal/couriers/aramex.go`, `labels.go`, `tracking.go` |
| DHL Express | live | `internal/couriers/dhl.go` |
| NBOX (QA, COD) | live | `internal/couriers/nbox.go` |
| Own delivery zones, time slots, daily capacity | live | `internal/shipping/local.go`, `slots.go` |
| Store pickup | live | `internal/shipping/local.go` |
| Snoonu | coming soon | none yet |
| WhatsApp order updates (own number) | live | `internal/notify/whatsapp.go` (Meta Cloud API, per-store number) |
| Email in the buyer's language | live | `internal/notify/service.go`, `internal/notify/locales/` |
| Google / Meta / TikTok / Snapchat feeds | live | `internal/marketing/feeds.go` |
| GA4, Google Ads, Meta, TikTok, Snapchat pixels | live | `internal/analytics/pixels.go` |

## Capabilities

| Claim | Code |
|---|---|
| Arabic and English storefront, RTL, per-language products/pages/menus | `internal/localize`, `internal/render/localize.go`, `themes/sahil` (`"rtl": true`) |
| Arabic admin; each person picks their language | `web/admin/src/lib/i18n.tsx`, `web/admin/src/locales/ar.ts` |
| Emails and WhatsApp follow the buyer's language | `internal/notify` (locale per message) |
| Arabic or Latin digits, Hijri dates on the storefront | `internal/render/formats.go`, `internal/render/localize.go` |
| Sahil theme, styles Sand / Night / Bloom; cart drawer, quick view, COD badges | `themes/sahil/theme.json`, `config/settings_data.json` presets |
| Visual editor (sections, devices, preview, publish) | module 20, `web/admin/src/routes/online-store/customize/Customize.tsx` |
| Code editor with versions and validation | module 19, `internal/theme` |
| Pages, blog, menus, redirects, contact forms | `internal/content` |
| Custom domain with SSL issued and renewed | `internal/domains`, Caddy on-demand TLS |
| Storefront search and filters | `internal/search` |
| SEO: titles, descriptions, redirects, sitemap | `internal/render/seo.go`, `internal/content` |
| One-page checkout | `internal/checkout` |
| Abandoned checkout recovery by email and WhatsApp | `internal/marketing` recipes, WhatsApp template `abandoned_checkout` |
| Discount codes, automatic discounts, buy X get Y | `internal/discounts` |
| Gift cards (plans with the `gift_cards` flag), store credit | `internal/giftcards`, `internal/orders/refunds.go` |
| Order timeline, manual orders with payment link (invoice) | `internal/orders` (`drafts.go`: `invoice_sent`) |
| Returns and exchanges requested by buyers | `internal/engage/returns.go` |
| Tax invoices and credit notes, PDF, English/Arabic; ZATCA e-invoicing | `internal/invoices` |
| Variants, collections (manual and rule-based), custom fields | `internal/catalog` (`rules.go`, `metafields.go`) |
| Multiple locations, transfers, stock counts, purchase orders | `internal/inventory` |
| CSV import and export (products, customers) | `internal/catalog` CSV, `internal/customers` import/export workers |
| Customer profiles, storefront accounts, segments | `internal/customers`, `internal/account`, `internal/customers/segmentql` |
| Email campaigns with opens and sales | `internal/marketing/campaigns.go` |
| Automations: welcome, win-back, birthday, abandoned cart | `internal/marketing/recipes.go` |
| Reviews, wishlists, back-in-stock alerts, gift messages | `internal/engage` |
| Dashboard, reports with export, live view, traffic sources | `internal/analytics` |
| Staff accounts, roles, permissions, activity log | `internal/authz`, `internal/audit` |
| Passkeys, two-step verification | `internal/identity/webauthn.go`, `mfa.go` |
| Sample products/orders that never email or charge, removable | `internal/sample` (module 32) |
| Unlimited products and orders | no product or order limit in `plans.limits` |
| Partner program: free development stores, collaborator requests, store transfer, partner dashboard, review before revenue share | `internal/partner` (`CreateDevStore`, `RequestCollaborator`, `StartTransfer`, `PartnerStores`, pending partner orgs) |

## Mockups

Product mockups (admin dashboard, order, stock, customer, editor, checkout,
storefronts) are UI illustrations with sample data: QAR amounts, `#SQ-2048`,
Gulf products. They draw only screens and options the platform has; the
checkout uses the platform's standard address fields (address, city,
country).
