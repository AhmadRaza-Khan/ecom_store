# Module 32 — Sample data (removable) and the developer seeder

Spec: `sooquna-specs/32_seed_dummy_data.txt`. (Not to be confused with
`MODULE-32-NOTES.md`, which covers spec 39, "storefront defaults".)

## Layout

| Piece | Where |
|---|---|
| Migration | `db/migrations/202610170052_sample_data.sql`: `seed_batches`, `seed_records` (RLS), `is_sample` on products, customers, orders, collections, pages, articles, discounts; `orders.source = 'sample'`; `store_settings.sample_in_reports` |
| Sample flag (leaf) | `internal/platform/sample`: `With(ctx)` / `Is(ctx)` / `Row(...)` / `Of(...)` |
| Module | `internal/sample`: datasets (`data_*.go`), pictures (`art/`), seeding (`seed.go`), removal (`remove.go`), jobs, routes, provisioning step |
| Fixtures factory | `internal/testutil/factory`: people (en+ar), phones, addresses, `@example.com` emails, in-store EAN-13s |
| Seeder | `cmd/seed` (`make seed ARGS="..."`), load test in `cmd/seed/loadtest.go` |
| Admin | `web/admin/src/components/SampleData.tsx` (Home banner, explore card, removal dialog, badges, reports switch); wizard step 3 in `routes/CreateStore.tsx` |
| Tests | `internal/adminapi/sample_data_test.go` (`TestSampleData`, `TestSampleDatasets`), `internal/testutil/factory`, `internal/sample/art`, `internal/platform/mailer` (`TestReserved`) |

## How "never sends anything" is enforced

Two signals, checked together: the context (`sample.With`, set while
seeding/removing) and the row's `is_sample` flag (so a merchant fulfilling
or refunding a sample order later still sends nothing).

- **Events**: `outbox.Event.Sample`; `Event.SampleWork()` also reads the
  row (and a live `seed_records` entry, so a just-deleted sample row counts).
  Webhooks, invoices, conversion pixels, COD confirmation, review requests,
  marketing flows and gift-card issuing skip sample events.
- **Notifications**: `notify.Send` skips emails/WhatsApp about a sample
  order (`RelatedType = "order"`); `notify.Notify` skips during seeding.
- **Marketing**: campaign audiences, win-back and birthday flows and
  product feeds leave sample customers/products out.
- **Money**: sample payments, refunds and mark-as-paid are `test`
  transactions with provider `sample`; ops GMV and store metrics exclude
  `is_sample`.
- **Reports**: `analytics.SyncOrder` keeps sample orders out of the facts
  unless "Show sample data in reports" is on (`ReportsArgs` re-applies it);
  developer seeding turns it on.
- **Safety net**: the SMTP2GO mailer refuses RFC 2606 / 6761 addresses
  (`example.com/.net/.org`, `.test`, `.example`, `.invalid`, `.localhost`).
  Sample customers and seeded dev users all live there.

## Removal

`DELETE /sample-data?keep_edited=true` queues `sample.remove`: orders →
customers → discounts → collections → products (stock ledger, metafields,
media links, rollups) → articles/blog → pages → pictures → menu items →
settings sample data turned on (grocery pickup and local delivery, the
warranty metafield definition). Items whose `version` moved since seeding
are kept when asked (flag cleared, provenance dropped), except orders and
customers (fake transactions and people always go; a customer a real order
belongs to stays). Ledgers that are append-only for the app (orders,
refunds, payments, customers, consents, inventory adjustments) are removed
by the platform role, every statement scoped to the store and the sample
flag or `test`/`sample` provider. The job verifies zero recorded rows remain
(and zero `is_sample` rows) before marking the batch `removed`.

## Decisions and deviations

- **Pictures**: no licensed photo library exists, so the module draws its
  own (parametric SVG studio illustrations in each variant's colour, no
  text), rasterized by libvips in the worker and imported per store through
  the normal media pipeline. Nothing is hotlinked; the API process never
  links libvips.
- **Sample orders** go through the draft-order engine (`orders.place`,
  shared with `CompleteDraft`): real pricing, tax, stock commits, customer
  stats and discount redemptions; then real fulfil/refund/cancel actions;
  then `BackdateSample` spreads them over 60 days.
- **Returned** orders are delivered orders refunded in full with restock
  (return requests are customer-initiated, feature-gated).
- **Wizard**: step 3 asks "What will you sell?" and offers "Start with
  sample products" (on by default); provisioning queues the seed job.
- **Dev seeder**: dev stores are moved to an active Grow subscription so the
  3-trials-per-owner rule (for real signups) doesn't block a seeded DB.
  Refuses `SOOQUNA_ENV=production` and non-local database hosts unless
  `--allow-db-host` names them.
- **Load test** (`--load-test`): COPY as the platform role, one transaction
  per store, six stores at a time. Invariants: order totals satisfy
  `orders_check`, each item's ledger equals its level, customer stats match.
  It skips pictures, search documents and report facts. Measured: 40 stores ×
  1,000 products × 5,000 orders in 15 s (including creating and provisioning
  the stores), so roughly 6–7 minutes for 1,000 stores.
