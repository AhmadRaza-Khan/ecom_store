/* Back-in-stock alert block (store feature "back_in_stock"). */
(() => {
  if (customElements.get('back-in-stock')) return;
  const strings = (() => { try { return JSON.parse(document.getElementById('ThemeStrings')?.textContent || '{}'); } catch { return {}; } })();
  class BackInStock extends HTMLElement {
    connectedCallback() {
      this.form = this.querySelector('form');
      this.msg = this.querySelector('[data-msg]');
      document.addEventListener('variant:change', (e) => {
        const v = e.detail?.variant;
        if (!v) return;
        this.hidden = v.available;
        this.form.elements.variant_id.value = v.id;
        this.msg.hidden = true;
        this.form.querySelector('button').disabled = false;
      });
      this.form.addEventListener('change', (e) => {
        if (e.target.name !== 'channel') return;
        const wa = e.target.value === 'whatsapp';
        this.form.querySelector('[data-email]').hidden = wa;
        this.form.querySelector('[data-email]').required = !wa;
        this.form.querySelector('[data-phone]').hidden = !wa;
        this.form.querySelector('[data-phone]').required = wa;
      });
      this.form.addEventListener('submit', (e) => this.submit(e));
    }
    async submit(e) {
      e.preventDefault();
      if (!this.form.reportValidity()) return;
      const f = this.form.elements;
      const wa = f.channel?.value === 'whatsapp';
      const body = { variant_id: f.variant_id.value, website: f.website.value, accepts_marketing: !!f.accepts_marketing?.checked };
      if (wa) body.phone = f.phone.value; else body.email = f.email.value;
      const button = this.form.querySelector('button');
      button.disabled = true;
      try {
        const res = await fetch('/apps/back-in-stock', { method: 'POST', credentials: 'same-origin',
          headers: { 'Content-Type': 'application/json', Accept: 'application/json', 'X-Sooquna-Storefront': '1' }, body: JSON.stringify(body) });
        const data = await res.json().catch(() => ({}));
        this.msg.hidden = false;
        this.msg.textContent = res.ok ? (strings.restockDone || 'Done') : (data.errors?.[0]?.message || data.detail || strings.error);
        this.msg.classList.toggle('is-error', !res.ok);
        if (!res.ok) button.disabled = false;
      } catch {
        button.disabled = false;
      }
    }
  }
  customElements.define('back-in-stock', BackInStock);
})();
