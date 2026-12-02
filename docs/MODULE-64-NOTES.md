# V2 module 64: combined listings (build notes)

Spec: `specs-v2/64_combined_listings.txt`. Deferred items are also in `docs/DEFERRED.md`.

## Where things are

- **Migration** `202612020092_combined_listings.sql`: `combined_listings` (one per family, keyed by the parent product:
  option name, version), `combined_listing_children` (child product unique per store, option value unique per family,
  swatch colour `#rrggbb` or swatch image, position), `collections.combined_display` (`children` | `family`),
  `combined_listing_settings.search_display`. `products.combined_listing_role` (the V1 hook column) is kept in step:
  `parent`, `child` or null.
- **Package** `internal/combined`:
  - `combined.go`: get (from the parent or any child), save (whole list, version check), delete, the collection and
    search display settings, the admin routes. Save checks: the parent isn't a child or a bundle; children are
    distinct, aren't the parent, don't lead or belong to another family, aren't bundles and have no option of their
    own with the family's option name; values differ (case-insensitive). Touched products emit `product.updated`, so
    search and webhooks follow.
  - `reports.go`: `sales_by_family` (sales facts grouped by the family's parent title; products outside a family
    count under their own title).
- **Storefront** (`internal/render/combined.go`): Liquid `product.combined_listing` (role, option name, selected
  value, children with product, url, value, swatch, available, selected, price, image; `available` across the
  family). The parent's page redirects (302) to the first available child, else the first. Parents are never listed
  in collections or search, and can't be added to the cart (`catalog` Sellable). With `family` display a collection
  keeps the family's first child there (by position, then id), in SQL; search collapses on the index field
  `family_id` (Meilisearch `distinct`).
- **Themes** (all four): the variant picker renders a `<combined-listing>` row of swatch links above the product's
  own options; `theme.js` swaps the product section through the section rendering API (`?section_id=`), pushes the
  new URL and re-swaps on back/forward, falling back to a normal navigation on any failure. Product cards show the
  family's swatches. Versions bumped (Sahil 1.2.0, others 1.1.0).
- **API**: `GET/PUT/DELETE /products/{id}/combined-listing`, `GET/PUT /collections/{id}/combined-display`
  (products scope); `GET/PUT /search/combined-display` is admin-only. Products carry `combined_listing_role`.
- **Admin**: product editor **Combined listing** card (`routes/products/CombinedCard.tsx`), **Product families** on
  the collection editor and on Search & discovery (`FamilyDisplayCard`), the report label.
- **Help**: `products/combined-listings` (en/ar).

## Decisions

- "One card per family" shows the family's first child in the collection rather than the parent: the parent's page
  only redirects, so the card links straight to a real product and its price and photo are a real product's.
- `product.options_with_values` isn't extended with the family's option. The first-party themes render
  `product.combined_listing`; adding an option whose values aren't on any variant would break variant matching in
  existing custom themes. Listed in DEFERRED.
- Swatch images: the API takes `swatch_asset_id`; the admin card sets colours only.
- Canonical URLs and hreflang stay per child (routes are unchanged).
