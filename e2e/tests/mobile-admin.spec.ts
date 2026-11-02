import { expect, test } from "../fixtures";
import { env } from "../lib/env";

// On a phone the admin never scrolls sideways: every page fits the screen
// (long URLs and labels truncate inside their cards).
test("admin pages fit a phone screen @mobile", async ({ shop, browser, isMobile }) => {
  test.skip(!isMobile, "phones only");
  const ctx = await browser.newContext({ ...test.info().project.use, ignoreHTTPSErrors: true, storageState: await shop.ctx.storageState() });
  const page = await ctx.newPage();
  await page.goto(`${env.admin}/stores`);
  await page.locator(`a[href="/store/${shop.store.handle}"]`).click();
  await page.waitForURL(/\/store\//);
  const wide: string[] = [];
  for (const path of ["", "/orders", "/products", `/products/${shop.product.id}`, "/customers", "/settings", "/settings/general",
    "/settings/notifications", "/settings/payment-methods", "/online-store/themes", "/analytics", "/marketing", "/discounts", "/orders/manual/new"]) {
    await page.goto(`${env.admin}/store/${shop.store.handle}${path}`);
    await page.waitForLoadState("networkidle");
    const [scroll, width] = await page.evaluate(() => [document.documentElement.scrollWidth, document.documentElement.clientWidth]);
    if (scroll > width) wide.push(`${path || "/"}: ${scroll}px wide on a ${width}px screen`);
  }
  expect(wide, "pages that scroll sideways").toEqual([]);
  await ctx.close();
});
