# V2 module 47: theme CLI, GitHub sync, theme store (build notes)

Spec: `specs-v2/47_theme_cli_github_theme_store.txt`. Built in three passes: **1 the CLI** (this pass), 2 GitHub
sync, 3 the theme store. Deferred items are also in `docs/DEFERRED.md`.

## Pass 1: the CLI

### Where things are

- **Program** `cmd/sooquna` → `internal/cli` (`Run(ctx, env, args)`): `login`, `logout`, `version`,
  `theme init | dev | push | pull | check | package | list | publish | delete | share`. `app …` is reserved (43).
  A 13 MB static binary; it doesn't link the platform (no database, renderer or server packages).
- **Sign-in** (`internal/cli/auth.go`): public OAuth client `sooquna-cli` (`oauth.CLIClient`, upserted by the API at
  start), authorization code + PKCE S256 through the browser to a one-time loopback listener
  (`http://127.0.0.1:<port>/callback`, RFC 8252; fosite matches loopback redirects ignoring the port), first-party
  scopes, refresh tokens. Credentials in the OS keychain (`zalando/go-keyring`), else a 0600 file in
  `$XDG_CONFIG_HOME/sooquna`.
- **Devices** (`cli_devices`, migration `202612040095_theme_cli.sql`; `internal/oauth/clidevices.go`; routes in
  `internal/adminapi/clidevices.go`): after login the CLI registers the computer (`POST /me/cli-devices`, only the
  CLI client may), touches it at most daily, and the user lists and signs out computers
  (`GET/DELETE /me/cli-devices`). Signing out revokes **only the CLI's** refresh families of that session (the
  browser session it signed in through also carries the admin's tokens).
- **API used**: the admin API as the user, with their permissions (like the mobile app), store by handle via
  `GET /me/stores`. New theme endpoints (`internal/theme/cli.go`):
  - `POST /themes/development?name=` (zip body): a development theme (`role development`, never published, up to
    20 per store, not counted in the 20 themes);
  - `POST /themes/{id}/files/batch` (`{files: [{path, content | content_base64 | delete}]}`, 1–50): each file is
    checked against the theme with the batch applied; failures are reported per file with line numbers and the
    rest saved; one audit entry per batch (also when nothing changed), one page-cache purge and live event;
  - `GET /themes/{id}/files/raw?path=`: any file as bytes (fonts and images too).
  The spec's `files:batch` is `files/batch` (a colon inside a path segment fights the router).
- **Sync**: checksums are the platform's (`themepkg.Sha`, sha256 of the bytes), compared with `GET /themes/{id}/files`;
  only differing files move. Pushes send layouts, templates and config last so their references exist when checked.
  Filters: `--only`/`--ignore` globs (`*`, `dir/`, `**`) and `.sooqunaignore`; only theme paths count.
- **`theme dev`** (`internal/cli/dev.go`): finds or makes "Development (hostname)", pushes the diff, gets a preview
  link (`POST /themes/{id}/preview`), then:
  - a local reverse proxy to the storefront with the preview cookie and query (real store data, rendered by the
    platform's renderer), rewriting redirects, absolute links and cookies to the local address, removing CSP, and
    injecting a live-reload script before `</body>`;
  - a 150 ms polling watcher (no fsnotify dependency, works on every OS and network drives) that uploads a batch
    and tells pages over SSE: CSS-only changes swap stylesheets, others reload. Test: CSS event well under 1 s.
- **`theme check`** runs `themepkg.Check` with **`internal/theme/liquidsyntax`**: Sooquna's Liquid preprocessing
  (moved out of `internal/render`, which now calls it) and a parse-only engine knowing the same tags. Linking the
  renderer would make the CLI 47 MB and pull in the server. `TestSyntaxTagsMatch` keeps the tag lists equal and
  `TestSyntaxCheckAgreesWithParse` compares both on every file of the four themes and broken samples.
- **Distribution**: `make cli` builds Linux, macOS and Windows (amd64, arm64) archives, `SHA256SUMS` and
  `install.sh` into `dist/cli`; the release workflow signs `SHA256SUMS` (cosign keyless bundle) and ships it;
  `deploy.sh` installs it at `/srv/sooquna/cli/<version>`, moves `latest` and `install.sh` (not on rollback);
  Caddy serves `sooquna.com/cli/`. `curl -fsSL https://sooquna.com/cli/install.sh | sh` checks the checksum.
- **Admin**: Storefront › Themes marks development themes (no Publish), and the "Building your own theme?" card
  shows the CLI commands, the docs link and the user's signed-in computers with Sign out.
- **Docs**: developer docs `docs/themes/cli` (install, sign-in, dev, push/pull flags, `.sooqunaignore`, check,
  package, troubleshooting); the workflow page; help `online-store/themes` (en/ar).

### Decisions

- **Loopback + PKCE, no device code**: the spec allows either; the loopback flow needs no new grant type in fosite
  and the browser is on the same computer as the CLI anyway (it opens the local preview).
- **The user's own permissions**, not an app token: the CLI is a staff tool; collaborators work the same way.
- **Proxy to the real storefront** instead of rendering locally: the spec's "renders via our renderer … proxy shows
  real store data" — pages are the platform's own render of the development theme, so what you see is what
  shoppers will get.
- **Polling, not fsnotify**: no new dependency, same behaviour everywhere; 150 ms is inside the 1 s target.
- **Development themes can't be published** (existing `ErrDevTheme`): push to an unpublished theme, then publish.

### Tests

- `internal/cli`: globs and filters, zips, login (PKCE, state check, keychain, device registration, logout),
  init/push/pull/clean/only/nodelete/live guard/unpublished/publish/share/delete against a fake platform, check and
  package, the dev proxy (script injection, links, cookies, CSP, redirects, preview cookie) and CSS vs reload events.
- `internal/oauth`: the CLI signs in on a random loopback port; other redirects are refused; devices; sign-out ends
  the CLI's refresh tokens and keeps the admin's.
- `internal/adminapi/theme_cli_test.go`: the real CLI against the real admin API: pull with byte-identical fonts,
  matching checksums, the development theme (made once, not publishable), a mixed push with a refused file, batch
  limits and validation, raw files, view-only staff, other stores.
- `internal/render`: the syntax checker agrees with the renderer.

## Pass 2: GitHub sync (§2)

### What's built

- **GitHub App client** (`internal/platform/github`): app JWTs (RS256), cached installation tokens, the OAuth code
  exchange to list the installations a GitHub user can access, repositories, branches, the Git Data API (trees, blobs,
  commits with text inline, refs), zip archives for bulk reads, pull requests, and webhook signatures.
  `githubtest` is an in-memory GitHub for tests.
- **Linking accounts** (`internal/themegit`): Link starts the App install or a GitHub sign-in with a one-time state in
  Valkey; the public callback links only installations GitHub says the signed-in user can access (an installation id
  in the URL proves nothing). `github_installations` per store; Unlink ends that account's connections.
- **Connections** (`theme_git_connections`): a theme ↔ repository, branch and optional folder. Import makes a new
  unpublished theme (`source = 'github'`) from a folder with `layout/theme.liquid`; export commits an existing theme
  to an empty branch or folder. One theme per connection; a folder can't be inside or around another connected one in
  the same branch.
- **Sync**: `theme_git_files` keeps, per file, the git blob sha and theme sha both sides last agreed on, so a sync
  knows which side changed without reading contents:
  repo only → written to the theme; theme only → one commit by the App; both, with different content → the theme takes
  the repository's version and the admin's goes to `sooquna/conflict-<time>` with a pull request; deleted on both →
  forgotten. `.sooqunaignore` and non-theme paths are skipped on both sides. Files the theme refuses stay listed on
  the connection (`failed_files`, status error), keep their old base so they're retried, and the repository is never
  reverted; a refused conflict file is agreed at {repo, admin} so it doesn't open another pull request.
- **Triggers**: push webhook → sync job; `theme.updated` (editor, code editor, CLI, API) → sync job after 3 s, except
  GitHub sync's own writes (actor `github-sync`); Sync now; a sweep every 5 minutes. One job per connection (unique
  while waiting or running), one run at a time (advisory lock), a branch that moved during the commit snoozes the
  job, and edits made during a run make it run again. Nothing new on either side costs one GitHub request.
- **Webhooks**: push; installation deleted/suspend/unsuspend (connections disconnected and back); repositories
  removed from the installation (connection error).
- **Admin**: Storefront › Themes: a GitHub card (connections with status, last sync, failed files, the conflict pull
  request, Sync now, Disconnect; linked accounts with Unlink), Connect from GitHub (link an account, pick account,
  repository, branch and folder, import or put a theme there), Connect to GitHub in a theme's menu, and a
  repo@branch badge on connected themes. The return from GitHub shows a toast.
- **Docs**: developer `docs/themes/github`; help `online-store/themes` (en/ar).

### Decisions

- **A GitHub App, not OAuth app tokens**: commits come from the App, access is per repository, and nothing breaks
  when the staff member who connected leaves.
- **Per-file agreed versions instead of commit ancestry**: works the same after force-pushes and squash merges and
  needs no git history walk.
- **Repository wins conflicts**: the spec's "repo is source of truth"; the admin's work is kept in a pull request
  rather than silently dropped.
- **The `/themes/{id}/github` routes are admin-only**: they're excluded from the public app API (apps don't manage
  a store's GitHub accounts).
- **Off without `GITHUB_APP_ID`**: the card is hidden and the routes answer "not set up".

### Tests

- `internal/platform/github`: key formats, URLs, the OAuth exchange, every API call against the fake, fast-forward
  refusal, token caching, error mapping (403 vs rate limit), blob ids and signatures.
- `internal/adminapi/theme_github_test.go`: linking (wrong user's installation, none, cancelled, state used once),
  repositories and branches, import into a folder, duplicates and overlapping folders, push → theme with ignored and
  outside files, webhook signature and branch filter, the job (and its re-run after its own writes), admin edit →
  commit with no echo, same change both sides, conflict → branch + one pull request, refused file retried and not
  reverted, deletions both ways, export, Sync now and the sweep, suspend/unsuspend, lost repository access and a
  deleted branch, disconnect, unlink, permissions.

## Pass 3: the theme store (§3)

### What's built

- **Listings** (`theme_store_listings`, platform data): Sooquna's four themes listed free from the start; partner
  listings with handle (= library key), name, tagline, description, price (free or 10–2,000 QAR), industries,
  features, catalog size, presets each on a demo store of the partner's organization, docs URL, support email/page,
  revenue share (80% default, ops sets it) and status draft → listed → delisted.
- **Versions** (`theme_store_versions`): the partner uploads a zip with a changelog from the dashboard. The automated
  checks (`themepkg.Review`) run first and a failure refuses the upload with one field error per check: theme check
  clean, theme.json name and semver version newer than every approved one, `license`, all eleven templates,
  `locales/ar*`, no tracker hosts, minified JS only with a source map; warnings for >20 physical left/right CSS
  properties and outside scripts. A passing version's files go into the library (`library_themes`, `partner_org_id`,
  `latest = false`) and wait in the ops review queue, one at a time per listing (withdraw to replace).
- **Review** (ops console › Theme store): the reviewer runs Lighthouse mobile and axe on each preset's demo store and
  records the score; approval needs no failed check, Lighthouse ≥ 85, no serious axe issues, Arabic/RTL ticked and
  the demos working. Approving makes the version the library's latest (stores see the update) and lists a draft
  listing; rejecting needs notes for the partner and drops the files. Listings can be delisted/relisted, revenue
  share changed, reviews hidden.
- **Buying** (`billing.StartPurchase`): a one-time `purchase` invoice and a `purchase` checkout paid on SkipCash's
  one-off page (`Gateway.StartPayment`); the checkout settles like a subscription checkout and calls the module's
  hook (`OnPurchase("theme")`) in the platform transaction that issues the invoice. The hook writes the store's
  license (`theme_licenses`, RLS), the partner's earning (`partner_earnings` source `theme`, `payable_after` = sale +
  15 days, which payout generation respects) and queues `themestore.install`, which adds an unpublished copy.
- **Licenses** (`theme.SetLicenseCheck`): installing or publishing a paid listed theme needs an active license;
  development stores install and publish paid themes free; a delisted theme can't be newly installed, except by
  stores that already have it or a license. Publishing sets the license's `published_at`.
- **Refunds**: within 14 days and never published, the merchant asks under Purchased themes; the license ends, the
  store's copies are removed, the invoice shows refunded, the earning is reversed and a pending refund appears in ops
  (Theme store › Refunds) to pay back in SkipCash's portal and mark paid with its reference.
- **Updates (18 §9, also for Sooquna's themes)**: `GET/POST /themes/{id}/update`. The changelogs since the installed
  version (approved ones only), then a 3-way merge of installed version, latest and the store's files into a new
  unpublished copy: untouched files take the new version, files only the merchant changed are kept, settings and
  template/section JSON changed on both sides keep the merchant's, code changed on both sides takes the new
  version; both are listed as conflicts.
- **Reviews**: one per store that has the theme, 1–5 stars and text; partner replies; ops hides.
- **Surfaces**: admin Storefront › Themes › Theme store (filters, detail with presets, versions, reviews, buy/add,
  return from payment, purchased themes and refunds) and the Update modal; partner dashboard Themes (listings,
  submit/withdraw versions with failed checks shown, review notes, sales with payable dates); ops console Theme store
  (queue, version sheet with checks and demo links, listings, refunds); public `/public/v1/theme-store/listings[/{handle}]`
  shown on the marketing site's /themes page; developer docs `docs/themes/theme-store`; help `online-store/themes`.

### Decisions

- **Partner themes live in the theme library**, so installing, the renderer, updates and export work unchanged; the
  library's first-party list and the default theme ignore partner rows.
- **Presets are demo stores**, not preset files: a theme's presets are its `settings_data.json` presets already;
  the store page shows each preset on a real store.
- **Lighthouse and axe are recorded by the reviewer**, not run by the platform (no headless runner in production
  yet; see DEFERRED).
- **Refunds are owed, then paid by ops**: SkipCash has no refund API. Earnings for theme sales only become payable
  after the refund window, so payouts never include a sale that's later refunded.
- **Licenses are per store and don't move** with a store export/import.
- **Bundled themes now declare `"license": "commercial"`** in theme.json so they pass the same checks.

### Tests

- `internal/theme/themepkg/review_test.go`: the four bundled themes pass; each failing and warning check.
- `internal/adminapi/theme_store_test.go`: partner listing validation (membership, demo store ownership, taken
  handle), failed and passing submissions, one in review, ops reject/approve rules, browse with filters and sort,
  public API, free install, unlicensed install refused, review rules, purchase → invoice, license, 80% earning with
  payable_after, install job, second purchase refused, reviews/replies/hiding, refund (copies removed, earning
  reversed, refund paid by ops, license gone), buy again + publish → not refundable, update gating (in review: no
  update) and the 3-way merge result, delisting, partner sales and versions, development store installs free.
