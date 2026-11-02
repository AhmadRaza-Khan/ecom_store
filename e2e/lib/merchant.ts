import { expect, type BrowserContext, type Page } from "@playwright/test";
import { env } from "./env";
import { linkIn, waitForMail } from "./mailpit";
import { totp } from "./totp";

export type Merchant = { email: string; password: string; totpSecret?: string };
export type Store = { id: string; handle: string; url: string; locationId: string };
export type Call = <T = any>(method: string, path: string, data?: unknown) => Promise<T>;

const uid = () => `${Date.now().toString(36)}${Math.random().toString(36).slice(2, 6)}`;

// accountsAPI calls the accounts JSON API in the context's own session (CSRF
// cookie + header, as the accounts pages do).
async function accountsAPI(ctx: BrowserContext) {
  const page = await ctx.newPage();
  await page.goto(`${env.accounts}/login`);
  await page.close();
  const csrf = (await ctx.cookies(env.accounts)).find((c) => c.name === "__Host-sooquna_csrf")?.value;
  if (!csrf) throw new Error("no CSRF cookie from the accounts site");
  return async (method: string, path: string, data?: unknown) => {
    const res = await ctx.request.fetch(`${env.accounts}${path}`, { method, data, headers: { "X-CSRF-Token": csrf, Origin: env.accounts } });
    const body = await res.json().catch(() => ({}));
    if (!res.ok()) throw new Error(`${method} ${path}: ${res.status()} ${JSON.stringify(body)}`);
    return body;
  };
}

// signUpMerchant creates an account in this browser context, verifies its
// email from Mailpit and, with mfa, turns on the authenticator app and signs
// in again with it (payment settings need a recent second factor).
export async function signUpMerchant(ctx: BrowserContext, opts: { mfa?: boolean; email?: string } = {}): Promise<Merchant> {
  const m: Merchant = { email: opts.email ?? `e2e-${uid()}@example.com`, password: env.password };
  const call = await accountsAPI(ctx);
  await call("POST", "/api/signup", { email: m.email, password: m.password, name: "E2E Owner" });
  const verify = await waitForMail(m.email, /verify|confirm/i);
  const token = new URL(linkIn(verify, /verify-email/)).searchParams.get("token");
  await call("POST", "/api/email/verify", { token });
  if (opts.mfa) {
    const setup = await call("POST", "/api/mfa/totp/setup");
    m.totpSecret = setup.secret as string;
    await call("POST", "/api/mfa/totp/confirm", { code: totp(m.totpSecret) });
    await call("POST", "/api/logout");
    const login = await call("POST", "/api/login", { email: m.email, password: m.password });
    expect(login.redirect).toContain("/login/mfa");
    await call("POST", "/api/login/mfa", { method: "totp", code: totp(m.totpSecret, Date.now() + 30_000) });
  }
  return m;
}

// adminAPI opens the admin in the context (OAuth with the accounts
// session) and returns a caller for the Admin API with the admin's token.
export async function adminAPI(ctx: BrowserContext): Promise<{ page: Page; call: Call }> {
  const page = await ctx.newPage();
  await page.goto(env.admin + "/");
  await page.waitForURL((u) => u.origin === new URL(env.admin).origin && u.pathname !== "/bff/callback");
  // Tokens are short-lived: ask the BFF each time (it caches until expiry),
  // with the context's cookies, so pages navigating don't get in the way.
  const token = async () => {
    const res = await ctx.request.post(`${env.admin}/bff/token`, { headers: { "X-Requested-With": "sooquna-admin", Origin: env.admin } });
    if (!res.ok()) throw new Error(`BFF token: ${res.status()}`);
    return (await res.json()).access_token as string;
  };
  // Signed in once the sign-in round trip has set the BFF session.
  await expect.poll(async () => (await ctx.request.post(`${env.admin}/bff/token`,
    { headers: { "X-Requested-With": "sooquna-admin", Origin: env.admin } })).status(), { timeout: 30_000 }).toBe(200);
  const call: Call = async (method, path, data) => {
    const res = await ctx.request.fetch(`${env.admin}/api${path}`, { method, data, headers: { Authorization: `Bearer ${await token()}` } });
    if (res.status() === 204) return undefined as never;
    const body = await res.json().catch(() => ({}));
    if (!res.ok()) throw new Error(`${method} ${path}: ${res.status()} ${JSON.stringify(body)}`);
    return body;
  };
  return { page, call };
}

// checkoutReadyStore creates a store that can take a cash-on-delivery order:
// a flat delivery rate for Qatar, cash on delivery on, no password, and a
// product in stock. Payment settings need the merchant signed in with mfa.
export async function checkoutReadyStore(call: Call, name = `E2E Kitchen ${uid()}`): Promise<Store> {
  await call("POST", "/admin/v1/onboarding/profile", { type: "merchant", name: "E2E Owner", country: "QA", locale: "en",
    merchant: { selling_now: false, industry: "grocery" } }).catch(() => undefined); // once per account
  const created = await call<{ store_id: string; handle: string }>("POST", "/admin/v1/stores",
    { name, country: "QA", currency: "QAR", locales: ["en", "ar"], color: "#1c1917", industry: "grocery", seed_demo: false });
  const s = (p: string) => `/admin/v1/stores/${created.store_id}${p}`;
  await expect.poll(async () => (await call<{ finished: boolean }>("GET", s("/provisioning"))).finished, { timeout: 60_000 }).toBe(true);

  const locations = await call<{ data: { id: string }[] }>("GET", s("/locations"));
  const locationId = locations.data[0].id;
  const profiles = await call<{ data: { id: string; is_default: boolean }[] }>("GET", s("/shipping/profiles"));
  const general = await call<any>("GET", s(`/shipping/profiles/${profiles.data.find((p) => p.is_default)!.id}`));
  const group = general.groups[0];
  const zone = group.zones[0];
  await call("PUT", s(`/shipping/profiles/${general.id}`), { name: general.name, version: general.version, groups: [{
    id: group.id, location_ids: [locationId], zones: [{ id: zone.id, name: "Qatar", countries: [{ code: "QA" }],
      rates: [{ name: "Standard delivery", price: "15" }] }] }] });
  await call("PUT", s("/payments/providers/cod"), { enabled: true });
  const prefs = await call<any>("GET", s("/online-store/preferences"));
  // The fields the admin's Preferences form sends.
  await call("PUT", s("/online-store/preferences"), { version: prefs.version, home_title: prefs.home_title, home_description: prefs.home_description,
    share_image_asset_id: prefs.share_image_asset_id, password_enabled: false, password: "", password_message: prefs.password_message,
    spam_protection: prefs.spam_protection, blocked_countries: prefs.blocked_countries, verification_tags: prefs.verification_tags });
  return { id: created.store_id, handle: created.handle, url: env.store(created.handle), locationId };
}

export async function createProduct(call: Call, store: Store, p: { title: string; price: string; stock?: number; tags?: string[] }) {
  return call<{ id: string; handle: string; variants: { id: string }[] }>("POST", `/admin/v1/stores/${store.id}/products`, {
    title: p.title, status: "active", body_html: `<p>${p.title}, made fresh.</p>`, tags: p.tags ?? [],
    variants: [{ price: p.price, inventory_quantities: [{ location_id: store.locationId, available: p.stock ?? 50 }] }],
  });
}

// openAdmin opens a page of a store's admin in the merchant's context. The
// admin starts at the store chooser after signing in, so pick the store first.
export async function openAdmin(ctx: BrowserContext, handle: string, path = ""): Promise<Page> {
  const page = await ctx.newPage();
  await page.goto(`${env.admin}/stores`);
  await page.locator(`a[href="/store/${handle}"]`).click();
  await page.waitForURL((u) => u.pathname.startsWith(`/store/${handle}`));
  if (path) await page.goto(`${env.admin}/store/${handle}${path}`);
  return page;
}
