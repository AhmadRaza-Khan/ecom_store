# Manual QA (per milestone)

What automation can't judge: real devices, real keyboards, real networks and
real money. Run an exploratory session per milestone (specs 37 §4) and file
what you find with the device, browser, language and steps.

## Devices and browsers

| Device | Browsers |
|---|---|
| iPhone (current and one older iOS) | Safari |
| Android phone | Chrome, Samsung Internet |
| Desktop | Chrome, Safari, Firefox, Edge |

Each in English and Arabic.

## Journeys

Shopper, on every device:

- Browse, search (including predictive search), filter a collection, open a
  product with variants and images.
- Add to cart, change quantities in the drawer and on the cart page, apply a
  discount code and a gift card.
- Check out with cash on delivery, then with a card. Card payments go through
  the gateways' sandboxes with their 3-D Secure test cards (challenge passed,
  challenge failed, abandoned in the middle), then once in live mode with a
  real card for a small amount, refunded afterwards.
- Order status page, customer account sign-in, order history.

Merchant:

- Sign up to first product on a phone.
- Fulfil and refund an order on a phone.
- Theme editor: drag sections, edit text, switch language, save, preview on
  mobile.
- Custom domain: connect a real domain on staging, follow the DNS
  instructions, wait for verification and the certificate, set it as primary,
  check the old address redirects.

## Arabic and mixed text

- Type with an Arabic keyboard in every field the shopper and merchant use:
  search, addresses, product titles, notes, discount codes.
- Mixed bidirectional text: Arabic product titles with English SKUs, sizes and
  numbers; prices and phone numbers inside Arabic sentences; order numbers in
  emails. Nothing reversed, no punctuation on the wrong side.
- Arabic emails (confirmation, shipping, refund, invoice) in Gmail and Outlook,
  on phone and desktop.

## Network

- Slow 3G throttling (browser devtools or the phone's developer settings):
  storefront usable, checkout never double-submits, clear errors when offline.

## Pilot sign-off

Before the public launch (M5), five pilot merchants each run their store for
real (products, orders, fulfilment, refunds) and sign off acceptance. Record
who signed off, when, and the open issues each one raised.
