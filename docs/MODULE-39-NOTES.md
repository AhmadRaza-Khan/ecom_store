# V2 module 39: point of sale (build notes)

Spec: `specs-v2/39_pos.txt`. Deferred items are also in `docs/DEFERRED.md`.

## Where things are

- **Migration** `202611300088_pos.sql`: `pos_pairing_codes`, `pos_devices`, `pos_staff_pins`, `pos_sessions`,
  `pos_shifts`, `pos_cash_movements`, `pos_offline_sales` (every sale's journal, idempotent by key),
  `pos_receipt_templates`; `orders.pos_device_id`, `pos_shift_id`, `pos_location_id`, `staff_member_id`; the
  `pos_pairing_by_code` and `pos_device_by_token` lookups (before the store is known); the plan limit
  `pos_locations` (Starter/Basic 1, Grow 3, Advanced 10).
- **Permissions** (03): `pos.access`, `pos.discount_apply`, `pos.price_override`, `pos.refund`, `pos.cash_manage`,
  `pos.view_shift_reports`, `pos.manage`; a `pos_staff` system role (sells; managers get the rest through admin and
  store manager).
- **Service** `internal/pos`: `pos.go` (devices, pairing, PINs, sessions, the request context), `sell.go` (catalog,
  customers, pricing, sales, offline batches, receipts, returns), `shifts.go` (shifts, cash, Z-report, receipt
  templates), `handler.go` (the API).
- **Orders** `internal/orders/pos.go`: `CreatePOSOrder` (placed through the draft pricing path, with the till's
  location, tenders, tip, hand-over and offline rules), `PricePOS`, `SendReceipt`.
- **Inventory**: `Engine.SellAt` (a sale at a given location) and `Change.Oversell` (an offline sale may take stock
  below zero). A change that adds stock (a return) into a level that's already below zero is no longer refused.
- **Gift cards**: `PayAtPOS` (balance checked under a row lock, debited in the sale's transaction).
- **Invoices**: `ReceiptQR` (the ZATCA payload for a Saudi seller with a tax number), `QRImage`.
- **API**: `/pos/v1` — device routes (`POST /devices/register`, `GET /staff`, `POST /session`) and till routes behind
  the device token (`X-POS-Device`) and the staff session (bearer): `/me`, `/catalog?since`, `/customers`,
  `/carts/price`, `/orders` (idempotent), `/offline-sales/batch`, `/orders/{id}/receipt`, `/receipt/send`,
  `/returns`, `/shifts…`. Admin routes under the store: `/pos/pairing-codes`, `/pos/devices`, `/pos/pins`,
  `/pos/receipt-templates/{location}`, `/pos/shifts`, `/pos/offline-sales`.
- **Admin**: Settings › Point of sale (`web/admin/src/routes/settings/PointOfSale.tsx`).
- **Help**: `sales-channels/point-of-sale` (English, Arabic).
- **App**: `sooquna-pos-app/` (kept out of git), see its README.
- **Test**: `internal/adminapi/pos_test.go` (pairing, PINs, selling, duplicates, powers, split tenders, offline sync
  with oversell and payment differences, receipts, a cash return restocked at the till, the Z-report).

## Decisions

- **Auth**: a device token (pairing code, 15 minutes, once) plus a staff PIN session of 12 hours bound to the device.
  The PIN is Argon2-hashed per store, 4–6 digits, no repeated or consecutive digits; 5 wrong PINs lock it for
  5 minutes. Requests run as the staff member with their own permissions, limited to the device's location.
  Removing a device, or setting a new PIN, ends its sessions.
- **Selling** goes through the draft pricing path (the same totals and taxes as manual orders). Stock is taken at the
  device's location and the items are handed over at once (a fulfillment marked picked up); ship-to-customer lines
  stay unfulfilled and are allocated like online orders.
- **Idempotency**: every sale (online or offline) is journaled in `pos_offline_sales` by its key first; the same key
  answers with the first result and changes nothing.
- **Offline**: the server accepts what the device charged (the device can't know today's taxes exactly); a difference
  is left as a note on the order and the order is partly paid or overpaid accordingly. Stock may go below zero; the
  sale is flagged `short` and the order says so. A sale that can't be recorded is kept with its error and listed in the
  admin; the till keeps it until it's dismissed.
- **Cash**: only cash tenders move the drawer (what pays, after change). Cash sales need an open shift online.
  Expected cash = float + cash sales + cash in − cash out − cash refunds, fixed at closing.
- **Returns** at the till use the order refund (13) with restock to the device's location; `pos.refund` is the till's
  power to refund (the till grants the order service's refund permission for that call).
- **Receipts**: each sale's simplified tax invoice is issued in the sale's transaction (15), so the receipt has its
  number and, in KSA, the ZATCA QR. The app prints through the system print dialog on 80 mm paper.
- **Pricing in the app**: online, the server prices the cart; offline, the app adds prices, line and cart discounts.
- **Discount codes** at the till are not offered: staff apply discounts directly (`pos.discount_apply`); codes stay an
  online checkout feature (16 channel eligibility deferred).
- **The app** is its own Expo project next to the merchant app (not the shared monorepo yet): the merchant app was being
  tested on a phone, and both apps' shared pieces (API, i18n, UI, scanner) are separate modules ready to move.

## Deferred (also in DEFERRED.md)

- Card terminal integrations (SoftPOS / Tap to Phone, paired terminals): the `terminal` gateway adapter. Today the card
  is taken on the merchant's own terminal and recorded with its approval code.
- Direct ESC/POS printing over Bluetooth or LAN (and cash drawer kick): today the system print dialog.
- Invoice series per location (15): one series per store today.
- Discount codes and `pos` channel eligibility for discounts (16).
- Sales by POS location / staff in Analytics (26): today the Z-report and shift list.
- Loyalty (50) at the till; tips setting UI on devices (the API takes a tip).
- The shared React Native monorepo (`apps/merchant`, `apps/pos`, `packages/*`).
