import AxeBuilder from "@axe-core/playwright";
import type { Page } from "@playwright/test";
import { expect, test } from "../fixtures";
import { addToCart } from "../lib/buyer";
import { openAdmin } from "../lib/merchant";

// Accessibility (specs 37 §1): no serious or critical WCAG 2.1 AA problems on
// the pages shoppers and merchants use most.
async function audit(page: Page, name: string) {
  const r = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa"]).analyze();
  const bad = r.violations.filter((v) => v.impact === "serious" || v.impact === "critical");
  expect.soft(bad.map((v) => `${v.id} (${v.impact}): ${v.help} — ${v.nodes.slice(0, 3).map((n) => n.target.join(" ")).join(", ")}`),
    `${name} has accessibility problems`).toEqual([]);
}

test("storefront pages", async ({ shop, page }) => {
  for (const [name, path] of [["home", "/"], ["product", `/products/${shop.product.handle}`], ["collection", "/collections/all"], ["Arabic home", "/ar"]]) {
    await page.goto(shop.store.url + path);
    await audit(page, name);
  }
  await addToCart(page, shop.store.url, shop.product.handle);
  await page.goto(`${shop.store.url}/cart`);
  await audit(page, "cart");
  await page.goto(`${shop.store.url}/checkout`);
  await page.waitForURL(/\/checkouts\//);
  await audit(page, "checkout");
});

test("admin pages", async ({ shop }) => {
  const admin = await openAdmin(shop.ctx, shop.store.handle);
  for (const path of ["", "/orders", "/products", `/products/${shop.product.id}`, "/customers", "/settings"]) {
    await admin.goto(`${admin.url().split("/store/")[0]}/store/${shop.store.handle}${path}`);
    await admin.waitForLoadState("networkidle");
    await audit(admin, `admin ${path || "home"}`);
  }
});
