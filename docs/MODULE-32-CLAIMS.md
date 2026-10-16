# Module 39/32: storefront default features, claims

A capability is listed as shipped only when every column points at real code. Nothing is claimed that
isn't shipped. The registry is `internal/features/registry.go`; per-store state is in `store_features`
(migration 0038); the admin page is Online store › Features (`web/admin/src/routes/online-store/Features.tsx`).
The renderer skips theme items tagged `"capability"` while the feature is off (`internal/render/state.go`,
`features.go`), and the editor hides them (`routes/online-store/customize`).

| Capability | Tables | Go API | Storefront (theme) | Admin | Tests | Status |
|---|---|---|---|---|---|---|
| wishlist | `wishlist_items` (0040) | `engage/wishlist.go` (`/apps/wishlist*`) | `blocks/wishlist-button`, `sections/main-wishlist`, `templates/wishlist.json`, `assets/wishlist.js` | Features › Wishlist insights | `TestWishlistAndReviews` | shipped |
| product_search | (search 25) | predictive search | `sections/predictive-search` (tagged) | Online store › Search | capability gating (`features_test.go`) | shipped (gating) |
| variants_display | — | — | `blocks/variant-picker` color swatches, swatch images | Features | capability gating (`features_test.go`) | shipped |
| reviews | `product_reviews`, `review_votes`, `review_requests` (0041) | `engage/reviews.go`, `reviewpage.go` | `blocks/product-rating`, `sections/product-reviews`, `snippets/stars`, rich-snippet `aggregateRating` | Growth › Reviews | `TestWishlistAndReviews` | shipped |
| related_products | — | renderer recommendations, `recently_viewed` | `sections/related-products`, `sections/recently-viewed` | Features | capability gating (`features_test.go`) | shipped |
| back_in_stock | `stock_notifications` (0042) | `engage/stock.go` (email + WhatsApp) | `blocks/back-in-stock` | Features › insights | `TestBackInStockAndGiftMessages` | shipped |
| abandoned_cart | checkout recovery columns (0045) | `marketing/recovery.go` (3 steps, single-use code, WhatsApp opt-in, manual send) | checkout `?recover=` / `?discount=` | Orders › Abandoned checkouts, Marketing | `TestAbandonedCheckoutRecovery` | shipped (spec 27 §1) |
| discounts_storefront | `discount_codes.expires_at/max_uses` (0045) | free-shipping threshold in renderer | `snippets/cart-summary` free-shipping bar | Features | capability gating (`features_test.go`) | shipped |
| cod_confirmation | order COD columns (0043) | `engage/cod.go` (hold, confirm, decline, sweep) | account order panel | Order detail COD banner | `TestCODConfirmationAndReturns` | shipped |
| whatsapp_share | — | — | `blocks/share`, `blocks/whatsapp-cta`, `sections/whatsapp-button` | Features | capability gating (`features_test.go`) | shipped |
| order_notifications | `whatsapp_settings` (0039) | `notify/whatsapp.go` (Meta Cloud API, templates, webhook) | — | Settings › Notifications › WhatsApp | `whatsapp_test.go` | shipped |
| product_badges | `product_sales_ranks` (0043) | `engage/events.go` bestseller ranks | `blocks/product-badges`, `snippets/badges` | Features | capability gating (`features_test.go`) | shipped |
| announcement_bar | — | — | `sections/announcement-bar` (schedule, countries, close) | theme editor | capability gating (`features_test.go`) | shipped |
| newsletter_capture | (customers consent) | customers storefront form | `blocks/newsletter`, `sections/newsletter`, `sections/newsletter-popup` | Customers › Segments | capability gating (`features_test.go`) | shipped |
| stock_status | — | — | `blocks/inventory-status` (low-stock) | theme editor | capability gating (`features_test.go`) | shipped |
| size_guide | — | — | `blocks/size-chart` | theme editor | capability gating (`features_test.go`) | shipped |
| order_tracking | — | `account` order status page and lookup | footer "Track your order", `/orders/{token}` | — | `account_test.go` | shipped |
| returns_requests | `return_requests` (0043) | `engage/returns.go` | account order panel | Orders › Returns | `TestCODConfirmationAndReturns` | shipped |
| reorder | — | `account/orders.go` buy again | account order page | — | `account_test.go` | shipped |
| gift_cards | `gift_cards`, `gift_card_transactions`, `checkouts.applied_gift_cards` (0046) | `internal/giftcards` (issue on purchase, redeem at checkout, refunds, scheduled delivery, balance check) | `snippets/gift-card-recipient`, `/gift_cards/check`, checkout code field | Catalog › Gift cards, refund "as gift card" | `TestGiftCards` | shipped (spec 16 §4, paid plans) |
| gift_message | checkout and order gift columns (0043) | `engage/gift.go` | checkout field, account panel, packing slip | Order detail | `TestBackInStockAndGiftMessages` | shipped |
| quick_view | — | — | `snippets/product-card` + `layout/theme` quick view | Features | capability gating (`features_test.go`) | shipped |
| image_zoom | — | — | `sections/main-product` zoom dialog | Features | capability gating (`features_test.go`) | shipped |

## Analytics (spec 26)

`internal/analytics`, migration 0044: first-party collector `/.sooquna/e`, daily-partitioned events,
sessions, order facts, rollups, about 48 reports plus `abandoned_recovery`, CSV and xlsx export, scheduled
report emails, live view (Redis + SSE), consent banner, pixels with server-side conversions (Meta CAPI,
TikTok, Snapchat, GA4 MP) and sandboxed custom pixels. Admin: Analytics, Reports, Live view, Settings ›
Customer events. Tests: `TestAnalytics`, `TestServerSideConversions`.

## Marketing (spec 27)

`internal/marketing`, migration 0045:

| Spec | Shipped as | Tests |
|---|---|---|
| §1 abandoned checkout recovery | `recovery.go`, admin send/copy/WhatsApp link, report | `TestAbandonedCheckoutRecovery` |
| §2 automations | `flows.go`, `recipes.go` (welcome, thank-you, win-back, birthday, VIP), triggers, frequency cap | `TestCampaignsAutomationsFeedsSEO` |
| §3 email campaigns | `content.go` block builder (header, heading, text, image, button, live products, discount, divider, social, spacer; en/ar RTL), `campaigns.go`, `messages.go` (consent + suppression at send, RFC 8058 one-click unsubscribe, opens, clicks, 5-day attribution, plan quota `marketing_emails`, separate SMTP2GO key `SMTP2GO_MARKETING_API_KEY`) | same |
| §4 SEO tools | `seo.go` bulk editor, alt text, broken links, rich-result readiness; verification tags in Preferences | same |
| §5 product feeds | `feeds.go` Google format XML/TSV for Google, Meta, TikTok, Snapchat, secret token, hourly cache, checks | same |
| §6 activity and UTM | `activity.go` overview, admin UTM builder | same |

Not built (stated in the spec as later phases): Content API pushes to Merchant Center, WhatsApp commerce
catalog, loyalty/referral, overage billing for emails (spec 29; sending stops at the quota and the owner
is told).
