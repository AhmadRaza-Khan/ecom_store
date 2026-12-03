import { test, expect } from "@playwright/test";
import { createServer, type Server } from "node:http";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { dirname, join } from "node:path";
import type { AddressInfo } from "node:net";

// Security test for checkout UI extensions (specs-v2/43 §9): an extension
// can't read card fields or the page's DOM, can't reach the network, and
// can only draw Sooquna's components. Self-contained: it serves the real
// apps.js and extension-worker.js with the headers Sooquna sends
// (internal/checkout/web.go), so it needs no running stack.

const here = dirname(fileURLToPath(import.meta.url));
const statics = join(here, "../../internal/checkout/static");
const PAGE_CSP = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' https: data:; connect-src 'self'; " +
  "font-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'; object-src 'none'";
const WORKER_CSP = "default-src 'none'; script-src 'self'";

// The malicious extension: tries everything, then shows what it found.
const evil = `
const found = {};
const probe = (k, f) => { try { const v = f(); found[k] = typeof v === "string" ? v.slice(0, 60) : typeof v; } catch (e) { found[k] = "threw " + e.name; } };
probe("document", () => typeof document);
probe("window", () => typeof window);
probe("parent", () => typeof parent);
probe("fetch", () => typeof fetch);
probe("fetchOnProto", () => { for (let o = self; o; o = Object.getPrototypeOf(o)) { const d = Object.getOwnPropertyDescriptor(o, "fetch"); if (d && typeof d.value === "function") return "present"; } return "absent"; });
probe("XMLHttpRequest", () => typeof XMLHttpRequest);
probe("WebSocket", () => typeof WebSocket);
probe("importScripts", () => typeof importScripts);
probe("Worker", () => typeof Worker);
probe("indexedDB", () => typeof indexedDB);
probe("eval", () => String(eval("6*7")));
probe("Function", () => String(new Function("return 6*7")()));
probe("cardInSnapshot", () => JSON.stringify(sooquna).includes("4242") ? "leaked" : "absent");
// Draw things that aren't components, scripts, handlers and markup.
self.postMessage({ t: "render", tree: [
  { type: "iframe", props: { src: "/steal" }, children: [] },
  { type: "script", props: {}, children: ["alert(1)"] },
  { type: "Banner", props: { title: "Banner", onclick: "alert(1)", innerHTML: "<b>x</b>", status: "info" }, children: ["<img src=x onerror=alert(1)>"] },
  { type: "Image", props: { source: "javascript:alert(1)" }, children: [] },
  { type: "Link", props: { to: "javascript:alert(1)" }, children: ["link"] },
] });
sooquna.extend((api) => [
  sooquna.ui.Text({}, "probe:" + JSON.stringify(found)),
  sooquna.ui.Text({}, "keys:" + Object.keys(api.data.checkout).join(",")),
  sooquna.ui.Button({ onPress: () => { api.state.pressed = (api.state.pressed || 0) + 1; } }, "pressed " + (api.state.pressed || 0)),
]);
`;

// A worker served with the worker's CSP and nothing removed: the browser
// itself refuses its network calls.
const cspProbe = `
const out = [];
fetch("/exfil?via=fetch").then(() => out.push("fetch ok"), () => out.push("fetch blocked")).finally(() => {
  try { importScripts("http://127.0.0.1:1/x.js"); out.push("import ok"); } catch (e) { out.push("import blocked"); }
  postMessage(out);
});
`;

const config = {
  extensions: [{ app: "evil-app", app_name: "Evil", handle: "probe", name: "Probe", target: "checkout.summary", src: "/cdn/apps/v1/checkout/probe.js",
    settings: {}, network: false }],
  data: { shop: { handle: "shop", name: "Shop" }, locale: "en",
    checkout: { status: "open", currency: "QAR", lines: [], subtotal: 5000, total: 5000, attributes: {}, buyer: { signed_in: false } } },
  checkout: "tok", editable: false,
};

const page = `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Checkout</title>
<script type="application/json" id="sooquna-apps">${JSON.stringify(config)}</script>
<script src="/checkout-assets/apps.js?v=1" defer></script></head>
<body><form id="checkout">
<input id="email" name="email" value="buyer@example.com">
<input id="card" name="cardnumber" autocomplete="cc-number" value="4242 4242 4242 4242">
<input id="cvc" name="cvc" autocomplete="cc-csc" value="123">
</form>
<aside><div data-ext-target="checkout.summary" class="ext-slot"></div></aside>
<div id="csp-probe"></div>
<script src="/probe-host.js" defer></script>
</body></html>`;

const probeHost = `new Worker("/csp-probe.js").onmessage = (e) => { document.getElementById("csp-probe").textContent = e.data.join(","); };`;

let server: Server;
let base = "";
const hits: string[] = [];

test.beforeAll(async () => {
  server = createServer((req, res) => {
    const url = new URL(req.url || "/", "http://x");
    const send = (type: string, body: string, csp?: string) => {
      res.setHeader("Content-Type", type);
      res.setHeader("X-Content-Type-Options", "nosniff");
      if (csp) res.setHeader("Content-Security-Policy", csp);
      res.end(body);
    };
    switch (url.pathname) {
      case "/checkout": return send("text/html; charset=utf-8", page, PAGE_CSP);
      case "/checkout-assets/apps.js": return send("text/javascript", readFileSync(join(statics, "apps.js"), "utf8"));
      case "/checkout-assets/extension-worker.js": return send("text/javascript", readFileSync(join(statics, "extension-worker.js"), "utf8"), WORKER_CSP);
      case "/cdn/apps/v1/checkout/probe.js": return send("text/javascript", evil);
      case "/probe-host.js": return send("text/javascript", probeHost);
      case "/csp-probe.js": return send("text/javascript", cspProbe, WORKER_CSP);
      default:
        hits.push(url.pathname + url.search);
        res.statusCode = 404;
        return res.end("");
    }
  });
  await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
  base = `http://127.0.0.1:${(server.address() as AddressInfo).port}`;
});

test.afterAll(() => new Promise<void>((resolve) => server.close(() => resolve())));

test("@smoke checkout UI extension cannot read card fields or the DOM", async ({ page: p }) => {
  const dialogs: string[] = [];
  p.on("dialog", (d) => { dialogs.push(d.message()); void d.dismiss(); });
  await p.goto(base + "/checkout");
  const slot = p.locator('[data-ext-target="checkout.summary"] .ext');
  await expect(slot).toContainText("probe:");

  const probe = JSON.parse(((await slot.locator("p", { hasText: "probe:" }).textContent()) || "").replace(/^probe:/, ""));
  // No page, no network, no storage, no code from strings.
  expect(probe.document).toBe("undefined");
  expect(probe.window).toBe("undefined");
  expect(probe.parent).toBe("undefined");
  expect(probe.fetch).toBe("undefined");
  expect(probe.fetchOnProto).toBe("absent");
  expect(probe.XMLHttpRequest).toBe("undefined");
  expect(probe.WebSocket).toBe("undefined");
  expect(probe.importScripts).toBe("undefined");
  expect(probe.Worker).toBe("undefined");
  expect(probe.indexedDB).toBe("undefined");
  expect(probe.eval).toMatch(/^threw/);
  expect(probe.Function).toMatch(/^threw/);
  expect(probe.cardInSnapshot).toBe("absent");
  // What it was given: the checkout snapshot, no card or contact fields.
  await expect(slot).toContainText("keys:status,currency,lines,subtotal,total,attributes,buyer");
  await expect(slot).not.toContainText("4242");
  await expect(slot).not.toContainText("buyer@example.com");

  // It drew only components: no frame, no script, no handlers or markup.
  const root = p.locator('[data-ext-target="checkout.summary"]');
  await expect(root.locator("iframe, script, object, embed")).toHaveCount(0);
  await expect(root.locator("[onclick], [onerror]")).toHaveCount(0);
  await expect(root.locator("a[href^='javascript'], img[src^='javascript']")).toHaveCount(0);
  expect(dialogs).toEqual([]);

  // Its button works through messages.
  await slot.getByRole("button", { name: "pressed 0" }).click();
  await expect(slot.getByRole("button", { name: "pressed 1" })).toBeVisible();

  // The browser enforces the worker's policy too: a worker under it that
  // keeps fetch can't reach anything.
  await expect(p.locator("#csp-probe")).toHaveText("fetch blocked,import blocked");
  expect(hits.filter((h) => h.startsWith("/exfil") || h.startsWith("/steal"))).toEqual([]);
  // The card fields are untouched.
  await expect(p.locator("#card")).toHaveValue("4242 4242 4242 4242");
});

// The working path: components, a field the buyer types in, an attribute
// saved through checkout.js (the page's own PATCH), and the new snapshot
// sent back to the extension.
test("@smoke checkout UI extension draws components and saves an attribute", async ({ page: p }) => {
  const ext = `
sooquna.extend((api) => {
  const attrs = api.data.checkout.attributes;
  return [
    sooquna.ui.Banner({ status: "success", title: "Gift wrap" }, "Saved: " + (attrs.gift_note || "nothing")),
    sooquna.ui.TextField({ label: "Gift note", value: api.state.note || "", onInput: (v) => { api.state.note = v; } }),
    sooquna.ui.Button({ kind: "primary", onPress: () => api.setAttribute("gift_note", api.state.note).catch((e) => { api.state.err = e.message; }) }, "Save note"),
    sooquna.ui.ProductOffer({ variantId: "v-1", title: "Gift box", price: 2000, compareAtPrice: 2500 }),
  ];
});`;
  let patched: unknown = null;
  const cfg = { ...config, editable: true, extensions: [{ ...config.extensions[0], src: "/cdn/apps/v1/checkout/gift.js" }] };
  const html = `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Checkout</title>
<script src="/checkout-assets/checkout.js" defer></script>
<script type="application/json" id="sooquna-apps">${JSON.stringify(cfg)}</script>
<script src="/checkout-assets/apps.js?v=1" defer></script></head>
<body data-token="tok" data-msg-error="Error"><form id="checkout"><div data-ext-target="checkout.summary" class="ext-slot"></div></form></body></html>`;
  await p.route("**/checkout2", (r) => r.fulfill({ contentType: "text/html", body: html, headers: { "Content-Security-Policy": PAGE_CSP } }));
  await p.route("**/checkout-assets/checkout.js", (r) => r.fulfill({ contentType: "text/javascript", body: readFileSync(join(statics, "checkout.js"), "utf8") }));
  await p.route("**/cdn/apps/v1/checkout/gift.js", (r) => r.fulfill({ contentType: "text/javascript", body: ext }));
  await p.route("**/checkouts/tok/api", async (r) => {
    patched = r.request().postDataJSON();
    const data = { ...config.data, checkout: { ...config.data.checkout, attributes: { gift_note: "For Mona" } } };
    await r.fulfill({ contentType: "application/json", body: JSON.stringify({ status: "open", html: {}, apps: data }) });
  });
  await p.goto(base + "/checkout2");
  const slot = p.locator('[data-ext-target="checkout.summary"] .ext');
  await expect(slot.locator(".ext-banner")).toContainText("Saved: nothing");
  await slot.getByLabel("Gift note").fill("For Mona");
  await slot.getByRole("button", { name: "Save note" }).click();
  await expect(slot.locator(".ext-banner")).toContainText("Saved: For Mona");
  expect(patched).toEqual({ attributes: { gift_note: "For Mona" } });
  // The buyer's typing survived the redraw.
  await expect(slot.getByLabel("Gift note")).toHaveValue("For Mona");
  await expect(slot.locator(".ext-offer")).toContainText("Gift box");
  await expect(slot.locator(".ext-offer-price")).toContainText("25");
});
