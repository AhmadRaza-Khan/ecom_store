# PCI DSS

Spec 34 §4, spec 12. Target: **SAQ A**. Card data never touches Sooquna's systems.

## Why SAQ A

- Buyers enter card details only on the payment provider's own page or fields (SkipCash, Sadad,
  MyFatoorah, Tap, …). Checkout redirects to it; Sooquna receives the result by verified webhook.
- Sooquna never receives, stores or logs a card number, CVV or track data. Provider keys are
  encrypted at rest and never shown again after saving.
- The checkout is Sooquna's own page (not the theme's): no theme, app or pixel script runs on it. Apps' checkout
  UI extensions (specs-v2/43 §5) run in Web Workers served with `default-src 'none'; script-src 'self'`, with no
  DOM and their network and storage APIs removed; they describe Sooquna components that `apps.js` draws, and get a
  snapshot without card or contact details. Pixels run in an opaque-origin sandbox frame that gets events by
  message. `e2e/tests/checkout-extension-sandbox.spec.ts` checks an extension can't read card fields or the page.

## Payment page scripts (6.4.3, 11.6.1)

| Requirement | How |
|---|---|
| Inventory of scripts on the payment page, with a reason for each | `internal/checkout/script-inventory.json` |
| Integrity of each script | its SHA-256 is pinned in the inventory; scripts are compiled into the binary (`go:embed`), so they can't change on the server |
| Only authorized scripts execute | checkout CSP: `script-src 'self'`, no `unsafe-inline`/`unsafe-eval`, `frame-ancestors 'none'`, `form-action 'self'` |
| Change detection | `TestCheckoutScriptInventory` fails CI when a script is added, inlined or changed, or the CSP is weakened. Approving a change = updating the inventory in a reviewed commit |
| Header tampering | The CSP and the other headers are set by the binary; the weekly ZAP scan reports missing headers |

## Recurring

| Task | When | Owner |
|---|---|---|
| SAQ A self-assessment | yearly, and when a payment flow changes | founder |
| ASV external scan (if a provider/acquirer requires it for SAQ A) | quarterly | founder, through an approved scanning vendor |
| Review the script inventory | every checkout change (CI enforces) | developer |
| Confirm no card data in logs | yearly with the SAQ (log scrubbing: `platform/otel/scrub.go`) | developer |
