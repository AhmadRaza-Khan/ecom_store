// Rewards points (specs-v2/50): keeps "Earn N points" in step with the
// chosen variant's price. Points = price × points per unit ÷ unit, rounded
// down, as the store earns them on the order.
(() => {
  if (customElements.get('loyalty-points')) return;
  customElements.define('loyalty-points', class extends HTMLElement {
    connectedCallback() {
      this.onChange = (e) => {
        const v = e.detail && e.detail.variant;
        if (!v) return;
        const per = Number(this.dataset.perUnit) || 0;
        const unit = Number(this.dataset.unit) || 100;
        const points = Math.floor((Number(v.price) * per) / unit + 1e-9);
        this.hidden = points < 1;
        const text = this.querySelector('[data-loyalty-text]');
        if (text) text.textContent = (this.dataset.text || '').replace('{points}', points.toLocaleString(document.documentElement.lang || undefined));
      };
      document.addEventListener('variant:change', this.onChange);
    }
    disconnectedCallback() {
      document.removeEventListener('variant:change', this.onChange);
    }
  });
})();
