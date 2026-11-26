import type { Page } from "@playwright/test";
import type { Call, Store } from "../lib/merchant";

// The help center's screenshots (specs-v2/59 §2): each is an admin page of a
// store full of sample data, captured in English and Arabic by capture.spec.ts
// into web/marketing/src/assets/help/<locale>/<name>.png. Articles show them
// with ![…](../../../../assets/help/en/<name>.png) (Arabic: …/ar/…).
// Change a page in the admin, then `make help-screenshots`.
export type Ctx = { call: Call; store: Store; first: (path: string) => Promise<string> };
export type Shot = {
  name: string;
  /** The admin page, relative to /store/<handle>; a function for pages that need an id. */
  path: string | ((c: Ctx) => Promise<string>);
  /** Something to do before the picture (open a menu, a dialog). */
  act?: (page: Page) => Promise<void>;
};

export const shots: Shot[] = [
  { name: "home", path: "" },
  { name: "products", path: "/products" },
  { name: "product-new", path: "/products/new" },
  { name: "product", path: async (c) => `/products/${await c.first("/products?limit=1")}` },
  { name: "collections", path: "/collections" },
  { name: "gift-cards", path: "/gift_cards" },
  { name: "inventory", path: "/inventory" },
  { name: "stock-counts", path: "/inventory/counts" },
  { name: "purchase-orders", path: "/purchase-orders" },
  { name: "orders", path: "/orders" },
  { name: "order", path: async (c) => `/orders/${await c.first("/orders?limit=1")}` },
  { name: "manual-order", path: "/orders/manual/new" },
  { name: "recovered-carts", path: "/orders/recovered" },
  { name: "returns", path: "/orders/returns" },
  { name: "customers", path: "/customers" },
  { name: "segments", path: "/customers/segments" },
  { name: "inbox", path: "/inbox" },
  { name: "discounts", path: "/discounts" },
  { name: "campaigns", path: "/marketing/campaigns" },
  { name: "automations", path: "/marketing/automations" },
  { name: "whatsapp-broadcasts", path: "/marketing/whatsapp" },
  { name: "feeds", path: "/marketing/feeds" },
  { name: "reviews", path: "/reviews" },
  { name: "themes", path: "/storefront/themes" },
  { name: "features", path: "/storefront/features" },
  { name: "pages", path: "/storefront/pages" },
  { name: "menus", path: "/storefront/menus" },
  { name: "blog", path: "/storefront/blog" },
  { name: "preferences", path: "/storefront/preferences" },
  { name: "seo", path: "/storefront/seo" },
  { name: "search", path: "/storefront/search" },
  { name: "translate", path: "/storefront/translate" },
  { name: "custom-content", path: "/storefront/custom-content" },
  { name: "analytics", path: "/analytics" },
  { name: "reports", path: "/analytics/reports" },
  { name: "settings", path: "/settings" },
  { name: "store-profile", path: "/settings/store-profile" },
  { name: "languages", path: "/settings/languages" },
  { name: "policies", path: "/settings/policies" },
  { name: "payments", path: "/settings/payment-methods" },
  { name: "checkout", path: "/settings/checkout" },
  { name: "shipping", path: "/settings/shipping" },
  { name: "taxes", path: "/settings/taxes" },
  { name: "invoices", path: "/settings/invoices" },
  { name: "warehouses", path: "/settings/warehouses" },
  { name: "notifications", path: "/settings/notifications" },
  { name: "custom-fields", path: "/settings/custom-fields" },
  { name: "customer-accounts", path: "/settings/customer-accounts" },
  { name: "customer-events", path: "/settings/customer-events" },
  { name: "team", path: "/settings/team" },
  { name: "subscription", path: "/settings/subscription" },
  { name: "domains", path: "/settings/domains" },
  { name: "apps", path: "/settings/apps" },
  { name: "help-panel", path: "/orders", act: async (page) => {
    await page.getByRole("button", { name: /^(Help|المساعدة)$/ }).first().click();
    // Wait for the article list (the help index comes from the website).
    await page.getByRole("dialog").locator("li").first().waitFor();
  } },
];
