// accounts.sooquna.com client script. No framework, no inline handlers (strict CSP).
(() => {
  "use strict";
  const $ = (sel, root = document) => root.querySelector(sel);
  const $$ = (sel, root = document) => Array.from(root.querySelectorAll(sel));
  const msg = (k) => document.body.dataset["msg" + k] || "";
  const csrf = () => ($('meta[name="csrf-token"]') || {}).content || "";

  async function api(method, url, body, rawBody) {
    const headers = { "X-CSRF-Token": csrf(), Accept: "application/json" };
    let payload;
    if (rawBody !== undefined) { headers["Content-Type"] = "application/json"; payload = rawBody; }
    else if (body !== undefined) { headers["Content-Type"] = "application/json"; payload = JSON.stringify(body); }
    let res;
    try {
      res = await fetch(url, { method, headers, body: payload, credentials: "same-origin" });
    } catch {
      return { ok: false, data: { detail: msg("Error") } };
    }
    let data = {};
    try { data = await res.json(); } catch { /* empty body */ }
    return { ok: res.ok, status: res.status, data };
  }

  function showError(container, data) {
    const el = $("[data-error]", container) || $("[data-webauthn-error]", container.closest("section") || document);
    if (!el) { alert((data && data.detail) || msg("Error")); return; }
    let text = (data && data.detail) || msg("Error");
    if (data && Array.isArray(data.errors) && data.errors.length) text = data.errors.map((e) => e.message).join(" ");
    el.textContent = text;
    el.hidden = false;
  }

  // Shared handling of API results: redirects, step-up, captcha, recovery codes.
  function handle(el, res) {
    const d = res.data || {};
    if (!res.ok) {
      if (d.code === "step_up_required") {
        location.assign("/login?reauth=1&return_to=" + encodeURIComponent(location.pathname + location.search));
        return;
      }
      if (d.code === "captcha_required") { location.reload(); return; }
      showError(el, d);
      if (window.turnstile) try { window.turnstile.reset(); } catch { /* not rendered */ }
      return;
    }
    if (d.redirect) { location.assign(d.redirect); return; }
    if (d.recovery_codes && d.recovery_codes.length) showCodes(d.recovery_codes);
    if (el.dataset.done) {
      const note = document.createElement("p");
      note.className = "notice";
      note.setAttribute("role", "status");
      note.textContent = el.dataset.done;
      if (el.tagName === "FORM" && !el.hasAttribute("data-reload")) el.replaceWith(note); else el.after(note);
    }
    if (el.hasAttribute("data-reset") && el.reset) el.reset();
    if (el.hasAttribute("data-reload") && !(d.recovery_codes && d.recovery_codes.length)) setTimeout(() => location.reload(), 300);
  }

  function formData(form) {
    const out = {};
    for (const [k, v] of new FormData(form).entries()) {
      if (k === "cf-turnstile-response") { out.captcha = v; continue; }
      const input = form.elements[k];
      if (input && input.dataset && "int" in input.dataset) out[k] = parseInt(v, 10);
      else if (v === "true" || v === "false") out[k] = v === "true";
      else out[k] = v;
    }
    return out;
  }

  function busy(btn, on) {
    if (!btn) return;
    if (on) { btn.dataset.label = btn.textContent; btn.textContent = msg("Working"); btn.disabled = true; }
    else { btn.textContent = btn.dataset.label || btn.textContent; btn.disabled = false; }
  }

  // ---- sign in, Shopify style: the email first, then the password ----
  // Registered before the API submit handler so Enter on the email step
  // moves on instead of submitting. Without JS both fields show at once.
  for (const form of $$("form[data-two-step]")) {
    const email = form.elements.email, password = form.elements.password;
    const echo = $("[data-email-echo]", form), identity = $("[data-identity]", form), emailErr = $("[data-email-error]", form);
    const toEmail = () => {
      form.classList.add("on-email"); form.classList.remove("on-password");
      if (identity) identity.hidden = true;
      email.focus();
    };
    const toPassword = () => {
      const v = email.value.trim();
      if (!/^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(v)) {
        email.setAttribute("aria-invalid", "true");
        if (emailErr) emailErr.hidden = false;
        email.focus();
        return;
      }
      email.removeAttribute("aria-invalid");
      if (emailErr) emailErr.hidden = true;
      echo.textContent = v;
      identity.hidden = false;
      form.classList.remove("on-email"); form.classList.add("on-password");
      password.focus();
    };
    form.classList.add("on-email");
    $("[data-next]", form).addEventListener("click", toPassword);
    $("[data-change]", form).addEventListener("click", toEmail);
    form.addEventListener("submit", (ev) => {
      if (form.classList.contains("on-email")) { ev.preventDefault(); ev.stopImmediatePropagation(); toPassword(); }
    });
  }

  for (const btn of $$("[data-reveal]")) {
    btn.addEventListener("click", () => {
      const input = btn.parentElement.querySelector("input");
      const show = input.type === "password";
      input.type = show ? "text" : "password";
      btn.textContent = msg(show ? "Hide" : "Show");
      btn.setAttribute("aria-label", btn.textContent);
      btn.setAttribute("aria-pressed", String(show));
    });
  }

  for (const form of $$("form[data-api]")) {
    form.addEventListener("submit", async (ev) => {
      ev.preventDefault();
      const err = $("[data-error]", form);
      if (err) err.hidden = true;
      const btn = $('button[type="submit"]', form);
      busy(btn, true);
      const res = await api(form.dataset.method || "POST", form.dataset.api, formData(form));
      busy(btn, false);
      handle(form, res);
    });
  }

  for (const btn of $$("button[data-api]")) {
    btn.addEventListener("click", async () => {
      if (btn.hasAttribute("data-confirm") && !confirm(msg("Confirm"))) return;
      busy(btn, true);
      const res = await api(btn.dataset.method || "POST", btn.dataset.api, {});
      busy(btn, false);
      handle(btn, res);
    });
  }

  // ---- recovery codes ----
  function showCodes(codes) {
    const panel = $("[data-codes-panel]");
    if (!panel) return;
    const list = $("[data-codes-list]", panel);
    list.replaceChildren(...codes.map((c) => { const li = document.createElement("li"); li.textContent = c; return li; }));
    panel.hidden = false;
    panel.dataset.codes = codes.join("\n");
    panel.scrollIntoView({ behavior: "smooth", block: "center" });
  }
  const dl = $("[data-codes-download]");
  if (dl) dl.addEventListener("click", () => {
    const blob = new Blob([$("[data-codes-panel]").dataset.codes + "\n"], { type: "text/plain" });
    const a = document.createElement("a");
    a.href = URL.createObjectURL(blob);
    a.download = "sooquna-recovery-codes.txt";
    a.click();
    URL.revokeObjectURL(a.href);
  });

  // ---- TOTP setup ----
  const totpBtn = $("[data-totp-setup]");
  if (totpBtn) totpBtn.addEventListener("click", async () => {
    busy(totpBtn, true);
    const res = await api("POST", "/api/mfa/totp/setup", {});
    busy(totpBtn, false);
    if (!res.ok) { handle(totpBtn, res); return; }
    const panel = $("[data-totp-panel]");
    $("[data-totp-qr]", panel).src = "data:image/svg+xml;base64," + btoa(res.data.qr_svg);
    $("[data-totp-secret]", panel).textContent = res.data.secret.replace(/(.{4})/g, "$1 ").trim();
    panel.hidden = false;
    totpBtn.hidden = true;
    $("input[name=code]", panel).focus();
  });
  const totpConfirm = $("form[data-codes]");
  if (totpConfirm) totpConfirm.setAttribute("data-reload", "");

  // ---- MFA page panels ----
  for (const link of $$("[data-show-panel]")) {
    link.addEventListener("click", (ev) => {
      ev.preventDefault();
      for (const p of $$("[data-mfa-panel]")) p.hidden = p.dataset.mfaPanel !== link.dataset.showPanel;
      for (const l of $$("[data-show-panel]")) l.hidden = l === link;
    });
  }

  // ---- WebAuthn ----
  const b64u = {
    decode: (s) => Uint8Array.from(atob(s.replace(/-/g, "+").replace(/_/g, "/") + "===".slice((s.length + 3) % 4)), (c) => c.charCodeAt(0)).buffer,
    encode: (buf) => btoa(String.fromCharCode(...new Uint8Array(buf))).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, ""),
  };
  const supported = () => !!(window.PublicKeyCredential && navigator.credentials);

  function creationOptions(pk) {
    if (PublicKeyCredential.parseCreationOptionsFromJSON) return PublicKeyCredential.parseCreationOptionsFromJSON(pk);
    return { ...pk, challenge: b64u.decode(pk.challenge), user: { ...pk.user, id: b64u.decode(pk.user.id) },
      excludeCredentials: (pk.excludeCredentials || []).map((c) => ({ ...c, id: b64u.decode(c.id) })) };
  }
  function requestOptions(pk) {
    if (PublicKeyCredential.parseRequestOptionsFromJSON) return PublicKeyCredential.parseRequestOptionsFromJSON(pk);
    return { ...pk, challenge: b64u.decode(pk.challenge),
      allowCredentials: (pk.allowCredentials || []).map((c) => ({ ...c, id: b64u.decode(c.id) })) };
  }
  function credentialJSON(cred) {
    if (cred.toJSON) return JSON.stringify(cred.toJSON());
    const r = cred.response;
    const response = { clientDataJSON: b64u.encode(r.clientDataJSON) };
    if (r.attestationObject) {
      response.attestationObject = b64u.encode(r.attestationObject);
      if (r.getTransports) response.transports = r.getTransports();
    } else {
      response.authenticatorData = b64u.encode(r.authenticatorData);
      response.signature = b64u.encode(r.signature);
      if (r.userHandle) response.userHandle = b64u.encode(r.userHandle);
    }
    return JSON.stringify({ id: cred.id, rawId: b64u.encode(cred.rawId), type: cred.type, response,
      clientExtensionResults: cred.getClientExtensionResults ? cred.getClientExtensionResults() : {} });
  }
  function webauthnError(btn, text) {
    const el = $("[data-webauthn-error]", btn.closest("section") || document) || $("[data-webauthn-error]");
    if (el) { el.textContent = text; el.hidden = false; } else alert(text);
  }

  async function ceremony(btn, beginURL, beginBody, finishURL, kind) {
    if (!supported()) { webauthnError(btn, msg("PasskeyUnsupported")); return; }
    busy(btn, true);
    try {
      const begin = await api("POST", beginURL, beginBody);
      if (!begin.ok) { handle(btn, begin); return; }
      const opts = begin.data.options.publicKey;
      const cred = kind === "create"
        ? await navigator.credentials.create({ publicKey: creationOptions(opts) })
        : await navigator.credentials.get({ publicKey: requestOptions(opts), mediation: "optional" });
      if (!cred) return;
      let url = finishURL;
      if (begin.data.ceremony) url += (url.includes("?") ? "&" : "?") + "ceremony=" + encodeURIComponent(begin.data.ceremony);
      const fin = await api("POST", url, undefined, credentialJSON(cred));
      if (!fin.ok) { webauthnError(btn, (fin.data && fin.data.detail) || msg("Error")); return; }
      handle(btn, fin);
    } catch (e) {
      if (e && e.name !== "NotAllowedError" && e.name !== "AbortError") webauthnError(btn, msg("Error"));
    } finally {
      busy(btn, false);
    }
  }

  const pkLogin = $("[data-passkey-login]");
  if (pkLogin) pkLogin.addEventListener("click", () => ceremony(pkLogin, "/api/webauthn/login/begin", {},
    "/api/webauthn/login/finish?return_to=" + encodeURIComponent(pkLogin.dataset.returnTo || ""), "get"));

  const mfaKey = $("[data-mfa-webauthn]");
  if (mfaKey) mfaKey.addEventListener("click", () => ceremony(mfaKey, "/api/login/mfa/webauthn/begin", {}, "/api/login/mfa/webauthn/finish", "get"));

  for (const btn of $$("[data-webauthn-register]")) {
    btn.setAttribute("data-reload", "");
    btn.addEventListener("click", () => ceremony(btn, "/api/webauthn/register/begin",
      { passkey: btn.dataset.webauthnRegister === "passkey" }, "/api/webauthn/register/finish", "create"));
  }
})();
