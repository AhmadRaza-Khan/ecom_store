# V2 module 44 Stage B: native merchant app (build notes)

Spec: `specs-v2/44_merchant_mobile_app.txt`. Stage A (the installable admin, push and forced updates) and the
first version of the app are commit `595cc1a`. Deferred items are also in `docs/DEFERRED.md`.

The app is `sooquna-merchant-app/`: Expo SDK 58, Expo Router and TanStack Query. It's kept out of this repository
(`.gitignore`), so commit and back it up separately. It uses the same admin API as the web admin, with the
signed-in staff member's permissions, so no backend changes were needed for Stage B.

## What Stage B added

- **Order actions** (`src/components/order/`):
  - **Cancel** with a reason, restock, refund and a customer email.
  - **Refund** items with a stepper, plus delivery. The amount comes from `/refunds/calculate`, and a typed
    amount belongs to the items it was typed for.
  - **Shipping label.** This uses the courier endpoints (14): options, quotes, then buy. The label PDF is
    fetched signed in (`apiPDF`) and opens in the phone's print/share sheet (`expo-print`). The fulfil sheet offers
    "Buy a shipping label instead".
  - **Packing slip.** The web admin's slip (items and quantities, no prices) is rendered on the phone and printed
    or saved as a PDF.
  - **Timeline** with staff comments: add, and delete your own.
- **New order** (`src/app/new-order.tsx`) is a draft order (13 §4).
  - Pick products (a product with one variant is added straight away) and a customer, or type a phone/email.
    Delivery is optional. Totals come from `/draft-orders/calculate`.
  - Then **Share payment link** (create, then `payment-link`, then the share sheet with a message),
    **Paid already** (complete, marked paid) or **Pays on delivery** (complete with `payment_pending`).
- **New product** (`src/app/new-product.tsx`): photos from the camera or library are uploaded straight to file
  storage (the presigned flow, 24; now in `src/lib/upload.ts`). Then one variant with price, SKU, barcode (scan
  it) and stock at the first location, saved as active or draft.
- **Customers** (`customers.tsx`, `customer/[id].tsx`): search; call, WhatsApp and email; spent, orders and
  average order; the latest orders (`/orders?customer_id=`). Hidden contact details for roles without them follow
  the API's `pii_masked`.
- **Inventory** (`inventory.tsx`, `count/[id].tsx`, `receive/[kind]/[id].tsx`):
  - **Stock counts**: start one at a location. Each scan adds one unit (`/stock-counts/{id}/scan`), or you type
    the number. The To count / Differences filters show progress, then Apply.
  - **Receiving**: transfers (in transit or partly received) and purchase orders (ordered or partly received).
    Scanning a barcode or SKU adds one arrived unit, and units can be marked damaged/rejected. "Everything
    arrived" fills the rest in. A PO receive updates costs.
- **Store**: the More tab has links to new order, add product, customers, inventory and staff (each shown only
  with its permission). It also shows the store status (open, password protected or paused) with an in-app
  preview of the storefront.
  - Home shows who's on the store right now (`/analytics/live`, refreshed every 30 seconds) and two more quick
    actions.
  - The staff list is read-only on the phone; invites and role changes stay in the full admin (step-up).
- **Shared pieces**: `Scanner` (the camera barcode reader, used by Scan, new product, counts and receiving),
  `Sheet`/`Check`/`Options` (task sheets), `uploadPhoto`.
- Every string is in English and Arabic (`src/lib/locales`). Layout uses start/end, so it's RTL-safe.
- Expo packages were aligned with SDK 58 (`expo install --fix`), adding `expo-print` and the `expo-image` config
  plugin. `expo-doctor` passes 20/20, and typecheck and lint are clean.

## Decisions

- **No monorepo yet.** The spec's shared `apps/merchant` + `apps/pos` layout with `packages/*` waits for POS (39),
  the second app that would share them. The pieces that will move are already separate modules:
  - `src/lib/api.ts` will become api-client;
  - `src/lib/auth.tsx` will become auth;
  - `src/lib/i18n.ts` and `locales` will become i18n;
  - `src/lib/ui.tsx` will become ui;
  - `components/Scanner.tsx` will become scanner;
  - `src/lib/upload.ts` will become upload.
- **No generated API client.** The admin API the app uses isn't in the public OpenAPI (30 covers the public Admin
  API). The app keeps hand-written types next to its screens, like the web admin. Generating the client is listed
  with the monorepo.
- **Labels and slips print through the OS** (AirPrint / Android print service, or save/share as PDF). That needs
  no printer setup in Sooquna.
- **Idempotency keys** are made per submit. The buttons are disabled while a request is pending, so a double tap
  can't send two.

## Deferred (also in DEFERRED.md)

- The monorepo with POS (39) and the generated API client: waits for 39.
- Order list saved views (the web admin's custom views). The phone has the fixed filters to fulfil, unpaid, COD
  and all.
- Editing an order's items, and returns, from the phone (web admin only).
- Real-device checks and store review: owner/dev items in `PRE-LAUNCH.md`.
