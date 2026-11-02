import { expect, test } from "@playwright/test";
import { env } from "../lib/env";
import { linkIn, waitForMail } from "../lib/mailpit";
import { adminAPI, signUpMerchant } from "../lib/merchant";

// A partner builds a development store and hands it to the client: the
// client accepts from the email and becomes its owner; the partner stays on
// as a collaborator.
test("partner transfers a development store to a client", async ({ browser }) => {
  const partnerCtx = await browser.newContext({ ignoreHTTPSErrors: true });
  await signUpMerchant(partnerCtx, { mfa: true });
  const { call } = await adminAPI(partnerCtx);
  await call("POST", "/admin/v1/onboarding/profile", { type: "partner", name: "E2E Partner", country: "QA", locale: "en",
    partner: { company: `E2E Agency ${Date.now().toString(36)}`, website: "", services: ["store_setup"], team_size: "1", accept_agreement: true } });
  const { organizations } = await call<{ organizations: { id: string; type: string }[] }>("GET", "/admin/v1/me/organizations");
  const org = organizations.find((o) => o.type === "partner")!;

  const name = `Client Shop ${Date.now().toString(36)}`;
  const dev = await call<{ store_id: string; handle: string }>("POST", `/admin/v1/partners/${org.id}/development-stores`,
    { name, country: "QA", currency: "QAR", locales: ["en", "ar"], color: "#1c1917", industry: "grocery", seed_demo: false });
  await expect.poll(async () => (await call<{ finished: boolean }>("GET", `/admin/v1/stores/${dev.store_id}/provisioning`)).finished, { timeout: 60_000 }).toBe(true);

  const client = `e2e-client-${Date.now().toString(36)}@example.com`;
  await call("POST", `/admin/v1/stores/${dev.store_id}/transfers`, { email: client, keep_collaborator: true });

  const clientCtx = await browser.newContext({ ignoreHTTPSErrors: true });
  await signUpMerchant(clientCtx, { email: client });
  const mail = await waitForMail(client, new RegExp(`is transferring ${name} to you`));
  const page = await clientCtx.newPage();
  await page.goto(linkIn(mail, /transfers\/accept/));
  await expect(page.getByRole("heading", { name: "Accept store" })).toBeVisible();
  await page.getByRole("button", { name: "Accept" }).click();
  await page.waitForURL((u) => u.pathname !== "/transfers/accept", { timeout: 30_000 });

  await page.goto(`${env.admin}/stores`);
  await expect(page.getByRole("link", { name: new RegExp(name) })).toContainText("Owner");
  await waitForMail(client, new RegExp(`${name} was transferred`)).catch(() => undefined); // to the old and new owner
  const theirs = await call<{ stores: { handle: string; role?: string }[] }>("GET", `/admin/v1/me/stores?q=${dev.handle}&limit=5`);
  expect(theirs.stores.map((s) => s.handle), "the partner keeps collaborator access").toContain(dev.handle);
  await partnerCtx.close();
  await clientCtx.close();
});
