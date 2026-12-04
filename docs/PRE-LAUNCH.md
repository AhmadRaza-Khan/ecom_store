# Before public launch

Things to finish before Sooquna is opened to the public. Tick them off here (and commit) as they're done.
Details for each are in `docs/security/launch-gate.md` and `docs/runbooks/restore.md`.

## Owner (accounts, purchases, decisions)

- [ ] **Offsite database backups.** Create a second Cloudflare account, an R2 bucket
      (`sooquna-db-backups`, lifecycle: delete after 35 days) and an Object Read & Write token for it;
      run `age-keygen` on your own computer and keep the private key offline. Then add the `BACKUP_*`
      lines to `/etc/sooquna/sooquna.env` and enable the timer (`docs/runbooks/restore.md`).
- [ ] **Extend `sooquna.store` to at least 2 more years**, with auto-renew (Public Suffix List requirement).
- [ ] **Public Suffix List** entry for `sooquna.store`: pull request to github.com/publicsuffix/list,
      then the `_psl` TXT record (`docs/security/launch-gate.md`).
- [ ] **External penetration test**: no open critical or high findings (scope in `launch-gate.md`).
- [ ] **Two-factor authentication** on every provider account: DigitalOcean, both Cloudflare accounts,
      GitHub, Google, SMTP2GO, Hostinger.
- [ ] R2 `sooquna-private` lifecycle rule: delete `exports/` after 7 days.
- [ ] R2 `sooquna-assets` CORS rule: GET and HEAD from any origin, so storefront 3D viewers can load models
      (specs-v2/68; `[{"AllowedOrigins":["*"],"AllowedMethods":["GET","HEAD"],"AllowedHeaders":["*"],"MaxAgeSeconds":86400}]`).
- [ ] Optional: switch on the 3D model service (`docker compose --profile model3d up -d model3d`, then
      `MODEL3D_URL=http://model3d:7100` in `sooquna.env`) for optimized models, posters and USDZ. Needs about 1 GB of RAM
      while it works.
- [ ] Optional: event destinations (specs-v2/67). AWS: an IAM user allowed only `sts:AssumeRole` (keys in
      `EVENTS_AWS_ACCESS_KEY_ID`/`EVENTS_AWS_SECRET_ACCESS_KEY`, its account in `EVENTS_AWS_ACCOUNT_ID`). Google: a
      service account with no roles of its own (its JSON key in `EVENTS_GCP_CREDENTIALS`). Then try one EventBridge bus
      and one Pub/Sub topic end to end, and a 10k events/min burst into Pub/Sub (backlog under a minute).
- [ ] GraphQL bulk export at scale (specs-v2/56): run `bulkOperationRunQuery` over a store with ~1M products on the
      staging box; it should finish and the JSONL validate (also watch the worker's memory and the time per page).
- [ ] 3D/AR device check (specs-v2/68): a few real merchant models (30 MB GLBs should come out under 8 MB without
      visible loss), then **View in your space** on an iPhone (Quick Look) and an Android phone (Scene Viewer).
- [ ] **Theme CLI downloads (47)**: after the first release with the CLI, check `https://sooquna.com/cli/latest/`
      lists the six archives and `SHA256SUMS`, run `curl -fsSL https://sooquna.com/cli/install.sh | sh` on a Mac and a
      Linux box, then `sooquna login` and `sooquna theme dev --store <a test store>`: a CSS save should show in the
      browser in under a second. On a droplet provisioned before this, create the folder once:
      `sudo install -d -m 755 -o deploy -g deploy /srv/sooquna/cli` (done 2026-12-03), and install the new Caddyfile: copy it to
      `/etc/caddy/Caddyfile`, check it as root with the env loaded (caddy.env is root-only; a bare `caddy validate` fails on
      `email`): `bash -c 'set -a; . /etc/caddy/caddy.env; set +a; caddy adapt --config /etc/caddy/Caddyfile >/dev/null && echo OK'`,
      then `systemctl reload caddy` (Caddyfile installed and reloaded 2026-12-03; release v2026.12.03 deployed).
- [ ] **GitHub App for theme sync (47)** (held until the spec is done): on GitHub, create an organization-owned
      GitHub App named Sooquna (slug `sooquna`) with: permissions Contents read and write, Pull requests read and
      write, Metadata read; event Push (installation events are always sent); callback / redirect URI
      `https://api.sooquna.com/public/v1/github/callback` with "Request user authorization (OAuth) during
      installation" on (the setup URL then stays empty); webhook URL `https://api.sooquna.com/public/v1/github/webhook` with a random secret; "Any
      account" can install it. Generate a private key and a client secret, then set `GITHUB_APP_ID`,
      `GITHUB_APP_SLUG` (just `sooquna`, not a URL), `GITHUB_APP_CLIENT_ID`, `GITHUB_APP_CLIENT_SECRET`, `GITHUB_APP_PRIVATE_KEY` (the PEM, `\n`
      for newlines) and `GITHUB_WEBHOOK_SECRET` in `/etc/sooquna/sooquna.env` for the API and the worker, and restart
      them at the running version: `cd /opt/sooquna && SOOQUNA_VERSION=$(tail -n 1 .versions) docker compose --env-file
      /etc/sooquna/sooquna.env up -d --force-recreate api worker`. Without `GITHUB_APP_ID` the GitHub card stays hidden.
      App created in the `sooquna` organization and set on the server (done 2026-12-03, loaded without errors).
      Still to do: connect a test repository, push, and see the theme change.
- [ ] **QNB payments** (owner + dev): get a QNB test merchant account (merchant.acquiring@qnb.com: e-commerce, Hosted
      Checkout) and run one test order end to end on a store: Settings › Payments › QNB with the TEST merchant ID, API
      password and the gateway address QNB gives. Check that (1) the gateway address passes (it must end in
      `.mastercard.com`), (2) the buyer lands on QNB's payment page (`<gateway>/checkout/pay/<session>`), (3) after paying,
      the order is confirmed on return. If QNB's page needs its checkout.js instead of the direct `/checkout/pay` link,
      the change is in `QNB.Create` (internal/payments/qnb.go). Nothing to deploy beyond the release (migration
      `202612050103_qnb.sql`).
- [ ] **App Store and app billing (43, pass 5)** (held until the spec is done): nothing to configure (the migration
      runs with the release; `AppBillingJob` runs in the worker every 6 h). After deploying: (1) list a test app from a
      partner account and approve it through the ops API `/app-store/submissions/{id}/decision`; (2) from a non-development
      test store, approve a recurring charge (SkipCash sandbox), then run the billing job on the 1st (or wait) and pay the
      apps bill under Settings › Billing; check the partner earning and its payable date; (3) try the kill switch on the
      test app and check its token stops working. Owner: the app revenue share (85% after the first QAR 3.64M per
      partner, 100% before), the 30-day overdue block and the 14-day payable delay are in the partner terms; give
      app reviewers `ops.partners.manage` and the kill switch to `ops.trust.manage` holders.
- [ ] **Theme store (47)** (held until the spec is done): nothing to configure; after deploying, (1) check that
      `https://api.sooquna.com/public/v1/theme-store/listings` lists Sahil, Sufra, Anbar and Dukkan and that the
      /themes page on sooquna.com shows them; (2) with a SkipCash sandbox profile, buy a paid test listing from a test
      store and check the purchase invoice, the license, the theme added to the library, the partner earning with its
      payable date, then a refund from Purchased themes appearing under ops console › Theme store › Refunds; (3) give
      the reviewers the checklist (Lighthouse mobile ≥ 85 and axe on each demo store) and the ops role
      `ops.partners.manage`. Owner: the theme store revenue share (80%) and the 14-day refund window are in the
      partner agreement and the terms.
- [ ] Company details on the website: registered address and CR number
      (`web/marketing/src/content/site.ts`), and a lawyer's review of the legal pages.
- [ ] Optional: Google Safe Browsing API key (`GOOGLE_SAFE_BROWSING_KEY`).
- [x] Reserved IP on the droplet before merchants connect their own domains (then update DNS). Done 2026-11-29:
      64.225.87.212; DNS on the three domains updated. Left: the ops desktop app's Server setting, and the
      deploy host in GitHub secrets if it still holds the old address.
- [ ] Hardware security keys (FIDO2, e.g. YubiKey; two, one spare) for the ops console, then switch off the
      interim software keys (`deploy/ops/README.md` > "Switching to security keys").
- [ ] Full-disk encryption on the laptop that runs the ops console (then stop using `OPS_ALLOW_UNENCRYPTED_DISK`).
- [ ] **Help center support inbox**: set up a helpdesk (Help Scout, Freshdesk or Crisp) and put its address
      in `SUPPORT_INBOX` (`/etc/sooquna/sooquna.env`); until then "Contact support" goes to `CONTACT_INBOX`.
- [ ] **Native review of the Arabic help articles** (`web/marketing/src/content/docs/ar/help`, 71 articles,
      each marked `NEEDS NATIVE REVIEW`), with the rest of the Arabic site.

- [ ] **AI features (54): background removal.** Pin `danielgatis/rembg` to a tested version in
      `deploy/production/docker-compose.yml`, start it (`--profile imagetools`), check memory on the droplet (~1 GB while
      working), then set `IMAGE_TOOLS_URL=http://imagetools:7000` and restart the worker.
- [ ] **AI features (54): smart search.** Decide on `SEARCH_EMBEDDER=huggingface` (multilingual model inside
      Meilisearch; needs more memory and CPU while indexing; raise Meilisearch's `mem_limit`), set it for api, worker and
      storefront, and reindex.
- [ ] **AI features (54): Arabic QA.** A native speaker reviews a set of generated Arabic product descriptions, SEO
      texts and translations (with a glossary) and confirms they read as written in Arabic.
- [ ] **Workflows (55): plan limits.** Confirm the active workflows per plan (Starter 5, Basic 10, Grow 50,
      Advanced 200) and the runs a month (1,000 / 5,000 / 50,000 / 500,000), set in the `workflows` migration.

- [ ] **Push notifications (44)**: `go run ./cmd/vapidkeys`, put `VAPID_PUBLIC_KEY` / `VAPID_PRIVATE_KEY` in
      `/etc/sooquna/sooquna.env` (api and worker), restart. Keep the pair forever (subscriptions depend on it).
- [ ] **Merchant app (44, `sooquna-merchant-app/`, kept out of git)**: Apple Developer Program and Google Play
      Console accounts, an Expo account (EAS builds), the app's store listings; then `mobile_app_versions` rows per
      release (minimum supported version per platform).
- [ ] **POS app (39, `sooquna-pos-app/`, kept out of git)**: an EAS project and store listings
      (`com.sooquna.pos`); on a real tablet in English and Arabic: pair, PIN sign-in, a cash sale with change, a card
      sale, 2 hours offline with 100 sales then reconnect (every order once, stock right), an Arabic receipt on an
      80 mm thermal printer through the print dialog, a shift whose Z-report matches its orders and cash.
- [ ] **Merchant app on real phones (44 Stage B)**: a development build on an iPhone and an Android phone, in English
      and Arabic: fulfil an order with a bought label in under 30 seconds, print a packing slip, a stock count by
      scanning, receive a transfer, a new order with a payment link, a new product from the camera. Then App Store and
      Play review.
- [ ] **AI Builder: Anthropic account**: organisation, billing card, rate-limit tier, and two API keys
      (staging, production). Put the production key in `/etc/sooquna/sooquna.env` as `ANTHROPIC_API_KEY`.
- [ ] **AI Builder: staged rollout**: copy `internal/ai/aiconfig/ai-models.yaml` to
      `/etc/sooquna/ai/ai-models.yaml` on the server (chmod 644), list the pilot stores under `enabled_stores`,
      set `AI_CONFIG_FILE=/etc/sooquna/ai/ai-models.yaml`, restart api and worker. Empty the list to open it to
      every store. Until `ANTHROPIC_API_KEY` is set, the AI Builder is off everywhere.
- [ ] **AI Builder: credits and price**: confirm the credits per plan and the 2.0 cost multiplier in
      `ai-models.yaml` (defaults decided in `internal/ai/AI_NOTES.md`).
- [ ] **AI Builder: native Arabic review** of the system prompt's Arabic guidance and of eval outputs.
- [ ] **AI Builder: lawyer's review** of the AI paragraphs added to the Terms, Privacy policy and DPA.

- [ ] **Platform billing: SkipCash recurring payments.** Ask SkipCash to enable recurring payments on
      Sooquna's own merchant account (separate from any store's). In the ops console, Billing > SkipCash:
      add the sandbox credentials, press Test and pay the 1.00 QAR page with a test card; then subscribe a
      test store to a plan in the sandbox and check the next month's charge arrives (SkipCash's sandbox can
      shorten the interval). Put the webhook URL shown there in SkipCash's portal for both environments.
      Then add the production credentials and switch to production.
- [ ] **Platform billing: the second charge.** On the first real (or long sandbox) subscription, check that
      SkipCash's next charge lands one month after the first payment, matching the period end Sooquna
      sets (ops console › Revenue › Payments). The rest of how recurring payments work is settled (Done).
- [ ] **Platform billing: company details on invoices**: registered address and tax registration number
      (`BILLING_COMPANY_ADDRESS`, `BILLING_COMPANY_TAX_ID` in `/etc/sooquna/sooquna.env`), and
      `billing@sooquna.com` set up to receive replies.
- [ ] **Platform billing: business switches**: trial length (30 days), freeze/close after 14/60 unpaid days,
      payment required after the trial (`BILLING_REQUIRE_PAYMENT_AFTER_TRIAL`). Stores whose trial already
      ended enter dunning when billing is deployed: 14 days to pay before they're frozen.
- [ ] **Marketplaces (62): Amazon test run.** With a real amazon.ae seller account, connect via
      self-authorization, list one product in the SP-API sandbox and then live. Place a test order, ship it
      with tracking, and check Seller Central shows the shipment. Sandbox answers are canned, so this
      confirms the live calls.
- [ ] **Marketplaces (62): optional Sooquna SP-API app.** To offer "Authorize on Amazon" instead of
      self-authorization, register Sooquna as an Amazon SP-API developer (public app, with Amazon's data
      protection review). Then set `AMAZON_SPAPI_APP_ID`, `AMAZON_LWA_CLIENT_ID` and `AMAZON_LWA_CLIENT_SECRET`,
      and the redirect URI `https://api.sooquna.com/public/v1/channels/amazon/callback`.
- [ ] **Marketplaces (62): noon partnership.** Apply to noon (automation@noon.com) as an integration partner
      for its API platform (FBPI / commercial APIs). The noon adapter is built once noon shares its docs.

## Developer

- [ ] **AI Builder evals**: run `AI_EVALS=1 ANTHROPIC_API_KEY=… go test ./internal/adminapi -run TestAIEvals -timeout 2h`
      once the key exists, review `internal/ai/evals/report.json`, and save it as `baseline.json`. Re-run on every
      prompt, tool, router or model-ID change.

- [ ] First monthly restore drill after backups are on (`/opt/sooquna/restore-drill.sh`), result in the runbook.
- [ ] SSH over a private network (Tailscale), then close port 22 to the internet.
- [ ] Spec 37: load tests and the release checklist.

## Done

- [x] SkipCash recurring payments, tested in the sandbox, 2026-11-01: the first payment is charged on
      `startDate`, so Sooquna sends today (a later date only saves the card, and the page shows 0.00);
      `firstPaymentAmount` may be lower than the recurring amount (prorations and promos work); `endDate`
      may be at most 3,650 days after `startDate` (Sooquna sends 9 years).
- [x] Cloudflare Email Address Obfuscation off (sooquna.com, sooquna.qa), 2026-10-21
- [x] Cloudflare minimum TLS 1.2, 2026-10-21
- [x] Restore drill: all 233 tables in 15 s, 2026-10-21
- [x] Tests, CI and local dev on Postgres 18, as production, 2026-10-21
- [x] Ops console on production (interim software key), first operator enrolled, 2026-10-21
