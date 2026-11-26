import { existsSync } from "node:fs";
import { resolve } from "node:path";
import { describe, expect, it } from "vitest";
import { router } from "../router";
import { helpFor, helpMatch, rootHelp, searchHelp, storeHelp, type HelpIndex } from "./help";

// specs-v2/59 §6: every admin route has a help link, and it resolves.
const helpDir = resolve(__dirname, "../../../marketing/src/content/docs");
const article = (slug: string, ar = false) => resolve(helpDir, ar ? "ar/help" : "help", `${slug}.mdx`);

// Routes that only redirect (pages moved in the redesign) or catch unknown URLs.
const redirects = new Set(["/", "/store/$handle/content", "/store/$handle/settings/files", "/store/$handle/customers/privacy", "/store/$handle/$",
  "/store/$handle/storefront/themes/$themeId/code"]);

describe("help links", () => {
  const paths = Object.keys(router.routesByPath).filter((p) => !redirects.has(p));

  it("finds the admin's routes", () => {
    expect(paths.length).toBeGreaterThan(100);
  });

  it("maps every admin route to an article", () => {
    const moved = /^\/store\/\$handle(\/settings)?\/(content\/|online-store\/|draft_orders|orders\/abandoned|general$|plan$|users$|payments$|locations|custom-data$|content$)/;
    const missing = paths.filter((p) => !moved.test(p) && helpMatch(p.replace("$handle", "demo")) === undefined);
    expect(missing).toEqual([]);
  });

  it("links only to articles that exist", () => {
    const slugs = new Set([...Object.values(storeHelp), ...Object.values(rootHelp), "getting-started/find-your-way"]);
    expect([...slugs].filter((s) => !existsSync(article(s)))).toEqual([]);
  });

  it("picks the most specific article", () => {
    expect(helpFor("/store/demo/orders")).toBe("orders/process-orders");
    expect(helpFor("/store/demo/orders/123/refund")).toBe("orders/refunds");
    expect(helpFor("/store/demo/orders/manual/9")).toBe("orders/manual-orders");
    expect(helpFor("/store/demo/settings/shipping/local-delivery/4")).toBe("shipping/local-delivery");
    expect(helpFor("/store/demo/products/1/variants/2")).toBe("products/variants");
    expect(helpFor("/store/demo")).toBe("getting-started/find-your-way");
    expect(helpFor("/store/demo/")).toBe("getting-started/find-your-way");
    expect(helpFor("/stores/new")).toBe("getting-started/create-your-store");
    expect(helpFor("/somewhere/else")).toBe("getting-started/find-your-way");
  });
});

describe("help search", () => {
  const a = (slug: string, locale: "en" | "ar", title: string, text = "") =>
    ({ slug, locale, title, description: "", section: "", url: "", embed: "", headings: [], text });
  const index: HelpIndex = { sections: [], articles: [
    a("domains/connect-a-domain", "en", "Connect your domain", "Add a CNAME record at your registrar."),
    a("orders/cash-on-delivery", "en", "Cash on delivery", "Confirm COD orders on WhatsApp."),
    a("domains/connect-a-domain", "ar", "اربط نطاقك", "أضف سجل CNAME لدى مسجّل النطاق."),
  ] };

  it("ranks titles first and needs every word", () => {
    expect(searchHelp(index, "domain", "en").map((x) => x.slug)).toEqual(["domains/connect-a-domain"]);
    expect(searchHelp(index, "cname whatsapp", "en")).toEqual([]);
    expect(searchHelp(index, "COD whatsapp", "en").map((x) => x.slug)).toEqual(["orders/cash-on-delivery"]);
  });

  it("searches Arabic, falling back to English articles", () => {
    expect(searchHelp(index, "نطاق", "ar").map((x) => x.locale)).toEqual(["ar"]);
    expect(searchHelp(index, "cash", "ar").map((x) => x.slug)).toEqual(["orders/cash-on-delivery"]);
  });
});
