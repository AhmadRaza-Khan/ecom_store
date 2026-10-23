# AI Builder: discovery notes

Answers to the brief's section 0, read from the code (2026-10-23), and the
decisions taken for its gaps and open items.

## 1. Backend layout

- Go 1.26 monorepo. The API is `cmd/api` wiring the services in `internal/app`;
  every domain is a package under `internal/` (catalog, content, theme,
  localize, media, billing, ...). There is no `apps/api`: the AI gateway lives
  in `internal/ai` and its subpackages.
- HTTP: chi behind `authz.Router` (every route declares a permission or
  `NoAudit` with a reason; mutating routes must write an audit event).
- Background work: River (Postgres-backed) in `cmd/worker`, tenant jobs
  through `jobs.InsertForStore`; periodic jobs via `river.PeriodicJob`.
- PostgreSQL 18 with row-level security per store (`db.TenantTx`,
  `app.store_id`); sqlc for some packages, raw SQL in others.
- Object storage: S3 API (Cloudflare R2 in production, SeaweedFS locally).
- Valkey for caches, rate limits, pub/sub (store events over SSE).

## 2. Theme contract

- Themes are Shopify-style Liquid themes (`themes/sahil`): `layout/`,
  `templates/*.json` (section instances), `sections/*.liquid` with a
  `{% schema %}` JSON block, `blocks/*.liquid` (theme blocks), `snippets/`,
  `assets/`, `config/settings_schema.json` + `config/settings_data.json`,
  `locales/{en.default,ar}.json` (+ `.schema.json` for editor labels,
  `ar.content.json` for store content strings).
- Schema format and value rules: `internal/theme/themepkg` (`ParseSchema`,
  `ParseTemplate`, `Check`, `CheckFile`, `CheckValues`, `CheckValue`). The
  Liquid engine is `internal/render` (`Parse`).
- Section settings are stored per store in the store's own copy of the
  template / section-group JSON (`templates/index.json`, `sections/*-group.json`).
- Tokens: there is no separate token file. Colours, fonts and spacing are
  theme settings (`settings_schema.json`: color schemes, font pickers, ranges)
  whose values live in `settings_data.json` (`current`, `presets`). The
  theme's CSS reads them as CSS variables built in `layout/theme.liquid`.
  "Tokens" in the brief = these theme settings; "presets" = `settings_data.presets`
  and section/block `presets` in schemas.
- There is no `themes/THEMES_NOTES.md` (gap, below). The spec rules (logical
  properties, no raw colours outside settings, locale strings, money filter)
  are in `sooquna-specs/18_theme_architecture.txt` and enforced by review only.
- More themes will come; the library (`themes/` embedded, `library_themes`
  tables) holds them. The AI works on the theme the merchant picks.

## 3. Store customisation model

- Installing a theme copies it into the store (`themes`, `theme_files`,
  `theme_blobs`): every store has its own files. Library files stay shared
  and read-only (`library_*` tables, never written by the app role).
- So the store's theme IS the override layer: the AI may write the store's
  theme files within the allowlist (section 4). It never touches library
  files, the renderer, checkout, the API or admin code.
- Merchants edit in two ways: the visual editor (JSON files only, through a
  shared draft) and the code editor (any file, staff with `themes.edit_code`).

## 4. Draft / publish / versioning

- Visual editor: one shared draft per theme (`theme_editor_drafts`), ops
  applied server side (`ApplyDraft`), Save writes new file versions.
- Every saved file has history (`theme_file_versions`); whole-theme restore
  points exist (`theme_snapshots`, manual + daily automatic).
- Content objects (products, collections, pages, articles) have a `version`
  column (optimistic locking); translations have no history.
- Rule from Ahmad: the AI works within the existing infrastructure and
  doesn't change core modules (renderer, editor draft engine, checkout,
  catalog logic). It calls their public services like any other client.
- Decision: each AI job has a changeset (`ai_changesets` + `ai_changeset_items`,
  new tables owned by `internal/ai`) that records what the job changed:
  * Theme items go into the theme's existing editor draft through
    `theme.ApplyDraft` (the same ops the visual editor sends), so they show
    in the editor and its preview exactly like a person's edits. The
    changeset keeps each touched file's draft document from before the job
    (Discard puts those back) and after it.
  * Content items (products, collections, pages, articles, translations) are
    held in the changeset only, as before/after values, until Apply.
  * Apply: a theme snapshot (`theme_snapshots`, the code editor's restore
    points) is taken, the draft is saved with `theme.SaveDraft`, and content
    is written with the catalog / content / localize services. Undo restores
    the snapshot's files for the touched paths and writes the before-values
    back. Conflicts are detected at apply time: a touched draft file changed
    by someone else since the job wrote it, or an object whose version moved.
  * New custom sections (`sections/ai-*.liquid`) are written as new theme
    files through the theme code service when created, because the preview
    can only render files that exist. Shoppers never see them until a
    template references them, which only happens through the draft and
    Apply; Discard deletes them again.

## 5. Preview

- The storefront renders a theme with its editor draft overlaid when the URL
  carries a design token (`render.newState` -> `theme.DraftFiles` ->
  `compiled.overlay`). The admin's preview iframe uses it.
- Decision: theme changes preview in the editor's existing preview (they are
  in the draft). Content changes preview as a before/after table in the AI
  panel (per-row accept/reject), as the brief asks for bulk jobs; nothing in
  the renderer changes.

## 6. Data objects and SEO fields

| Object | Content fields | SEO fields | Arabic |
| --- | --- | --- | --- |
| Product | title, body_html, tags, product_type, vendor | seo_title, seo_description, handle | translations: title, body_html, seo_title, seo_description, handle |
| Variant | title (options) | - | translations |
| Product media | alt | alt | translations (media alt) |
| Collection | title, body_html | seo_title, seo_description, handle | translations |
| Page | title, body_html | seo_title, seo_description, handle | translations |
| Blog / article | title, body_html, excerpt | seo_title, seo_description, handle | translations |
| Store | name, policies | home meta title/description (store SEO settings) | translations (shop) |
| Menus | item titles | - | translations |

- Arabic values live in `translations` (`localize.Put(type, id, "ar", fields)`),
  including translated handles (`/ar/products/<arabic handle>`).
- OG image: products use the first image; store has a social sharing image
  setting. JSON-LD is rendered by the platform for products, collections,
  articles, breadcrumbs and the organisation (the AI only suggests where the
  platform renders it).
- HTML is sanitised with `catalog.SanitizeHTML` / `content.Sanitize`.

## 7. Plans and billing

- `plans.limits` JSON per plan (`staff_seats`, `locations`, `files_gb`, ...),
  read with `billing.Limit(store, key)`. Plans: starter, basic, grow,
  advanced, development (+ trial state on the subscription).
- Decision: AI credits come from the AI config file (brief section 9), not
  `plans.limits`, so changing them is a config change.

## 8. Admin UI

- React + Vite SPA (`web/admin`), Tailwind with design tokens, brand
  `#8A1538`, Lucide icons, shared components in `src/components/ui.tsx`.
  English and Arabic (`src/locales/*.{en,ar}.ts`, checked 100% by
  `check-i18n`), RTL via logical classes.
- The theme editor is `src/routes/online-store/customize/Customize.tsx`
  (full-screen, sidebar + preview iframe). Product and collection lists are
  in `src/routes/products/`.

## 9. Secrets and config

- Env vars loaded with `config.Load` (struct tags), production values in
  `/etc/sooquna/sooquna.env` on the droplet (root-only), GitHub secrets for CI.
- Decision: `ANTHROPIC_API_KEY` there (separate key for staging);
  `AI_CONFIG_FILE` optionally points at a YAML that replaces the embedded
  default (`internal/ai/aiconfig/ai-models.yaml`), so model IDs, prices,
  budgets and credits change without a code deploy.

## 10. Image pipeline

- libvips in the worker (`internal/media/mediaproc`): sanitise, auto-rotate,
  sRGB, renditions (webp widths, avif), originals capped at 4096 px.
- On-the-fly transforms through signed URLs (`internal/media/mediaurl`:
  width, height, crop, format) served by the image service.
- No background removal and no image generation exist.

## Usage limits (no unlimited AI on any plan)

Rule from Ahmad: every merchant is rate limited; no plan has unlimited use.

- Credits: a monthly cap per plan and a daily cap (a share of the monthly),
  for every plan including trial and development. A job that would cross a
  cap stops and keeps its draft.
- Rate limits (existing `platform/ratelimit` token buckets in Valkey):
  messages per store per minute, per user per minute, and per client IP.
- Concurrency: one running job per store; bulk jobs capped in items.
- Per-job budgets: turns, tokens and cost by task type.
- All numbers live in the AI config; a global kill switch and a per-store
  disable list sit next to them.

## Gaps and decisions

| Gap / open item | Decision |
| --- | --- |
| No THEMES_NOTES.md | The theme contract summary is generated from the theme itself (schemas, settings, locales) at runtime (`ai/contract`); the CSS/locale rules are enforced by `ai/validate`, which theme CI can reuse. |
| No separate token files | Tokens = theme settings (colours, fonts, ranges) in `settings_data.json`; "raw hex outside token files" means: no colour literals in section/snippet CSS or Liquid; colours come from settings / CSS variables. |
| Credits per plan | AI on every plan. Monthly credits: trial 300, starter 500, basic 1,500, grow 5,000, advanced 20,000, development 300; daily cap 25% of monthly. 1 credit = US$0.01 of retail value; credits = API cost (USD) x 100 x multiplier. All in config. |
| Cost -> credit multiplier | 2.0 (covers API cost, retries, evals and margin). Config. |
| Custom sections in v1 | Yes, validated (code checks + render checks), DEEP tier, never downgraded. |
| Image generation | Not in v1. `ImageProvider` interface with no implementation; tools don't offer it. |
| Session / log retention | 90 days (config), purged by a daily job. Applied-change audit events follow the store's audit retention. |
| Anthropic account | Owner task: org, billing, rate-limit tier, separate staging + production keys (PRE-LAUNCH.md). |
| Legal text | Privacy policy and terms get an "AI features" paragraph (Anthropic as a processor of store content; no customer PII sent). |
| Native Arabic reviewer | Owner task before launch (PRE-LAUNCH.md); the eval rubric scores Arabic with a model judge meanwhile. |
| Default Arabic register | Modern Standard Arabic everywhere; Gulf dialect only when the merchant asks. |
| Server-side refusal fallback | Requests go through the beta Messages API with `fallbacks: "default"` (server-side-fallback-2026-07-01) on Sonnet/Opus tiers; the router's own fallback handles overload and 5xx. |
| Production TODO guard | The release build fails if the AI config contains `TODO(` (`go test ./internal/ai/aiconfig -run TestNoTODO`). |

## Found while building

| Gap | Decision |
| --- | --- |
| Product image alt text has no translations on the platform | The AI writes alt text in the store's primary language only. Arabic alt text needs a platform change (a `media` translation resource); not done, per the rule of not changing core modules. |
| A full product save re-creates option rows (new option ids) and bumps versions | That is the catalog's normal update path (the public API's PUT does the same); names, values, variants and stock are kept. Covered by the round-trip assertions in `TestAIContentJobBlocksClaimsAndAppliesBothLanguages`. |
| English theme strings have no override layer | `set_locale_strings` writes the theme's default locale file at Apply (customize permission; JSON only). Arabic goes through the existing `theme_strings` translations. |
| Process images (resize/crop/convert) | The media pipeline already does it for every image (renditions, WebP/AVIF, 4096 px cap) and themes crop with `image_url`; no AI tool needed. Image generation: `ImageProvider` interface only. |
| Render checks at 360/768/1280 px and screenshots | No headless browser runs in production. `render_preview` renders the page in English and Arabic through the storefront (Liquid errors, HTTP errors); `CSS` flags fixed widths over 360 px; contrast is computed from colour settings. Screenshot self-review is left out. |
| Rollout flag `PUBLIC_ENABLE_AI_BUILDER` | Server side instead: the AI is off until `ANTHROPIC_API_KEY` is set, and `enabled_stores` in the AI config limits it to pilot stores. The admin hides every entry point when it's off for the store. |

## Acceptance checklist (brief section 13)

- No AI change reaches a live store without Apply; Undo works for theme files, content and strings: `TestAIThemeJobValidatesEscalatesAppliesAndUndoes`, `TestAIContentJobBlocksClaimsAndAppliesBothLanguages`.
- Only allowlisted targets; store scoping and owner-only conversations: tools call services with the merchant's own permissions, `Target.check`, `read_theme_file` allowlist, `TestAILimitsAndScoping`.
- Validators block raw colours, physical CSS, hardcoded strings, external scripts and fonts, missing en/ar keys, fabricated claims: `internal/ai/validate` tests and fixtures.
- Router tiers, escalation, fallback and budgets, logged in `ai_calls`; model IDs and prices only in `ai-models.yaml`: `internal/ai/router` tests, the theme job test.
- Prompt caching on the stable prefix (tools + system + theme contract); cache reads metered per call (`ai_calls.cache_read_tokens`, the ops dashboard's cache hit %).
- Bulk content through Message Batches when async, merchant notified (`ai.job.finished` store event): `TestAIBulkContentGoesThroughBatches`.
- Credits from real token usage, monthly and daily caps per plan, no unlimited plan, rate limits, one job per store; the release fails on a `TODO(` in the config (`TestNoTODO`).
- No customer PII reaches the API (no customer/order tools); the key never reaches the browser.
- Admin panel: brand colours, Lucide icons, RTL, streaming steps, Stop, diff, credits, suggestions, feedback.
- Evals: 36 tasks and a judge (`internal/ai/evals`); first run and baseline need the API key (PRE-LAUNCH.md).
- Privacy policy, terms and DPA updated for AI processing (English and Arabic; lawyer's review in PRE-LAUNCH.md).
