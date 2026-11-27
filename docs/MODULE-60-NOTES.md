# V2 module 60: customer self-service order changes (build notes)

Spec: `specs-v2/60_customer_self_service_orders.txt`.

## Where things are

- **Database**: `db/migrations/202611260077_order_customer_changes.sql`
  - `order_change_settings`: one row per store; defaults apply when there is no row.
  - `order_customer_requests`: every cancel, edit, address and contact change, with reason, payload,
    amounts and status (`applied | pending_payment | payment_failed | rejected`).
  - `order_action_challenges`: guest codes (hashed), attempts, and the 30-minute grant.
  - `orders.customer_changes_closed_at` closes the window.
  - `payment_attempts.change_request_id`: a third payment owner, next to checkout and draft.
- **Rules and changes**: `internal/orders/selfservice.go`
  - `customerChanges` decides what's open. The window closes if any of these apply:
    - off;
    - cancelled;
    - sample order;
    - window closed;
    - any fulfillment;
    - an on-hold fulfillment order;
    - an excluded tag;
    - a payment method that isn't allowed;
    - past the window.

    Windows count from `processed_at`.
  - `CustomerCancel` reuses the staff cancel (`cancelOrder`):
    - restocks;
    - refunds what was paid, or gives store credit as a gift card when that's allowed and chosen;
    - notifies the customer;
    - sends the `orders/cancelled` webhook with `by_customer`.
  - `CustomerEdit` reuses the order edit engine (`setLineQuantity`, `addLines`, `retax`).
    - It then re-checks discounts (`recheckDiscounts`).
    - A preview runs the same transaction and rolls it back.
  - `PayChangeIn` / `ChangePaymentFailed` are called by payments when the balance for an edit is
    paid or abandoned.
  - `asBuyer` runs buyer changes without a staff location scope. The audit actor is the customer
    (set by `internal/orderchanges`).
- **Storefront**: `internal/orderchanges`
  - Routes under `/apps/order-changes/{token}/`: `code`, `verify`, `cancel`, `edit`, `address`,
    `contact`.
  - Protection on every route:
    - an `X-Sooquna-Storefront` header and a same-origin check (CSRF);
    - 30 requests a minute per visitor;
    - 3 codes per 15 minutes per order;
    - 5 tries per code.
  - The "Change or cancel" card on `/orders/{token}` and `/account/orders/{id}` (`panel.go`,
    `templates/panel.html`). The `data-change-form` handler in `account.js` previews first, then
    confirms.
- **Payments**: `internal/payments/flow.go`
  - A change request can own a payment attempt (token `chg_<order token>`).
  - The buyer comes back to `/orders/{token}?payment=paid|failed|pending`.
- **Admin**:
  - Settings › Checkout › "Order changes by customers" (`CheckoutSettings.tsx`, `OrderChangesCard`).
  - `GET`/`PUT /settings/order-changes`, permission `settings.checkout`.
  - The "Order changes by customers" report (`customer_order_changes`).
- **Notifications**:
  - Customer:
    - `order_edited` (email and WhatsApp);
    - `order_action_code` (email; WhatsApp AUTHENTICATION template);
    - the existing `order_cancelled` and refund emails.
  - Staff (push and in-app):
    - `order_cancelled_by_customer`;
    - `order_changed_by_customer`;
    - `order_customer_refund`. This one is always sent, even with "Tell staff" off.
- **Label purchase** (`couriers/labels.go`) closes the window *before* calling the courier.
- **Help**: `help/payments/checkout.mdx` (English and Arabic), section "Order changes by customers".
- **Tests**: `internal/adminapi/orderchanges_test.go` covers:
  - the settings API;
  - guest verification;
  - cancel (restock, refund, record, audit actor, notification);
  - the window closing on label purchase and on time;
  - an edit (preview, apply, stock, notification, the order page card);
  - an edit that needs payment and is then abandoned.

## Decisions

1. **Card and pay-later refunds are recorded, not pushed to the provider.**
   - Gateway refunds aren't automated in V1. A cancel or edit on a card-paid order records the
     refund and always alerts staff (`order_customer_refund`) to issue it in the provider's portal.
   - That's why card and pay later are *off* by default: the default methods are COD, manual and
     free.
   - When provider refunds are automated, only `tellStaff`'s refund alert needs to change.
2. **No item edits once an invoice is issued.**
   - V1 15 §2 says issued invoices never change. On an invoiced order, only cancelling is offered;
     its refund produces the credit note.
3. **An edit can't empty the order.** Removing everything is a cancellation, with its own window
   and reason (`invalid_empty`).
4. **Address changes stay in the same country.** A new country can change shipping zones, rates,
   tax and duties. That's a staff edit.
5. **Delivery slot changes aren't built yet.** Local delivery slots (14) would need slot capacity
   re-checks. The buyer can still change the address; staff change the slot.
6. **"Add items" is phase 2b in the spec** and isn't built.
7. **An edit that costs more on a paid-online order** is recorded as `pending_payment`, and the
   order is untouched. When the payment confirms, the edit is applied in a savepoint:
   - If it still applies, it commits and the payment is recorded.
   - If it doesn't (stock gone, window closed), the money is kept as a payment on the order, the
     request is `rejected`, and staff are alerted to refund.

   A failed or abandoned payment marks the request `payment_failed`.
8. **COD and manual orders that cost more** simply update: the outstanding amount grows. Nothing is
   collected up front.
9. **Liquid `order.cancellable` / `editable_until` / `edit_url` don't apply.**
   - Order pages are platform account templates, not theme templates, and themes have no order
     drop.
   - The card on the order page covers it. If themes ever render order pages, `CustomerChangesFor`
     gives the values.
10. **WhatsApp COD "Cancel" / "Change address" buttons (58) keep their existing flow.** They act on
    unconfirmed COD orders, which the merchant confirms. They don't go through these windows.
11. **Guest grants last 30 minutes**, in an HttpOnly cookie, and are stored hashed. Signed-in owners
    need no code.

## Needs native review

The Arabic strings in these files:
- `internal/orderchanges/locales/ar.json`;
- the `order_edited` and `order_action_code` entries in `internal/notify/locales/ar.json` and
  `internal/notify/whatsapp/ar.json`;
- the `och.*` keys in `checkout.ar.ts` and the `an.*` keys in `analytics.ar.ts`;
- the new section of `ar/help/payments/checkout.mdx`.
