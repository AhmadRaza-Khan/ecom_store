# V2 module 51: bundles (build notes)

Spec: `specs-v2/51_bundles.txt`.

## Where things are

- **Migration** `202611280081_bundles.sql`:
  - `products.kind` (`standard`, `bundle` or `mix_match`);
  - table `bundle_components`: bundle variant → component variant, with quantity and position;
  - table `mix_match_bundles`: the collection or variant list, the sizes `[{count, price}]`, and
    whether duplicates are allowed;
  - SQL functions `bundle_available(variant)` (the scarcest component's online stock ÷ the quantity
    the bundle takes; NULL when nothing limits it) and `bundle_component_available`.
- **The `bundles` package** (`internal/bundles`):
  - The admin API `GET` and `PUT /products/{id}/bundle`, permission `products.edit`, audited.
    Validation refuses:
    - the product's own variants as components;
    - bundles inside bundles;
    - gift cards;
    - more than 20 items;
    - making a product that other bundles contain into a bundle itself.
  - Saving a product as a bundle or box sets its own inventory items to untracked.
  - The pricing stage **`bundles`**, inserted after `lines` and before `discounts`:
    - A bundle line gets its `Components`: variant, quantity, own price as the split weight, tax
      code, shipping and weight.
    - A box line is checked: the count is a box size, every item is eligible, duplicates only if
      allowed, and there's stock. Then it's priced by its size. An invalid box is reported and taken
      out of the cart.
    - A bundle's weight is the sum of its components unless the bundle variant sets its own (14).
- **Stock** (09):
  - `inventory.AvailabilityOf` and the storefront's variant data use `bundle_available`. A bundle is
    sold out as soon as any component is, and the cart refuses more than can be sold.
  - At payment, checkout holds the **components'** stock, adding up a component that's also on its
    own line. So a bundle and the same item sold alone can't oversell (the reservation checks real
    stock), and the order commits component stock.
- **Tax** (15): the tax stage taxes a bundle as its components (each with its own tax code) on its
  share of the bundle's price and discounts (`checkout.splitBundle`, using `money.Allocate`), then
  adds them back up on the bundle line.
- **Orders** (13): a bundle becomes:
  - a **grouping line**: price 0, ships nothing, counted fulfilled. It keeps `_bundle_price`
    in its hidden properties.
  - a **line per component** with `parent_line_id`, carrying its share of the price, its share of
    each discount, its tax, its stock item and its location.

  The share per unit is rounded up, and the rounding goes back as a `bundle` allocation (new
  `pricing.ClassBundle`), so the lines add up to the bundle's price exactly. That rounding isn't
  counted in `total_discounts`.

  Fulfilment and packing use the component lines. Refunds work per component (its share), or for
  all of them. Order edits refuse bundle lines (`invalid_bundle_edit`).
- **Emails**: the bundle line shows with its items as the detail and their total as the amount.
- **Admin**:
  - A **Bundle** card on the product page (`BundleCard.tsx`). It chooses the kind; for a bundle,
    components per option, with price vs. value and how many can be sold; for a box, collection,
    sizes and duplicates.
  - The order page shows "Bundle of …" on the bundle line and "In …" on its items.
- **Storefront** (18):
  - Liquid `product.kind`, `product.bundle` (kind, sizes, items, variant_ids, allow_duplicates,
    items_property) and `variant.components`, documented in `internal/theme/spec/objects.yaml`.
  - Each theme has a new **Bundle contents** section: "What's inside" for bundles, and the box
    builder (`assets/bundle-box.js`) for mix-and-match. The builder adds one box with
    `properties._items`.
  - The checkout summary lists a bundle's items under it.
- **Report** "Bundle sales": the bundle, units, sales (its items' shares), and the items it took.
- **Help**: `help/products/bundles.mdx` (English and Arabic).
- **Tests**: `internal/adminapi/bundles_test.go`.
  - `TestBundles` covers:
    - validation;
    - availability min(5/1, 4/2) = 2;
    - the order lines (grouping line, two items summing to the bundle price, a 54/36 split);
    - shipping per item;
    - committed component stock;
    - availability after the sale;
    - the edit guard;
    - a refund of one item for its share;
    - selling the component alone making the bundle unsellable (no oversell);
    - the report.
  - `TestMixMatchBox` covers the size price, an invalid count and an ineligible item.

## Decisions

1. **The money is on the component lines; the bundle line is a group.** That's how tax per item,
   shipping per location, refunds per item and reports by product work without special cases. The
   bundle's own price is kept in `_bundle_price` and is the sum of its items.
2. **Variant-selectable bundles** are bundle variants that each have their own components (a "Red"
   gift box holds the red items). That covers the spec's "option mapping"; the
   `option_mapping` column is there for a future picker where the buyer chooses each component's
   option separately.
3. **Mix-and-match boxes are priced by size** from `sizes`. The box product's own variant price
   isn't used. Prices are set in the store currency.
4. **One level only**: a bundle can't contain a bundle, and a product inside bundles can't become one.
5. **Bundles are sold through checkout only.** Draft orders, the order editor and post-purchase
   offers refuse bundle and box variants (`invalid_bundle`, "add their items instead"). Those paths
   don't expand a bundle into its items, so they'd sell it without taking the items' stock.
6. **Volume offers** ("buy 2–3 together for X% off") stay discounts (16), as the spec says.
7. **App functions (43, `cart.transform`) can't extend this yet**, because module 43 isn't built.
   The pricing stage is the seam.
8. **The search index (25) needs no change**: a bundle is a normal product, and its availability
   comes through the same availability query as storefront pages.

## Fixed along the way

- **Generated code**: `sqlc generate` brought the generated models up to date with the tables
  added since module 58 (generated code only).
- **Liquid spec**: the review additions from module 48 (photos, featured, filters, `shop.reviews`)
  are now in the spec too.

## Needs native review

The Arabic strings in these files:
- the four themes' `locales/ar.json` (`bundles.*`);
- the admin `catalog.ar.ts` (`bundle.*`), `orders.ar.ts` (`ord.in_bundle`, `ord.bundle_of`) and
  `analytics.ar.ts` keys;
- `ar/help/products/bundles.mdx`.
