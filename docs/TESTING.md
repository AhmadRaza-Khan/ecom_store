# Testing

How Sooquna is tested (specs 37), how to run each layer, and the rules CI
enforces. New behaviour comes with a test at the lowest layer that can catch
it: a pricing rule is a unit or property test, a permission is an API test,
a merchant journey is an E2E test.

## The layers

| Layer | Where | Run |
|---|---|---|
| Unit + property | `internal/**/_test.go`; property tests use [rapid](https://pkg.go.dev/pgregory.net/rapid) (`*_prop_test.go`: tax, discounts, money, allocation) | `go test ./internal/pricing/...` |
| Integration | services against real Postgres / Valkey / Meilisearch / S3 via testcontainers (`internal/testutil/pgtest`, `valkeytest`, `meilitest`, `s3test`); RLS isolation and concurrency suites run with `-race` | `go test -race ./...` (needs Docker) |
| API + contract | `internal/adminapi`: handler tests through the real router; `TestAPIResponsesMatchOpenAPI` checks every recorded docs example against the OpenAPI document (kin-openapi) | `go test ./internal/adminapi` |
| Renderer | Liquid compatibility golden files, docs examples, theme-check over every first-party theme | `go test ./internal/render` |
| Fuzz | `FuzzNormalizeHost`, `FuzzParse` (Liquid), `FuzzCompile` (segments), `FuzzReader` (CSV), `FuzzAddress`, `FuzzWebhookSignatures`; seeds run with every `go test`, nightly fuzzing in `.github/workflows/fuzz.yml` | `go test ./internal/render -run '^$' -fuzz FuzzParse -fuzztime 1m` |
| Admin frontend | Vitest + Testing Library + MSW (`web/admin/src/**/*.test.ts(x)`, setup in `src/test/`) | `cd web/admin && npm test` |
| E2E | Playwright against the full stack (`e2e/`) | see below |
| Accessibility | axe-core inside the E2E suite (`e2e/tests/a11y.spec.ts`): no serious or critical WCAG 2.1 AA issue on storefront, cart, checkout, admin | part of E2E |
| Visual | `e2e/tests/visual.spec.ts`: storefront and checkout, en + ar, desktop + mobile | part of E2E (`@visual`) |
| Load | k6 scripts in `load/` with the acceptance targets as thresholds | see [load/README.md](../load/README.md) |
| Security | ZAP baseline weekly (`.github/workflows/dast.yml`), semgrep project rules, govulncheck, gitleaks, the fuzz targets above | CI |

Test data comes from factories (`internal/testutil/factory`) and each test's
own store; never from shared mutable fixtures.

## E2E (Playwright)

The suites in `e2e/tests` drive the real sign-up, admin, storefront and
checkout, and read emails from Mailpit:

| Suite | Covers |
|---|---|
| `smoke.spec.ts` `@smoke` | sign up → verify email → onboarding → create store → add product → product live |
| `checkout-cod.spec.ts` `@smoke` | buyer checkout (COD) → confirmation email → merchant confirms, fulfils with tracking → shipping email → cash collected → partial refund → refund email |
| `manual-order.spec.ts` | manual (draft) order with a custom item → marked paid → invoice email |
| `step-up.spec.ts` `@smoke` | a sensitive setting without two-step verification → turn it on → sign in again → back on the setting, form open |
| `staff.spec.ts` | invite → accept from email → a marketing role can't reach orders (navigation and API) |
| `arabic.spec.ts` | Arabic storefront and checkout right-to-left (desktop and mobile), admin language switch |
| `theme-code.spec.ts` | code editor save is live; restoring the file's older version takes it back |
| `theme-editor.spec.ts` | visual editor: drag a section, edit a block, save, storefront updated |
| `partner-transfer.spec.ts` | partner development store transferred to a client, who accepts from the email |
| `a11y.spec.ts`, `visual.spec.ts` | accessibility and screenshots (above) |

Not automated here (no sandbox in the compose stack), checked on staging and
in [MANUAL-QA.md](MANUAL-QA.md): card payments with 3-D Secure in the
gateways' sandboxes, and the custom domain flow (DNS verification and
certificate).

### Running locally

```sh
make dev                                   # dependencies, migrations, api/storefront/worker, admin
# E2E reads every email from Mailpit: the platform must send with MAIL_PROVIDER=smtp
cd e2e && npm ci && npx playwright install chromium
npx playwright test                        # everything
npx playwright test --grep @smoke          # what pull requests run
npx playwright test tests/staff.spec.ts --headed
```

`E2E_CHANNEL=chrome` uses the installed Chrome instead of Playwright's
Chromium. `E2E_DOMAIN`, `E2E_PORT`, `E2E_ADMIN_URL`, `E2E_ACCOUNTS_URL` and
`E2E_MAILPIT_URL` point the suite at another stack (`e2e/lib/env.ts`).

Writing tests: use the `shop` fixture (a checkout-ready store per worker) for
anything that doesn't change the store's theme or settings, `ownShop` for a
store of the test's own. Helpers in `e2e/lib`: `merchant.ts` (sign-up, Admin
API calls, `openAdmin`), `buyer.ts` (cart and COD checkout), `mailpit.ts`
(wait for an email, find a link in it). Find elements by role and visible
label, as a person would.

### Visual baselines

Screenshots differ between machines (fonts), so baselines come from CI's
browser image. A test with no baseline writes one and passes; the e2e
workflow uploads them as the `visual-baselines` artifact. Review the images,
then commit them under `e2e/tests/__screenshots__/`. After an intended visual
change, run the workflow with `grep: @visual` after deleting the changed
baselines, and commit the new ones.

## CI rules (specs 37 §2)

A pull request merges only when:

- Go tests pass with `-race` (`ci.yml` › test);
- coverage of `internal/` doesn't drop: `cmd/covercheck` compares each package
  in `.github/coverage-floors.txt` with its floor. When you add tests, raise
  the floors: `go test -coverpkg=./internal/... -coverprofile=coverage.out ./... && go run ./cmd/covercheck -update`.
  The target for pricing, payments, inventory, tax and auth is 80% or more;
  floors below that are the current state, not the goal;
- lint (golangci-lint), semgrep project rules, govulncheck and gitleaks are clean;
- the OpenAPI snapshot is current (`TestPublicAdminAPI`; regenerate with
  `UPDATE_SNAPSHOTS=1`) and the docs examples' responses match it;
- migrations go up, down and up again, and `lint-rls` passes;
- admin typecheck, translations, Vitest and build pass;
- the Playwright `@smoke` suites pass (`e2e.yml`).

Nightly: every E2E suite on desktop and mobile, and the fuzz targets.

Full CI on a pull request should stay under 15 minutes; nightly suites under 60.

## Flaky tests

A flaky test is never retried away or left failing:

1. Within 24 hours, quarantine it with an owner, a date at most a week out
   and the issue tracking the fix: `testutil.Quarantine(t, "owner", "2026-11-04", "#412 …")`
   in Go, `quarantine("owner", "2026-11-04", "#412 …")` from `e2e/lib/quarantine.ts`
   in Playwright.
2. The test is skipped until that date and fails again after it, so a
   quarantine can't be forgotten.
3. Fix the cause (usually a missing wait on a real signal, shared state or
   time) within the week and remove the quarantine.

CI retries Playwright tests once to report flakiness; a test that passes
only on retry shows as flaky in the report and gets the same treatment.

## Chaos and resilience (staging game days)

Run quarterly and before each major release, on staging, with someone
watching the dashboards and alerts. Each drill has an expected outcome; write
down what happened and file what didn't hold.

| Drill | Expected |
|---|---|
| Kill the worker in the middle of jobs | jobs are picked up again after the River rescue window; no email or webhook sent twice to a customer (idempotency keys) |
| Stop Valkey | the storefront keeps serving pages; note what degrades (sessions, carts, rate limits) and that it all recovers when Valkey returns |
| Slow payment gateway (latency injected at the egress proxy) | checkout shows processing, never charges twice; the reconcile job settles the payment |
| Duplicate and reordered gateway webhooks | one payment recorded per gateway reference |
| Fail the database over during checkouts | in-flight checkouts either complete or return a retryable error; no order without its payment, no oversell |
