/* Sufra theme — small vanilla web components. No dependencies. */
(() => {
  const strings = (() => { try { return JSON.parse(document.getElementById('ThemeStrings').textContent); } catch { return {}; } })();
  const decimals = (c) => (['KWD', 'BHD', 'OMR', 'JOD', 'IQD', 'LYD', 'TND'].includes(c) ? 3 : ['JPY', 'KRW'].includes(c) ? 0 : 2);
  const symbols = { USD: '$', EUR: '€', GBP: '£' };
  // Same format as the server's money filter: "QAR 1,234.50".
  const money = (minor, cur = strings.currency || 'QAR') => {
    const d = decimals(cur);
    const n = (minor / 10 ** d).toLocaleString('en-US', { minimumFractionDigits: d, maximumFractionDigits: d });
    return symbols[cur] ? symbols[cur] + n : `${cur} ${n}`;
  };
  // Header group height (announcement bar + header) for full-screen heroes.
  const headerGroup = document.querySelectorAll('.sooquna-section-group-header-group');
  // --sticky-top: what a sticky header covers, so the menu chips and
  // anchors stop right under it.
  const setHeaderHeight = () => {
    let h = 0;
    headerGroup.forEach((el) => { h += el.getBoundingClientRect().height; });
    document.documentElement.style.setProperty('--header-group-h', `${Math.round(h)}px`);
    const sticky = document.querySelector('.section-header:has(.header--sticky)');
    document.documentElement.style.setProperty('--sticky-top', `${sticky ? Math.round(sticky.getBoundingClientRect().height) : 0}px`);
  };
  setHeaderHeight();
  if ('ResizeObserver' in window) { const ro = new ResizeObserver(setHeaderHeight); headerGroup.forEach((el) => ro.observe(el)); }

  // Filters (facets): checkboxes apply right away; empty price fields stay
  // out of the URL; one dropdown open at a time.
  document.querySelectorAll('[data-facets-form]').forEach((form) => {
    form.addEventListener('change', (e) => { if (e.target.matches('[data-facet-input]')) form.requestSubmit(); });
    form.addEventListener('submit', () => {
      form.querySelectorAll('input[type="number"]').forEach((i) => { if (i.value === '') i.disabled = true; });
    });
    const panels = form.querySelectorAll('[data-facet]');
    panels.forEach((d) => d.addEventListener('toggle', () => {
      if (d.open) panels.forEach((o) => { if (o !== d) o.open = false; });
    }));
    document.addEventListener('click', (e) => { if (!form.contains(e.target)) panels.forEach((d) => { d.open = false; }); });
  });

  const sectionsURL = (ids) => `${location.pathname}?sections=${ids.join(',')}`;
  const parse = (html) => new DOMParser().parseFromString(html, 'text/html');
  const fetchJSON = async (url, opts = {}) => {
    const res = await fetch(url, { headers: { Accept: 'application/json', ...(opts.body && !(opts.body instanceof FormData) ? { 'Content-Type': 'application/json' } : {}) }, ...opts });
    const data = await res.json().catch(() => ({}));
    if (!res.ok) throw new Error(data.description || data.message || strings.error);
    return data;
  };

  // ---------- cart ----------
  const cart = {
    async refresh() {
      const data = await fetchJSON('/cart.js');
      document.querySelectorAll('[data-cart-count]').forEach((el) => {
        const changed = el.textContent !== String(data.item_count);
        el.textContent = data.item_count;
        el.classList.toggle('is-empty', !data.item_count);
        if (changed) { el.classList.remove('is-bump'); void el.offsetWidth; el.classList.add('is-bump'); }
      });
      const drawer = document.querySelector('cart-drawer');
      const page = document.querySelector('[data-cart-page]');
      const bar = document.querySelector('[data-cart-bar]');
      const ids = [];
      if (drawer) ids.push('cart-drawer');
      if (page) ids.push('template--main');
      if (bar) ids.push('cart-bar');
      if (ids.length) {
        const html = await fetchJSON(sectionsURL(ids));
        if (drawer && html['cart-drawer']) {
          const fresh = parse(html['cart-drawer']).querySelector('cart-drawer');
          if (fresh) drawer.replaceChildren(...fresh.childNodes);
        }
        if (page && html['template--main']) {
          const fresh = parse(html['template--main']).querySelector('[data-cart-page]');
          if (fresh) page.replaceChildren(...fresh.childNodes);
        }
        if (bar && html['cart-bar']) {
          const fresh = parse(html['cart-bar']).querySelector('[data-cart-bar]');
          if (fresh) bar.replaceChildren(...fresh.childNodes);
        }
      }
      this.data = data;
      document.querySelectorAll('card-add').forEach((el) => el.sync?.(data));
      return data;
    },
    async add(form) {
      const body = new FormData(form);
      const qty = document.querySelector(`input[name="quantity"][form="${form.id}"]`);
      if (qty && !body.has('quantity')) body.set('quantity', qty.value);
      await fetchJSON('/cart/add.js', { method: 'POST', body });
      await this.refresh();
      this.open();
    },
    async change(line, quantity) {
      await fetchJSON('/cart/change.js', { method: 'POST', body: JSON.stringify({ line, quantity }) });
      await this.refresh();
    },
    open() {
      const drawer = document.querySelector('cart-drawer');
      if (drawer && document.body.dataset.cartType === 'drawer') drawer.open();
      else if (!document.querySelector('[data-cart-page]')) location.href = strings.rootUrl.replace(/\/$/, '') + '/cart';
    },
  };
  window.SooqunaCart = cart;

  class CartDrawer extends HTMLElement {
    connectedCallback() {
      this.addEventListener('click', (e) => { if (e.target.closest('[data-close]')) this.close(); });
      this.addEventListener('keydown', (e) => { if (e.key === 'Escape') this.close(); });
    }
    open() {
      this.hidden = false;
      document.body.style.overflow = 'hidden';
      this.previous = document.activeElement;
      requestAnimationFrame(() => this.querySelector('[data-close].icon-button')?.focus());
    }
    close() { this.hidden = true; document.body.style.overflow = ''; this.previous?.focus?.(); }
  }
  customElements.define('cart-drawer', CartDrawer);

  document.addEventListener('click', (e) => {
    const toggle = e.target.closest('[data-cart-toggle]');
    if (toggle && document.querySelector('cart-drawer') && document.body.dataset.cartType === 'drawer') {
      e.preventDefault();
      document.querySelector('cart-drawer').open();
    }
    const remove = e.target.closest('[data-cart-remove]');
    if (remove) {
      const item = remove.closest('.cart-item');
      item.classList.add('is-updating');
      cart.change(Number(item.dataset.line), 0).catch((err) => { item.classList.remove('is-updating'); alert(err.message); });
    }
  });
  let qtyTimer;
  document.addEventListener('change', (e) => {
    const input = e.target.closest('[data-cart-quantity]');
    if (!input) return;
    const item = input.closest('.cart-item');
    clearTimeout(qtyTimer);
    qtyTimer = setTimeout(() => {
      item.classList.add('is-updating');
      cart.change(Number(item.dataset.line), Math.max(0, Number(input.value) || 0)).catch((err) => { item.classList.remove('is-updating'); alert(err.message); });
    }, 300);
  });

  // ---------- product forms ----------
  document.addEventListener('submit', async (e) => {
    const form = e.target.closest('[data-product-form]');
    if (!form || !window.fetch) return;
    e.preventDefault();
    const button = form.querySelector('[data-add-button], button[type="submit"]') || document.querySelector(`[form="${form.id}"][data-add-button]`);
    const error = form.querySelector('[data-form-error]');
    button?.classList.add('is-loading');
    if (error) error.hidden = true;
    try {
      await cart.add(form);
      document.getElementById('QuickView')?.close();
    } catch (err) {
      if (error) { error.textContent = err.message; error.hidden = false; } else alert(err.message);
    } finally {
      button?.classList.remove('is-loading');
    }
  });
  document.addEventListener('click', async (e) => {
    const buy = e.target.closest('[data-buy-now]');
    if (!buy) return;
    const form = buy.closest('form');
    buy.classList.add('is-loading');
    try {
      const body = new FormData(form);
      const qty = document.querySelector(`input[name="quantity"][form="${form.id}"]`);
      if (qty) body.set('quantity', qty.value);
      await fetchJSON('/cart/add.js', { method: 'POST', body });
      location.href = '/checkout';
    } catch (err) {
      buy.classList.remove('is-loading');
      alert(err.message);
    }
  });

  class QuantityInput extends HTMLElement {
    connectedCallback() {
      this.input = this.querySelector('input');
      this.addEventListener('click', (e) => {
        const b = e.target.closest('button');
        if (!b) return;
        const min = Number(this.input.min || 0);
        const max = this.input.max ? Number(this.input.max) : Infinity;
        const v = Number(this.input.value) || 0;
        this.input.value = Math.min(max, Math.max(min, b.name === 'plus' ? v + 1 : v - 1));
        this.input.dispatchEvent(new Event('change', { bubbles: true }));
      });
    }
  }
  customElements.define('quantity-input', QuantityInput);

  // Quick add on cards and menu rows: "Add" puts one in the cart without
  // leaving the page; − and + then change that line. Every copy of the
  // same product on the page follows the cart.
  class CardAdd extends HTMLElement {
    connectedCallback() {
      this.form = this.querySelector('form');
      this.stepper = this.querySelector('.card-add__stepper');
      this.qty = this.querySelector('[data-qty]');
      this.form.addEventListener('submit', (e) => {
        e.preventDefault();
        this.run(() => fetchJSON('/cart/add.js', { method: 'POST', body: new FormData(this.form) }), true);
      });
      // Taps change the number at once; the cart gets the final amount
      // once the shopper stops tapping.
      this.stepper.addEventListener('click', (e) => {
        const b = e.target.closest('[data-step]');
        if (!b) return;
        const want = Math.max(0, (Number(this.qty.textContent) || 0) + Number(b.dataset.step));
        this.qty.textContent = want;
        clearTimeout(this.timer);
        this.timer = setTimeout(() => this.run(async () => {
          if (!cart.data) cart.data = await fetchJSON('/cart.js');
          const lines = (cart.data.items || []).filter((i) => String(i.variant_id) === this.dataset.variantId);
          if (!lines.length) return;
          const others = lines.slice(1).reduce((a, i) => a + i.quantity, 0);
          await fetchJSON('/cart/change.js', { method: 'POST', body: JSON.stringify({ id: lines[0].key, quantity: Math.max(0, want - others) }) });
        }), 350);
      });
    }
    async run(action, adding) {
      if (adding) this.classList.add('is-busy');
      try {
        await action();
        await cart.refresh();
        if (adding) this.querySelector('[data-step="1"]')?.focus();
      } catch (err) {
        alert(err.message);
      } finally {
        this.classList.remove('is-busy');
      }
    }
    sync(data) {
      const n = (data.items || []).filter((i) => String(i.variant_id) === this.dataset.variantId).reduce((a, i) => a + i.quantity, 0);
      const was = this.qty.textContent;
      this.qty.textContent = n;
      if (was !== String(n) && n > 0) { this.qty.classList.remove('is-bump'); void this.qty.offsetWidth; this.qty.classList.add('is-bump'); }
      const focusInStepper = this.stepper.contains(document.activeElement);
      this.form.hidden = n > 0;
      this.stepper.hidden = n === 0;
      if (n === 0 && focusInStepper) this.form.querySelector('button')?.focus();
    }
  }
  customElements.define('card-add', CardAdd);

  // Variant picker: picks the variant matching the selected options and
  // updates price, stock, buttons, image and the URL (no reload).
  class VariantPicker extends HTMLElement {
    connectedCallback() {
      this.info = this.closest('product-info');
      this.json = (() => { try { return JSON.parse(this.info?.querySelector('[data-product-json]')?.textContent || 'null'); } catch { return null; } })();
      this.addEventListener('change', () => this.update());
    }
    selected() {
      const out = [];
      this.querySelectorAll('fieldset').forEach((fs, i) => {
        const checked = fs.querySelector('input:checked') || fs.querySelector('select');
        out[i] = checked?.value;
        const label = fs.querySelector('[data-selected-value]');
        if (label) label.textContent = checked?.value || '';
      });
      return out;
    }
    update() {
      if (!this.json) return;
      const opts = this.selected();
      const v = this.json.variants.find((x) => (x.options || []).every((o, i) => o === opts[i]));
      const scope = this.info.closest('.section') || document;
      const add = scope.querySelectorAll('[data-add-button]');
      const idInput = this.info.querySelector('[data-variant-id]');
      if (!v) {
        add.forEach((b) => { b.disabled = true; b.textContent = strings.unavailable; });
        document.dispatchEvent(new CustomEvent('variant:change', { detail: { variant: null } }));
        return;
      }
      if (idInput) idInput.value = v.id;
      document.dispatchEvent(new CustomEvent('variant:change', { detail: { variant: v, productId: this.json.id } }));
      const pre = v.preorder && v.preorder.active;
      add.forEach((b) => { b.disabled = !v.available; b.textContent = pre ? strings.preorder : v.available ? strings.addToCart : strings.soldOut; });
      scope.querySelectorAll('[data-preorder-note]').forEach((n) => {
        const date = pre && v.preorder.expected_ship_date;
        n.hidden = !date;
        n.textContent = date ? (strings.preorderShips || '').replace(/\{\{\s*date\s*\}\}/, date) : '';
      });
      this.info.querySelector('[data-buy-now]')?.toggleAttribute('hidden', !v.available);
      scope.querySelectorAll('[data-price]').forEach((el) => {
        const sale = v.compare_at_price && v.compare_at_price > v.price;
        el.classList.toggle('price--sale', !!sale);
        el.classList.toggle('price--sold-out', !v.available);
        el.innerHTML = `<span class="price__current">${money(v.price)}</span>${sale ? `<s class="price__compare">${money(v.compare_at_price)}</s>` : ''}`;
      });
      const sku = this.info.querySelector('[data-sku]');
      if (sku) { sku.textContent = v.sku || ''; sku.parentElement.hidden = !v.sku; }
      const stock = this.info.querySelector('[data-stock]');
      if (stock) stock.querySelector('.stock__dot')?.classList.toggle('stock__dot--out', !v.available);
      if (v.featured_media_id || v.image_id) document.dispatchEvent(new CustomEvent('variant:media', { detail: { id: v.featured_media_id || v.image_id } }));
      if (this.info.dataset.updateUrl !== 'true') history.replaceState(null, '', `${this.info.dataset.url}?variant=${v.id}`);
    }
  }
  customElements.define('variant-picker', VariantPicker);

  class MediaGallery extends HTMLElement {
    connectedCallback() {
      this.list = this.querySelector('[data-gallery]');
      this.addEventListener('click', (e) => {
        const t = e.target.closest('[data-thumb]');
        if (t) this.show(t.dataset.thumb);
      });
      document.addEventListener('variant:media', (e) => this.show(e.detail.id));
    }
    show(id) {
      const item = this.querySelector(`[data-media-id="${CSS.escape(String(id))}"]`);
      if (!item) return;
      this.list.scrollTo({ left: item.offsetLeft - this.list.offsetLeft, behavior: 'smooth' });
      if (getComputedStyle(this.list).display === 'grid') item.scrollIntoView({ behavior: 'smooth', block: 'nearest' });
      this.querySelectorAll('[data-thumb]').forEach((b) => b.setAttribute('aria-current', b.dataset.thumb === String(id)));
    }
  }
  customElements.define('media-gallery', MediaGallery);

  class ProductInfo extends HTMLElement {}
  customElements.define('product-info', ProductInfo);

  // Sticky add to cart: shows once the main button scrolls away.
  class StickyCart extends HTMLElement {
    connectedCallback() {
      const form = document.getElementById(this.dataset.form);
      const target = form?.querySelector('[data-add-button]');
      if (!target || !('IntersectionObserver' in window)) return;
      const update = (r = target.getBoundingClientRect()) => { this.hidden = r.bottom > 0 && r.top < innerHeight ? true : r.top > 0; };
      new IntersectionObserver(([e]) => update(e.boundingClientRect)).observe(target);
      // A jump (back to top) never crosses the button: check on scroll too.
      let queued = false;
      addEventListener('scroll', () => { if (!queued) { queued = true; requestAnimationFrame(() => { queued = false; update(); }); } }, { passive: true });
    }
  }
  customElements.define('sticky-cart', StickyCart);

  // Quick view: the product page's quick-view template, in a dialog.
  const quick = document.getElementById('QuickView');
  document.addEventListener('click', async (e) => {
    const trigger = e.target.closest('[data-quick-view]');
    if (!trigger || !quick?.showModal) return;
    e.preventDefault();
    trigger.classList.add('is-loading');
    try {
      const res = await fetch(`${trigger.dataset.quickView}?view=quick-view`);
      const doc = parse(await res.text());
      quick.querySelector('[data-body]').replaceChildren(...doc.body.childNodes);
      quick.showModal();
    } finally {
      trigger.classList.remove('is-loading');
    }
  });
  quick?.addEventListener('click', (e) => { if (e.target === quick || e.target.closest('[data-close]')) quick.close(); });

  // Image zoom (store feature): the full image in a dialog; a click zooms
  // to 2.5× at the pointer, moving the pointer pans, a second click resets.
  const zoom = document.getElementById('ImageZoom');
  if (zoom?.showModal) {
    const stage = zoom.querySelector('[data-stage]');
    const img = zoom.querySelector('[data-image]');
    const reset = () => { stage.classList.remove('is-zoomed'); img.style.transformOrigin = ''; };
    const pan = (e) => {
      if (!stage.classList.contains('is-zoomed')) return;
      const r = stage.getBoundingClientRect();
      img.style.transformOrigin = `${((e.clientX - r.left) / r.width) * 100}% ${((e.clientY - r.top) / r.height) * 100}%`;
    };
    document.addEventListener('click', (e) => {
      const link = e.target.closest('[data-zoom]');
      if (!link) return;
      e.preventDefault();
      reset();
      img.src = link.href;
      img.alt = link.querySelector('img')?.alt || '';
      zoom.showModal();
    });
    stage.addEventListener('click', (e) => { stage.classList.toggle('is-zoomed'); pan(e); });
    stage.addEventListener('pointermove', pan);
    zoom.addEventListener('click', (e) => { if (e.target === zoom || e.target.closest('[data-close]')) zoom.close(); });
    zoom.addEventListener('close', reset);
  }

  // ---------- header: search, menu ----------
  // The header's search field is always there; suggestions open under it.
  document.querySelectorAll('[data-search]').forEach((wrap) => {
    const input = wrap.querySelector('[data-predictive]');
    const box = wrap.querySelector('[data-predictive-results]');
    if (!input || !box) return;
    let timer, ctrl;
    const close = () => { box.hidden = true; input.setAttribute('aria-expanded', 'false'); };
    input.addEventListener('input', () => {
      clearTimeout(timer);
      timer = setTimeout(async () => {
        const q = input.value.trim();
        if (q.length < 2) { box.innerHTML = ''; close(); return; }
        ctrl?.abort();
        ctrl = new AbortController();
        try {
          const res = await fetch(`${strings.rootUrl.replace(/\/$/, '')}/search/suggest?q=${encodeURIComponent(q)}&section_id=predictive-search`, { signal: ctrl.signal });
          box.innerHTML = await res.text();
          box.hidden = !box.textContent.trim();
          input.setAttribute('aria-expanded', String(!box.hidden));
        } catch { /* aborted */ }
      }, 200);
    });
    input.addEventListener('focus', () => { if (box.innerHTML.trim() && input.value.trim().length > 1) { box.hidden = false; input.setAttribute('aria-expanded', 'true'); } });
    wrap.addEventListener('keydown', (e) => { if (e.key === 'Escape' && !box.hidden) { close(); input.focus(); } });
    document.addEventListener('click', (e) => { if (!wrap.contains(e.target)) close(); });
  });
  document.addEventListener('click', (e) => {
    const closeDetails = e.target.closest('[data-close-details]');
    if (closeDetails) closeDetails.closest('details').open = false;
  });
  document.addEventListener('keydown', (e) => {
    if (e.key !== 'Escape') return;
    document.querySelectorAll('details[open][data-menu-drawer]').forEach((d) => { d.open = false; d.querySelector('summary')?.focus(); });
  });

  // Menu: the chip of the category on screen is marked and kept in view.
  const watchMenus = (root) => root.querySelectorAll('[data-menu]').forEach((menu) => {
    const chips = [...menu.querySelectorAll('[data-menu-chip]')];
    const groups = [...menu.querySelectorAll('[data-menu-group]')];
    if (!chips.length || !('IntersectionObserver' in window)) return;
    const mark = (id) => chips.forEach((c) => {
      const on = c.getAttribute('href') === `#${id}`;
      if (on) {
        c.setAttribute('aria-current', 'true');
        const row = c.closest('.chips');
        row?.scrollTo({ left: c.offsetLeft - row.offsetLeft - 16, behavior: 'smooth' });
      } else c.removeAttribute('aria-current');
    });
    const seen = new Map();
    const io = new IntersectionObserver((entries) => {
      entries.forEach((e) => seen.set(e.target.id, e.isIntersecting ? e.intersectionRatio : 0));
      const top = groups.find((g) => (seen.get(g.id) || 0) > 0);
      if (top) mark(top.id);
    }, { rootMargin: '-35% 0px -55% 0px', threshold: [0, .01] });
    groups.forEach((g) => io.observe(g));
    chips.forEach((c) => c.addEventListener('click', () => mark(c.getAttribute('href').slice(1))));
  });
  watchMenus(document);
  document.addEventListener('sooquna:section:load', (e) => watchMenus(e.target === document ? document : e.target));

  // ---------- small components ----------
  class SlideShow extends HTMLElement {
    connectedCallback() {
      this.track = this.querySelector('[data-track]');
      this.slides = [...this.track.children];
      this.dots = [...this.querySelectorAll('[data-dot]')];
      const rtl = document.dir === 'rtl' ? -1 : 1;
      const go = (i) => {
        this.index = (i + this.slides.length) % this.slides.length;
        this.track.scrollTo({ left: this.slides[this.index].offsetLeft * (rtl < 0 ? 1 : 1) - this.track.offsetLeft, behavior: 'smooth' });
        this.dots.forEach((d, j) => d.setAttribute('aria-current', j === this.index));
      };
      this.index = 0;
      this.show = (el) => { const n = this.slides.findIndex((x) => x === el || x.contains(el)); if (n >= 0) go(n); };
      this.dots[0]?.setAttribute('aria-current', 'true');
      this.querySelector('[data-next]')?.addEventListener('click', () => go(this.index + 1));
      this.querySelector('[data-prev]')?.addEventListener('click', () => go(this.index - 1));
      this.dots.forEach((d) => d.addEventListener('click', () => go(Number(d.dataset.dot))));
      if (this.dataset.autoplay === 'true' && this.slides.length > 1 && !matchMedia('(prefers-reduced-motion: reduce)').matches) {
        const ms = Number(this.dataset.speed || 6) * 1000;
        let t = setInterval(() => go(this.index + 1), ms);
        this.addEventListener('pointerenter', () => clearInterval(t));
        this.addEventListener('pointerleave', () => { t = setInterval(() => go(this.index + 1), ms); });
      }
    }
  }
  customElements.define('slide-show', SlideShow);

  // Rotating announcements. In the theme editor the chosen announcement
  // stays on screen until another one is chosen. Outside it, each one shows
  // only within its dates and countries; a closed bar stays closed.
  let country = null;
  const countryNeeded = () => document.querySelector('[data-rotate] [data-countries]:not([data-countries=""])');
  const countryReady = countryNeeded()
    ? fetch('/browsing_context_suggestions.json').then((r) => r.json()).then((d) => { country = d?.detected_values?.country?.handle || ''; }).catch(() => { country = ''; })
    : Promise.resolve();
  const inWindow = (el) => {
    const now = Date.now();
    const start = el.dataset.start ? Date.parse(el.dataset.start.replace(' ', 'T')) : NaN;
    const end = el.dataset.end ? Date.parse(el.dataset.end.replace(' ', 'T')) : NaN;
    if (!Number.isNaN(start) && now < start) return false;
    if (!Number.isNaN(end) && now > end) return false;
    const list = (el.dataset.countries || '').toUpperCase().split(/[\s,]+/).filter(Boolean);
    return !list.length || (!!country && list.includes(country));
  };
  const rotate = (track) => {
    if (track.rotator) return;
    const design = track.dataset.design === 'true';
    const all = [...track.children];
    let items = all;
    let i = 0, timer = null;
    const show = (n) => {
      items[i]?.classList.remove('is-active');
      i = (n + items.length) % items.length;
      items[i]?.classList.add('is-active');
    };
    const play = () => {
      clearInterval(timer);
      if (items.length > 1) timer = setInterval(() => show(i + 1), Number(track.dataset.rotate || 5) * 1000);
    };
    const filter = () => {
      if (design) return;
      all.forEach((el) => el.classList.remove('is-active'));
      items = all.filter(inWindow);
      i = 0;
      items[0]?.classList.add('is-active');
      const bar = track.closest('.announcement');
      if (bar) bar.hidden = items.length === 0 || bar.dataset.dismissed === 'true';
      play();
    };
    track.rotator = { show: (el) => { clearInterval(timer); show(items.indexOf(el)); }, play };
    filter();
    countryReady.then(filter);
  };
  // Closing the bar: remembered for this set of messages.
  document.querySelectorAll('.announcement[data-dismiss-key]').forEach((bar) => {
    const key = 'sooquna:announcement:' + bar.dataset.dismissKey;
    try { if (localStorage.getItem(key)) { bar.dataset.dismissed = 'true'; bar.hidden = true; } } catch { /* storage off */ }
    bar.querySelector('[data-announcement-close]')?.addEventListener('click', () => {
      bar.hidden = true;
      try { localStorage.setItem(key, '1'); } catch { /* storage off */ }
      setHeaderHeight?.();
    });
  });
  const rotateIn = (root) => root.querySelectorAll('[data-rotate]').forEach(rotate);
  rotateIn(document);
  document.addEventListener('sooquna:section:load', (e) => rotateIn(e.target === document ? document : e.target));
  document.addEventListener('sooquna:block:select', (e) => {
    const track = e.target.closest('[data-rotate]');
    if (track?.rotator) track.rotator.show(e.target.closest('[data-rotate] > *'));
    const show = e.target.closest('slide-show');
    show?.show?.(e.target);
  });
  document.addEventListener('sooquna:block:deselect', (e) => e.target.closest('[data-rotate]')?.rotator?.play());

  class LazyVideo extends HTMLElement {
    connectedCallback() {
      this.querySelector('button')?.addEventListener('click', () => {
        const f = document.createElement('iframe');
        f.src = this.dataset.src;
        f.allow = 'autoplay; encrypted-media; picture-in-picture';
        f.allowFullscreen = true;
        f.title = this.querySelector('img')?.alt || 'Video';
        this.append(f);
        this.querySelector('button').remove();
      }, { once: true });
    }
  }
  customElements.define('lazy-video', LazyVideo);

  class CountDown extends HTMLElement {
    connectedCallback() {
      const end = new Date(this.dataset.ends).getTime();
      if (Number.isNaN(end)) return;
      const set = (k, v) => { const el = this.querySelector(`[data-${k}]`); if (el) el.textContent = String(v).padStart(2, '0'); };
      const tick = () => {
        const s = Math.max(0, Math.floor((end - Date.now()) / 1000));
        set('days', Math.floor(s / 86400)); set('hours', Math.floor(s / 3600) % 24); set('minutes', Math.floor(s / 60) % 60); set('seconds', s % 60);
        if (s === 0) { clearInterval(this.t); this.querySelector('.countdown__units').hidden = true; this.querySelector('.countdown__done').hidden = false; }
      };
      tick();
      this.t = setInterval(tick, 1000);
    }
    disconnectedCallback() { clearInterval(this.t); }
  }
  customElements.define('count-down', CountDown);

  // Delivery estimate: "Order within 3h 20m to get it Sunday 12 Oct".
  class DeliveryEstimate extends HTMLElement {
    connectedCallback() {
      const cutoff = Number(this.dataset.cutoff || 14);
      const days = Number(this.dataset.days || 1);
      const skipFriday = this.dataset.friday === 'true';
      const now = new Date();
      const end = new Date(now);
      end.setHours(cutoff, 0, 0, 0);
      const late = now >= end;
      if (late) end.setDate(end.getDate() + 1);
      const date = new Date(end);
      for (let added = 0; added < days || (skipFriday && date.getDay() === 5);) {
        date.setDate(date.getDate() + 1);
        if (!(skipFriday && date.getDay() === 5)) added++;
      }
      if (skipFriday && date.getDay() === 5) date.setDate(date.getDate() + 1);
      const mins = Math.max(1, Math.round((end - now) / 60000));
      this.querySelector('[data-countdown]').textContent = `${Math.floor(mins / 60)}h ${mins % 60}m`;
      this.querySelector('[data-date]').textContent = date.toLocaleDateString(document.documentElement.lang, { weekday: 'long', day: 'numeric', month: 'short' });
    }
  }
  customElements.define('delivery-estimate', DeliveryEstimate);

  class ProductRecommendations extends HTMLElement {
    connectedCallback() {
      if (this.querySelector('.grid') || !('IntersectionObserver' in window)) return;
      const io = new IntersectionObserver(async ([e]) => {
        if (!e.isIntersecting) return;
        io.disconnect();
        const html = await (await fetch(this.dataset.url)).text();
        const fresh = parse(html).querySelector('product-recommendations');
        if (fresh?.innerHTML.trim()) this.innerHTML = fresh.innerHTML;
      }, { rootMargin: '0px 0px 400px 0px' });
      io.observe(this);
    }
  }
  customElements.define('product-recommendations', ProductRecommendations);

  document.addEventListener('click', (e) => {
    const share = e.target.closest('[data-share]');
    if (share && navigator.share) {
      e.preventDefault();
      navigator.share({ title: share.dataset.title, url: share.dataset.url }).catch(() => {});
    } else if (share) {
      navigator.clipboard?.writeText(share.dataset.url);
    }
  });
})();

// Combined listings (specs-v2/64): the family's swatches switch to another
// product without a full reload (the section is fetched and swapped, and the
// address follows); any failure falls back to a normal page load.
(() => {
  if (customElements.get('combined-listing')) return;
  class CombinedListing extends HTMLElement {
    connectedCallback() {
      this.addEventListener('click', (e) => {
        const a = e.target.closest('a[data-family-link]');
        if (!a || e.metaKey || e.ctrlKey || e.shiftKey || a.getAttribute('aria-current') === 'page') return;
        e.preventDefault();
        swapTo(a.href, this.dataset.section, true);
      });
    }
  }
  async function swapTo(url, sectionId, push) {
    const wrap = document.getElementById(`sooquna-section-${sectionId}`);
    if (!wrap) { location.href = url; return; }
    try {
      const u = new URL(url, location.href);
      u.searchParams.set('section_id', sectionId);
      const res = await fetch(u, { credentials: 'same-origin' });
      if (!res.ok) throw new Error(String(res.status));
      const doc = new DOMParser().parseFromString(await res.text(), 'text/html');
      const fresh = doc.getElementById(`sooquna-section-${sectionId}`);
      if (!fresh) throw new Error('section');
      wrap.replaceWith(fresh);
      if (push) history.pushState({ family: sectionId }, '', url);
      document.dispatchEvent(new CustomEvent('product:swapped', { detail: { url } }));
    } catch {
      location.href = url;
    }
  }
  window.addEventListener('popstate', (e) => {
    if (e.state && e.state.family) swapTo(location.href, e.state.family, false);
  });
  customElements.define('combined-listing', CombinedListing);
})();
