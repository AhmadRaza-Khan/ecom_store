import { test as base, expect, type Browser, type BrowserContext } from "@playwright/test";
import { adminAPI, checkoutReadyStore, createProduct, signUpMerchant, type Call, type Merchant, type Store } from "./lib/merchant";

export type Shop = { ctx: BrowserContext; merchant: Merchant; store: Store; call: Call; product: { id: string; handle: string; title: string; variantId: string } };

// makeShop: a merchant (two-step verification on) and a checkout-ready store,
// set up through the real sign-up, email and admin APIs. ctx is the
// merchant's signed-in browser context: new pages in it open the admin.
async function makeShop(browser: Browser): Promise<Shop> {
  const ctx = await browser.newContext({ ignoreHTTPSErrors: true });
  const merchant = await signUpMerchant(ctx, { mfa: true });
  const { call } = await adminAPI(ctx);
  const store = await checkoutReadyStore(call);
  const p = await createProduct(call, store, { title: "Kunafa Tray", price: "85", tags: ["diet:vegetarian"] });
  return { ctx, merchant, store, call, product: { id: p.id, handle: p.handle, title: "Kunafa Tray", variantId: p.variants[0].id } };
}

// shop is shared by a worker's tests, which must leave its theme as they
// found it; ownShop is a store for one test (theme edits, for example).
export const test = base.extend<{ ownShop: Shop }, { shop: Shop }>({
  shop: [async ({ browser }, use) => {
    const s = await makeShop(browser);
    await use(s);
    await s.ctx.close();
  }, { scope: "worker", timeout: 180_000 }],
  ownShop: async ({ browser }, use) => {
    const s = await makeShop(browser);
    await use(s);
    await s.ctx.close();
  },
});

export { expect };
