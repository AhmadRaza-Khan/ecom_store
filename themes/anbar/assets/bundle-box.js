/* Mix-and-match box (specs-v2/51): pick items up to a box size, then add one box with the choice. */
(() => {
  if (customElements.get('mix-match-box')) return;
  const strings = (() => { try { return JSON.parse(document.getElementById('ThemeStrings')?.textContent || '{}'); } catch { return {}; } })();
  const fill = (s, vars) => (s || '').replace(/\{\{\s*(\w+)\s*\}\}/g, (_, k) => vars[k] ?? '');
  class MixMatchBox extends HTMLElement {
    connectedCallback() {
      this.counts = {};
      this.sizes = JSON.parse(this.dataset.sizes || '[]');
      this.dup = this.dataset.duplicates === 'true';
      this.addEventListener('click', (e) => {
        const plus = e.target.closest('[data-box-plus]');
        const minus = e.target.closest('[data-box-minus]');
        if (plus) this.change(plus.dataset.boxPlus, 1);
        if (minus) this.change(minus.dataset.boxMinus, -1);
        if (e.target.closest('[data-box-add]')) this.add();
      });
      this.addEventListener('change', () => this.update());
      this.update();
    }
    size() { return Number(this.querySelector('input[type=radio]:checked')?.value || 0); }
    total() { return Object.values(this.counts).reduce((a, b) => a + b, 0); }
    change(id, d) {
      const n = (this.counts[id] || 0) + d;
      if (n < 0 || (d > 0 && this.total() >= this.size()) || (d > 0 && !this.dup && n > 1)) return;
      this.counts[id] = n;
      this.update();
    }
    update() {
      while (this.total() > this.size()) {
        const id = Object.keys(this.counts).find((k) => this.counts[k] > 0);
        this.counts[id] -= 1;
      }
      this.querySelectorAll('[data-box-count]').forEach((o) => { o.textContent = this.counts[o.dataset.boxCount] || 0; });
      const left = this.size() - this.total();
      this.querySelector('[data-box-status]').textContent = left > 0 ? fill(strings.boxLeft, { count: left }) : strings.boxFull || '';
      this.querySelector('[data-box-add]').disabled = left !== 0;
    }
    async add() {
      const items = [];
      Object.entries(this.counts).forEach(([id, n]) => { for (let i = 0; i < n; i++) items.push(id); });
      const button = this.querySelector('[data-box-add]');
      button.disabled = true;
      const res = await fetch('/cart/add.js', { method: 'POST', credentials: 'same-origin',
        headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
        body: JSON.stringify({ id: this.dataset.variantId, quantity: 1, properties: { [this.dataset.property]: items.join(',') } }) });
      if (res.ok) { document.dispatchEvent(new CustomEvent('cart:refresh')); location.href = '/cart'; }
      else { const d = await res.json().catch(() => ({})); this.querySelector('[data-box-status]').textContent = d.description || d.message || strings.error || ''; button.disabled = false; }
    }
  }
  customElements.define('mix-match-box', MixMatchBox);
})();
