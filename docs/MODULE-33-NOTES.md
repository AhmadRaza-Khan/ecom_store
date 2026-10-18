# Module 33: theme docs at sooquna.com/docs (build notes)

## Where things are

- **The spec** (single source of truth): `internal/theme/spec/{tags,filters,objects,settings}.yaml`,
  loaded and validated by `internal/theme/spec` (names, categories, compat notes, related and
  deprecated names point at real entries). The code editor's autocomplete
  (`render.LiquidSpec()`, `GET …/liquid/spec.json` in admin) reads it.
- **Coverage tests** (`internal/render/liquidspec_test.go`): every filter and tag the renderer
  registers (ours, the library's, the preprocessor's) has an entry and every entry is usable;
  every global and object kind the renderer builds is documented (source scan); every setting
  type `themepkg` accepts is documented, and nothing else.
- **Examples** render against a sample store in `TestSpecExamples`; outputs are recorded in
  `internal/theme/spec/testdata/examples.golden.json`. After changing an example or the
  renderer: `make docs-examples`.
- **The site**: Starlight inside the marketing Astro project (`web/marketing`), English at
  `/docs`, Arabic at `/ar/docs`. Hand-written pages in `src/content/docs/{docs,ar/docs}`.
  `scripts/docs-reference.mjs` (run by `astro.config.mjs` before every dev, build and check)
  generates the reference pages, the compatibility matrix, deprecations, the Admin API
  reference (from `api/public-admin-*.json`), the sidebar groups, and
  `/docs/liquid/spec.json`. Generated files are git-ignored.
- **Tutorial test**: `internal/adminapi/docs_tutorial_test.go` reads the code block from
  `getting-started/custom-page.mdx`, saves it on a fresh store's live theme and checks
  `/custom/ramadan-offers` and a store page using it, as the tutorial describes.
- **Feedback**: "Was this page helpful?" posts to `POST /public/v1/docs-feedback`
  (`internal/docsfeedback`): counters per page and language in `docs_feedback`, 30 votes an
  hour per IP, no voter data. No screen reads it (ops stays out of the website); query the
  table, or `docsfeedback.Service.Pages`.
- **llms.txt / llms-full.txt** at the site root, from the docs collection.
- **Admin API reference** (`/docs/api/admin/<resource>`): `scripts/docs-api.mjs` builds one page per
  resource from the OpenAPI snapshot and `api/examples/admin-<version>.yaml` (summary, query,
  body, path params, idempotency, file uploads and downloads per operation). Every operation
  has code in cURL, Node.js, Python, PHP, Go and C# (tabs synced across pages). The OpenAPI
  document has no body schemas, so the example bodies were written from the handlers' input
  types, and they're kept honest twice:
  - `TestAPIDocsExamples` (internal/adminapi) runs 175 of them in order against a test store
    with an all-scopes app token (each can use IDs from earlier responses: `$product.id`),
    and records the responses shown in the docs (`api/examples/testdata/`, IDs and times
    normalized). `TestAPIDocsExamplesCover`: every operation has an example. After changing
    the API or an example: `make api-examples`.
  - `scripts/check-api-snippets.mjs` (`make api-snippets`, CI) runs the generated code in each
    language against a recording server and checks it sends exactly the example's request.

## Decisions

- **Clean URLs.** The site builds with `build.format: "file"`, and Starlight then writes
  `.html` links. `scripts/docs-clean-urls.mjs` strips them after the build (after Pagefind
  has indexed); search results still say `.html`, and Caddy redirects `/docs/*.html`.
- **Arabic** follows the site's `PUBLIC_ENABLE_AR`: until the native review, Arabic docs
  pages are `noindex`, English pages carry no `ar` hreflang, and the language switch is
  hidden. Pages without an Arabic copy show the English text with Starlight's notice. An
  Arabic page whose English source has a newer `updated` date than its `translated` date
  shows a "translation pending" banner. Every Arabic docs file carries
  `NEEDS NATIVE REVIEW` (checked by `scripts/check-content.mjs`).
- **"Edit on GitHub"** shows only when `PUBLIC_DOCS_EDIT_URL` is set (the repository is private).
- **Colours** come from `src/styles/tokens.css` (a dark palette was added for the docs);
  the docs logo is a small export from `brand/build.py` (the master PNG was 1 MB).

## Fixed while documenting

Writing the reference against the renderer turned up bugs, now fixed and tested:

- `escape` and `escape_once` escaped twice under auto-escaping (`alt="{{ x | escape }}"` showed `&amp;lt;`).
- `sort_natural` returned an empty array for arrays from `split`.
- `newline_to_br` printed its `<br />` tags as text.
- A store page using a custom page rendered a Liquid error (wrong template path).
- `{% form 'newsletter' %}` sign-ups were silently dropped (only `'customer'` was handled).
- `{% # inline comments %}` printed as text; they're now comments.
- The code editor's custom page starter read `page.settings`, which doesn't exist.
- `<style data-Sooquna>` attribute casing.

Found while writing the API examples: `PUT /products/{id}` deletes variants left out of the
body (documented on the operation and in the API overview).

## Known gaps

- No editor screenshots on the setting-type pages and no result screenshots on the
  tutorials yet (spec 33 §4).
- Pagefind ranks short reference pages above guides for some queries ("custom page" finds the
  `custom_page` object first, then the tutorial).
- Liquid differences documented rather than changed: `and`/`or` evaluate left to right;
  `customer` has no orders or addresses; theme sign-in forms don't sign in; `article`, `blog`,
  `page` and `metaobject` settings give IDs; `liquid` settings aren't rendered; `.liquid`
  assets aren't rendered; no dynamic sources or hosted fonts yet.
