// Customer accounts: sign-in flows, profile, addresses and buy again,
// against the storefront account API (/account/api, module 10).
(() => {
  'use strict';
  const HEADERS = { 'Content-Type': 'application/json', 'X-Sooquna-Storefront': '1', Accept: 'application/json' };
  const api = async (method, path, body) => {
    const res = await fetch('/account/api' + path, { method, headers: HEADERS, credentials: 'same-origin', body: body ? JSON.stringify(body) : undefined });
    let data = {};
    try { data = await res.json(); } catch { /* empty */ }
    if (!res.ok) {
      const err = new Error(data.errors?.[0]?.message || data.detail || data.title || 'Something went wrong.');
      err.status = res.status;
      throw err;
    }
    return data;
  };
  const showError = (form, err) => {
    const box = form.querySelector('[data-error]');
    if (!box) return;
    box.textContent = err ? err.message : '';
    box.hidden = !err;
  };
  const busy = (form, on) => form.querySelectorAll('button').forEach((b) => { b.disabled = on; });
  const values = (form) => Object.fromEntries(new FormData(form).entries());
  const go = (url) => { window.location.assign(url && url.startsWith('/') && !url.startsWith('//') ? url : '/account'); };

  // ---------- sign in ----------
  const auth = document.querySelector('[data-auth]');
  if (auth) {
    const back = auth.dataset.return;
    let email = '';
    let phone = ''; // signing in with a code on WhatsApp
    let by = 'email';
    const step = (name) => auth.querySelector(`[data-step="${name}"]`);
    const submit = (name, fn) => {
      const form = step(name);
      form?.addEventListener('submit', async (e) => {
        e.preventDefault();
        if (!form.reportValidity()) return;
        showError(form, null);
        busy(form, true);
        try { await fn(form, values(form)); } catch (err) { showError(form, err); } finally { busy(form, false); }
      });
    };
    const sendCode = async () => {
      if (by === 'phone') await api('POST', '/phone-code', { phone, locale: document.documentElement.lang });
      else await api('POST', '/code', { email });
      const code = step('code');
      code.querySelector('[data-code-sent]').textContent = by === 'phone'
        ? auth.querySelector('[data-sent-phone-text]').content.textContent.replace('{phone}', phone)
        : auth.querySelector('[data-sent-text]').content.textContent.replace('{email}', email);
      step(by).hidden = true;
      auth.querySelector('[data-hint-email]')?.setAttribute('hidden', '');
      code.hidden = false;
      code.querySelector('input').focus();
    };
    submit('email', async (_, v) => { by = 'email'; email = v.email.trim(); await sendCode(); });
    submit('phone', async (_, v) => { by = 'phone'; phone = v.phone.trim(); await sendCode(); });
    submit('code', async (_, v) => {
      if (by === 'phone') await api('POST', '/phone-code/verify', { phone, code: v.code.trim() });
      else await api('POST', '/code/verify', { email, code: v.code.trim() });
      go(back);
    });
    const show = (name) => {
      ['email', 'phone', 'code'].forEach((n) => { const f = step(n); if (f) f.hidden = n !== name; });
      step(name)?.querySelector('input')?.focus();
    };
    auth.querySelector('[data-use-phone]')?.addEventListener('click', () => { auth.querySelector('[data-hint-email]')?.setAttribute('hidden', ''); show('phone'); });
    auth.querySelector('[data-use-email]')?.addEventListener('click', () => { auth.querySelector('[data-hint-email]')?.removeAttribute('hidden'); show('email'); });
    auth.querySelector('[data-resend]')?.addEventListener('click', () => sendCode().catch((err) => showError(step('code'), err)));
    auth.querySelector('[data-change-email]')?.addEventListener('click', () => show(by));
    submit('password', async (_, v) => { await api('POST', '/login', { email: v.email.trim(), password: v.password }); go(back); });
    submit('register', async (form, v) => {
      const res = await api('POST', '/register', { email: v.email.trim(), password: v.password, first_name: v.first_name, last_name: v.last_name,
        accepts_marketing: !!v.accepts_marketing });
      if (res.activation_sent) { form.hidden = true; auth.querySelector('[data-sent]').hidden = false; return; }
      go(back);
    });
    submit('recover', async (form, v) => { await api('POST', '/password/forgot', { email: v.email.trim() }); form.hidden = true; auth.querySelector('[data-sent]').hidden = false; });
    submit('activate', async (_, v) => { await api('POST', '/activate', { token: auth.dataset.token, password: v.password || '' }); go(back); });
    submit('reset', async (_, v) => { await api('POST', '/password/reset', { token: auth.dataset.token, password: v.password }); go(back); });
    auth.querySelector('[data-decline]')?.addEventListener('click', async () => {
      try { await api('POST', '/activate/decline', { token: auth.dataset.token }); go('/'); } catch (err) { showError(step('activate'), err); }
    });
  }

  // ---------- profile ----------
  const profile = document.querySelector('[data-profile]');
  profile?.addEventListener('submit', async (e) => {
    e.preventDefault();
    const v = values(profile);
    showError(profile, null);
    busy(profile, true);
    try {
      await api('PATCH', '/me', { first_name: v.first_name, last_name: v.last_name, phone: v.phone,
        accepts_email_marketing: !!v.accepts_email_marketing, accepts_sms_marketing: !!v.accepts_sms_marketing });
      profile.querySelector('[data-saved]').hidden = false;
    } catch (err) { showError(profile, err); } finally { busy(profile, false); }
  });
  document.querySelectorAll('[data-data-request]').forEach((b) => b.addEventListener('click', async () => {
    if (b.dataset.confirm && !window.confirm(b.dataset.confirm)) return;
    b.disabled = true;
    try { await api('POST', '/data-requests', { kind: b.dataset.dataRequest }); document.querySelector('[data-requested]').hidden = false; } catch (err) { window.alert(err.message); } finally { b.disabled = false; }
  }));

  // ---------- addresses ----------
  const dialog = document.querySelector('[data-address-dialog]');
  if (dialog) {
    const form = dialog.querySelector('[data-address-form]');
    const lang = form.dataset.lang;
    const optional = form.querySelector('[data-optional]').content.textContent;
    const box = form.querySelector('[data-schema-fields]');
    let editing = null;
    let current = {};
    const label = (m) => (m && (m[lang] || m.en)) || '';
    const fieldHTML = (f, value) => {
      const id = 'a_' + f.key.replace(/\W/g, '_');
      const text = label(f.label) + (f.required ? '' : ' ' + optional);
      const el = document.createElement('div');
      el.className = 'field' + (f.options?.length ? ' select' : '');
      let input;
      if (f.options?.length) {
        input = document.createElement('select');
        input.append(new Option('', ''));
        f.options.forEach((o) => input.append(new Option(label(o.label), o.code)));
      } else {
        input = document.createElement('input');
        input.placeholder = ' ';
        if (f.key === 'zip') input.setAttribute('dir', 'ltr');
      }
      input.id = id;
      input.name = f.key;
      input.required = !!f.required;
      input.value = value || '';
      const l = document.createElement('label');
      l.htmlFor = id;
      l.textContent = text;
      el.append(input, l);
      return el;
    };
    const renderSchema = async (country) => {
      const res = await fetch('/account/address-form?country=' + encodeURIComponent(country), { credentials: 'same-origin' });
      const schema = await res.json();
      // Regional fields (zone, building…) the store asks for are "extra.<name>".
      const valueOf = (key) => (key.startsWith('extra.') ? (current.extra || {})[key.slice(6)] : current[key]);
      box.replaceChildren(...schema.fields.map((f) => fieldHTML(f, valueOf(f.key))));
    };
    const country = form.elements.country_code;
    country.addEventListener('change', () => {
      box.querySelectorAll('input,select').forEach((i) => {
        if (i.name.startsWith('extra.')) current.extra = { ...current.extra, [i.name.slice(6)]: i.value };
        else current[i.name] = i.value;
      });
      renderSchema(country.value);
    });
    const open = async (addr) => {
      editing = addr?.id || null;
      current = addr || {};
      const title = form.querySelector('h2');
      title.textContent = editing ? title.dataset.titleEdit : title.dataset.titleNew;
      ['first_name', 'last_name', 'company', 'phone'].forEach((k) => { form.elements[k].value = current[k] || ''; });
      form.elements.default.checked = !!current.is_default;
      country.value = current.country_code || form.dataset.defaultCountry;
      showError(form, null);
      await renderSchema(country.value);
      dialog.showModal();
    };
    document.querySelector('[data-address-new]')?.addEventListener('click', () => open(null));
    document.querySelectorAll('[data-address-edit]').forEach((b) => b.addEventListener('click', () => open(JSON.parse(b.dataset.addressEdit))));
    dialog.querySelector('[data-close]').addEventListener('click', () => dialog.close());
    form.addEventListener('submit', async (e) => {
      e.preventDefault();
      if (!form.reportValidity()) return;
      const v = values(form);
      const body = { first_name: v.first_name, last_name: v.last_name, company: v.company, phone: v.phone, country_code: v.country_code,
        address1: v.address1 || '', address2: v.address2 || '', city: v.city || '', province_code: v.province_code || '', zip: v.zip || '', default: !!v.default,
        extra: Object.fromEntries(Object.entries(v).filter(([k]) => k.startsWith('extra.')).map(([k, x]) => [k.slice(6), x])) };
      busy(form, true);
      try {
        await api(editing ? 'PATCH' : 'POST', '/addresses' + (editing ? '/' + editing : ''), body);
        window.location.reload();
      } catch (err) { showError(form, err); } finally { busy(form, false); }
    });
    document.querySelectorAll('[data-address-delete]').forEach((b) => b.addEventListener('click', async () => {
      if (!window.confirm(b.dataset.confirm)) return;
      try { await api('DELETE', '/addresses/' + b.dataset.addressDelete); window.location.reload(); } catch (err) { window.alert(err.message); }
    }));
    document.querySelectorAll('[data-address-default]').forEach((b) => b.addEventListener('click', async () => {
      try { await api('POST', '/addresses/' + b.dataset.addressDefault + '/default'); window.location.reload(); } catch (err) { window.alert(err.message); }
    }));
  }

  // ---------- buy again ----------
  document.querySelectorAll('[data-reorder]').forEach((b) => b.addEventListener('click', async () => {
    b.disabled = true;
    try {
      const items = JSON.parse(b.dataset.reorder);
      const res = await fetch('/cart/add.js', { method: 'POST', credentials: 'same-origin', headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
        body: JSON.stringify({ items }) });
      if (!res.ok) {
        // Some items may be gone or sold out: add what's still available, one by one.
        for (const it of items) {
          await fetch('/cart/add.js', { method: 'POST', credentials: 'same-origin', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ items: [it] }) });
        }
      }
      window.location.assign(b.dataset.cart || '/cart');
    } finally { b.disabled = false; }
  }));

  // ---------- feature panels: forms post to their own endpoints ----------
  document.querySelectorAll('form[data-panel-form]').forEach((form) => form.addEventListener('submit', async (e) => {
    e.preventDefault();
    if (form.dataset.confirm && !window.confirm(form.dataset.confirm)) return;
    busy(form, true);
    showError(form, null);
    try {
      // Field names nest with dots ("lines.0.quantity"); names listed in
      // data-numbers (by last segment) are sent as numbers.
      const numbers = (form.dataset.numbers || '').split(',').filter(Boolean);
      // data-booleans: radio or checkbox values "true"/"on" sent as true.
      const booleans = (form.dataset.booleans || '').split(',').filter(Boolean);
      const body = {};
      new FormData(form).forEach((v, k) => {
        const path = k.split('.');
        const last = path[path.length - 1];
        let value = numbers.includes(last) ? Number(v) : booleans.includes(last) ? (v === 'true' || v === 'on') : v;
        let o = body;
        path.forEach((seg, i) => {
          const key = /^\d+$/.test(seg) ? Number(seg) : seg;
          if (i === path.length - 1) { o[key] = value; return; }
          if (o[key] === undefined) o[key] = /^\d+$/.test(path[i + 1]) ? [] : {};
          o = o[key];
        });
      });
      for (const [k, v] of Object.entries(body)) if (Array.isArray(v)) body[k] = v.filter((x) => x !== undefined);
      const res = await fetch(form.action, { method: 'POST', credentials: 'same-origin', headers: HEADERS, body: JSON.stringify(body) });
      if (!res.ok) {
        const data = await res.json().catch(() => ({}));
        throw new Error(data.errors?.[0]?.message || data.detail || 'Something went wrong.');
      }
      if (form.dataset.done) { form.replaceWith(Object.assign(document.createElement('p'), { className: 'notice', textContent: form.dataset.done })); return; }
      window.location.reload();
    } catch (err) { showError(form, err); busy(form, false); }
  }));

  // ---------- order changes: review the new total, then confirm (or pay) ----------
  // (internal/orderchanges). The first submit asks for a preview; the
  // second applies it, or goes to pay the difference first.
  document.querySelectorAll('form[data-change-form]').forEach((form) => {
    const summary = form.querySelector('[data-summary]');
    const submit = form.querySelector('[data-submit]');
    const fill = (tpl, k, v) => tpl.replace('{' + k + '}', v);
    let reviewed = false;
    form.addEventListener('change', () => { reviewed = false; summary.hidden = true; submit.textContent = submit.dataset.label || submit.textContent; });
    submit.dataset.label = submit.textContent;
    form.addEventListener('submit', async (e) => {
      e.preventDefault();
      busy(form, true);
      showError(form, null);
      try {
        const body = { set_quantity: [], variants: [], preview: !reviewed };
        const data = new FormData(form);
        for (const [k, v] of data) {
          const m = k.match(/^(set_quantity|variants)\.(\d+)\.(\w+)$/);
          if (!m) continue;
          const list = body[m[1]];
          list[m[2]] = list[m[2]] || {};
          list[m[2]][m[3]] = m[3] === 'quantity' ? Number(v) : v;
        }
        body.set_quantity = body.set_quantity.filter(Boolean);
        body.variants = body.variants.filter(Boolean);
        const res = await fetch(form.action, { method: 'POST', credentials: 'same-origin', headers: HEADERS, body: JSON.stringify(body) });
        const out = await res.json().catch(() => ({}));
        if (!res.ok) throw new Error(out.errors?.[0]?.message || out.detail || 'Something went wrong.');
        if (!reviewed) {
          summary.replaceChildren();
          const ul = document.createElement('ul');
          (out.changes || []).forEach((c) => ul.append(Object.assign(document.createElement('li'), { textContent: c })));
          summary.append(ul, Object.assign(document.createElement('p'), { textContent: fill(form.dataset.tTotal, 'total', out.total) }));
          if (out.amount_due) summary.append(Object.assign(document.createElement('p'), { className: 'strong', textContent: fill(form.dataset.tDue, 'amount', out.amount_due) }));
          if (out.refund) summary.append(Object.assign(document.createElement('p'), { textContent: fill(form.dataset.tRefund, 'amount', out.refund) }));
          summary.hidden = false;
          reviewed = true;
          busy(form, false);
          submit.textContent = out.amount_due ? form.dataset.payLabel : form.dataset.confirmLabel;
          return;
        }
        if (out.redirect_url) { window.location.assign(out.redirect_url); return; }
        window.location.reload();
      } catch (err) { showError(form, err); busy(form, false); }
    });
  });
})();
