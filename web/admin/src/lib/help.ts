// The merchant help center (specs-v2/59 §4) from inside the admin: which
// article answers each page, the help index the panel searches, and the
// last few errors the admin showed (sent with "Contact support").
//
// Every admin route has an article here; lib/help.test.ts fails CI when a
// route has none or the article doesn't exist (web/marketing
// src/content/docs/help/<slug>.mdx).

/** The website with the help center (sooquna.com). */
export const HELP_URL = ((import.meta.env.VITE_HELP_URL as string | undefined) || "https://sooquna.com").replace(/\/+$/, "");

/** helpPage is an article's public URL in the admin's language. */
export const helpPage = (slug: string, locale: string) => `${HELP_URL}${locale === "ar" ? "/ar" : ""}/help${slug ? `/${slug}` : ""}`;

/** helpEmbed is an article without the site around it, for the panel's frame. */
export const helpEmbed = (slug: string, locale: string) => `${HELP_URL}${locale === "ar" ? "/ar" : ""}/help-embed/${slug}`;

// Admin routes (relative to /store/$handle; others from the root) and the
// article that answers them. The longest matching pattern wins; $param
// segments match any one segment.
export const storeHelp: Record<string, string> = {
  "": "getting-started/find-your-way",
  "/orders": "orders/process-orders",
  "/orders/$orderId": "orders/process-orders",
  "/orders/$orderId/fulfill": "orders/fulfil-and-ship",
  "/orders/$orderId/refund": "orders/refunds",
  "/orders/manual": "orders/manual-orders",
  "/orders/recovered": "orders/recovered-carts",
  "/orders/returns": "orders/returns",
  "/products": "products/add-a-product",
  "/products/$productId/variants": "products/variants",
  "/collections": "products/collections",
  "/gift_cards": "products/gift-cards",
  "/inventory": "inventory/stock-levels",
  "/inventory/counts": "inventory/counts-and-transfers",
  "/transfers": "inventory/counts-and-transfers",
  "/purchase-orders": "inventory/purchase-orders",
  "/customers": "customers/customers",
  "/customers/segments": "customers/segments",
  "/inbox": "whatsapp/inbox",
  "/messages": "customers/customers",
  "/marketing": "marketing/email-campaigns",
  "/marketing/automations": "marketing/automations",
  "/marketing/whatsapp": "whatsapp/broadcasts",
  "/marketing/offers": "marketing/post-purchase-offers",
  "/launchpad": "marketing/launchpad",
  "/workflows": "marketing/workflows",
  "/loyalty": "marketing/loyalty",
  "/marketing/feeds": "marketing/product-feeds",
  "/discounts": "marketing/discounts",
  "/reviews": "marketing/reviews",
  "/storefront/themes": "online-store/themes",
  "/storefront/features": "online-store/features", // wishlist and back-in-stock insights
  "/apps": "online-store/apps",
  "/apps/store": "online-store/apps",
  "/storefront/pages": "online-store/pages",
  "/storefront/menus": "online-store/menus",
  "/storefront/blog": "online-store/blog",
  "/storefront/files": "products/photos",
  "/storefront/preferences": "online-store/preferences",
  "/storefront/seo": "marketing/seo",
  "/storefront/search": "online-store/search",
  "/storefront/translate": "online-store/languages",
  "/storefront/custom-content": "online-store/custom-content",
  "/analytics": "analytics/dashboard",
  "/analytics/reports": "analytics/reports",
  "/settings": "getting-started/find-your-way",
  "/settings/store-profile": "getting-started/setup-guide",
  "/settings/languages": "online-store/languages",
  "/settings/store-status": "online-store/preferences",
  "/settings/policies": "policies/store-policies",
  "/settings/payment-methods": "payments/payment-methods",
  "/settings/channels": "sales-channels/social",
  "/settings/pos": "sales-channels/point-of-sale",
  "/settings/ai": "account/ai-features",
  "/settings/checkout": "payments/checkout",
  "/settings/shipping": "shipping/zones-and-rates",
  "/settings/shipping/local-delivery": "shipping/local-delivery",
  "/settings/taxes": "taxes/vat",
  "/settings/invoices": "taxes/invoices",
  "/settings/warehouses": "inventory/warehouses",
  "/settings/inventory": "inventory/stock-levels",
  "/settings/notifications": "account/notifications",
  "/settings/custom-fields": "online-store/custom-content",
  "/settings/customer-accounts": "customers/accounts",
  "/settings/customer-privacy": "policies/privacy-requests",
  "/settings/customer-events": "marketing/tracking",
  "/settings/team": "account/team",
  "/settings/subscription": "account/plans-and-billing",
  "/settings/billing": "account/plans-and-billing",
  "/settings/domains": "domains/connect-a-domain",
  "/settings/apps": "account/apps",
  "/settings/activity": "account/team",
};

// Routes outside a store (the chooser, sign-up, editors, invitations).
export const rootHelp: Record<string, string> = {
  "/stores": "getting-started/create-your-store",
  "/onboarding": "getting-started/create-your-store",
  "/partners": "account/partners",
  "/apps/install": "account/apps",
  "/invitations": "account/team",
  "/ownership-transfers": "account/team",
  "/transfers": "account/partners",
  "/organizations": "account/partners",
  "/org/$org": "account/organizations",
  "/editor/$handle/themes/$themeId/customize": "online-store/visual-editor",
  "/editor/$handle/themes/$themeId/code": "online-store/custom-content",
};

const segs = (p: string) => p.split("/").filter(Boolean);

// matches: pattern is a prefix of path, segment by segment ($x = any).
function matches(pattern: string, path: string) {
  const a = segs(pattern), b = segs(path);
  return a.length <= b.length && a.every((s, i) => s.startsWith("$") || s === b[i]);
}

function best(map: Record<string, string>, path: string): string | undefined {
  let found: string | undefined, len = -1;
  for (const [pattern, slug] of Object.entries(map)) {
    // Longer patterns win; at the same length, exact segments beat $params.
    const n = segs(pattern).length * 10 + segs(pattern).filter((x) => !x.startsWith("$")).length;
    // "" (the store home) only answers the home page itself.
    if (pattern === "" ? segs(path).length === 0 : matches(pattern, path)) {
      if (n > len) { found = slug; len = n; }
    }
  }
  return found;
}

/** helpMatch is the article mapped to an admin URL path (/store/x/orders/1 or /stores), if any. */
export function helpMatch(pathname: string): string | undefined {
  const m = pathname.match(/^\/store\/[^/]+(\/.*)?$/);
  return m ? best(storeHelp, (m[1] ?? "").replace(/\/$/, "")) : best(rootHelp, pathname);
}

/** helpFor is the article for an admin URL path; the admin tour when none is mapped. */
export const helpFor = (pathname: string): string => helpMatch(pathname) ?? "getting-started/find-your-way";

// ---------- the help index (web/marketing src/pages/help-index.json.ts) ----------

export type HelpArticle = { slug: string; locale: "en" | "ar"; title: string; description: string; section: string; url: string; embed: string; headings: string[]; text: string };
export type HelpIndex = { sections: { id: string; label: string; ar: string }[]; articles: HelpArticle[] };

export async function loadHelpIndex(): Promise<HelpIndex> {
  const res = await fetch(`${HELP_URL}/help-index.json`);
  if (!res.ok) throw new Error(`help index: ${res.status}`);
  return res.json();
}

const fold = (s: string) => s.toLowerCase().normalize("NFKD").replace(/[ً-ٰٟ]/g, "").replace(/[أإآ]/g, "ا").replace(/ة/g, "ه").replace(/ى/g, "ي");

/** searchHelp ranks articles: title words count most, then headings, then text. */
export function searchHelp(index: HelpIndex, query: string, locale: string, limit = 8): HelpArticle[] {
  const words = fold(query).split(/\s+/).filter((w) => w.length > 1);
  if (words.length === 0) return [];
  // Arabic falls back to English for articles not translated yet.
  const lang = locale === "ar" ? "ar" : "en";
  const pool = index.articles.filter((a) => a.locale === lang);
  if (lang === "ar") {
    const have = new Set(pool.map((a) => a.slug));
    pool.push(...index.articles.filter((a) => a.locale === "en" && !have.has(a.slug)));
  }
  const scored = pool.map((a) => {
    const title = fold(a.title), heads = fold(a.headings.join(" ")), desc = fold(a.description), text = fold(a.text);
    let score = 0;
    for (const w of words) {
      const s = (title.includes(w) ? 10 : 0) + (heads.includes(w) ? 4 : 0) + (desc.includes(w) ? 3 : 0) + (text.includes(w) ? 1 : 0);
      if (s === 0) return { a, score: 0 }; // every word must appear somewhere
      score += s;
    }
    return { a, score };
  });
  return scored.filter((x) => x.score > 0).sort((x, y) => y.score - x.score).slice(0, limit).map((x) => x.a);
}

// ---------- recent errors (attached to support requests) ----------

export type RecentError = { status: number; code: string; message: string; request_id: string; path: string; at: string };
const recent: RecentError[] = [];

/** noteError keeps the admin's last five API errors (lib/api calls it). */
export function noteError(e: RecentError) {
  recent.push(e);
  if (recent.length > 5) recent.shift();
}

export const recentErrors = (): RecentError[] => [...recent];
