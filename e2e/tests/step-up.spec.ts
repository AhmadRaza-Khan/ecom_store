import { expect, test } from "@playwright/test";
import { env } from "../lib/env";
import { adminAPI, openAdmin, signUpMerchant } from "../lib/merchant";
import { totp } from "../lib/totp";

// A sensitive setting needs two-step verification. A merchant without it is
// sent to turn it on, then straight back to the setting they opened, after
// signing in again with the new second step: no finding their way back.
test("turning on two-step verification returns to the setting @smoke", async ({ browser }) => {
  const ctx = await browser.newContext({ ignoreHTTPSErrors: true });
  const m = await signUpMerchant(ctx); // no second step yet
  const { call } = await adminAPI(ctx);
  await call("POST", "/admin/v1/onboarding/profile", { type: "merchant", name: "E2E Owner", country: "QA", locale: "en", merchant: { selling_now: false, industry: "grocery" } });
  const store = await call<{ store_id: string; handle: string }>("POST", "/admin/v1/stores",
    { name: `Step Up ${Date.now().toString(36)}`, country: "QA", currency: "QAR", locales: ["en"], color: "#1c1917", industry: "grocery", seed_demo: false });
  await expect.poll(async () => (await call<{ finished: boolean }>("GET", `/admin/v1/stores/${store.store_id}/provisioning`)).finished, { timeout: 60_000 }).toBe(true);

  const page = await openAdmin(ctx, store.handle, "/settings/payment-methods");
  const settings = page.url();
  await page.getByRole("button", { name: /Activate|Manage/ }).first().click();
  const dialog = page.getByRole("dialog");
  await expect(dialog.getByText("Turn on two-step verification")).toBeVisible();
  await dialog.getByRole("link", { name: "Open account security" }).click();

  // The account page says why, and comes back once it's on.
  await page.waitForURL((u) => u.origin === new URL(env.accounts).origin && u.pathname === "/account");
  await expect(page.getByText("Turn on two-step verification below to continue")).toBeVisible();
  await page.getByRole("button", { name: "Set up authenticator app" }).click();
  await expect(page.locator("[data-totp-secret]")).toHaveText(/[A-Z2-7]{4}/);
  const secret = (await page.locator("[data-totp-secret]").textContent())!.replace(/\s+/g, "");
  await page.getByLabel("Verification code").fill(totp(secret));
  await page.getByRole("button", { name: "Turn on" }).click();
  await expect(page.locator("[data-codes-list] li").first()).toBeVisible();
  await page.getByRole("link", { name: "Continue to admin" }).click();

  // Sign in again with the new second step.
  await page.waitForURL((u) => u.pathname.startsWith("/login"));
  const pw = page.locator("input[name=password]");
  if (!(await pw.isVisible())) await page.getByRole("button", { name: /Continue with email/ }).click();
  await pw.fill(m.password);
  await page.locator("button[type=submit]").first().click();
  await page.waitForURL((u) => u.pathname.startsWith("/login/mfa"));
  const code = page.locator("input[name=code]").filter({ visible: true }).first();
  await code.fill(totp(secret, Date.now() + 30_000));
  await code.press("Enter");

  // Back on the setting, with its form open.
  await page.waitForURL((u) => u.origin === new URL(env.admin).origin && u.pathname === new URL(settings).pathname, { timeout: 30_000 });
  await expect(page.getByRole("dialog")).toBeVisible();
  await expect(page.getByRole("dialog").getByText("Turn on two-step verification")).toHaveCount(0);
  await ctx.close();
});
