// The Web Worker one checkout UI extension runs in (specs-v2/43 §5).
//
// The extension has no DOM: it describes what to show with Sooquna's
// components (sooquna.ui.*), and apps.js on the page draws them. It gets a
// snapshot of the checkout (no card or contact details), its settings, and
// three ways to act, each checked by the page: save a checkout attribute,
// add an item, and call its app's backend through Sooquna. The worker is
// served with "default-src 'none'; script-src 'self'": no network of its
// own. Its network and storage APIs are removed too, before the extension
// loads.
(() => {
  "use strict";
  const post = self.postMessage.bind(self);
  const load = self.importScripts.bind(self);
  const blocked = ["fetch", "XMLHttpRequest", "WebSocket", "WebTransport", "EventSource", "indexedDB", "caches", "BroadcastChannel",
    "Worker", "SharedWorker", "importScripts", "RTCPeerConnection", "webkitRTCPeerConnection", "FileReaderSync", "WebAssembly"];
  for (let o = self; o; o = Object.getPrototypeOf(o)) {
    for (const name of blocked) {
      if (Object.prototype.hasOwnProperty.call(o, name)) {
        try { delete o[name]; } catch { /* not configurable */ }
      }
    }
  }
  for (const name of blocked) {
    try { Object.defineProperty(self, name, { value: undefined, writable: false, configurable: false }); } catch { /* ignore */ }
  }

  const TYPES = ["Banner", "BlockStack", "InlineStack", "Heading", "Text", "Image", "Button", "Link", "Checkbox", "TextField", "Select",
    "Divider", "ProductOffer"];
  const ui = {};
  for (const type of TYPES) {
    ui[type] = (props, ...children) => ({
      type, props: props || {}, children: children.flat(Infinity).filter((c) => c !== null && c !== undefined && c !== false && c !== ""),
    });
  }
  Object.freeze(ui);

  let render = null;
  let data = null;
  let settings = {};
  let meta = {};
  let started = false;
  let handlers = new Map();
  let seq = 0;
  let scheduled = false;
  const pending = new Map();

  function serialize(node, depth) {
    if (typeof node === "string" || typeof node === "number") return String(node);
    if (!node || typeof node !== "object" || depth > 20 || !TYPES.includes(node.type)) return null;
    const props = {};
    for (const [k, v] of Object.entries(node.props || {})) {
      if (typeof v === "function") {
        const id = ++seq;
        handlers.set(id, v);
        props[k] = { $fn: id };
      } else if (v === null || ["string", "number", "boolean"].includes(typeof v)) {
        props[k] = v;
      } else if (Array.isArray(v)) {
        props[k] = v.map((x) => (x && typeof x === "object" ? { value: String(x.value ?? ""), label: String(x.label ?? x.value ?? "") } : String(x)));
      }
    }
    const children = [];
    for (const c of node.children || []) {
      const s = serialize(c, depth + 1);
      if (s !== null) children.push(s);
    }
    return { type: node.type, props, children };
  }

  function flush() {
    scheduled = false;
    if (!render || !data) return;
    handlers = new Map();
    let tree;
    try {
      tree = render(api);
    } catch (e) {
      post({ t: "error", message: String((e && e.message) || e) });
      return;
    }
    if (!Array.isArray(tree)) tree = [tree];
    const out = [];
    for (const n of tree) {
      const s = serialize(n, 0);
      if (s !== null) out.push(s);
    }
    post({ t: "render", tree: out });
  }

  function update() {
    if (scheduled) return;
    scheduled = true;
    Promise.resolve().then(flush);
  }

  function request(msg) {
    const id = ++seq;
    return new Promise((resolve, reject) => {
      pending.set(id, { resolve, reject });
      post(Object.assign({ id }, msg));
    });
  }

  const state = {};
  const api = Object.freeze({
    get data() { return data; },
    get settings() { return settings; },
    get target() { return meta.target; },
    get locale() { return meta.locale; },
    get extension() { return meta.extension; },
    state,
    ui,
    update,
    formatMoney(amount) {
      const cur = ((data && (data.checkout || data.order)) || {}).currency;
      try {
        const f = new Intl.NumberFormat(meta.locale, { style: "currency", currency: cur });
        return f.format(Number(amount) / 10 ** f.resolvedOptions().maximumFractionDigits);
      } catch {
        return String(amount);
      }
    },
    // Calls the app's backend (its app proxy URL) through Sooquna, with a
    // session token. Only with "network_access": true.
    fetch(path, options) {
      const o = options || {};
      return request({ t: "fetch", path: String(path), method: String(o.method || "GET").toUpperCase(),
        body: o.body === undefined ? null : String(o.body), content_type: String((o.headers && (o.headers["Content-Type"] || o.headers["content-type"])) || "") })
        .then((r) => ({ status: r.status, ok: r.status >= 200 && r.status < 300, text: async () => r.body, json: async () => JSON.parse(r.body) }));
    },
    // Saves a checkout attribute (null removes it); the order gets it.
    setAttribute(key, value) {
      return request({ t: "action", kind: "attribute", key: String(key), value: value === null || value === undefined ? null : String(value) });
    },
    // Adds an item to the checkout.
    addLine(variantId, quantity) {
      return request({ t: "action", kind: "add_line", variant_id: String(variantId), quantity: Number(quantity) || 1 });
    },
  });

  self.sooquna = Object.freeze({
    ui,
    extend(fn) {
      if (typeof fn !== "function" || render) return;
      render = fn;
      update();
    },
  });

  addEventListener("message", (ev) => {
    const m = ev.data || {};
    switch (m.t) {
      case "init": {
        if (started) return;
        started = true;
        data = m.data;
        settings = m.settings || {};
        meta = { target: m.target, locale: m.locale, extension: m.extension };
        if (typeof m.src === "string" && m.src.startsWith("/cdn/apps/")) {
          try {
            load(m.src);
          } catch (e) {
            post({ t: "error", message: String((e && e.message) || e) });
          }
        }
        update();
        break;
      }
      case "data":
        data = m.data;
        update();
        break;
      case "event": {
        const h = handlers.get(m.id);
        if (!h) return;
        try {
          const r = h(m.value);
          if (r && typeof r.then === "function") r.then(update, (e) => post({ t: "error", message: String((e && e.message) || e) }));
        } catch (e) {
          post({ t: "error", message: String((e && e.message) || e) });
        }
        update();
        break;
      }
      case "reply": {
        const p = pending.get(m.id);
        if (!p) return;
        pending.delete(m.id);
        if (m.ok) p.resolve(m.value);
        else p.reject(new Error(m.error || "Failed"));
        break;
      }
    }
  });
})();
