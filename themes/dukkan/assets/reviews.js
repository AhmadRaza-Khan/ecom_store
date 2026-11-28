/* Product reviews section (store feature "reviews"). */
(() => {
  if (customElements.get('product-reviews')) return;
  const strings = (() => { try { return JSON.parse(document.getElementById('ThemeStrings')?.textContent || '{}'); } catch { return {}; } })();
  const headers = { 'Content-Type': 'application/json', Accept: 'application/json', 'X-Sooquna-Storefront': '1' };
  class ProductReviews extends HTMLElement {
    connectedCallback() {
      this.dialog = this.querySelector('[data-review-dialog]');
      this.addEventListener('click', (e) => {
        if (e.target.closest('[data-review-open]')) this.dialog?.showModal();
        if (e.target.closest('[data-review-close]') || e.target === this.dialog) this.dialog?.close();
        const page = e.target.closest('[data-review-page]');
        if (page) { e.preventDefault(); this.reload({ reviews_page: page.dataset.reviewPage, reviews_sort: this.sort() }); }
        const vote = e.target.closest('[data-review-vote]');
        if (vote) this.vote(vote);
      });
      this.querySelector('[data-review-sort]')?.addEventListener('change', (e) => this.reload({ reviews_page: 1, reviews_sort: e.target.value }));
      this.querySelectorAll('[data-review-filter]').forEach((el) => el.addEventListener('change', () => this.reload({ reviews_page: 1, reviews_sort: this.sort() })));
      this.querySelector('[data-review-form]')?.addEventListener('submit', (e) => this.submit(e));
    }
    sort() { return this.querySelector('[data-review-sort]')?.value || 'newest'; }
    async reload(params) {
      const u = new URL(location.href);
      Object.entries(params).forEach(([k, v]) => u.searchParams.set(k, v));
      this.querySelectorAll('[data-review-filter]').forEach((el) => {
        const v = el.type === 'checkbox' ? (el.checked ? '1' : '') : el.value;
        if (v && v !== '0') u.searchParams.set(el.dataset.reviewFilter, v); else u.searchParams.delete(el.dataset.reviewFilter);
      });
      u.searchParams.set('section_id', this.dataset.section);
      const html = await (await fetch(u)).text();
      const fresh = new DOMParser().parseFromString(html, 'text/html').querySelector('product-reviews');
      if (fresh) { this.replaceWith(fresh); fresh.scrollIntoView({ block: 'start', behavior: 'smooth' }); }
    }
    async vote(b) {
      b.disabled = true;
      const res = await fetch(b.dataset.reviewVote, { method: 'POST', headers, credentials: 'same-origin', body: JSON.stringify({ helpful: true }) });
      if (res.ok) { const d = await res.json(); b.querySelector('span').textContent = d.helpful_count; }
    }
    async submit(e) {
      e.preventDefault();
      const form = e.target;
      if (!form.reportValidity()) return;
      const f = new FormData(form);
      const files = form.querySelector('[data-review-photos]')?.files;
      if (files && files.length > 5) { const m = form.querySelector('[data-review-msg]'); m.hidden = false; m.textContent = strings.reviewPhotosMax || ''; return; }
      const msg = form.querySelector('[data-review-msg]');
      const button = form.querySelector('[type="submit"]');
      button.disabled = true;
      // With photos: a multipart form (the browser sets its boundary); otherwise JSON.
      let res;
      if (files && files.length) {
        res = await fetch('/apps/reviews', { method: 'POST', headers: { Accept: 'application/json', 'X-Sooquna-Storefront': '1' }, credentials: 'same-origin', body: f });
      } else {
        f.delete('photos');
        const body = Object.fromEntries(f.entries());
        body.rating = Number(body.rating);
        res = await fetch('/apps/reviews', { method: 'POST', headers, credentials: 'same-origin', body: JSON.stringify(body) });
      }
      const data = await res.json().catch(() => ({}));
      msg.hidden = false;
      if (res.ok) {
        msg.textContent = data.status === 'published' ? strings.reviewThanks : strings.reviewPending;
        msg.classList.remove('is-error');
        form.querySelectorAll('input:not([type=hidden]), textarea, fieldset').forEach((el) => { el.disabled = true; });
        if (data.status === 'published') setTimeout(() => this.reload({ reviews_page: 1, reviews_sort: 'newest' }), 900);
      } else {
        msg.textContent = data.errors?.[0]?.message || data.detail || strings.error;
        msg.classList.add('is-error');
        button.disabled = false;
      }
    }
  }
  customElements.define('product-reviews', ProductReviews);
})();
