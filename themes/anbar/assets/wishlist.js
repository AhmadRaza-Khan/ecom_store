/* Wishlist (store feature "wishlist"). Signed-in customers' lists live in
   their account (/apps/wishlist); guests' in this browser until they sign in,
   when the list moves to the account. Loaded only while the feature is on. */
(() => {
  const script = document.getElementById('WishlistScript');
  const signedIn = script?.dataset.signedIn === 'true';
  const KEY = 'sooquna:wishlist';
  const headers = { 'Content-Type': 'application/json', Accept: 'application/json', 'X-Sooquna-Storefront': '1' };
  let ids = new Set();
  let guestAllowed = true;
  let max = 100;

  const readLocal = () => { try { return JSON.parse(localStorage.getItem(KEY) || '[]'); } catch { return []; } };
  const writeLocal = (list) => { try { localStorage.setItem(KEY, JSON.stringify(list)); } catch { /* private mode */ } };

  const paint = () => {
    document.querySelectorAll('[data-wishlist-toggle]').forEach((b) => {
      const on = ids.has(b.dataset.productId);
      b.setAttribute('aria-pressed', on ? 'true' : 'false');
      b.classList.toggle('is-active', on);
      b.setAttribute('aria-label', on ? b.dataset.labelRemove : b.dataset.labelAdd);
      const text = b.querySelector('[data-label-text]');
      if (text) text.textContent = on ? (b.dataset.textSaved || text.textContent) : (b.dataset.textSave || text.textContent);
    });
    document.querySelectorAll('[data-wishlist-count]').forEach((c) => {
      c.textContent = ids.size;
      c.classList.toggle('is-empty', ids.size === 0);
    });
  };

  const api = async (method, path, body) => {
    const res = await fetch('/apps/wishlist' + path, { method, headers, credentials: 'same-origin', body: body ? JSON.stringify(body) : undefined });
    const data = await res.json().catch(() => ({}));
    if (!res.ok) throw new Error(data.detail || data.title || 'error');
    return data;
  };
  const fromServer = (data) => {
    ids = new Set((data.items || []).map((i) => i.product_id));
    if (data.max) max = data.max;
    if (data.guest === false) guestAllowed = false;
    paint();
  };

  const load = async () => {
    if (signedIn) {
      const local = readLocal();
      if (local.length) {
        try {
          fromServer(await api('POST', '/merge', { items: local.map((product_id) => ({ product_id })) }));
          writeLocal([]);
          return;
        } catch { /* keep them for the next page */ }
      }
      try { fromServer(await api('GET', '')); } catch { /* feature off or offline */ }
    } else {
      ids = new Set(readLocal());
      paint();
      api('GET', '').then((d) => { guestAllowed = d.guest !== false; if (d.max) max = d.max; }).catch(() => {});
    }
  };

  document.addEventListener('click', async (e) => {
    const b = e.target.closest('[data-wishlist-toggle]');
    if (!b) return;
    e.preventDefault();
    const id = b.dataset.productId;
    const on = ids.has(id);
    if (!signedIn && !guestAllowed) {
      window.location.assign(`${script.dataset.loginUrl}?return_to=${encodeURIComponent(location.pathname + location.search)}`);
      return;
    }
    if (!on && ids.size >= max) return;
    on ? ids.delete(id) : ids.add(id);
    paint();
    if (signedIn) {
      try {
        fromServer(on ? await api('DELETE', '/' + id) : await api('POST', '', { product_id: id, variant_id: b.dataset.variantId || null }));
      } catch {
        on ? ids.add(id) : ids.delete(id);
        paint();
      }
    } else {
      writeLocal([...ids]);
    }
    if (on) document.querySelector(`[data-wishlist-item="${CSS.escape(id)}"]`)?.remove();
    document.dispatchEvent(new CustomEvent('wishlist:change', { detail: { productId: id, saved: !on } }));
  });

  // The wishlist page for guests: render their browser list on the server.
  const page = document.querySelector('[data-wishlist-page]');
  if (page && !signedIn && page.dataset.loaded !== 'true') {
    const list = readLocal();
    if (list.length) {
      const sectionId = page.closest('[id^="sooquna-section-"]')?.id.replace('sooquna-section-', '');
      fetch(`${location.pathname}?ids=${encodeURIComponent(list.slice(0, 100).join(','))}&section_id=${encodeURIComponent(sectionId)}`)
        .then((r) => r.text())
        .then((html) => {
          const doc = new DOMParser().parseFromString(html, 'text/html');
          const fresh = doc.querySelector('[data-wishlist-page]');
          if (fresh) { page.replaceWith(fresh); paint(); }
        });
    }
  }

  // Variant pickers keep the heart's variant current.
  document.addEventListener('variant:change', (e) => {
    document.querySelectorAll('[data-wishlist-toggle][data-variant-id]').forEach((b) => { if (e.detail?.variant) b.dataset.variantId = e.detail.variant.id; });
  });

  load();
})();
