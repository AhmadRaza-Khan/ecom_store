// Checkout page script (no framework; CSP allows only same-origin scripts).
// Every change is sent to the server, which re-prices the checkout and
// returns the page parts to swap in: one set of Go templates, no
// client-side pricing.
(() => {
  "use strict";
  const $ = (s, r = document) => r.querySelector(s);
  const $$ = (s, r = document) => Array.from(r.querySelectorAll(s));
  const body = document.body;
  const token = body.dataset.token;
  if (!token) return;
  const api = `/checkouts/${token}/api`;
  const form = $("#checkout");

  async function call(method, url, data) {
    let res;
    try {
      res = await fetch(url, {
        method, credentials: "same-origin",
        headers: { "Content-Type": "application/json", Accept: "application/json", "X-Sooquna-Checkout": "1" },
        body: data === undefined ? undefined : JSON.stringify(data),
      });
    } catch {
      return { ok: false, status: 0, data: { detail: body.dataset.msgError } };
    }
    let out = {};
    try { out = await res.json(); } catch { /* empty */ }
    return { ok: res.ok, status: res.status, data: out };
  }

  // ---- errors ----
  function clearErrors(scope = document) {
    for (const el of $$("[data-error-for]", scope)) { el.hidden = true; el.textContent = ""; }
    for (const el of $$(".field.invalid", scope)) el.classList.remove("invalid");
    const banner = $("[data-form-error]");
    if (banner) banner.hidden = true;
  }
  function showErrors(data) {
    const errors = (data && data.errors) || [];
    let first = null;
    for (const e of errors) {
      const slot = $(`[data-error-for="${CSS.escape(e.field)}"]`);
      if (slot) { slot.textContent = e.message; slot.hidden = false; first = first || slot; }
      const [prefix, key] = e.field.split(".");
      const input = key ? form.elements[`${prefix}[${key === "extra" ? e.field.slice(prefix.length + 1) : key}]`] : form.elements[e.field];
      if (input && input.closest) {
        const f = input.closest(".field");
        if (f) f.classList.add("invalid");
      }
    }
    if (!first) {
      const banner = $("[data-form-error]");
      if (banner) { banner.textContent = (data && data.detail) || body.dataset.msgError; banner.hidden = false; first = banner; }
    }
    if (first) first.scrollIntoView({ behavior: "smooth", block: "center" });
  }

  // ---- fragments ----
  function swap(view) {
    if (!view || !view.html) return;
    for (const [name, html] of Object.entries(view.html)) {
      for (const el of $$(`[data-fragment="${name}"]`)) el.innerHTML = html;
    }
    // Apps' checkout extensions (apps.js) get the new checkout.
    if (view.apps) document.dispatchEvent(new CustomEvent("sooquna:apps-data", { detail: view.apps }));
  }

  // ---- reading the form ----
  function addressOf(prefix) {
    const a = { extra: {} };
    for (const el of $$(`[name^="${prefix}["]`)) {
      const key = el.name.slice(prefix.length + 1, -1);
      if (key.startsWith("extra.")) a.extra[key.slice(6)] = el.value;
      else a[key] = el.value;
    }
    return a;
  }
  function contact() {
    const out = {};
    const email = form.elements.email, phone = form.elements.phone;
    if (email && email.dataset.emailOrPhone !== undefined) {
      const v = email.value.trim();
      if (v.includes("@")) { out.email = v; out.phone = ""; } else { out.phone = v; out.email = ""; }
    } else {
      if (email) out.email = email.value.trim();
      if (phone) out.phone = phone.value.trim();
    }
    return out;
  }

  // ---- sending changes ----
  let pending = {};
  let timer = null;
  let inflight = Promise.resolve();
  function queue(patch, delay = 0) {
    Object.assign(pending, patch);
    clearTimeout(timer);
    timer = setTimeout(flush, delay);
  }
  function flush() {
    clearTimeout(timer);
    const patch = pending;
    pending = {};
    if (!Object.keys(patch).length) return inflight;
    inflight = inflight.then(async () => {
      const res = await call("PATCH", api, patch);
      if (res.ok) { swap(res.data); return res; }
      showErrors(res.data);
      return res;
    });
    return inflight;
  }

  // contact
  for (const name of ["email", "phone"]) {
    const el = form.elements[name];
    if (el) el.addEventListener("input", () => queue(contact(), 700));
  }
  for (const name of ["marketing_email", "marketing_sms"]) {
    const el = form.elements[name];
    if (el) el.addEventListener("change", () => queue({ [name]: el.checked }));
  }

  // addresses
  for (const prefix of ["shipping_address", "billing_address"]) {
    const box = $(`[data-address="${prefix}"]`);
    if (!box) continue;
    box.addEventListener("input", (ev) => {
      if (ev.target.matches("[data-country]")) return;
      queue({ [prefix]: addressOf(prefix) }, 700);
    });
    box.addEventListener("change", (ev) => {
      if (ev.target.matches("select:not([data-country])")) queue({ [prefix]: addressOf(prefix) });
    });
    const country = $("[data-country]", box);
    if (country) country.addEventListener("change", async () => {
      const res = await call("GET", `${api}/address?prefix=${prefix}&country=${encodeURIComponent(country.value)}`);
      if (res.ok) $(`[data-address-fields="${prefix}"]`).innerHTML = res.data.html;
      const keep = addressOf(prefix);
      queue({ [prefix]: keep });
    });
  }
  const billingToggle = $("[data-billing-toggle]");
  if (billingToggle) billingToggle.addEventListener("change", () => {
    $('[data-address="billing_address"]').hidden = billingToggle.checked;
    const patch = { billing_same: billingToggle.checked };
    if (!billingToggle.checked) patch.billing_address = addressOf("billing_address");
    queue(patch);
  });

  // delivery method, rates, slots, payment, tips (radios live in fragments)
  form.addEventListener("change", async (ev) => {
    const t = ev.target;
    if (t.name === "delivery_method") {
      await call("PATCH", api, { delivery_method: t.value });
      location.reload(); // the address and options sections change shape
    } else if (t.name === "shipping_handle") {
      queue({ shipping_handle: t.value });
    } else if (t.name === "delivery_slot") {
      const [date, key] = t.value.split("|");
      queue({ delivery_slot: { date, key } });
    } else if (t.name === "payment_method") {
      queue({ payment_method: t.value });
    } else if (t.name === "note") {
      queue({ note: t.value }, 300);
    } else if (t.name === "gift") {
      const fields = $("[data-gift-fields]");
      if (fields) fields.hidden = !t.checked;
      queue({ gift: t.checked });
    } else if (t.name === "gift_message") {
      queue({ gift_message: t.value }, 300);
    }
  });
  document.addEventListener("click", (ev) => {
    const tip = ev.target.closest("[data-tip-percent]");
    if (tip) { ev.preventDefault(); queue({ tip_percent: parseInt(tip.dataset.tipPercent, 10) }); return; }
    const rm = ev.target.closest("[data-remove-code]");
    if (rm) { ev.preventDefault(); queue({ remove_code: rm.dataset.removeCode }); return; }
    const rw = ev.target.closest("[data-redeem-reward]");
    if (rw) {
      ev.preventDefault();
      rw.disabled = true;
      flush().then(() => call("PATCH", api, { redeem_reward: rw.dataset.redeemReward })).then((res) => {
        if (res.ok) { swap(res.data); return; }
        rw.disabled = false;
        const slot = $('[data-error-for="redeem_reward"]');
        const err = (res.data.errors || [])[0];
        if (slot) { slot.textContent = (err && err.message) || res.data.detail || body.dataset.msgError; slot.hidden = false; }
      });
      return;
    }
    const rg = ev.target.closest("[data-remove-gift-card]");
    if (rg) { ev.preventDefault(); queue({ remove_gift_card: rg.dataset.removeGiftCard }); }
  });

  // discount codes (the form lives in the summary fragment)
  document.addEventListener("submit", async (ev) => {
    const f = ev.target.closest("[data-code-form]");
    if (!f) return;
    ev.preventDefault();
    const input = f.elements.add_code;
    const code = input.value.trim();
    if (!code) return;
    await flush();
    const btn = $("button", f);
    btn.disabled = true;
    const res = await call("PATCH", api, { add_code: code });
    btn.disabled = false;
    if (res.ok) { swap(res.data); return; }
    const slot = $('[data-error-for="add_code"]');
    const err = (res.data.errors || [])[0];
    if (slot) { slot.textContent = (err && err.message) || res.data.detail || body.dataset.msgError; slot.hidden = false; }
  });

  // ---- apps' checkout extensions ----
  // apps.js asks for an attribute or an item an extension wants; it goes
  // after what the buyer typed, and the page redraws.
  document.addEventListener("sooquna:checkout-patch", (ev) => {
    const { change, done } = ev.detail || {};
    if (!change || typeof done !== "function") return;
    flush().then(() => call("PATCH", api, change)).then((res) => {
      if (res.ok) { swap(res.data); done({ ok: true }); return; }
      const err = ((res.data && res.data.errors) || [])[0];
      done({ ok: false, error: (err && err.message) || (res.data && res.data.detail) || body.dataset.msgError });
    });
  });

  // ---- pay ----
  form.addEventListener("submit", async (ev) => {
    ev.preventDefault();
    const btn = $("[data-pay]");
    if (!btn || btn.disabled) return;
    clearErrors();
    // Send everything typed so far, then complete with what the buyer saw.
    queue(Object.assign(contact(), form.elements["shipping_address[country_code]"] ? { shipping_address: addressOf("shipping_address") } : {},
      billingToggle && !billingToggle.checked ? { billing_address: addressOf("billing_address") } : {},
      !billingToggle && $('[data-address="billing_address"]') ? { billing_address: addressOf("billing_address") } : {}));
    const label = btn.textContent;
    btn.disabled = true;
    btn.textContent = body.dataset.msgWorking;
    await flush();
    const sig = $("[data-signature]");
    const method = form.querySelector('input[name="payment_method"]:checked');
    const terms = $("[data-terms]");
    const res = await call("POST", `${api}/complete`, {
      signature: sig ? sig.value : "", payment_method: method ? method.value : "", terms_accepted: !!(terms && terms.checked),
    });
    if (res.ok && res.data.redirect) { location.assign(res.data.redirect); return; }
    btn.disabled = false;
    btn.textContent = label;
    if (res.status === 409 && res.data.code === "price_changed") {
      swap(res.data.view);
      showErrors({ detail: body.dataset.msgChanged });
      return;
    }
    if (res.ok && res.data.status === "processing") { location.reload(); return; }
    showErrors(res.data);
  });

  // Back from the payment page: Safari (and some phone browsers) restore this
  // page from the back/forward cache as it was left, with Pay disabled.
  // Reload it so the button works and the payment's state is current.
  window.addEventListener("pageshow", (e) => { if (e.persisted) location.reload(); });

  // ---- mobile order summary ----
  const details = $(".mobile-summary");
  if (details) details.addEventListener("toggle", () => body.classList.toggle("summary-open", details.open));
})();
