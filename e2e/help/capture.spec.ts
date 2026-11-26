import { mkdirSync } from "node:fs";
import { resolve } from "node:path";
import { expect, test } from "@playwright/test";
import { env } from "../lib/env";
import { adminAPI, signUpMerchant } from "../lib/merchant";
import { shots, type Ctx } from "./shots";

// `make help-screenshots` (specs-v2/59 §2): a new merchant, a store full of
// sample data, then every page in help/shots.ts in both languages. Runs
// against the local stack (`make dev`, `make admin-dev`) or staging.
const out = resolve(import.meta.dirname, "../../web/marketing/src/assets/help");
const only = process.env.HELP_SHOTS?.split(",").filter(Boolean); // e.g. HELP_SHOTS=orders,order

test("help center screenshots", async ({ browser }) => {
  test.setTimeout(15 * 60_000);
  const ctx = await browser.newContext({ ignoreHTTPSErrors: true, viewport: { width: 1280, height: 800 }, deviceScaleFactor: 1 });
  await signUpMerchant(ctx, { email: `mona.${Date.now().toString(36)}@dohathreads.test` });
  const { page, call } = await adminAPI(ctx);
  await call("POST", "/admin/v1/onboarding/profile", { type: "merchant", name: "Mona Al-Kuwari", country: "QA", locale: "en",
    merchant: { selling_now: false, industry: "fashion" } }).catch(() => undefined);
  const created = await call<{ store_id: string; handle: string }>("POST", "/admin/v1/stores",
    { name: "Doha Threads", country: "QA", currency: "QAR", locales: ["en", "ar"], color: "#8A1538", industry: "fashion", seed_demo: true });
  const s = (p: string) => `/admin/v1/stores/${created.store_id}${p}`;
  await expect.poll(async () => (await call<{ finished: boolean }>("GET", s("/provisioning"))).finished, { timeout: 120_000 }).toBe(true);
  await expect.poll(async () => (await call<{ batch?: { status: string } }>("GET", s("/sample-data"))).batch?.status, { timeout: 300_000 }).toBe("ready");
  const store = { id: created.store_id, handle: created.handle, url: env.store(created.handle), locationId: "" };
  const c: Ctx = { call, store, first: async (path) => (await call<{ data: { id: string }[] }>("GET", s(path))).data[0].id };

  for (const locale of ["en", "ar"] as const) {
    mkdirSync(resolve(out, locale), { recursive: true });
    await page.evaluate((l) => localStorage.setItem("sooquna.locale", l), locale);
    for (const shot of shots) {
      if (only && !only.includes(shot.name)) continue;
      const path = typeof shot.path === "string" ? shot.path : await shot.path(c);
      await page.goto(`${env.admin}/store/${store.handle}${path}`);
      await expect(page.locator("html")).toHaveAttribute("dir", locale === "ar" ? "rtl" : "ltr");
      await page.waitForLoadState("networkidle");
      // Skeletons and spinners gone: the page has its data.
      await expect(page.locator('[aria-busy="true"], .animate-pulse')).toHaveCount(0, { timeout: 20_000 }).catch(() => undefined);
      if (shot.act) await shot.act(page);
      await page.screenshot({ path: resolve(out, locale, `${shot.name}.png`), animations: "disabled", caret: "hide" });
    }
  }
  await ctx.close();
});
