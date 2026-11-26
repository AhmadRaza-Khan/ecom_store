# V2 module 59: merchant help center (build notes)

Spec: `specs-v2/59_merchant_help_center.txt`.

## Where things are

- **The help site**: `sooquna.com/help` and `/ar/help`, in the same Starlight site as the theme docs
  (`web/marketing`). One Starlight site, two areas: `src/docs-route.ts` gives `/help` pages the help
  sidebar, title ("Sooquna Help") and home link, and `/docs` pages theirs.
  - The article list (sections, order, Arabic titles, which are "top" and must be in Arabic) is
    `src/help-nav.mjs`. It feeds the sidebar, the help home (`components/docs/HelpHome.astro`), the
    admin's index and the content check.
  - Articles: `src/content/docs/help/<section>/<slug>.mdx` (English, `updated:`) and
    `src/content/docs/ar/help/...` (Arabic, `translated:`, `NEEDS NATIVE REVIEW`). `related:` lists
    slugs; the footer (`components/docs/Footer.astro`) shows last updated, related articles, "Still
    need help?" and the existing "Was this page helpful?".
  - 84 English articles, 55 in Arabic (the spec asks for the top 50).
- **For the admin**:
  - `/help-index.json`: every article with its section, headings and plain text, for the help panel's
    search.
  - `/help-embed/<slug>` and `/ar/help-embed/<slug>`: an article without the site around it, shown in
    the panel's frame. Arabic embed pages fall back to the English article (with a note) until it's
    translated.
  - `scripts/csp.mjs` lets only the admin frame the embed pages (`frame-ancestors`) and read the index
    (CORS); everything else stays `frame-ancestors 'none'`. Dev Caddy adds the CORS header too.
- **The sales FAQ** that used to be at `/help` moved to `/faq` (the header's "Help" link now opens the
  help center; the home page's "more questions" goes to `/faq`).
- **Screenshots**: `make help-screenshots` (`e2e/help/`) signs up a merchant, creates a store with
  sample data, and captures every page in `e2e/help/shots.ts` in English and Arabic into
  `web/marketing/src/assets/help/{en,ar}/` (about 3 minutes). Needs `make dev` with local mail
  (`make dev SMTP2GO_API_KEY=` when `.env` uses SMTP2GO, which refuses test addresses) and
  `make marketing-dev` for the help panel shot. `HELP_SHOTS=orders,order` captures some.
- **Admin** (`web/admin`):
  - `lib/help.ts`: route → article map (`storeHelp`, `rootHelp`, longest match wins, exact segments
    beat `$params`), the index search (Arabic letters folded, Arabic falls back to English), and the
    last five API errors (`lib/api.ts` records them).
  - `components/HelpDrawer.tsx`: the panel. "?" in both top bars, the sidebar's Help, and
    "Troubleshooting help" on every `ErrorState` open it. It suggests the current page's article,
    lists popular ones, searches, shows the article in a frame with "Was this helpful?", and sends
    support requests. Searches with no result are counted.
  - `lib/help.test.ts` (CI): every admin route maps to an article, and every mapped article exists.
- **API**:
  - `internal/support`: `POST /admin/v1/stores/{id}/support/requests` (any member, 6 an hour per
    person). It emails `SUPPORT_INBOX` (else `CONTACT_INBOX`) with the store, the person, their role,
    the page, the browser and recent errors, with Reply-To set to the person. It returns a reference
    (`SQ-XXXXXX`) and writes an audit row (topic and reference, not the message).
  - `internal/docsfeedback`: votes now accept `/help` pages. There's also
    `POST /public/v1/help-searches`: queries with no result, counted per query and language
    (`help_searches`, migration 0076). Queries that look like personal data (an `@`, six or more
    digits) are dropped. `Service.Misses` lists the backlog; there's no screen, as with docs
    feedback.
- **Content check** (`scripts/check-content.mjs`), on top of the docs rules:
  - every nav article exists, with a date; top articles have an Arabic copy;
  - no help page is missing from the nav;
  - `related` slugs exist;
  - screenshots exist and match the language;
  - Arabic articles link to Arabic pages.

## Decisions

- **Problem `type` URIs are unchanged** (`/docs/api/errors#code`): they're part of the public Admin
  API contract. Instead, the admin links errors to the troubleshooting article (`ErrorState`), and
  "Contact support" carries the error codes and request IDs.
- **No helpdesk integration**: support requests are emails to a helpdesk address, which every common
  helpdesk turns into tickets (specs 31 lists Crisp, Help Scout and Freshdesk). Nothing is stored in
  Sooquna beyond the audit row.
- **Search**: the site uses Starlight's Pagefind (docs and help results together). The admin panel
  searches `help-index.json` in the browser: about 140 articles, no server index needed.
- **Snoonu**: the spec lists Snoonu under shipping, but there's no Snoonu integration. The couriers
  article covers Aramex, DHL Express and Nbox.

## Found and fixed along the way

- The Inventory page was titled "Invoices", and the Translate page "Transfers": locale keys
  (`inv.*`, `tr.title`) were defined twice with different text. The invoice keys are now
  `invoice.*` and Translate's title is `translate.title`. `scripts/check-i18n.mjs` now fails when one
  key has two different texts.
- Settings › Notifications showed a raw key for the low-stock email (`notif.type.inventory_low_stock`).

## Known gaps

- The Arabic articles need native review (`docs/PRE-LAUNCH.md`).
- Help searches on the website itself (Pagefind) aren't counted; only the admin panel's are.
