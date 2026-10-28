import { expect, test } from "../fixtures";
import { env } from "../lib/env";
import { linkIn, waitForMail } from "../lib/mailpit";
import { openAdmin, signUpMerchant } from "../lib/merchant";

// Staff permissions end to end: the owner invites a marketing manager, who
// accepts from the email and can then reach discounts but not orders — in
// the admin's navigation and at the API.
test("a marketing staff member can't see orders", async ({ shop, browser }) => {
  const email = `e2e-staff-${Date.now().toString(36)}@example.com`;
  await shop.call("POST", `/admin/v1/stores/${shop.store.id}/staff/invitations`, { email, role_key: "marketing", permissions: [], location_ids: null });
  const invite = await waitForMail(email, /You're invited to/);
  const link = linkIn(invite, /invitations\/accept/);

  const ctx = await browser.newContext({ ignoreHTTPSErrors: true });
  await signUpMerchant(ctx, { email });
  const page = await ctx.newPage();
  await page.goto(link);
  await expect(page.getByRole("heading", { name: "Join team" })).toBeVisible();
  await page.getByRole("button", { name: "Accept" }).click();
  await page.waitForURL((u) => u.pathname.startsWith(`/store/${shop.store.handle}`) || u.pathname === "/stores");

  const admin = await openAdmin(ctx, shop.store.handle);
  const nav = admin.getByRole("navigation").first();
  await expect(nav.getByRole("link", { name: "Discounts" })).toBeVisible();
  await expect(nav.getByRole("link", { name: "Orders", exact: true })).toHaveCount(0);

  // Typing the address doesn't help either: the API refuses.
  await admin.goto(`${env.admin}/store/${shop.store.handle}/orders`);
  await expect(admin.getByText(/permission|access/i).first()).toBeVisible();
  const status = await admin.evaluate(async (id) => {
    const tok = await (await fetch("/bff/token", { method: "POST", headers: { "X-Requested-With": "sooquna-admin" } })).json();
    return (await fetch(`/api/admin/v1/stores/${id}/orders`, { headers: { Authorization: `Bearer ${tok.access_token}` } })).status;
  }, shop.store.id);
  expect(status).toBe(403);
  await ctx.close();
});
