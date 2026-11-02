import { expect, test } from "../fixtures";
import { addToCart } from "../lib/buyer";
import { openAdmin } from "../lib/merchant";

// Arabic is a first-class language: the storefront, checkout and admin turn
// right-to-left and speak Arabic end to end.
test("an Arabic shopper browses and checks out right-to-left @mobile", async ({ shop, browser }) => {
  const ctx = await browser.newContext({ ignoreHTTPSErrors: true, locale: "ar-QA" });
  const page = await ctx.newPage();
  await page.goto(`${shop.store.url}/ar/products/${shop.product.handle}`);
  await expect(page.locator("html")).toHaveAttribute("dir", "rtl");
  await expect(page.locator("html")).toHaveAttribute("lang", /^ar/);
  await addToCart(page, `${shop.store.url}/ar`, shop.product.handle);

  await page.goto(`${shop.store.url}/ar/checkout`);
  await page.waitForURL(/\/checkouts\/[a-z0-9]+/);
  await expect(page.locator("html")).toHaveAttribute("dir", "rtl");
  await expect(page.getByRole("button", { name: /ادفع الآن|إتمام الطلب/ })).toBeVisible();
  // Prices stay left-to-right inside right-to-left text.
  await expect(page.getByText(/85[.,]00/).filter({ visible: true }).first()).toBeVisible();
  await ctx.close();
});

test("the admin switches to Arabic", async ({ shop }) => {
  const admin = await openAdmin(shop.ctx, shop.store.handle, "/orders");
  await admin.getByRole("button", { name: "العربية" }).click();
  await expect(admin.locator("html")).toHaveAttribute("dir", "rtl");
  await expect(admin.getByRole("link", { name: "الطلبات" }).first()).toBeVisible();
  await admin.getByRole("button", { name: "English" }).click();
  await expect(admin.locator("html")).toHaveAttribute("dir", "ltr");
});
