import type { Page } from "@playwright/test";
import { expect, test } from "../fixtures";
import { addToCart } from "../lib/buyer";

// Visual regression (specs 37 §1): the storefront and checkout in English
// and Arabic, on desktop and mobile. Baselines come from CI's browser image
// (fonts differ between machines): a missing one is written and uploaded
// with the run, to be reviewed and committed. Each run's store has a new
// name, so whatever shows it is masked.
const masked = (page: Page) => [page.locator(".header__heading, .header__logo, .footer__copy, .footer__heading, [data-store-name]"),
  page.locator("header").getByRole("link").first(), page.locator(".shop-name, .store-name")];

for (const lang of ["", "/ar"]) {
  const tag = lang ? "ar" : "en";
  test(`product page ${tag} @visual`, async ({ shop, page }) => {
    await page.goto(`${shop.store.url}${lang}/products/${shop.product.handle}`);
    await page.evaluate(() => document.fonts.ready);
    await expect(page).toHaveScreenshot(`product-${tag}.png`, { mask: masked(page) });
  });

  test(`checkout ${tag} @visual`, async ({ shop, page }) => {
    await addToCart(page, `${shop.store.url}${lang}`, shop.product.handle);
    await page.goto(`${shop.store.url}${lang}/checkout`);
    await page.waitForURL(/\/checkouts\//);
    await page.evaluate(() => document.fonts.ready);
    await expect(page).toHaveScreenshot(`checkout-${tag}.png`, { mask: masked(page) });
  });
}
