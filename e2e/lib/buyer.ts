import { expect, type Page } from "@playwright/test";

export type Buyer = { email: string; first: string; last: string; address: string; city: string; phone: string };

export const buyer = (tag = "buyer"): Buyer => ({
  email: `e2e-${tag}-${Date.now().toString(36)}${Math.random().toString(36).slice(2, 5)}@example.com`,
  first: "Mariam", last: "Al-Kuwari", address: "Building 12, Street 340", city: "Doha", phone: "+97455512345",
});

// addToCart opens a product and adds one to the cart.
export async function addToCart(page: Page, storeURL: string, handle: string) {
  await page.goto(`${storeURL}/products/${handle}`);
  const add = page.getByRole("main").getByRole("button", { name: /Add to cart|أضف إلى السلة/ }).first();
  const added = page.waitForResponse((r) => r.url().includes("/cart/add") && r.ok());
  await add.click();
  await added;
}

// checkoutCOD pays for the cart with cash on delivery and returns the order
// name from the thank-you page.
export async function checkoutCOD(page: Page, storeURL: string, b: Buyer): Promise<string> {
  await page.goto(`${storeURL}/checkout`);
  await page.waitForURL(/\/checkouts\/[a-z0-9]+/);
  await page.getByLabel("Email").first().fill(b.email);
  await page.locator('select[name="shipping_address[country_code]"]').selectOption("QA");
  const f = (k: string) => page.locator(`[name="shipping_address[${k}]"]`);
  await f("first_name").fill(b.first);
  await f("last_name").fill(b.last);
  await f("address1").fill(b.address);
  await f("city").fill(b.city);
  await f("phone").fill(b.phone);
  await expect(page.getByText("Standard delivery")).toBeVisible();
  await page.locator('[name="payment_method"][value="cod"]').check();
  await page.getByRole("button", { name: /Pay now|Complete order/ }).click();
  await page.waitForURL(/thank[-_]you|\/orders\//, { timeout: 30_000 });
  const name = (await page.getByText(/#\d{4,}/).first().textContent())!.match(/#\d+/)![0];
  return name;
}
