# V2 module 54: AI features (build notes)

Spec: `specs-v2/54_ai_features.txt`. Built on the AI Builder (`internal/ai`, `internal/ai/AI_NOTES.md`): the same model
client and router, credits, rate limits, config file and kill switch. Deferred items are also in `docs/DEFERRED.md`.

## Where things are

- **Migration** `202611300090_ai_features.sql`: `ai_requests` (every one-shot call: feature, model, tokens, cost, credits,
  status; the scrubbed prompt and answer in `debug`, cleared after 7 days), `ai_brand_profiles` (tone, about, glossary,
  words to avoid, Arabic style and register, translation provider, smart search), `assistant_conversations` and
  `assistant_messages` (the model messages and what the panel shows; deleted after 30 days), `ai_image_edits`.
- **Permission** (03): `ai.use`. Admin and store manager have it (built from all permissions); added to the product
  manager and marketing roles. The AI Builder's routes now require it too (its status route stays open so the admin can
  hide entry points); what any AI result changes is still saved with the field's own permission.
- **Package** `internal/ai`:
  - `brand.go`: the brand profile and the voice part of every prompt; banned-word checks.
  - `generate.go`: `Generate` (one-shot drafts) with the feature table: product description, product SEO, collection
    description and SEO, blog post, page, policy (marked for legal review, placeholders for missing facts), campaign
    email, alt text (the model sees the photo), section text, search synonyms (from the last 30 days' searches that found
    nothing). `callCredits` records every call in `ai_requests`; `usable` is the common gate (permission, the store's AI
    on, rate limits, credits).
  - `translate.go`: `Translate` (a `localize.Translator` with the glossary and voice) and `MT`, which picks the AI or
    DeepL per store (`translation`: auto | ai | mt). `app.Build` hands localize the `MT` router.
  - `assistant.go`, `help.go`: the assistant (below); the help center embedded from
    `web/marketing/src/content/docs/helpdocs.go` and searched by word overlap.
  - `imagetools.go`: background removal (the rembg service), new backgrounds and 2× enlarging (pure Go), as a worker job
    (`ai.image_edit`); the result is imported as a new `product_media` file.
  - `assist_handler.go`: the routes.
- **Credits**: `creditsUsed` adds `ai_requests` to the builder's jobs, so one monthly and daily cap covers everything.
- **Kill switch per store** (31): the ops console's feature flag `ai_off` (its `stores` list); the global switch and pilot
  list stay in the AI config. The ops AI dashboard adds usage by feature and by store.
- **Search** (25): `meili.Embedder`, `meili.Hybrid`; `SEARCH_EMBEDDER=huggingface` adds a multilingual embedder to the
  storefront products index (applied without waiting; Meilisearch embeds in the background); stores that turn smart
  search on get hybrid queries (semantic ratio 0.5) when a text search has no explicit sort.
- **API** (store): `GET/PUT /ai/brand`, `POST /ai/generate`, `GET /ai/assistant/conversations`,
  `GET/DELETE /ai/assistant/conversations/{id}`, `POST /ai/assistant/ask`,
  `POST /ai/assistant/conversations/{id}/actions/{action}`, `POST /ai/images/edits`, `GET /ai/images/edits/{id}`.
- **Admin**: `components/Generate.tsx` (the Generate button and dialog) in the product editor (description, SEO, photo
  alt text), collections, blog posts, pages, policies, the email editor (campaigns and automations), theme text settings
  and search synonyms; `routes/products/ImageTools.tsx` (the wand on a saved product's photo); `components/Assistant.tsx`
  (Ask in the top bar); Settings › AI (`routes/settings/AI.tsx`).
- **Deploy**: the `imagetools` service (rembg) in `deploy/production/docker-compose.yml`, behind the `imagetools`
  profile; `IMAGE_TOOLS_URL` turns the tools on. `SEARCH_EMBEDDER` for smart search (api, worker, storefront).
- **Help**: `account/ai-features` (English, Arabic).
- **Tests**: `internal/adminapi/ai_features_test.go` (drafts follow the brand and write nothing, HTML cleaned, banned
  words flagged, prompts recorded, permissions, credits exhausted, the per-store switch, translation with the glossary,
  the assistant's help answers, proposals confirmed through the normal API and recorded, customer reports refused,
  history, privacy between staff, every image operation through a fake removal service).

## Decisions

- **Drafts, not writes**: `/ai/generate` returns fields; the editor puts them in the form and the page's own Save writes
  them. The assistant only proposes (`Action` with the exact admin API request); the panel sends it as the person after
  they confirm, so permissions, validation and audit are the normal ones.
- **What the model sees**: the record loaded by the server (and its photos) under the editor's unsaved values; store
  text wrapped as data (`asData`). No customer data: the assistant has no customer tools and the reports that list
  customers are excluded.
- **Assistant model**: the fast tier (`short_answer`), up to 6 turns per question, answers in the person's language.
  Analytics through the existing reports (26) and the dashboard; product lookups through the catalog list.
- **Help for the assistant**: the help articles are embedded in the Go binary from the website's content folder (one
  source; the website ignores the Go file).
- **Arabic**: written natively by default (not translated), Modern Standard Arabic unless the store picks a light Gulf
  register; the glossary carries fixed Arabic names.
- **Image tools**: background removal is a self-hosted model (rembg, CPU) so photos stay on our servers and cost no
  credits; compositing and enlarging are plain Go (CatmullRom). Enlarging isn't AI upscaling; it's labelled "Enlarge 2×".
- **Smart search**: a multilingual sentence model run inside Meilisearch (no external embedding API, no data leaving).
  Facet counts still come from the keyword query.
- **Theme helpers**: text settings get Generate; colour suggestions stay with the AI Builder in the theme editor
  ("make this section match my brand"), which already edits theme settings with review.

## Deferred (also in DEFERRED.md)

- Notification text drafts: the notification templates aren't editable by merchants yet.
- AI upscaling and generated backgrounds (beyond solid colours and the gradient): need an image model provider.
- Streaming assistant answers: answers arrive whole today (a few seconds).
- A help search with embeddings for the assistant (word overlap today).
- Native-speaker QA set for Arabic drafts (pre-launch).
