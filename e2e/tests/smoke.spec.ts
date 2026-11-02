import { expect, test } from "@playwright/test";
import { env } from "../lib/env";
import { linkIn, waitForMail } from "../lib/mailpit";
import { adminAPI } from "../lib/merchant";

// The merchant's first ten minutes, through the real pages: sign up, verify
// the email, tell us about you, create a store, add a product, and see it on
// the storefront.
test("sign up, create a store, add a product, see it live @smoke", async ({ page, context }) => {
  const email = `e2e-smoke-${Date.now().toString(36)}@example.com`;

  await page.goto(`${env.accounts}/signup`);
  await page.locator("input[name=email]").fill(email);
  await page.locator("input[name=password]").fill(env.password);
  await page.locator("button[type=submit]").click();
  await page.waitForURL((u) => u.pathname === "/account");

  const verify = await waitForMail(email, /verify|confirm/i);
  await page.goto(linkIn(verify, /verify-email/));

  await page.goto(env.admin + "/");
  await page.waitForURL((u) => u.pathname === "/onboarding");
  await page.getByRole("button", { name: /A merchant/ }).click();
  await page.getByLabel("Your name").fill("Smoke Owner");
  await page.getByRole("button", { name: "Not yet" }).click();
  await page.getByRole("button", { name: "Continue" }).click();

  await page.waitForURL((u) => u.pathname === "/stores/new");
  const name = `Smoke Kitchen ${Date.now().toString(36)}`;
  await page.getByLabel("Store name").fill(name);
  await page.getByRole("button", { name: "Continue" }).click();
  await expect(page.getByText("Step 2 of 3")).toBeVisible();
  await page.getByRole("button", { name: "Continue" }).click();
  await expect(page.getByText("Step 3 of 3")).toBeVisible();
  await page.getByRole("radio", { name: "Grocery & food" }).click();
  await page.getByRole("button", { name: "Create store" }).click();
  await page.waitForURL(/\/store\/[a-z0-9-]+/, { timeout: 60_000 });
  const handle = new URL(page.url()).pathname.split("/")[2];

  await page.goto(`${env.admin}/store/${handle}/products/new`);
  await page.getByRole("textbox", { name: "Title", exact: true }).fill("Saffron Rice Pudding");
  await page.getByRole("textbox", { name: "Price (QAR)", exact: true }).fill("24");
  await page.getByLabel("Available Main location").fill("10");
  await page.getByRole("button", { name: "Save", exact: true }).click();
  await page.waitForURL(/\/products\/[0-9a-f-]{36}$/);

  // Launching needs a paid plan; a new store opens its storefront by turning
  // the password off, as the fixture does.
  const { call } = await adminAPI(context);
  const stores = await call<{ stores: { id: string; handle: string }[] }>("GET", `/admin/v1/me/stores?q=${handle}&limit=20`);
  const id = stores.stores.find((s) => s.handle === handle)!.id;
  const prefs = await call<any>("GET", `/admin/v1/stores/${id}/online-store/preferences`);
  await call("PUT", `/admin/v1/stores/${id}/online-store/preferences`, { version: prefs.version, home_title: prefs.home_title,
    home_description: prefs.home_description, share_image_asset_id: prefs.share_image_asset_id, password_enabled: false, password: "",
    password_message: prefs.password_message, spam_protection: prefs.spam_protection, blocked_countries: prefs.blocked_countries,
    verification_tags: prefs.verification_tags });

  await page.goto(`${env.store(handle)}/products/saffron-rice-pudding`);
  await expect(page.getByRole("heading", { name: "Saffron Rice Pudding" })).toBeVisible();
  await expect(page.getByText(/QAR\s*24/).first()).toBeVisible();
  await expect(page.getByRole("main").getByRole("button", { name: "Add to cart" }).first()).toBeEnabled();
});
