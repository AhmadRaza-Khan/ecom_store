// Apps on checkout, thank-you and order status pages (specs-v2/43 §5):
// runs each checkout UI extension in its own Web Worker and draws what it
// describes with Sooquna's components only, in its target's slot. The
// worker never touches this page: it gets a snapshot of the checkout, and
// what it asks for (save an attribute, add an item, call its app's backend)
// is checked here and done by Sooquna. Then feeds checkout events to the
// store's pixels in the customer events sandbox (module 26).
(() => {
  "use strict";
  const cfgEl = document.getElementById("sooquna-apps");
  if (!cfgEl) return;
  let cfg;
  try { cfg = JSON.parse(cfgEl.textContent); } catch { return; }
  const script = document.currentScript;
  const version = script ? new URL(script.src, location.href).searchParams.get("v") || "" : "";
  const lang = document.documentElement.lang || "en";

  // ---- pixels ----
  function consent() {
    const m = document.cookie.match(/(?:^|; )_sooquna_consent=([^;]*)/);
    if (m) {
      const c = decodeURIComponent(m[1]);
      return { analytics: c.includes("a1"), marketing: c.includes("m1") };
    }
    // Without a choice, only stores that don't ask for consent share events.
    const free = !!cfg.pixels && cfg.pixels.consent === "never";
    return { analytics: free, marketing: free };
  }
  function pixels() {
    const events = cfg.events || [];
    if (!cfg.pixels || !cfg.pixels.key || !events.length) return;
    const c = consent();
    if (!c.analytics && !c.marketing) return;
    const f = document.createElement("iframe");
    f.setAttribute("sandbox", "allow-scripts");
    f.setAttribute("aria-hidden", "true");
    f.tabIndex = -1;
    f.hidden = true;
    f.src = "/.sooquna/sandbox?pixels=" + encodeURIComponent(cfg.pixels.key);
    // The page's URL has the checkout's token: pixels get the step only.
    const url = location.origin + (cfg.order ? "/orders" : cfg.data && cfg.data.order ? "/checkout/thank-you" : "/checkout");
    f.addEventListener("load", () => {
      for (const e of events) {
        const ev = { name: e.name, id: crypto.randomUUID ? crypto.randomUUID() : String(Date.now() + Math.random()), timestamp: new Date().toISOString(),
          data: e.data || {}, context: { url, title: document.title, referrer: "" } };
        try { f.contentWindow.postMessage({ sooquna: ev, consent: c }, "*"); } catch { /* the sandbox is gone */ }
      }
    });
    document.body.appendChild(f);
  }
  pixels();

  // ---- checkout UI extensions ----
  const exts = cfg.extensions || [];
  if (!exts.length) return;
  const MAX_NODES = 500;
  const MAX_TEXT = 5000;
  const running = [];

  function money(amount) {
    const cur = ((cfg.data && (cfg.data.checkout || cfg.data.order)) || {}).currency;
    try {
      const f = new Intl.NumberFormat(lang, { style: "currency", currency: cur });
      return f.format(Number(amount) / 10 ** f.resolvedOptions().maximumFractionDigits);
    } catch {
      return String(amount);
    }
  }
  const text = (v) => String(v === null || v === undefined ? "" : v).slice(0, MAX_TEXT);
  const pick = (v, allowed, def) => (allowed.includes(v) ? v : def);
  // Images and links: https, or a path on this store.
  function safeURL(v, images) {
    const s = String(v || "");
    if (s.startsWith("/") && !s.startsWith("//")) return images ? (s.startsWith("/cdn/") ? s : "") : s;
    try { return new URL(s).protocol === "https:" ? s : ""; } catch { return ""; }
  }
  let uid = 0;

  function send(r, fn, value) {
    if (fn && typeof fn === "object" && Number.isInteger(fn.$fn)) r.w.postMessage({ t: "event", id: fn.$fn, value });
  }

  // create makes the element for a node; update sets its props. el._box is
  // where its children go.
  function create(r, v) {
    let el;
    switch (v.type) {
      case "Banner":
        el = document.createElement("div");
        el._title = el.appendChild(document.createElement("strong"));
        el._box = el.appendChild(document.createElement("div"));
        break;
      case "BlockStack": case "InlineStack":
        el = document.createElement("div");
        break;
      case "Heading":
        el = document.createElement("h3");
        break;
      case "Text":
        el = document.createElement("p");
        break;
      case "Image":
        el = document.createElement("img");
        el.loading = "lazy";
        el.decoding = "async";
        break;
      case "Divider":
        el = document.createElement("hr");
        break;
      case "Link":
        el = document.createElement("a");
        el.rel = "noopener noreferrer";
        el.target = "_blank";
        break;
      case "Button":
        el = document.createElement("button");
        el.type = "button";
        el.addEventListener("click", () => send(r, el._p.onPress));
        break;
      case "Checkbox": {
        el = document.createElement("label");
        el._input = el.appendChild(document.createElement("input"));
        el._input.type = "checkbox";
        el._label = el.appendChild(document.createElement("span"));
        el._input.addEventListener("change", () => send(r, el._p.onChange, el._input.checked));
        break;
      }
      case "TextField": case "Select": {
        el = document.createElement("div");
        const id = "ext-field-" + ++uid;
        el._input = el.appendChild(document.createElement(v.type === "Select" ? "select" : v.props.multiline ? "textarea" : "input"));
        el._input.id = id;
        el._label = el.appendChild(document.createElement("label"));
        el._label.htmlFor = id;
        el._error = el.appendChild(document.createElement("p"));
        el._error.className = "error";
        if (v.type === "TextField") {
          el._input.placeholder = " ";
          el._input.addEventListener("input", () => send(r, el._p.onInput, el._input.value));
          // Enter never submits the checkout.
          el._input.addEventListener("keydown", (e) => { if (e.key === "Enter" && el._input.tagName === "INPUT") e.preventDefault(); });
        }
        el._input.addEventListener("change", () => send(r, el._p.onChange, el._input.value));
        break;
      }
      case "ProductOffer": {
        el = document.createElement("div");
        el._img = el.appendChild(document.createElement("img"));
        el._img.loading = "lazy";
        const info = el.appendChild(document.createElement("div"));
        info.className = "ext-offer-info";
        el._name = info.appendChild(document.createElement("p"));
        el._name.className = "ext-offer-name";
        el._price = info.appendChild(document.createElement("p"));
        el._price.className = "ext-offer-price";
        el._btn = info.appendChild(document.createElement("button"));
        el._btn.type = "button";
        el._btn.className = "secondary ext-button";
        el._btn.addEventListener("click", async () => {
          el._btn.disabled = true;
          const res = await act({ kind: "add_line", variant_id: String(el._p.variantId || ""), quantity: Number(el._p.quantity) || 1 });
          el._btn.disabled = false;
          send(r, el._p.onAdd, { ok: res.ok, error: res.error || null });
        });
        break;
      }
      default:
        return null;
    }
    el._t = v.type + (v.type === "TextField" && v.props.multiline ? ":m" : "");
    if (!el._box) el._box = el;
    return el;
  }

  function update(r, el, v) {
    const p = v.props || {};
    el._p = p;
    switch (v.type) {
      case "Banner": {
        const status = pick(p.status, ["info", "success", "warning", "critical"], "info");
        el.className = "notice ext-banner ext-" + status + (status === "warning" ? " warning" : status === "critical" ? " error-notice" : "");
        el.setAttribute("role", status === "critical" ? "alert" : "status");
        el._title.textContent = text(p.title);
        el._title.hidden = !p.title;
        break;
      }
      case "BlockStack":
        el.className = "ext-stack ext-gap-" + pick(p.gap, ["none", "tight", "base", "loose"], "base");
        break;
      case "InlineStack":
        el.className = "ext-inline ext-gap-" + pick(p.gap, ["none", "tight", "base", "loose"], "base") + " ext-align-" +
          pick(p.align, ["start", "center", "end", "space-between"], "start");
        break;
      case "Heading":
        el.className = "ext-heading";
        break;
      case "Text":
        el.className = "ext-text ext-size-" + pick(p.size, ["small", "base", "large"], "base") + (p.emphasis === "bold" ? " ext-bold" : "") +
          (p.appearance === "subdued" ? " muted" : p.appearance === "critical" ? " ext-critical" : p.appearance === "success" ? " ext-ok" : "");
        break;
      case "Image": {
        const src = safeURL(p.source || p.src, true);
        if (el.getAttribute("src") !== src) { if (src) el.src = src; else el.removeAttribute("src"); }
        el.alt = text(p.alt);
        el.className = "ext-image" + (p.fit === "cover" ? " ext-cover" : "");
        if (Number(p.width) > 0) el.style.maxInlineSize = Math.min(Number(p.width), 1200) + "px"; else el.style.removeProperty("max-inline-size");
        break;
      }
      case "Divider":
        el.className = "ext-divider";
        break;
      case "Link": {
        const href = safeURL(p.to || p.href, false);
        if (href) el.href = href; else el.removeAttribute("href");
        el.className = "small-link";
        break;
      }
      case "Button":
        el.className = (p.kind === "primary" ? "primary" : p.kind === "plain" ? "ext-plain" : "secondary") + " ext-button";
        el.disabled = !!p.disabled || !!p.loading;
        el.setAttribute("aria-busy", p.loading ? "true" : "false");
        if (p.accessibilityLabel) el.setAttribute("aria-label", text(p.accessibilityLabel)); else el.removeAttribute("aria-label");
        break;
      case "Checkbox":
        el.className = "check";
        el._input.checked = !!p.checked;
        el._input.disabled = !!p.disabled;
        el._label.textContent = text(p.label);
        break;
      case "TextField": case "Select": {
        el.className = "field" + (v.type === "Select" ? " select" : "") + (p.error ? " invalid" : "");
        const input = el._input;
        if (v.type === "Select") {
          const opts = Array.isArray(p.options) ? p.options.slice(0, 200) : [];
          const sig = JSON.stringify(opts);
          if (el._opts !== sig) {
            el._opts = sig;
            input.replaceChildren(...opts.map((o) => {
              const op = document.createElement("option");
              op.value = typeof o === "object" ? o.value : o;
              op.textContent = text(typeof o === "object" ? o.label : o);
              return op;
            }));
          }
        } else if (input.tagName === "INPUT") {
          input.type = pick(p.type, ["text", "email", "number", "tel"], "text");
          if (Number(p.maxLength) > 0) input.maxLength = Math.min(Number(p.maxLength), MAX_TEXT); else input.removeAttribute("maxlength");
        }
        // The buyer's typing wins over a stale value.
        const val = text(p.value);
        if (document.activeElement !== input && input.value !== val) input.value = val;
        input.disabled = !!p.disabled;
        input.required = !!p.required;
        el._label.textContent = text(p.label);
        el._error.textContent = text(p.error);
        el._error.hidden = !p.error;
        break;
      }
      case "ProductOffer": {
        el.className = "card ext-offer";
        const img = safeURL(p.image, true);
        el._img.hidden = !img;
        if (img && el._img.getAttribute("src") !== img) el._img.src = img;
        el._img.alt = text(p.imageAlt || p.title);
        el._name.textContent = text(p.title);
        el._price.textContent = (Number(p.compareAtPrice) > Number(p.price) ? money(p.compareAtPrice) + " → " : "") + money(p.price);
        el._btn.textContent = text(p.buttonLabel) || (lang.startsWith("ar") ? "أضف" : "Add");
        el._btn.disabled = !cfg.editable || !!p.disabled;
        break;
      }
    }
  }

  // patch draws nodes into box, keeping elements that stay the same type
  // (a field keeps its focus and what the buyer typed).
  function patch(r, box, nodes, budget) {
    let i = 0;
    for (const v of nodes) {
      if (budget.n++ >= MAX_NODES) break;
      let cur = box.childNodes[i];
      if (typeof v === "string") {
        if (cur && cur.nodeType === 3) {
          if (cur.data !== v) cur.data = text(v);
        } else {
          const t = document.createTextNode(text(v));
          if (cur) box.replaceChild(t, cur); else box.appendChild(t);
        }
        i++;
        continue;
      }
      if (!v || typeof v !== "object") continue;
      const key = v.type + (v.type === "TextField" && v.props && v.props.multiline ? ":m" : "");
      if (!cur || cur._t !== key) {
        const el = create(r, v);
        if (!el) continue;
        if (cur) box.replaceChild(el, cur); else box.appendChild(el);
        cur = el;
      }
      update(r, cur, v);
      // Leaves never take children (images, fields, offers...).
      if (["BlockStack", "InlineStack", "Banner", "Text", "Heading", "Button", "Link"].includes(v.type)) {
        patch(r, cur._box, Array.isArray(v.children) ? v.children : [], budget);
      }
      i++;
    }
    while (box.childNodes.length > i) box.removeChild(box.lastChild);
  }

  // ---- what extensions ask for ----
  function act(a) {
    if (!cfg.checkout || !cfg.editable) return Promise.resolve({ ok: false, error: "The checkout can't change here." });
    let change;
    if (a.kind === "attribute" && typeof a.key === "string") change = { attributes: { [a.key]: a.value === null ? null : String(a.value) } };
    else if (a.kind === "add_line") change = { add_line: { variant_id: String(a.variant_id), quantity: Math.max(1, Math.min(100, Number(a.quantity) || 1)) } };
    else return Promise.resolve({ ok: false, error: "Unknown action." });
    // checkout.js sends it with the buyer's other changes and redraws the page.
    return new Promise((resolve) => {
      document.dispatchEvent(new CustomEvent("sooquna:checkout-patch", { detail: { change, done: resolve } }));
    });
  }

  async function backend(r, m) {
    if (!r.ext.network) return { ok: false, error: "This extension didn't ask for network access." };
    const path = String(m.path || "/");
    if (!path.startsWith("/") || path.startsWith("//") || path.length > 2000) return { ok: false, error: "Use a path on the app's backend, like /offers." };
    const method = ["GET", "POST", "PUT", "PATCH", "DELETE"].includes(m.method) ? m.method : "GET";
    const body = method === "GET" || typeof m.body !== "string" ? null : m.body;
    if (body && body.length > 64 * 1024) return { ok: false, error: "The request is over 64 KB." };
    try {
      const res = await fetch("/.sooquna/extensions/" + encodeURIComponent(r.ext.app) + "/fetch", {
        method: "POST", credentials: "same-origin",
        headers: { "Content-Type": "application/json", Accept: "application/json", "X-Sooquna-Checkout": "1" },
        body: JSON.stringify({ extension: r.ext.handle, checkout: cfg.checkout || "", order: cfg.order || "", path, method, body,
          content_type: String(m.content_type || "") }),
      });
      const out = await res.json();
      if (!res.ok) return { ok: false, error: out.detail || "The app didn't answer." };
      return { ok: true, value: { status: out.status, body: String(out.body || "") } };
    } catch {
      return { ok: false, error: "The app didn't answer." };
    }
  }

  function fail(r, msg) {
    console.warn("[" + r.ext.app + "/" + r.ext.handle + "] " + text(msg).slice(0, 500));
  }

  function stop(r, why) {
    r.dead = true;
    r.w.terminate();
    r.root.replaceChildren();
    fail(r, why);
  }

  function onMessage(r, m) {
    if (r.dead || !m || typeof m !== "object") return;
    const reply = (res) => r.w.postMessage({ t: "reply", id: m.id, ok: res.ok, value: res.value, error: res.error });
    switch (m.t) {
      case "render": {
        // An extension that redraws without end is stopped.
        const now = Date.now();
        if (now - r.since > 1000) { r.since = now; r.renders = 0; }
        if (++r.renders > 60) { stop(r, "stopped: more than 60 renders a second"); return; }
        patch(r, r.root, Array.isArray(m.tree) ? m.tree : [], { n: 0 });
        break;
      }
      case "action":
        act(m).then(reply);
        break;
      case "fetch":
        backend(r, m).then(reply);
        break;
      case "error":
        fail(r, m.message);
        break;
    }
  }

  const workerURL = "/checkout-assets/extension-worker.js?v=" + encodeURIComponent(version);
  for (const ext of exts) {
    const slot = document.querySelector('[data-ext-target="' + CSS.escape(String(ext.target)) + '"]');
    if (!slot || typeof ext.src !== "string" || !ext.src.startsWith("/cdn/apps/")) continue;
    const root = slot.appendChild(document.createElement("div"));
    root.className = "ext";
    root.dataset.app = ext.app;
    root.dataset.extension = ext.handle;
    let w;
    try { w = new Worker(workerURL, { name: ext.app + "/" + ext.handle }); } catch { continue; }
    const r = { ext, root, w, since: 0, renders: 0, dead: false };
    running.push(r);
    w.onmessage = (ev) => onMessage(r, ev.data);
    w.onerror = (ev) => { ev.preventDefault(); fail(r, ev.message); };
    w.postMessage({ t: "init", src: ext.src, data: cfg.data, settings: ext.settings || {}, target: ext.target, locale: lang,
      extension: { app: ext.app, handle: ext.handle, name: ext.name } });
  }

  // A fresh snapshot whenever checkout.js redraws the page.
  document.addEventListener("sooquna:apps-data", (e) => {
    cfg.data = e.detail;
    for (const r of running) if (!r.dead) r.w.postMessage({ t: "data", data: e.detail });
  });
})();
